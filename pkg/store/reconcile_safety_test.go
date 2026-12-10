package store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources/birdwatcher"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
	"github.com/alice-lg/alice-lg/pkg/store/testdata"
)

// A blockingRoutesBackend pauses inside SetRoutes so a test can
// land a reconcile between the source check and the write.
type blockingRoutesBackend struct {
	RoutesStoreBackend
	entered chan struct{}
	release chan struct{}
}

func (b *blockingRoutesBackend) SetRoutes(
	ctx context.Context,
	sourceID string,
	routes api.LookupRoutes,
) error {
	close(b.entered)
	<-b.release
	return b.RoutesStoreBackend.SetRoutes(ctx, sourceID, routes)
}

// A blockingNeighborsBackend pauses inside SetNeighbors for the
// same reason.
type blockingNeighborsBackend struct {
	NeighborsStoreBackend
	entered chan struct{}
	release chan struct{}
}

func (b *blockingNeighborsBackend) SetNeighbors(
	ctx context.Context,
	sourceID string,
	neighbors api.Neighbors,
) error {
	close(b.entered)
	<-b.release
	return b.NeighborsStoreBackend.SetNeighbors(ctx, sourceID, neighbors)
}

// awaitBackendWrite waits for a write to reach the blocking backend,
// and fails at once if the write returns before it or never arrives.
func awaitBackendWrite(t *testing.T, entered <-chan struct{}, writeDone <-chan error) {
	t.Helper()
	select {
	case <-entered:
	case err := <-writeDone:
		t.Fatal("the write returned before it reached the backend:", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the write never reached the backend")
	}
}

// assertWriteExcludesReconcile fails unless the parked write holds
// the reconcile lock, so a reconcile has to wait for it.
func assertWriteExcludesReconcile(t *testing.T, mu *sync.RWMutex) {
	t.Helper()
	if mu.TryLock() {
		mu.Unlock()
		t.Fatal("a reconcile could run while the write is in flight")
	}
}

// A parkedJitter holds a refresh in its jitter wait so a test can
// land a reconcile before the refresh goes on.
type parkedJitter struct {
	entered chan struct{}
	release chan struct{}
}

func newParkedJitter() *parkedJitter {
	return &parkedJitter{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (j *parkedJitter) wait() {
	close(j.entered)
	<-j.release
}

// park starts a refresh and returns once it waits in its jitter,
// with a channel closed when the refresh finishes.
func (j *parkedJitter) park(t *testing.T, refresh func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		refresh()
		close(done)
	}()
	select {
	case <-j.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh never reached its jitter wait")
	}
	return done
}

// finish releases the parked refresh and waits for it to end.
func (j *parkedJitter) finish(t *testing.T, done <-chan struct{}) {
	t.Helper()
	close(j.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the parked refresh did not finish")
	}
}

// countingBirdwatcher returns a birdwatcher source backed by a test
// server that fails every request, and the count of its requests.
func countingBirdwatcher(t *testing.T, id string) (*config.SourceConfig, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
	t.Cleanup(srv.Close)

	src := &config.SourceConfig{
		ID:      id,
		Name:    id,
		Backend: config.SourceBackendBirdwatcher,
	}
	src.Birdwatcher.API = srv.URL + "/"
	src.Birdwatcher.Type = "multi_table"
	return src, requests
}

// TestSourcesStoreAccessorsAfterRemovalDoNotPanic proves the
// accessors a refresh uses after its jitter sleep tolerate a
// source that a reload removed while it slept.
func TestSourcesStoreAccessorsAfterRemovalDoNotPanic(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1"},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)

	// A refresh locks the source, then sleeps for jitter.
	if err := s.LockSource("src1"); err != nil {
		t.Fatal(err)
	}

	// The reload lands during that sleep.
	s.reconcile(&config.Config{})

	if src := s.Get("src1"); src != nil {
		t.Error("expected nil source config, got", src)
	}
	if name := s.GetName("src1"); name != "" {
		t.Error("expected empty name, got", name)
	}
	if inst := s.GetInstance("src1"); inst != nil {
		t.Error("expected nil instance, got", inst)
	}
}

// TestRoutesStoreRefreshSurvivesSourceRemoval proves the routes
// refresh exits cleanly when its source disappears mid refresh.
func TestRoutesStoreRefreshSurvivesSourceRemoval(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()

	if err := s.sources.LockSource("rs1"); err != nil {
		t.Fatal(err)
	}
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "rs2", Name: "rs2"},
		},
	})

	// This is the sequence safeUpdateSource runs after its
	// jitter sleep. None of it may panic.
	src := s.sources.Get("rs1")
	name := s.sources.GetName("rs1")
	if src != nil || name != "" {
		t.Error("expected rs1 to be gone, got", src, name)
	}
	s.sources.RefreshError("rs1", "refresh failed")
}

