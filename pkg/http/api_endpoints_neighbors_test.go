package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/julienschmidt/httprouter"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources/openbgpd"
	"github.com/alice-lg/alice-lg/pkg/store"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const (
	// Longer than the refresh jitter of up to 29 s before the first fill.
	neighborsTestFillTimeout      = 35 * time.Second
	neighborsTestPollInterval     = 10 * time.Millisecond
	neighborsTestShowNeighborBody = `{"neighbors": []}`
	neighborsTestShowNeighborPath = "/v1/bgpd/show/neighbor"
	neighborsTestSourceID         = "rs1"
)

// With forced refresh on, cached_at must carry the time of the refresh
// the request ran, not the time of the store's earlier fill.
func TestAPINeighborsListCachedAtWithForcedRefresh(t *testing.T) {
	var requests atomic.Int32
	routeServer := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != neighborsTestShowNeighborPath {
				http.NotFound(w, r)
				return
			}
			requests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(neighborsTestShowNeighborBody))
		}))
	t.Cleanup(routeServer.Close)

	cfg := &config.Config{
		Server: config.ServerConfig{EnableNeighborsStatusRefresh: true},
		Sources: []*config.SourceConfig{{
			Backend: config.SourceBackendOpenBGPDStateServer,
			ID:      neighborsTestSourceID,
			Name:    neighborsTestSourceID,
			OpenBGPD: openbgpd.Config{
				API:  routeServer.URL,
				ID:   neighborsTestSourceID,
				Name: neighborsTestSourceID,
			},
		}},
	}
	neighborsStore := store.NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	s := NewServer(cfg, nil, nil, neighborsStore)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go neighborsStore.Start(ctx)
	deadline := time.Now().Add(neighborsTestFillTimeout)
	for !neighborsStore.IsInitialized(neighborsTestSourceID) {
		if time.Now().After(deadline) {
			t.Fatal("the neighbors store never filled from the test route server")
		}
		time.Sleep(neighborsTestPollInterval)
	}
	filled, err := neighborsStore.GetStatus(neighborsTestSourceID)
	if err != nil {
		t.Fatal(err)
	}
	filledAt := filled.LastRefresh

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	params := httprouter.Params{{Key: "id", Value: neighborsTestSourceID}}
	res, err := s.apiNeighborsList(ctx, req, params)
	if err != nil {
		t.Fatal(err)
	}

	if got := requests.Load(); got != 2 {
		t.Fatalf("expected the fill and one forced refresh, the route server saw %d requests", got)
	}
	refreshed, err := neighborsStore.GetStatus(neighborsTestSourceID)
	if err != nil {
		t.Fatal(err)
	}
	refreshedAt := refreshed.LastRefresh
	if refreshedAt.Equal(filledAt) {
		t.Fatalf("the forced refresh left LastRefresh unchanged at %s", refreshedAt)
	}
	neighborsResponse, ok := res.(*api.NeighborsResponse)
	if !ok {
		t.Fatalf("expected a neighbors response, got %T", res)
	}
	cachedAt := neighborsResponse.Meta.CacheStatus.CachedAt
	if !cachedAt.Equal(refreshedAt) {
		t.Errorf("cached_at is %s, the forced refresh ran at %s and the fill at %s",
			cachedAt.Format(time.RFC3339Nano),
			refreshedAt.Format(time.RFC3339Nano),
			filledAt.Format(time.RFC3339Nano))
	}
}
