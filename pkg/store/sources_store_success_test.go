package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const (
	successOtherSourceID = "rs-other"
	successSourceID      = "rs-success"
	// Reads of a result that must not depend on map iteration order.
	successOrderReads = 100
	// Wall clock gap before each refresh, so refresh times differ.
	successTimeStep = 2 * time.Millisecond
)

var errSuccessTestRefresh = errors.New("refresh failed")

// A reader of the time the data of a source dates from.
type successTimeReader struct {
	name string
	read func() time.Time
}

func makeSuccessTestStores() (*NeighborsStore, *RoutesStore) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: successOtherSourceID, Name: successOtherSourceID},
			{ID: successSourceID, Name: successSourceID},
		},
	}
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	routes := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	return neighbors, routes
}

// Runs one refresh of a source, failed when refreshErr is set,
// and returns the LastRefresh it leaves.
func refreshTestSource(
	t *testing.T,
	sourcesStore *SourcesStore,
	sourceID string,
	refreshErr error,
) time.Time {
	t.Helper()
	time.Sleep(successTimeStep)
	if err := sourcesStore.LockSource(sourceID); err != nil {
		t.Fatal(err)
	}
	if refreshErr != nil {
		sourcesStore.RefreshError(sourceID, refreshErr)
	} else if err := sourcesStore.RefreshSuccess(sourceID); err != nil {
		t.Fatal(err)
	}
	status, err := sourcesStore.GetStatus(sourceID)
	if err != nil {
		t.Fatal(err)
	}
	return status.LastRefresh
}

func neighborsUpdatedAt(stats *api.NeighborsStoreStats, name string) time.Time {
	for _, rs := range stats.RouteServers {
		if rs.Name == name {
			return rs.UpdatedAt
		}
	}
	return time.Time{}
}

func routesUpdatedAt(stats *api.RoutesStoreStats, name string) time.Time {
	for _, rs := range stats.RouteServers {
		if rs.Name == name {
			return rs.UpdatedAt
		}
	}
	return time.Time{}
}

// The readers of each store that date the data of successSourceID.
func makeSuccessTimeReaders(
	neighbors *NeighborsStore,
	routes *RoutesStore,
) map[string][]successTimeReader {
	ctx := context.Background()
	return map[string][]successTimeReader{
		"neighbors": {
			{"CachedAt", func() time.Time { return neighbors.CachedAt(ctx) }},
			{"SourceCachedAt", func() time.Time { return neighbors.SourceCachedAt(successSourceID) }},
			{"Stats UpdatedAt", func() time.Time {
				return neighborsUpdatedAt(neighbors.Stats(ctx), successSourceID)
			}},
		},
		"routes": {
			{"CachedAt", func() time.Time { return routes.CachedAt(ctx) }},
			{"Stats UpdatedAt", func() time.Time {
				return routesUpdatedAt(routes.Stats(ctx), successSourceID)
			}},
		},
	}
}

func storeSources(
	neighbors *NeighborsStore,
	routes *RoutesStore,
) map[string]*SourcesStore {
	return map[string]*SourcesStore{
		"neighbors": neighbors.sources,
		"routes":    routes.sources,
	}
}

func TestSuccessTimeKeptOnFailedRefresh(t *testing.T) {
	neighbors, routes := makeSuccessTestStores()
	readers := makeSuccessTimeReaders(neighbors, routes)
	for storeName, sourcesStore := range storeSources(neighbors, routes) {
		t.Run(storeName, func(t *testing.T) {
			success := refreshTestSource(t, sourcesStore, successSourceID, nil)
			refreshTestSource(t, sourcesStore, successOtherSourceID, nil)
			failed := refreshTestSource(t, sourcesStore, successSourceID, errSuccessTestRefresh)
			if !failed.After(success) {
				t.Fatalf("fixture: LastRefresh %s did not move past the success at %s",
					failed, success)
			}
			for _, reader := range readers[storeName] {
				if got := reader.read(); !got.Equal(success) {
					t.Errorf("%s after a failed refresh: got %s, want the success at %s",
						reader.name, got, success)
				}
			}
		})
	}
}

func TestSuccessTimeMovesOnSuccessfulRefresh(t *testing.T) {
	neighbors, routes := makeSuccessTestStores()
	readers := makeSuccessTimeReaders(neighbors, routes)
	for storeName, sourcesStore := range storeSources(neighbors, routes) {
		t.Run(storeName, func(t *testing.T) {
			first := refreshTestSource(t, sourcesStore, successSourceID, nil)
			refreshTestSource(t, sourcesStore, successOtherSourceID, nil)
			again := refreshTestSource(t, sourcesStore, successSourceID, nil)
			refreshTestSource(t, sourcesStore, successOtherSourceID, nil)
			if !again.After(first) {
				t.Fatalf("fixture: LastRefresh %s did not move past the first success at %s",
					again, first)
			}
			for _, reader := range readers[storeName] {
				if got := reader.read(); !got.Equal(again) {
					t.Errorf("%s after a second success: got %s, want %s",
						reader.name, got, again)
				}
			}
		})
	}
}

func TestCachedAtSkipsSourcesWithoutData(t *testing.T) {
	ctx := context.Background()

	neighbors, _ := makeSuccessTestStores()
	if got := neighbors.CachedAt(ctx); !got.IsZero() {
		t.Errorf("no refresh yet: got %s, want the zero time", got)
	}

	refreshTestSource(t, neighbors.sources, successOtherSourceID, errSuccessTestRefresh)
	refreshTestSource(t, neighbors.sources, successSourceID, errSuccessTestRefresh)
	if got := neighbors.CachedAt(ctx); !got.IsZero() {
		t.Errorf("only failed refreshes: got %s, want the zero time", got)
	}

	success := refreshTestSource(t, neighbors.sources, successSourceID, nil)
	for read := 0; read < successOrderReads; read++ {
		if got := neighbors.CachedAt(ctx); !got.Equal(success) {
			t.Fatalf("one source with data, one only failed, read %d: got %s, want the success at %s",
				read, got, success)
		}
	}
}