// TestAwaitNeighborStoreReturnsWhenSourceRemoved proves the
// routes refresh stops waiting on a neighbor store that will
// never initialize a source which no longer exists.
func TestAwaitNeighborStoreReturnsWhenSourceRemoved(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()

	// rs3 is registered but its neighbors never initialize.
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "rs3", Name: "rs3"},
		},
	})

	src := s.sources.Get("rs3")
	done := make(chan error, 1)
	go func() {
		done <- s.awaitNeighborStore(ctx, src)
	}()

	// Remove it again; the wait must end.
	s.Reconcile(ctx, &config.Config{})

	select {
	case err := <-done:
		if err == nil {
			t.Error("expected an error for the removed source")
		}
	case <-time.After(5 * time.Second):
		t.Error("awaitNeighborStore did not return for a removed source")
	}
}

// TestRoutesStoreReconcileBeatsInFlightWrite proves a refresh
// that started before a reload cannot write routes back for a
// source the reload purged.
func TestRoutesStoreReconcileBeatsInFlightWrite(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()

	blocking := &blockingRoutesBackend{
		RoutesStoreBackend: s.backend,
		entered:            make(chan struct{}),
		release:            make(chan struct{}),
	}
	s.backend = blocking

	routes := testdata.LoadTestLookupRoutes("rs1", "rs1")
	src := s.sources.Get("rs1")
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- s.setRoutes(ctx, src, routes)
	}()
	awaitBackendWrite(t, blocking.entered, writeDone) // past the source check
	assertWriteExcludesReconcile(t, &s.reconcileMu)

	reconcileDone := make(chan struct{})
	go func() {
		s.Reconcile(ctx, &config.Config{
			Sources: []*config.SourceConfig{
				{ID: "rs2", Name: "rs2"},
			},
		})
		close(reconcileDone)
	}()

	// Give the reload a chance to get ahead of the write.
	time.Sleep(100 * time.Millisecond)
	close(blocking.release)

	if err := <-writeDone; err != nil {
		t.Fatal("the write in flight failed:", err)
	}
	<-reconcileDone

	found, err := s.LookupPrefix(ctx, "193.200.", api.NewSearchFilters())
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Error(
			"a refresh in flight restored routes for a purged source, got",
			len(found))
	}
}

