package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

// TestSourcesStoreReconcileAddsAndRemoves proves that reconcile
// computes the correct add and remove sets, preserves the status
// of surviving sources, and reuses their SourceConfig instance.
func TestSourcesStoreReconcileAddsAndRemoves(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1"},
			{ID: "src2", Name: "src2"},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)

	// Warm src2 so we can prove its status survives a reconcile.
	if err := s.LockSource("src2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshSuccess("src2"); err != nil {
		t.Fatal(err)
	}

	newCfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src2", Name: "src2"},
			{ID: "src3", Name: "src3"},
		},
	}
	added, changed, removed := s.reconcile(newCfg)

	if len(added) != 1 || added[0] != "src3" {
		t.Error("expected added [src3], got", added)
	}
	if len(changed) != 0 {
		t.Error("expected no changed sources, got", changed)
	}
	if len(removed) != 1 || removed[0] != "src1" {
		t.Error("expected removed [src1], got", removed)
	}
	if s.Exists("src1") {
		t.Error("src1 should have been removed")
	}
	if !s.Exists("src2") || !s.Exists("src3") {
		t.Error("src2 and src3 should be present")
	}

	// The surviving source keeps its original config instance.
	if s.sources["src2"] != cfg.Sources[1] {
		t.Error("src2 config pointer should be preserved across reconcile")
	}

	// The surviving source keeps its warm (initialized) status.
	st2, err := s.GetStatus("src2")
	if err != nil {
		t.Fatal(err)
	}
	if !st2.Initialized {
		t.Error("src2 status should remain initialized across reconcile")
	}

	// The new source starts fresh with the store's refresh interval.
	st3, err := s.GetStatus("src3")
	if err != nil {
		t.Fatal(err)
	}
	if st3.Initialized {
		t.Error("src3 should not be initialized yet")
	}
	if st3.RefreshInterval != time.Minute {
		t.Error("src3 should inherit the refresh interval")
	}
}

// TestSourcesStoreReconcileNoChange proves a reconcile against an
// identical configuration is a no-op.
func TestSourcesStoreReconcileNoChange(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1"},
			{ID: "src2", Name: "src2"},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)

	added, changed, removed := s.reconcile(cfg)
	if len(added) != 0 || len(changed) != 0 || len(removed) != 0 {
		t.Error(
			"expected no changes, got added", added,
			"changed", changed, "removed", removed)
	}
}

// TestRoutesStoreReconcilePurgesRemovedSource proves that routes
// for a removed source are purged from the backend, so stale routes
// no longer surface in a prefix lookup.
func TestRoutesStoreReconcilePurgesRemovedSource(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore() // imports rs1 routes

	before, err := s.LookupPrefix(ctx, "193.200.", api.NewSearchFilters())
	if err != nil {
		t.Fatal(err)
	}
	if len(before) == 0 {
		t.Fatal("expected rs1 routes before reconcile")
	}

	// Drop rs1, keep rs2, add rs3.
	cfg := &config.Config{
		Server: config.ServerConfig{RoutesStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{
			{ID: "rs2", Name: "rs2"},
			{ID: "rs3", Name: "rs3"},
		},
	}
	s.Reconcile(ctx, cfg)

	if s.sources.Exists("rs1") {
		t.Error("rs1 should have been removed from the source set")
	}
	if !s.sources.Exists("rs3") {
		t.Error("rs3 should have been added to the source set")
	}

	after, err := s.LookupPrefix(ctx, "193.200.", api.NewSearchFilters())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Error("expected rs1 routes to be purged, got", len(after))
	}
}

