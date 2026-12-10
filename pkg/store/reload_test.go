package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
	"github.com/alice-lg/alice-lg/pkg/store/testdata"
)

const configTwoSources = `
[server]
listen_http = 127.0.0.1:7340
stream_parser_throttle = 5

[source.rs1]
name = rs1
[source.rs1.birdwatcher]
api = http://198.51.100.1:29184/
type = multi_table

[source.rs2]
name = rs2
[source.rs2.birdwatcher]
api = http://198.51.100.2:29184/
type = multi_table
`

const configOneSource = `
[server]
listen_http = 127.0.0.1:7340
stream_parser_throttle = 5

[source.rs1]
name = rs1
[source.rs1.birdwatcher]
api = http://198.51.100.1:29184/
type = multi_table
`

const configNoSources = `
[server]
listen_http = 127.0.0.1:7340
stream_parser_throttle = 5
`

// configBroken has a source without a backend, which fails to load.
const configBroken = `
[server]
listen_http = 127.0.0.1:7340
stream_parser_throttle = 5

[source.rs1]
name = rs1
`

// configBadGoBGP adds a GoBGP source whose certificate cannot be read.
const configBadGoBGP = configTwoSources + `
[source.rs3]
name = rs3
[source.rs3.gobgp]
host = 192.0.2.3:50051
tls_crt = /nonexistent/rs3.crt
`

// writeReloadConfig writes content to the configuration file at path.
func writeReloadConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// reloadFixture is a running configuration with its registry,
// stores and reloader, backed by the in-memory backends.
type reloadFixture struct {
	path      string
	cfg       *config.Config
	registry  *SourcesRegistry
	routes    *RoutesStore
	neighbors *NeighborsStore
	reloader  *Reloader
}

// newReloadFixture loads content from a new configuration file
// and builds the running state from it.
func newReloadFixture(t *testing.T, content string) *reloadFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "alice.conf")
	writeReloadConfig(t, path, content)
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewSourcesRegistry(cfg)
	neighbors := NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	routes := NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	return &reloadFixture{
		path:      path,
		cfg:       cfg,
		registry:  registry,
		routes:    routes,
		neighbors: neighbors,
		reloader:  NewReloader(cfg, registry, routes, neighbors),
	}
}

// assertSources fails unless the registry and both stores hold
// exactly the given source IDs.
func (f *reloadFixture) assertSources(t *testing.T, ids ...string) {
	t.Helper()
	if got := len(f.registry.Sources()); got != len(ids) {
		t.Errorf("expected %d sources in the registry, got %d", len(ids), got)
	}
	for _, s := range []*SourcesStore{f.routes.sources, f.neighbors.sources} {
		if got := len(s.GetSourceIDs()); got != len(ids) {
			t.Errorf("expected %d sources in a store, got %d", len(ids), got)
		}
	}
	for _, id := range ids {
		if f.registry.SourceByID(id) == nil {
			t.Errorf("expected %s in the registry", id)
		}
		if !f.routes.sources.Exists(id) || !f.neighbors.sources.Exists(id) {
			t.Errorf("expected %s in both stores", id)
		}
	}
}

// TestReloaderAppliesSourceChange proves a reload applies a removed
// source to the registry and both stores and keeps the client of
// an unchanged source.
func TestReloaderAppliesSourceChange(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)
	held := f.registry.SourceByID("rs1")

	writeReloadConfig(t, f.path, configOneSource)
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.assertSources(t, "rs1")
	if f.registry.SourceByID("rs1") != held {
		t.Error("the unchanged source should keep its configuration and client")
	}
}

// TestReloaderAddsSource proves a reload adds a new source to the
// registry and both stores.
func TestReloaderAddsSource(t *testing.T) {
	f := newReloadFixture(t, configOneSource)

	writeReloadConfig(t, f.path, configTwoSources)
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderKeepsEverySourceOfUnchangedFile proves a reload of the
// unchanged example configuration keeps every source, its client
// and its refresh state.
func TestReloaderKeepsEverySourceOfUnchangedFile(t *testing.T) {
	data, err := os.ReadFile("../config/testdata/alice.conf")
	if err != nil {
		t.Fatal(err)
	}
	f := newReloadFixture(t, string(data))
	held := f.registry.Sources()
	for _, src := range held {
		if err := f.routes.sources.RefreshSuccess(src.ID); err != nil {
			t.Fatal(err)
		}
	}

	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, src := range held {
		if f.registry.SourceByID(src.ID) != src {
			t.Errorf("%s should keep its configuration and client", src.ID)
		}
		if initialized, _ := f.routes.sources.IsInitialized(src.ID); !initialized {
			t.Errorf("%s should keep its refresh state", src.ID)
		}
	}
}

// TestReloaderRefusesEmptySources proves a reload of a file with no
// sources is refused and keeps every source and its warmed routes.
func TestReloaderRefusesEmptySources(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, configTwoSources)
	if err := importRoutes(f.routes, f.cfg.Sources[0], testdata.RoutesResponse()); err != nil {
		t.Fatal(err)
	}

	writeReloadConfig(t, f.path, configNoSources)
	if err := f.reloader.Reload(ctx); !errors.Is(err, config.ErrNoSources) {
		t.Errorf("expected ErrNoSources, got %v", err)
	}
	f.assertSources(t, "rs1", "rs2")
	found, err := f.routes.LookupPrefix(ctx, "193.200.", api.NewSearchFilters())
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Error("a refused reload purged the warmed routes")
	}
}