// TestNeighborsStoreReconcileBeatsInFlightWrite proves the same
// for the neighbors store.
func TestNeighborsStoreReconcileBeatsInFlightWrite(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore()

	blocking := &blockingNeighborsBackend{
		NeighborsStoreBackend: s.backend,
		entered:               make(chan struct{}),
		release:               make(chan struct{}),
	}
	s.backend = blocking

	neighbors := api.Neighbors{
		&api.Neighbor{ID: "ID2233_AS2342", ASN: 2342},
	}
	inst := s.sources.GetInstance("rs1")
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- s.setNeighbors(ctx, inst, "rs1", neighbors)
	}()
	awaitBackendWrite(t, blocking.entered, writeDone)
	assertWriteExcludesReconcile(t, &s.reconcileMu)

	reconcileDone := make(chan struct{})
	go func() {
		s.Reconcile(ctx, &config.Config{
			Sources: []*config.SourceConfig{
				{ID: "rs2", Name: "rs2"},
			},
		})
		close(reconcileDone)
	}()

	time.Sleep(100 * time.Millisecond)
	close(blocking.release)

	if err := <-writeDone; err != nil {
		t.Fatal("the write in flight failed:", err)
	}
	<-reconcileDone

	if _, err := s.backend.GetNeighborsAt(ctx, "rs1"); err == nil {
		t.Error("a refresh in flight restored neighbors for a purged source")
	}
}

// TestSourcesStoreReconcileDetectsChangedSource proves an edited
// source definition is applied on reload rather than silently
// kept at its old settings.
func TestSourcesStoreReconcileDetectsChangedSource(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1"},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)
	if err := s.LockSource("src1"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshSuccess("src1"); err != nil {
		t.Fatal(err)
	}

	// Same ID, different API endpoint.
	newSrc := &config.SourceConfig{ID: "src1", Name: "src1 renamed"}
	newSrc.Birdwatcher.API = "http://192.0.2.1:29184"
	added, changed, removed := s.reconcile(&config.Config{
		Sources: []*config.SourceConfig{newSrc},
	})

	if len(added) != 0 || len(removed) != 0 {
		t.Error("expected no adds or removes, got", added, removed)
	}
	if len(changed) != 1 || changed[0] != "src1" {
		t.Error("expected changed [src1], got", changed)
	}
	if s.Get("src1") != newSrc {
		t.Error("changed source should adopt the new configuration")
	}
	if s.GetName("src1") != "src1 renamed" {
		t.Error("changed source should serve the new name")
	}

	// A changed source has to re-warm against its new settings.
	st, err := s.GetStatus("src1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Initialized {
		t.Error("changed source status should be reset")
	}
}

// TestSourcesStoreReconcileIgnoresEquivalentConfig proves a
// reload of an unchanged file keeps the memoized instance and
// reports nothing.
func TestSourcesStoreReconcileIgnoresEquivalentConfig(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1", Blackholes: []string{"192.0.2.1"}},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)
	held := s.Get("src1")

	// A freshly parsed but identical configuration.
	added, changed, removed := s.reconcile(&config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1", Blackholes: []string{"192.0.2.1"}},
		},
	})

	if len(added) != 0 || len(changed) != 0 || len(removed) != 0 {
		t.Error("expected no changes, got", added, changed, removed)
	}
	if s.Get("src1") != held {
		t.Error("an unchanged source should keep its config instance")
	}
}

// TestRoutesStoreRejectsWriteFromReplacedSource proves a refresh
// that started against the previous definition of an edited
// source cannot write its result once the reload has landed.
func TestRoutesStoreRejectsWriteFromReplacedSource(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()

	stale := s.sources.Get("rs1")
	routes := testdata.LoadTestLookupRoutes("rs1", "rs1")

	// The operator points rs1 somewhere else and reloads.
	edited := &config.SourceConfig{ID: "rs1", Name: "rs1"}
	edited.Birdwatcher.API = "http://192.0.2.9:29184"
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{edited},
	})

	if err := s.setRoutes(ctx, stale, routes); err == nil {
		t.Error("a write from the replaced definition was accepted")
	}

	found, err := s.LookupPrefix(ctx, "193.200.", api.NewSearchFilters())
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Error("expected no routes for the re-warming source, got", len(found))
	}
}