// TestNeighborsStoreReconcilePurgesRemovedSource proves that
// neighbors for a removed source are purged from the backend.
func TestNeighborsStoreReconcilePurgesRemovedSource(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore() // rs1 and rs2 populated

	if _, err := s.backend.GetNeighborsAt(ctx, "rs1"); err != nil {
		t.Fatal("expected rs1 neighbors before reconcile:", err)
	}

	// Drop rs1, keep rs2.
	cfg := &config.Config{
		Server: config.ServerConfig{NeighborsStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{
			{ID: "rs2", Name: "rs2"},
		},
	}
	s.Reconcile(ctx, cfg)

	if s.sources.Exists("rs1") {
		t.Error("rs1 should have been removed from the source set")
	}
	// Assert against the backend directly: the store level
	// GetNeighborsAt would report the source as uninitialized
	// regardless of whether the backend was purged.
	if _, err := s.backend.GetNeighborsAt(ctx, "rs1"); err == nil {
		t.Error("expected rs1 neighbors to be purged from the backend")
	}
	if _, err := s.backend.GetNeighborsAt(ctx, "rs2"); err != nil {
		t.Error("rs2 neighbors should remain:", err)
	}
}

// flakyPurgeNeighborsBackend is an in-memory neighbors backend whose
// RemoveSource fails while fail is set, as a database error would.
type flakyPurgeNeighborsBackend struct {
	*memory.NeighborsBackend
	fail bool
}

func (b *flakyPurgeNeighborsBackend) RemoveSource(ctx context.Context, id string) error {
	if b.fail {
		return errors.New("purge failed")
	}
	return b.NeighborsBackend.RemoveSource(ctx, id)
}

// flakyPurgeRoutesBackend is an in-memory routes backend whose
// RemoveSource fails while fail is set, and that records AddSource.
type flakyPurgeRoutesBackend struct {
	*memory.RoutesBackend
	fail  bool
	added []string
}

func (b *flakyPurgeRoutesBackend) AddSource(ctx context.Context, id string) error {
	b.added = append(b.added, id)
	return b.RoutesBackend.AddSource(ctx, id)
}

func (b *flakyPurgeRoutesBackend) RemoveSource(ctx context.Context, id string) error {
	if b.fail {
		return errors.New("purge failed")
	}
	return b.RoutesBackend.RemoveSource(ctx, id)
}

// TestNeighborsStoreSearchesSkipSourceWithFailedPurge proves the
// neighbor searches skip an edited source whose purge failed, and
// search it again once a refresh has replaced its neighbors.
func TestNeighborsStoreSearchesSkipSourceWithFailedPurge(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore() // rs1 and rs2 populated
	s.backend = &flakyPurgeNeighborsBackend{NeighborsBackend: s.backend.(*memory.NeighborsBackend), fail: true}

	s.Reconcile(ctx, &config.Config{
		Server: config.ServerConfig{NeighborsStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{
			{ID: "rs1", Name: "rs1 edited"},
			{ID: "rs2", Name: "rs2"},
		},
	})
	if _, err := s.backend.GetNeighborsAt(ctx, "rs1"); err != nil {
		t.Fatal("expected the failed purge to leave rs1 neighbors:", err)
	}

	lookup, err := s.LookupNeighbors(ctx, "Peer")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lookup["rs1"]; ok {
		t.Error("the lookup should skip rs1 until it is refreshed")
	}
	filtered, err := s.FilterNeighbors(ctx, api.NeighborFilterFromQueryString("asn=31078"))
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 0 {
		t.Errorf("the filter should skip rs1 until it is refreshed, got %d neighbors", len(filtered))
	}

	// A refresh replaces the neighbors the failed purge left.
	replacement := api.Neighbors{&api.Neighbor{ID: "new1", ASN: 65099, Description: "Peer replacement"}}
	if err := s.backend.SetNeighbors(ctx, "rs1", replacement); err != nil {
		t.Fatal(err)
	}
	if err := s.sources.RefreshSuccess("rs1"); err != nil {
		t.Fatal(err)
	}
	lookup, err = s.LookupNeighbors(ctx, "Peer")
	if err != nil {
		t.Fatal(err)
	}
	if got := lookup["rs1"]; len(got) != 1 || got[0].ID != "new1" {
		t.Errorf("the lookup should return only the replacement neighbor of rs1, got %v", got)
	}
	for query, want := range map[string]int{"asn=65099": 1, "asn=31078": 0} {
		filtered, err := s.FilterNeighbors(ctx, api.NeighborFilterFromQueryString(query))
		if err != nil {
			t.Fatal(err)
		}
		if len(filtered) != want {
			t.Errorf("filter %s: expected %d neighbors, got %d", query, want, len(filtered))
		}
	}
}

// TestNeighborsStoreReconcileRetriesFailedPurge proves a removed
// source whose purge failed is purged on the next reconcile, even
// when the configuration has not changed since.
func TestNeighborsStoreReconcileRetriesFailedPurge(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore() // rs1 and rs2 populated
	be := &flakyPurgeNeighborsBackend{NeighborsBackend: s.backend.(*memory.NeighborsBackend), fail: true}
	s.backend = be
	cfg := &config.Config{
		Server:  config.ServerConfig{NeighborsStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{{ID: "rs2", Name: "rs2"}},
	}

	s.Reconcile(ctx, cfg)
	if _, err := be.GetNeighborsAt(ctx, "rs1"); err != nil {
		t.Fatal("expected the failed purge to leave rs1 neighbors:", err)
	}

	be.fail = false
	s.Reconcile(ctx, cfg)
	if _, err := be.GetNeighborsAt(ctx, "rs1"); err == nil {
		t.Error("expected the next reconcile to purge rs1")
	}
}

// TestRoutesStoreReconcileRetriesFailedPurge proves the same for
// the routes of a removed source.
func TestRoutesStoreReconcileRetriesFailedPurge(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore() // rs1 has routes
	be := &flakyPurgeRoutesBackend{RoutesBackend: s.backend.(*memory.RoutesBackend), fail: true}
	s.backend = be
	cfg := &config.Config{
		Server:  config.ServerConfig{RoutesStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{{ID: "rs2", Name: "rs2"}},
	}

	s.Reconcile(ctx, cfg)
	if _, _, err := be.CountRoutesAt(ctx, "rs1"); err != nil {
		t.Fatal("expected the failed purge to leave rs1 routes:", err)
	}

	be.fail = false
	s.Reconcile(ctx, cfg)
	if _, _, err := be.CountRoutesAt(ctx, "rs1"); !errors.Is(err, sources.ErrSourceNotFound) {
		t.Errorf("expected the next reconcile to purge rs1, got %v", err)
	}
}

// TestRoutesStoreReconcileSkipsRegistrationAfterFailedPurge proves an
// edited source whose purge failed is not registered again, which
// would repeat the failed drop without a time limit, and that the
// reconcile reports the failure.
func TestRoutesStoreReconcileSkipsRegistrationAfterFailedPurge(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()
	be := &flakyPurgeRoutesBackend{RoutesBackend: s.backend.(*memory.RoutesBackend), fail: true}
	s.backend = be

	err := s.Reconcile(ctx, &config.Config{
		Server: config.ServerConfig{RoutesStoreRefreshInterval: 1},
		Sources: []*config.SourceConfig{
			{ID: "rs1", Name: "rs1 edited"},
			{ID: "rs2", Name: "rs2"},
		},
	})
	if err == nil {
		t.Error("expected the failed purge to come back from the reconcile")
	}
	for _, id := range be.added {
		if id == "rs1" {
			t.Error("rs1 should not be registered after its purge failed")
		}
	}
}

// editDuringNeighborsRead returns a neighbors store whose first read
// of rs1 is interrupted by a reload that edits rs1 and fails to purge
// its neighbors, so the read returns the neighbors of the old rs1.
func editDuringNeighborsRead(t *testing.T) *NeighborsStore {
	ctx := context.Background()
	s := makeTestNeighborsStore() // rs1 and rs2 populated
	flaky := &flakyPurgeNeighborsBackend{NeighborsBackend: s.backend.(*memory.NeighborsBackend), fail: true}
	s.backend = &replacingNeighborsBackend{
		NeighborsStoreBackend: flaky,
		sourceID:              "rs1",
		replace: func() {
			s.Reconcile(ctx, &config.Config{
				Server: config.ServerConfig{NeighborsStoreRefreshInterval: 1},
				Sources: []*config.SourceConfig{
					{ID: "rs1", Name: "rs1 edited"},
					{ID: "rs2", Name: "rs2"},
				},
			})
		},
	}
	return s
}

// TestNeighborsStoreSearchesSkipSourceEditedDuringRead proves the
// neighbor searches drop the result of a source that a reload edited
// while they read it.
func TestNeighborsStoreSearchesSkipSourceEditedDuringRead(t *testing.T) {
	ctx := context.Background()

	lookup, err := editDuringNeighborsRead(t).LookupNeighbors(ctx, "Peer")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lookup["rs1"]; ok {
		t.Error("the lookup should drop rs1, edited during the read")
	}

	filtered, err := editDuringNeighborsRead(t).FilterNeighbors(ctx, api.NeighborFilterFromQueryString("asn=31078"))
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 0 {
		t.Errorf("the filter should drop rs1, edited during the read, got %d neighbors", len(filtered))
	}
}
