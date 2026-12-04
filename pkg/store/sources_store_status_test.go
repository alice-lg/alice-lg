package store

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const (
	statusReadIterations = 200
	statusRefreshGap     = time.Millisecond
	statusSourceID       = "rs1"
)

var (
	errStatusTestRefresh = errors.New("refresh failed")

	// statusReadSink keeps the compiler from dropping the field reads.
	statusReadSink int64
)

func makeStatusTestConfig() *config.Config {
	return &config.Config{
		Sources: []*config.SourceConfig{
			{ID: statusSourceID, Name: statusSourceID},
		},
	}
}

func makeStatusTestStores() (*NeighborsStore, *RoutesStore) {
	cfg := makeStatusTestConfig()
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	routes := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	return neighbors, routes
}

// Backend that finishes a refresh while Stats counts the neighbors.
type refreshDuringCountBackend struct {
	NeighborsStoreBackend
	refresh func()
}

func (b *refreshDuringCountBackend) CountNeighborsAt(
	ctx context.Context,
	sourceID string,
) (int, error) {
	if b.refresh != nil {
		b.refresh()
	}
	return b.NeighborsStoreBackend.CountNeighborsAt(ctx, sourceID)
}

func TestGetStatusReturnsCopy(t *testing.T) {
	neighbors, _ := makeStatusTestStores()

	status, err := neighbors.GetStatus(statusSourceID)
	if err != nil {
		t.Fatal(err)
	}
	status.State = StateBusy
	status.Initialized = true

	again, err := neighbors.GetStatus(statusSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if again.State != StateInit {
		t.Errorf("store state changed through a returned status: %s", again.State)
	}
	if again.Initialized {
		t.Error("store initialized flag changed through a returned status")
	}
}

func TestGetStatusUnknownSource(t *testing.T) {
	neighbors, _ := makeStatusTestStores()
	status, err := neighbors.GetStatus("unknown")
	if err == nil || status != nil {
		t.Errorf("expected nil status and an error, got %v, %v", status, err)
	}
}

// Every reader that goes through GetStatus runs while both stores'
// source moves through busy, ready and error. Run with -race.
func TestGetStatusReadersDuringRefresh(t *testing.T) {
	neighbors, routes := makeStatusTestStores()
	ctx := context.Background()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, sources := range []*SourcesStore{neighbors.sources, routes.sources} {
		wg.Add(1)
		go func(sources *SourcesStore) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = sources.LockSource(statusSourceID)
				_ = sources.RefreshSuccess(statusSourceID)
				_ = sources.LockSource(statusSourceID)
				sources.RefreshError(statusSourceID, errStatusTestRefresh)
				runtime.Gosched()
			}
		}(sources)
	}

	for range statusReadIterations {
		for _, sources := range []*SourcesStore{neighbors.sources, routes.sources} {
			status, err := sources.GetStatus(statusSourceID)
			if err != nil {
				t.Fatal(err)
			}
			// Handlers do other work between fetching and reading a status.
			runtime.Gosched()
			statusReadSink += status.LastRefresh.UnixNano() +
				int64(status.LastRefreshDuration) + int64(status.State)
		}
		neighbors.Stats(ctx)
		routes.Stats(ctx)
	}
	close(stop)
	wg.Wait()
}

// Each route server entry must take its state and update time from
// one status read, even when a refresh ends between the two fields.
func TestNeighborsStatsOneStatusPerEntry(t *testing.T) {
	backend := &refreshDuringCountBackend{
		NeighborsStoreBackend: memory.NewNeighborsBackend(),
	}
	neighbors := NewNeighborsStore(makeStatusTestConfig(), backend)
	if err := neighbors.sources.RefreshSuccess(statusSourceID); err != nil {
		t.Fatal(err)
	}
	if err := neighbors.sources.LockSource(statusSourceID); err != nil {
		t.Fatal(err)
	}
	busy, err := neighbors.GetStatus(statusSourceID)
	if err != nil {
		t.Fatal(err)
	}
	busyAt, busyState := busy.LastRefresh, busy.State.String()
	backend.refresh = func() {
		time.Sleep(statusRefreshGap)
		if err := neighbors.sources.RefreshSuccess(statusSourceID); err != nil {
			t.Error(err)
		}
	}

	stats := neighbors.Stats(context.Background())

	refreshed, err := neighbors.GetStatus(statusSourceID)
	if err != nil {
		t.Fatal(err)
	}
	refreshedAt, refreshedState := refreshed.LastRefresh, refreshed.State.String()
	if refreshedAt.Equal(busyAt) {
		t.Fatalf("the refresh during Stats left LastRefresh unchanged at %s", refreshedAt)
	}
	if len(stats.RouteServers) != 1 {
		t.Fatalf("expected one route server in the stats, got %d", len(stats.RouteServers))
	}
	entry := stats.RouteServers[0]
	fromBusy := entry.State == busyState && entry.UpdatedAt.Equal(busyAt)
	fromRefreshed := entry.State == refreshedState && entry.UpdatedAt.Equal(refreshedAt)
	if !fromBusy && !fromRefreshed {
		t.Errorf("stats paired state %s with updated_at %s, the store held %s at %s, then %s at %s",
			entry.State, entry.UpdatedAt.Format(time.RFC3339Nano),
			busyState, busyAt.Format(time.RFC3339Nano),
			refreshedState, refreshedAt.Format(time.RFC3339Nano))
	}
}