// TestReloaderKeepsSourcesOnParseError proves a reload of a file
// that fails to load keeps the running sources.
func TestReloaderKeepsSourcesOnParseError(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)

	writeReloadConfig(t, f.path, configBroken)
	if err := f.reloader.Reload(context.Background()); err == nil {
		t.Error("expected a load error for a source without a backend")
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderKeepsSourcesWhenFileIsMissing proves a reload after
// the file was removed keeps the running sources.
func TestReloaderKeepsSourcesWhenFileIsMissing(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)

	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if err := f.reloader.Reload(context.Background()); err == nil {
		t.Error("expected an error for a missing file")
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderRefusesBadGoBGPSource proves a reload adding a GoBGP
// source with an unreadable certificate keeps the running sources.
func TestReloaderRefusesBadGoBGPSource(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)

	writeReloadConfig(t, f.path, configBadGoBGP)
	if err := f.reloader.Reload(context.Background()); err == nil {
		t.Fatal("expected the reload to be refused")
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderKeepsStartupStreamParserThrottle proves a source added
// by a reload takes the stream parser throttle the process started
// with, not the one in the reloaded file.
func TestReloaderKeepsStartupStreamParserThrottle(t *testing.T) {
	f := newReloadFixture(t, configOneSource)

	throttled := strings.Replace(configTwoSources,
		"stream_parser_throttle = 5", "stream_parser_throttle = 10", 1)
	writeReloadConfig(t, f.path, throttled)
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.registry.SourceByID("rs2").Birdwatcher.StreamParserThrottle; got != 5 {
		t.Errorf("expected the startup throttle 5, got %d", got)
	}
}

// TestReloaderKeepsStartupRejectCommunities proves an OpenBGPD source
// added by a reload takes the rejection reasons the process started
// with, not the ones in the reloaded file.
func TestReloaderKeepsStartupRejectCommunities(t *testing.T) {
	f := newReloadFixture(t, configOneSource)

	withOpenBGPD := configOneSource + `
[rejection_reasons]
65000:1:1 = Rejected for the test

[source.rs3]
name = rs3
[source.rs3.openbgpd-state-server]
api = http://198.51.100.3:29111/api
`
	writeReloadConfig(t, f.path, withOpenBGPD)
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.registry.SourceByID("rs3").OpenBGPD.RejectCommunities; len(got) != 0 {
		t.Errorf("expected the startup rejection communities (none), got %v", got)
	}
}

// TestReloaderReleasesRemovedSource proves the registry, the stores
// and the reloader keep no reference to a source a reload removed,
// once the startup source list is dropped as the command does.
func TestReloaderReleasesRemovedSource(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)
	freed := make(chan struct{})
	runtime.SetFinalizer(f.registry.SourceByID("rs2"), func(*config.SourceConfig) {
		close(freed)
	})
	f.cfg.Sources = nil

	writeReloadConfig(t, f.path, configOneSource)
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		runtime.GC()
		select {
		case <-freed:
			runtime.KeepAlive(f)
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	runtime.KeepAlive(f)
	t.Fatal("the removed source is still referenced after the reload")
}

// TestReloaderRefusesCollidingRoutesTablesForPostgres proves a
// reload is refused when the running store is Postgres and two
// source IDs of the file map to the same routes table, even when
// the file names the memory store.
func TestReloaderRefusesCollidingRoutesTablesForPostgres(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)
	running := *f.cfg
	running.Server.StoreBackend = "postgres"
	reloader := NewReloader(&running, f.registry, f.routes, f.neighbors)

	writeReloadConfig(t, f.path, configTwoSources+`
[source.rs-1]
name = rs-1
[source.rs-1.birdwatcher]
api = http://198.51.100.3:29184/
type = multi_table

[source.rs_1]
name = rs_1
[source.rs_1.birdwatcher]
api = http://198.51.100.4:29184/
type = multi_table
`)
	err := reloader.Reload(context.Background())
	if err == nil || !strings.Contains(err.Error(), "routes_rs_1") {
		t.Fatalf("expected a shared routes table error, got %v", err)
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderRefusesFileThatPanicsWhileLoading proves a file that
// makes the configuration loader panic is refused with an error and
// the running sources stay.
func TestReloaderRefusesFileThatPanicsWhileLoading(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)
	// A large community under a key already used for a standard one
	// makes the community parser panic.
	writeReloadConfig(t, f.path, configOneSource+`
[bgp_communities]
65000:1 = standard
65000:1:2 = large
`)
	err := f.reloader.Reload(context.Background())
	if err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("expected a panic while loading to come back as an error, got %v", err)
	}
	f.assertSources(t, "rs1", "rs2")
}

// TestReloaderReportsFailedPurge proves a reload whose purge fails
// applies the sources and returns the error, and that reloading the
// same file retries the purge.
func TestReloaderReportsFailedPurge(t *testing.T) {
	f := newReloadFixture(t, configTwoSources)
	be := &flakyPurgeNeighborsBackend{
		NeighborsBackend: f.neighbors.backend.(*memory.NeighborsBackend),
		fail:             true,
	}
	f.neighbors.backend = be

	writeReloadConfig(t, f.path, configOneSource)
	if err := f.reloader.Reload(context.Background()); err == nil {
		t.Fatal("expected the failed purge to come back from the reload")
	}
	f.assertSources(t, "rs1")

	be.fail = false
	if err := f.reloader.Reload(context.Background()); err != nil {
		t.Fatal("expected the retried purge to succeed:", err)
	}
}
