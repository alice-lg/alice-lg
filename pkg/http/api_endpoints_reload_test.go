package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/julienschmidt/httprouter"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

// Collect the route server IDs from a list response, sorted so
// the assertion does not depend on the response ordering.
func routeServerIDs(res response) []string {
	rs, ok := res.(api.RouteServersResponse)
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(rs.RouteServers))
	for _, s := range rs.RouteServers {
		ids = append(ids, s.ID)
	}
	sort.Strings(ids)
	return ids
}

// TestApiRouteServersListFollowsReload proves the route server
// list tracks a configuration reload, so a source added on
// SIGHUP is served and a removed one disappears, without a
// restart.
func TestApiRouteServersListFollowsReload(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "rs1", Name: "rs1"},
			{ID: "rs2", Name: "rs2"},
		},
	}
	s := &Server{cfg: cfg, sources: store.NewSourcesRegistry(cfg)}

	res, err := s.apiRouteServersList(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := routeServerIDs(res)
	if len(ids) != 2 || ids[0] != "rs1" || ids[1] != "rs2" {
		t.Fatal("expected rs1 and rs2, got", ids)
	}

	// Drop rs1, keep rs2, add rs3.
	s.sources.Reconcile(&config.Config{
		Sources: []*config.SourceConfig{
			{ID: "rs2", Name: "rs2"},
			{ID: "rs3", Name: "rs3"},
		},
	})

	res, err = s.apiRouteServersList(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids = routeServerIDs(res)
	if len(ids) != 2 || ids[0] != "rs2" || ids[1] != "rs3" {
		t.Error("expected rs2 and rs3 after the reload, got", ids)
	}

	// The configuration loaded at startup is never rewritten,
	// which is why the API cannot be served from it.
	if len(cfg.Sources) != 2 || cfg.Sources[0].ID != "rs1" {
		t.Error("startup config should be untouched, got", cfg.Sources)
	}
}

// unavailableBirdwatcher returns a birdwatcher source backed by a
// test server that fails every request.
func unavailableBirdwatcher(t *testing.T, id string) *config.SourceConfig {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
	t.Cleanup(srv.Close)

	src := &config.SourceConfig{
		ID:      id,
		Name:    id,
		Type:    config.SourceTypeBird,
		Backend: config.SourceBackendBirdwatcher,
	}
	src.Birdwatcher.API = srv.URL + "/"
	src.Birdwatcher.Type = "multi_table"
	return src
}

// TestApiEndpointsFollowReload proves the endpoints that query a
// route server directly resolve it through the reloaded sources:
// a removed source is not found and an added one is queried.
func TestApiEndpointsFollowReload(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{unavailableBirdwatcher(t, "rs1")},
	}
	s := &Server{
		cfg:            cfg,
		sources:        store.NewSourcesRegistry(cfg),
		neighborsStore: store.NewNeighborsStore(cfg, memory.NewNeighborsBackend()),
	}
	s.sources.Reconcile(&config.Config{
		Sources: []*config.SourceConfig{unavailableBirdwatcher(t, "rs2")},
	})

	endpoints := map[string]func(context.Context, *http.Request, httprouter.Params) (response, error){
		"neighbors list":      s.apiNeighborsList,
		"routes filtered":     s.apiRoutesListFiltered,
		"routes not exported": s.apiRoutesListNotExported,
		"routes received":     s.apiRoutesListReceived,
		"route server status": s.apiRouteServerStatusShow,
	}
	for name, endpoint := range endpoints {
		call := func(rsID string) error {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			params := httprouter.Params{
				{Key: "id", Value: rsID},
				{Key: "neighborId", Value: "n1"},
			}
			_, err := endpoint(context.Background(), req, params)
			return err
		}
		if err := call("rs1"); !errors.Is(err, ErrSourceNotFound) {
			t.Errorf("%s: expected the removed rs1 not found, got %v", name, err)
		}
		if err := call("rs2"); err == nil || errors.Is(err, ErrSourceNotFound) {
			t.Errorf("%s: expected the added rs2 to be queried, got %v", name, err)
		}
	}
}
