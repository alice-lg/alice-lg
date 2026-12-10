package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
)

// Reloader applies the source definitions of the configuration
// file to the running process without a restart. Settings
// outside the sources are read at startup only.
type Reloader struct {
	mu             sync.Mutex
	file           string
	sources        *SourcesRegistry
	routesStore    *RoutesStore
	neighborsStore *NeighborsStore

	// Values a source takes from settings outside the sources,
	// as the process started with them.
	rejectCommunities    api.Communities
	streamParserThrottle int
	storeBackend         string
}

// NewReloader creates a reloader for the file the running
// configuration was loaded from.
func NewReloader(
	running *config.Config,
	sources *SourcesRegistry,
	routesStore *RoutesStore,
	neighborsStore *NeighborsStore,
) *Reloader {
	return &Reloader{
		file:                 running.File,
		sources:              sources,
		routesStore:          routesStore,
		neighborsStore:       neighborsStore,
		rejectCommunities:    running.UI.RoutesRejections.Reasons.Communities(),
		streamParserThrottle: running.Server.StreamParserThrottle,
		storeBackend:         running.Server.StoreBackend,
	}
}

// Reload loads the configuration file again and reconciles the
// source registry and both stores with its sources. A file that
// fails config.Check is refused and the running sources are kept.
// An error after the sources were applied means a backend failed to
// purge or register a source. The next reload retries the purge of a
// removed source; the next refresh of an edited source replaces its
// data and registers it.
// The outcome is logged.
func (r *Reloader) Reload(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reload(ctx)
}

// reload does the work of Reload; the caller holds r.mu.
func (r *Reloader) reload(ctx context.Context) error {
	cfg, err := r.check()
	// The running store backend decides, which a reloaded file
	// that names another backend cannot change.
	if err == nil && r.storeBackend == "postgres" {
		err = config.CheckRoutesTables(cfg.Sources)
	}
	if err != nil {
		log.Println("[reload] keeping the running sources, the reload failed:", err)
		return err
	}

	// A source keeps the startup values of settings outside the
	// sources, which a reload does not apply.
	for _, src := range cfg.Sources {
		switch src.Backend {
		case config.SourceBackendBirdwatcher:
			src.Birdwatcher.StreamParserThrottle = r.streamParserThrottle
		case config.SourceBackendOpenBGPDStateServer,
			config.SourceBackendOpenBGPDBgplgd:
			src.OpenBGPD.RejectCommunities = r.rejectCommunities
		}
	}

	r.sources.Reconcile(cfg)
	err = errors.Join(
		r.neighborsStore.Reconcile(ctx, cfg),
		r.routesStore.Reconcile(ctx, cfg))
	if err != nil {
		log.Println("[reload] applied", len(cfg.Sources), "sources from", cfg.File,
			"but a backend failed (a removed source is purged again on the next reload,"+
				" an edited source is repaired by its next refresh):", err)
		return err
	}

	log.Println("[reload] applied", len(cfg.Sources), "sources from", cfg.File)
	return nil
}

// check loads the file with config.Check and returns a panic while
// loading as an error, so a bad file cannot end the process.
func (r *Reloader) check() (cfg *config.Config, err error) {
	defer func() {
		if p := recover(); p != nil {
			cfg, err = nil, fmt.Errorf("loading %s panicked: %v", r.file, p)
		}
	}()
	return config.Check(r.file)
}