// TestNeighborsStoreRejectsWriteFromReplacedSource is the same check
// for the neighbors store, which compares source instances.
func TestNeighborsStoreRejectsWriteFromReplacedSource(t *testing.T) {
	ctx := context.Background()
	source := func(api string) *config.SourceConfig {
		src := &config.SourceConfig{
			ID:      "rs1",
			Name:    "rs1",
			Backend: config.SourceBackendBirdwatcher,
		}
		src.Birdwatcher.API = api
		src.Birdwatcher.Type = "multi_table"
		return src
	}
	s := NewNeighborsStore(&config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.1:29184")},
	}, memory.NewNeighborsBackend())
	stale := s.sources.GetInstance("rs1")
	if stale == nil {
		t.Fatal("the test source has no instance")
	}

	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.9:29184")},
	})

	neighbors := api.Neighbors{&api.Neighbor{ID: "ID2233_AS2342", ASN: 2342}}
	if err := s.setNeighbors(ctx, stale, "rs1", neighbors); !errors.Is(err, ErrSourceRemoved) {
		t.Errorf("expected ErrSourceRemoved, got %v", err)
	}
	if _, err := s.backend.GetNeighborsAt(ctx, "rs1"); err == nil {
		t.Error("a write from the replaced definition was stored")
	}
}

// TestSourcesStoreReconcileTreatsMovedSourceAsUnchanged proves that
// inserting a source ahead of others does not purge and refetch them.
func TestSourcesStoreReconcileTreatsMovedSourceAsUnchanged(t *testing.T) {
	cfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src1", Name: "src1", Order: 0},
			{ID: "src2", Name: "src2", Order: 1},
		},
	}
	s := NewSourcesStore(cfg, time.Minute, 1)

	newCfg := &config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src0", Name: "src0", Order: 0},
			{ID: "src1", Name: "src1", Order: 1},
			{ID: "src2", Name: "src2", Order: 2},
		},
	}
	added, changed, removed := s.reconcile(newCfg)

	if len(added) != 1 || added[0] != "src0" {
		t.Error("expected added [src0], got", added)
	}
	if len(changed) != 0 {
		t.Error("expected moved sources to be unchanged, got", changed)
	}
	if len(removed) != 0 {
		t.Error("expected no removed sources, got", removed)
	}
}

// TestSourcesRegistryReconcileMovesSourceAndKeepsInstance proves the
// registry takes a moved source's new position and keeps its client.
func TestSourcesRegistryReconcileMovesSourceAndKeepsInstance(t *testing.T) {
	bw := birdwatcher.Config{API: "http://198.51.100.1:29184/", Type: "multi_table"}
	src := &config.SourceConfig{
		ID:          "src1",
		Name:        "src1",
		Order:       0,
		Backend:     config.SourceBackendBirdwatcher,
		Birdwatcher: bw,
	}
	r := NewSourcesRegistry(&config.Config{Sources: []*config.SourceConfig{src}})
	instance := r.SourceInstanceByID("src1")
	if instance == nil {
		t.Fatal("expected src1 to build a client")
	}

	r.Reconcile(&config.Config{
		Sources: []*config.SourceConfig{
			{ID: "src0", Name: "src0", Order: 0, Backend: config.SourceBackendBirdwatcher},
			{ID: "src1", Name: "src1", Order: 1, Backend: config.SourceBackendBirdwatcher, Birdwatcher: bw},
		},
	})

	if got := r.SourceByID("src1").Order; got != 1 {
		t.Errorf("expected src1 at order 1, got %d", got)
	}
	if r.SourceInstanceByID("src1") != instance {
		t.Error("the moved source should keep its instance")
	}
}

// TestRoutesStoreRefreshSuccessIgnoresReplacedSource proves a refresh
// that finishes after a reload replaced its source does not mark the
// empty replacement as initialized.
func TestRoutesStoreRefreshSuccessIgnoresReplacedSource(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()
	stale := s.sources.Get("rs1")

	edited := &config.SourceConfig{ID: "rs1", Name: "rs1"}
	edited.Birdwatcher.API = "http://192.0.2.9:29184"
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{edited},
	})

	if err := s.refreshSuccess(stale); err != nil {
		t.Fatal(err)
	}
	if initialized, _ := s.sources.IsInitialized("rs1"); initialized {
		t.Error("a stale refresh marked the replaced source initialized")
	}
}

