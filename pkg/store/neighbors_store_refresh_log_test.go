package store

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources/openbgpd"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const (
	refreshLogAnsweringSourceID   = "rs-answering"
	refreshLogFailedLine          = "refreshing neighbors from " + refreshLogUnavailableSourceID + " failed"
	refreshLogRefreshedLine       = "refreshed neighbors from "
	refreshLogUnavailableSourceID = "rs-unavailable"
)

// Runs one neighbors refresh from a state server served by handler and
// returns what the refresh logged.
func refreshNeighborsLog(
	t *testing.T,
	sourceID string,
	handler http.HandlerFunc,
) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	cfg := &config.Config{
		Sources: []*config.SourceConfig{{
			Backend: config.SourceBackendOpenBGPDStateServer,
			ID:      sourceID,
			Name:    sourceID,
			OpenBGPD: openbgpd.Config{
				API:  server.URL,
				ID:   sourceID,
				Name: sourceID,
			},
		}},
	}
	store := NewNeighborsStore(cfg, memory.NewNeighborsBackend())

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	store.safeUpdateSource(context.Background(), sourceID)
	return logged.String()
}

func TestNeighborsRefreshSuccessLogsRefreshedLine(t *testing.T) {
	output := refreshNeighborsLog(t, refreshLogAnsweringSourceID,
		func(res http.ResponseWriter, _ *http.Request) {
			res.Header().Set("Content-Type", "application/json")
			fmt.Fprint(res, `{"neighbors": []}`)
		})

	refreshed := refreshLogRefreshedLine + refreshLogAnsweringSourceID
	if !strings.Contains(output, refreshed) {
		t.Errorf("a successful refresh did not log %q: %q", refreshed, output)
	}
}

func TestNeighborsRefreshFailureLogsNoRefreshedLine(t *testing.T) {
	output := refreshNeighborsLog(t, refreshLogUnavailableSourceID,
		func(res http.ResponseWriter, _ *http.Request) {
			http.Error(res, "unavailable", http.StatusServiceUnavailable)
		})

	if !strings.Contains(output, refreshLogFailedLine) {
		t.Fatalf("fixture: the refresh did not fail: %q", output)
	}
	refreshed := refreshLogRefreshedLine + refreshLogUnavailableSourceID
	if strings.Contains(output, refreshed) {
		t.Errorf("a failed refresh logged %q: %q", refreshed, output)
	}
}
