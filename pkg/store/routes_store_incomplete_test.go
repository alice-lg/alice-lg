package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources"
	"github.com/alice-lg/alice-lg/pkg/sources/birdwatcher"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const (
	incompleteAPIMeta = `"api": {"Version": "2.2.4", "result_from_cache": false,
		"cache_status": {"cached_at": {"date": "2026-11-23T00:00:00Z"}}},
		"ttl": "2026-11-23T00:05:00Z"`
	incompleteFailingPath = "/routes/filtered/R192_0_2_2"
	incompleteServerTime  = "2006-01-02T15:04:05.999999999Z07:00"
	incompleteSourceID    = "rs-incomplete"
)

// Modes of the fake birdwatcher: every request answers, the filtered
// routes of the second protocol fail, or every request fails.
const (
	dumpComplete = iota
	dumpOneFetchFails
	dumpServerDown
)

// A multi table birdwatcher with two BGP protocols, which fails
// requests as its mode says.
type incompleteDumpServer struct {
	sync.Mutex
	mode int
}

func (s *incompleteDumpServer) setMode(mode int) {
	s.Lock()
	defer s.Unlock()
	s.mode = mode
}

func (s *incompleteDumpServer) ServeHTTP(res http.ResponseWriter, req *http.Request) {
	s.Lock()
	mode := s.mode
	s.Unlock()
	if mode == dumpServerDown ||
		(mode == dumpOneFetchFails && req.URL.Path == incompleteFailingPath) {
		http.Error(res, "internal error", http.StatusInternalServerError)
		return
	}
	res.Header().Set("Content-Type", "application/json")
	route := `{"network": %q, "gateway": %q, "from_protocol": %q}`
	switch req.URL.Path {
	case "/protocols":
		fmt.Fprintf(res, `{%s, "protocols": {
			"R192_0_2_1": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.1", "table": "T192_0_2_1"},
			"R192_0_2_2": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.2", "table": "T192_0_2_2"}}}`,
			incompleteAPIMeta)
	case "/routes/filtered/R192_0_2_1":
		fmt.Fprintf(res, `{%s, "routes": [`+route+`]}`, incompleteAPIMeta, "203.0.113.0/25", "192.0.2.1", "R192_0_2_1")
	case "/routes/filtered/R192_0_2_2":
		fmt.Fprintf(res, `{%s, "routes": [`+route+`]}`, incompleteAPIMeta, "203.0.113.128/25", "192.0.2.2", "R192_0_2_2")
	case "/routes/pipe/filtered":
		fmt.Fprintf(res, `{%s, "routes": []}`, incompleteAPIMeta)
	case "/routes/table/master4":
		fmt.Fprintf(res, `{%s, "routes": [`+route+`]}`, incompleteAPIMeta, "198.51.100.0/24", "192.0.2.1", "R192_0_2_1")
	default:
		http.NotFound(res, req)
	}
}

func TestRoutesStoreKeepsIncompleteDump(t *testing.T) {
	server := &incompleteDumpServer{}
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)

	cfg := &config.Config{
		Sources: []*config.SourceConfig{{
			ID:      incompleteSourceID,
			Name:    incompleteSourceID,
			Backend: config.SourceBackendBirdwatcher,
			Birdwatcher: birdwatcher.Config{
				API:        httpServer.URL,
				MainTable:  "master4",
				ServerTime: incompleteServerTime,
				Type:       "multi_table",
			},
		}},
	}
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	backend := memory.NewRoutesBackend()
	routes := NewRoutesStore(neighbors, cfg, backend)

	// The neighbors are in place, so the refresh does not wait for them.
	ctx := context.Background()
	if err := neighbors.backend.SetNeighbors(ctx, incompleteSourceID, api.Neighbors{
		{ID: "R192_0_2_1"},
		{ID: "R192_0_2_2"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := neighbors.sources.RefreshSuccess(incompleteSourceID); err != nil {
		t.Fatal(err)
	}

	// Steps run in order on one store, as consecutive refreshes.
	steps := []struct {
		name           string
		mode           int
		wantState      State
		wantFiltered   uint
		wantIncomplete bool
	}{
		{
			name:           "filtered routes of one protocol fail",
			mode:           dumpOneFetchFails,
			wantState:      StateReady,
			wantFiltered:   1,
			wantIncomplete: true,
		},
		{
			name:           "route server fails after an incomplete refresh",
			mode:           dumpServerDown,
			wantState:      StateError,
			wantFiltered:   1,
			wantIncomplete: true,
		},
		{
			name:         "all filtered routes answer again",
			mode:         dumpComplete,
			wantState:    StateReady,
			wantFiltered: 2,
		},
		{
			name:         "route server fails after a complete refresh",
			mode:         dumpServerDown,
			wantState:    StateError,
			wantFiltered: 2,
		},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			server.setMode(step.mode)
			if err := routes.sources.LockSource(incompleteSourceID); err != nil {
				t.Fatal(err)
			}
			// A failed refresh is recorded as safeUpdateSource does.
			err := routes.updateSource(ctx, routes.sources.Get(incompleteSourceID))
			if err != nil && step.wantState != StateError {
				t.Fatalf("refresh failed: %v", err)
			}
			if err == nil && step.wantState == StateError {
				t.Fatal("fixture: the refresh did not fail")
			}
			if err != nil {
				routes.sources.RefreshError(incompleteSourceID, err)
			}

			imported, filtered, err := backend.CountRoutesAt(ctx, incompleteSourceID)
			if err != nil {
				t.Fatalf("no routes stored: %v", err)
			}
			if imported != 1 || filtered != step.wantFiltered {
				t.Errorf("expected 1 imported and %d filtered routes stored, got %d and %d",
					step.wantFiltered, imported, filtered)
			}

			status, err := routes.sources.GetStatus(incompleteSourceID)
			if err != nil {
				t.Fatal(err)
			}
			if status.State != step.wantState || !status.Initialized {
				t.Errorf("expected an initialized %s source, got %s (initialized %t)",
					step.wantState, status.State, status.Initialized)
			}
			apiStatus := routes.Status(ctx).Sources[incompleteSourceID]
			if apiStatus.Incomplete != step.wantIncomplete {
				t.Errorf("expected incomplete %t in the store status, got %t",
					step.wantIncomplete, apiStatus.Incomplete)
			}
			if step.wantState == StateError {
				return
			}
			lastErr, _ := status.LastError.(error)
			if !step.wantIncomplete {
				if status.LastError != nil {
					t.Errorf("a complete refresh kept the error: %v", status.LastError)
				}
				return
			}
			if !errors.Is(lastErr, sources.ErrRoutesIncomplete) {
				t.Errorf("expected the status error to wrap ErrRoutesIncomplete, got: %v", status.LastError)
			}
			if lastErr == nil || !strings.Contains(lastErr.Error(), "R192_0_2_2") {
				t.Errorf("status error does not name the failed fetch: %v", status.LastError)
			}
		})
	}
}