// TestNeighborsStoreRefreshSuccessIgnoresReplacedSource is the same
// check for the neighbors store, which compares source instances.
func TestNeighborsStoreRefreshSuccessIgnoresReplacedSource(t *testing.T) {
	ctx := context.Background()
	source := func(api string) *config.SourceConfig {
		src := &config.SourceConfig{
			ID:      "rs1",
			Name:    "rs1",
			Backend: config.SourceBackendBirdwatcher,
		}
		src.Birdwatcher.API = api
		src.Birdwatcher.Type = "multi_table"
		return src
	}
	s := NewNeighborsStore(&config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.1:29184")},
	}, memory.NewNeighborsBackend())
	stale := s.sources.GetInstance("rs1")
	if stale == nil {
		t.Fatal("the test source has no instance")
	}

	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.9:29184")},
	})

	if err := s.refreshSuccess(stale, "rs1"); err != nil {
		t.Fatal(err)
	}
	if initialized, _ := s.sources.IsInitialized("rs1"); initialized {
		t.Error("a stale refresh marked the replaced source initialized")
	}
}

// TestRoutesStoreRefreshErrorIgnoresReplacedSource proves a stale
// refresh that fails does not mark the replacement as failed.
func TestRoutesStoreRefreshErrorIgnoresReplacedSource(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()
	stale := s.sources.Get("rs1")

	edited := &config.SourceConfig{ID: "rs1", Name: "rs1"}
	edited.Birdwatcher.API = "http://192.0.2.9:29184"
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{edited},
	})

	s.refreshError(stale, errors.New("stale refresh failed"))
	status, err := s.sources.GetStatus("rs1")
	if err != nil {
		t.Fatal(err)
	}
	if status.State == StateError || status.LastError != nil {
		t.Error("a stale refresh marked the replaced source as failed")
	}
}

// TestNeighborsStoreRefreshErrorIgnoresReplacedSource is the same
// check for the neighbors store.
func TestNeighborsStoreRefreshErrorIgnoresReplacedSource(t *testing.T) {
	ctx := context.Background()
	source := func(api string) *config.SourceConfig {
		src := &config.SourceConfig{
			ID:      "rs1",
			Name:    "rs1",
			Backend: config.SourceBackendBirdwatcher,
		}
		src.Birdwatcher.API = api
		src.Birdwatcher.Type = "multi_table"
		return src
	}
	s := NewNeighborsStore(&config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.1:29184")},
	}, memory.NewNeighborsBackend())
	stale := s.sources.GetInstance("rs1")
	if stale == nil {
		t.Fatal("the test source has no instance")
	}

	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{source("http://192.0.2.9:29184")},
	})

	s.refreshError(stale, "rs1", errors.New("stale refresh failed"))
	status, err := s.sources.GetStatus("rs1")
	if err != nil {
		t.Fatal(err)
	}
	if status.State == StateError || status.LastError != nil {
		t.Error("a stale refresh marked the replaced source as failed")
	}
}

// TestStoreStatsSurviveConcurrentReload proves the status endpoints do
// not panic when a reload removes a source they are iterating over.
func TestStoreStatsSurviveConcurrentReload(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()
	both := &config.Config{Sources: []*config.SourceConfig{s.sources.Get("rs1"), s.sources.Get("rs2")}}
	one := &config.Config{Sources: []*config.SourceConfig{s.sources.Get("rs1")}}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			s.neighbors.Reconcile(ctx, one)
			s.Reconcile(ctx, one)
			s.neighbors.Reconcile(ctx, both)
			s.Reconcile(ctx, both)
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
			s.Stats(ctx)
			s.neighbors.Stats(ctx)
		}
	}
}

