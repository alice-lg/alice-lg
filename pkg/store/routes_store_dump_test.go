package store

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources"
	"github.com/alice-lg/alice-lg/pkg/sources/birdwatcher"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

// The handler gets every dump, including those which are
// incomplete, but is not invoked if fetching the routes failed.
func TestRoutesStoreOnRoutesDump(t *testing.T) {
	server := &incompleteDumpServer{}
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)

	const id = "rs-dump"
	cfg := &config.Config{
		Sources: []*config.SourceConfig{{
			ID:      id,
			Backend: config.SourceBackendBirdwatcher,
			Birdwatcher: birdwatcher.Config{
				API:        httpServer.URL,
				MainTable:  "master4",
				ServerTime: incompleteServerTime,
				Type:       "multi_table",
			},
		}},
	}
	ctx := context.Background()
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	// The second neighbor is not visible
	if err := neighbors.backend.SetNeighbors(
		ctx, id, api.Neighbors{{ID: "R192_0_2_1"}}); err != nil {
		t.Fatal(err)
	}
	if err := neighbors.sources.RefreshSuccess(id); err != nil {
		t.Fatal(err)
	}

	var dump *RoutesDump
	routes := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	routes.OnRoutesDump(func(_ context.Context, d *RoutesDump) { dump = d })

	if err := routes.updateSource(ctx, cfg.Sources[0]); err != nil {
		t.Fatal(err)
	}
	if dump == nil || dump.SourceID != id || dump.Err != nil ||
		len(dump.Imported) != 1 || len(dump.Filtered) != 2 {
		t.Fatalf("unexpected dump: %+v", dump)
	}
	if len(dump.Neighbors) != 1 || dump.Neighbors["R192_0_2_1"] == nil {
		t.Error("unexpected neighbors:", dump.Neighbors)
	}
	if dump.FetchStarted.IsZero() || dump.FetchFinished.Before(dump.FetchStarted) {
		t.Error("unexpected times:", dump.FetchStarted, dump.FetchFinished)
	}

	server.setMode(dumpOneFetchFails)
	if err := routes.updateSource(ctx, cfg.Sources[0]); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(dump.Err, sources.ErrRoutesIncomplete) {
		t.Error("the dump should be incomplete, got:", dump.Err)
	}

	dump = nil
	server.setMode(dumpServerDown)
	if err := routes.updateSource(ctx, cfg.Sources[0]); err == nil {
		t.Error("the refresh should have failed")
	}
	if dump != nil {
		t.Error("there should be no dump:", dump)
	}
}
