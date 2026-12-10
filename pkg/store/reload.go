package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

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

	// lastHash is the hash of the file the running sources came
	// from, and pendingHash of a newer file seen on the last poll.
	lastHash    [sha256.Size]byte
	pendingHash [sha256.Size]byte
}

// errFileChangedDuringReload refuses a file that changed between the
// polls that confirmed it and the reload that read it again.
var errFileChangedDuringReload = errors.New(
	"the file changed after the polls that confirmed it")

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
		lastHash:             running.Hash,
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
	return r.reload(ctx, nil)
}

// reload does the work of Reload; the caller holds r.mu. With a
// confirmed hash, a file whose contents differ from it is refused.
func (r *Reloader) reload(ctx context.Context, confirmed *[sha256.Size]byte) error {
	cfg, err := r.check()
	// The polls confirmed one set of contents; a reload applies only
	// those, not a write that landed after them.
	if err == nil && confirmed != nil && cfg.Hash != *confirmed {
		err = errFileChangedDuringReload
	}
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
	// The sources follow this file now, even when a backend failed.
	r.lastHash = cfg.Hash
	r.pendingHash = [sha256.Size]byte{}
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

// Watch polls the configuration file at the interval and reloads
// the sources when its contents change, until the context is done.
func (r *Reloader) Watch(ctx context.Context, interval time.Duration) {
	log.Println("[reload] watching", r.file, "for changes every", interval)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_, _ = r.reloadIfChanged(ctx) // reload logs the outcome
			// The next poll comes one interval after this one ends, so
			// a poll held up by a reload cannot be followed at once.
			timer.Reset(interval)
		}
	}
}

// reloadIfChanged reloads the sources once two polls in a row
// read the same contents that differ from the file they came from,
// and reports whether it tried. A file that cannot be read is
// reported and left to the next polls, which confirm it once it
// can be read again.
func (r *Reloader) reloadIfChanged(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := os.ReadFile(r.file)
	if err != nil {
		r.pendingHash = [sha256.Size]byte{}
		log.Println("[reload] keeping the running sources, cannot read the file:", err)
		return false, err
	}
	hash := sha256.Sum256(data)
	if hash == r.lastHash {
		// Back to the running contents: a newer file seen before
		// was not the one that stayed.
		r.pendingHash = [sha256.Size]byte{}
		return false, nil
	}
	// A file read in the middle of a write can still parse,
	// so new contents wait for the next poll to read them again.
	if hash != r.pendingHash {
		r.pendingHash = hash
		return false, nil
	}
	return true, r.reload(ctx, &hash)
}