// TestMetricsCollectSurvivesConcurrentReload proves a metrics scrape
// does not panic when a reload removes a source it is iterating
// over; the scrape runs outside the HTTP handler's recovery.
func TestMetricsCollectSurvivesConcurrentReload(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore()
	m := newMetrics(ctx, s)
	both := &config.Config{Sources: []*config.SourceConfig{s.sources.Get("rs1"), s.sources.Get("rs2")}}
	one := &config.Config{Sources: []*config.SourceConfig{s.sources.Get("rs1")}}
	neighbors := api.Neighbors{&api.Neighbor{ID: "n1", ASN: 65000}}

	ch := make(chan prometheus.Metric, 1024)
	drained := make(chan struct{})
	go func() {
		for range ch {
		}
		close(drained)
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			s.Reconcile(ctx, one)
			s.Reconcile(ctx, both)
			if err := s.backend.SetNeighbors(ctx, "rs2", neighbors); err != nil {
				t.Error(err)
				return
			}
			if err := s.sources.RefreshSuccess("rs2"); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var scrapes sync.WaitGroup
	for i := 0; i < 8; i++ {
		scrapes.Add(1)
		go func() {
			defer scrapes.Done()
			for {
				select {
				case <-done:
					return
				default:
					m.Collect(ch)
				}
			}
		}()
	}
	scrapes.Wait()
	close(ch)
	<-drained
}

// TestAwaitNeighborStoreReturnsWhenSourceEdited proves a refresh waiting
// on the neighbor store gives up when a reload edits its source, since
// the edited source keeps the ID but gets its own refresh.
func TestAwaitNeighborStoreReturnsWhenSourceEdited(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()

	// rs3 is registered but its neighbors never initialize.
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{{ID: "rs3", Name: "rs3"}},
	})
	stale := s.sources.Get("rs3")

	done := make(chan error, 1)
	go func() {
		done <- s.awaitNeighborStore(ctx, stale)
	}()

	edited := &config.SourceConfig{ID: "rs3", Name: "rs3"}
	edited.Birdwatcher.API = "http://192.0.2.9:29184"
	s.Reconcile(ctx, &config.Config{Sources: []*config.SourceConfig{edited}})

	select {
	case err := <-done:
		if !errors.Is(err, ErrSourceRemoved) {
			t.Errorf("expected ErrSourceRemoved, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("awaitNeighborStore did not return for an edited source")
	}
}

// TestNeighborsStoreRefreshSkipsSourceRemovedDuringJitter proves a
// refresh whose source is removed during its jitter wait returns
// without querying it.
func TestNeighborsStoreRefreshSkipsSourceRemovedDuringJitter(t *testing.T) {
	ctx := context.Background()
	removed, requests := countingBirdwatcher(t, "rs1")
	s := NewNeighborsStore(&config.Config{
		Sources: []*config.SourceConfig{removed},
	}, memory.NewNeighborsBackend())
	jitter := newParkedJitter()
	s.refreshJitter = jitter.wait

	parked := jitter.park(t, func() { s.safeUpdateSource(ctx, "rs1") })
	s.Reconcile(ctx, &config.Config{})
	jitter.finish(t, parked)

	if n := requests.Load(); n != 0 {
		t.Error("the refresh queried a removed source:", n, "requests")
	}
}

// TestNeighborsStoreRefreshSkipsSourceReplacedDuringJitter proves a
// refresh whose source is edited during its jitter wait never queries
// the old definition, while the replacement runs its own refresh.
func TestNeighborsStoreRefreshSkipsSourceReplacedDuringJitter(t *testing.T) {
	ctx := context.Background()
	stale, staleRequests := countingBirdwatcher(t, "rs1")
	edited, editedRequests := countingBirdwatcher(t, "rs1")
	s := NewNeighborsStore(&config.Config{
		Sources: []*config.SourceConfig{stale},
	}, memory.NewNeighborsBackend())
	jitter := newParkedJitter()
	s.refreshJitter = jitter.wait

	parked := jitter.park(t, func() { s.safeUpdateSource(ctx, "rs1") })
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{edited},
	})

	// The parked refresh holds only the old status, so the
	// replacement refreshes while it waits.
	s.refreshJitter = func() {}
	s.safeUpdateSource(ctx, "rs1")
	if editedRequests.Load() == 0 {
		t.Error("the replacement did not run its own refresh")
	}

	jitter.finish(t, parked)
	if n := staleRequests.Load(); n != 0 {
		t.Error("the refresh queried the replaced definition:", n, "requests")
	}
	status, err := s.sources.GetStatus("rs1")
	if err != nil {
		t.Fatal(err)
	}
	if status.State != StateError {
		t.Error("the replacement lost the outcome of its own refresh, got", status.State)
	}
}

// TestRoutesStoreRefreshSkipsSourceRemovedDuringJitter is the same
// check for the routes store.
func TestRoutesStoreRefreshSkipsSourceRemovedDuringJitter(t *testing.T) {
	ctx := context.Background()
	removed, requests := countingBirdwatcher(t, "rs1")
	cfg := &config.Config{Sources: []*config.SourceConfig{removed}}
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	if err := neighbors.sources.RefreshSuccess("rs1"); err != nil {
		t.Fatal(err)
	}
	s := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	jitter := newParkedJitter()
	s.refreshJitter = jitter.wait

	parked := jitter.park(t, func() { s.safeUpdateSource(ctx, "rs1") })
	s.Reconcile(ctx, &config.Config{})
	jitter.finish(t, parked)

	if n := requests.Load(); n != 0 {
		t.Error("the refresh queried a removed source:", n, "requests")
	}
}

// TestRoutesStoreRefreshSkipsSourceReplacedDuringJitter is the same
// check for the routes store.
func TestRoutesStoreRefreshSkipsSourceReplacedDuringJitter(t *testing.T) {
	ctx := context.Background()
	stale, staleRequests := countingBirdwatcher(t, "rs1")
	edited, editedRequests := countingBirdwatcher(t, "rs1")
	cfg := &config.Config{Sources: []*config.SourceConfig{stale}}
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	if err := neighbors.sources.RefreshSuccess("rs1"); err != nil {
		t.Fatal(err)
	}
	s := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	jitter := newParkedJitter()
	s.refreshJitter = jitter.wait

	parked := jitter.park(t, func() { s.safeUpdateSource(ctx, "rs1") })
	s.Reconcile(ctx, &config.Config{
		Sources: []*config.SourceConfig{edited},
	})

	// The parked refresh holds only the old status, so the
	// replacement refreshes while it waits.
	s.refreshJitter = func() {}
	s.safeUpdateSource(ctx, "rs1")
	if editedRequests.Load() == 0 {
		t.Error("the replacement did not run its own refresh")
	}

	jitter.finish(t, parked)
	if n := staleRequests.Load(); n != 0 {
		t.Error("the refresh queried the replaced definition:", n, "requests")
	}
	status, err := s.sources.GetStatus("rs1")
	if err != nil {
		t.Fatal(err)
	}
	if status.State != StateError {
		t.Error("the replacement lost the outcome of its own refresh, got", status.State)
	}
}

// replacingNeighborsBackend runs replace once, on the first read of
// sourceID, before it answers the read.
type replacingNeighborsBackend struct {
	NeighborsStoreBackend
	sourceID string
	replace  func()
	once     sync.Once
}

func (b *replacingNeighborsBackend) CountNeighborsAt(
	ctx context.Context,
	sourceID string,
) (int, error) {
	if sourceID == b.sourceID {
		b.once.Do(b.replace)
	}
	return b.NeighborsStoreBackend.CountNeighborsAt(ctx, sourceID)
}

func (b *replacingNeighborsBackend) GetNeighborsAt(
	ctx context.Context,
	sourceID string,
) (api.Neighbors, error) {
	if sourceID == b.sourceID {
		b.once.Do(b.replace)
	}
	return b.NeighborsStoreBackend.GetNeighborsAt(ctx, sourceID)
}

// TestMetricsCollectSkipsSourceReplacedDuringRead proves a scrape does
// not label the neighbors of a source that a reload replaced, and that
// was refreshed again, while the scrape read them, with the name of the
// replaced definition.
func TestMetricsCollectSkipsSourceReplacedDuringRead(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore()
	m := newMetrics(ctx, s)
	s.backend = &replacingNeighborsBackend{
		NeighborsStoreBackend: s.backend,
		sourceID:              "rs1",
		replace: func() {
			s.Reconcile(ctx, &config.Config{Sources: []*config.SourceConfig{
				{ID: "rs1", Name: "rs1 renamed"},
				s.sources.Get("rs2"),
			}})
			if err := s.backend.SetNeighbors(ctx, "rs1", api.Neighbors{
				&api.Neighbor{ID: "n1", ASN: 65001},
			}); err != nil {
				t.Error(err)
			}
			if err := s.sources.RefreshSuccess("rs1"); err != nil {
				t.Error(err)
			}
		},
	}

	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(m)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["route_server_id"] == "rs1" && labels["route_server_name"] == "rs1" {
				t.Fatalf("a neighbor of the replaced source carries its old name: %v", labels)
			}
		}
	}
}

// TestNeighborsStoreStatsSkipsSourceReplacedDuringCount proves a row
// of the store status never pairs the status of a replaced source with
// the name of its replacement.
func TestNeighborsStoreStatsSkipsSourceReplacedDuringCount(t *testing.T) {
	ctx := context.Background()
	s := makeTestNeighborsStore()
	s.backend = &replacingNeighborsBackend{
		NeighborsStoreBackend: s.backend,
		sourceID:              "rs1",
		replace: func() {
			s.Reconcile(ctx, &config.Config{Sources: []*config.SourceConfig{
				{ID: "rs1", Name: "rs1 renamed"},
				s.sources.Get("rs2"),
			}})
		},
	}
	// The replaced source is left out of this snapshot: any row for
	// rs1 would mix the old status with the replacement's data.
	for _, row := range s.Stats(ctx).RouteServers {
		if row.Name == "rs1" || row.Name == "rs1 renamed" {
			t.Errorf("a row mixes the replaced source with its replacement: %+v", row)
		}
	}
}

// replacingRoutesBackend runs replace once, on the first count of
// sourceID, before it answers the count.
type replacingRoutesBackend struct {
	RoutesStoreBackend
	sourceID string
	replace  func()
	once     sync.Once
}

func (b *replacingRoutesBackend) CountRoutesAt(
	ctx context.Context,
	sourceID string,
) (uint, uint, error) {
	if sourceID == b.sourceID {
		b.once.Do(b.replace)
	}
	return b.RoutesStoreBackend.CountRoutesAt(ctx, sourceID)
}

// TestRoutesStoreStatsSkipsSourceReplacedDuringCount proves the same
// for the routes store.
func TestRoutesStoreStatsSkipsSourceReplacedDuringCount(t *testing.T) {
	ctx := context.Background()
	s := makeTestRoutesStore()
	s.backend = &replacingRoutesBackend{
		RoutesStoreBackend: s.backend,
		sourceID:           "rs1",
		replace: func() {
			s.Reconcile(ctx, &config.Config{Sources: []*config.SourceConfig{
				{ID: "rs1", Name: "rs1 renamed"},
				s.sources.Get("rs2"),
			}})
		},
	}
	for _, row := range s.Stats(ctx).RouteServers {
		if row.Name == "rs1" || row.Name == "rs1 renamed" {
			t.Errorf("a row mixes the replaced source with its replacement: %+v", row)
		}
	}
}
