package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
)

// The backends below have no pool, so any database access panics.

// TestAddSourceRefusesSharedTable proves AddSource refuses a source
// whose routes table a registered source already uses.
func TestAddSourceRefusesSharedTable(t *testing.T) {
	b := NewRoutesBackend(nil, []*config.SourceConfig{{ID: "rs-1"}})
	if err := b.AddSource(context.Background(), "rs_1"); err == nil {
		t.Error("expected an error for a shared routes table")
	}
	if b.hasSource("rs_1") {
		t.Error("rs_1 should not be registered")
	}
}

// TestSetRoutesRefusesSharedTable proves SetRoutes refuses to write
// a source whose routes table another registered source uses.
func TestSetRoutesRefusesSharedTable(t *testing.T) {
	b := NewRoutesBackend(nil, []*config.SourceConfig{{ID: "rs-1"}})
	if err := b.SetRoutes(context.Background(), "RS_1", nil); err == nil {
		t.Error("expected an error for a shared routes table")
	}
}

// TestRemoveSourceKeepsSharedTable proves RemoveSource unregisters a
// source but leaves a table another registered source still uses.
func TestRemoveSourceKeepsSharedTable(t *testing.T) {
	b := NewRoutesBackend(nil, []*config.SourceConfig{{ID: "rs-1"}, {ID: "rs_1"}})
	if err := b.RemoveSource(context.Background(), "rs_1"); err != nil {
		t.Fatal(err)
	}
	if b.hasSource("rs_1") || !b.hasSource("rs-1") {
		t.Error("expected only rs-1 to stay registered")
	}
}

// TestRemoveSourceDropsTableWithoutSourceLock proves RemoveSource
// unregisters the source and drops its table without holding the
// source lock, within a time limit.
func TestRemoveSourceDropsTableWithoutSourceLock(t *testing.T) {
	b := NewRoutesBackend(nil, []*config.SourceConfig{{ID: "rs1"}, {ID: "rs2"}})
	dropped := ""
	b.dropTable = func(ctx context.Context, tbl string) error {
		if !b.sourcesMu.TryLock() {
			t.Error("RemoveSource holds the source lock while it drops the table")
		} else {
			b.sourcesMu.Unlock()
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the drop has no time limit")
		}
		dropped = tbl
		return nil
	}
	if err := b.RemoveSource(context.Background(), "rs1"); err != nil {
		t.Fatal(err)
	}
	if dropped != "routes_rs1" {
		t.Errorf("expected routes_rs1 to be dropped, got %q", dropped)
	}
	if b.hasSource("rs1") || !b.hasSource("rs2") {
		t.Error("expected only rs2 to stay registered")
	}
}

// TestRLockSourcesBoundsTheQuery proves a query that holds the source
// lock runs under a context that ends within lockedQueryTimeout, and
// that releasing it frees the lock.
func TestRLockSourcesBoundsTheQuery(t *testing.T) {
	b := NewRoutesBackend(nil, nil)
	ctx, unlock := b.rlockSources(context.Background())
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > lockedQueryTimeout {
		t.Error("the query has no deadline within lockedQueryTimeout")
	}
	if b.sourcesMu.TryLock() {
		t.Error("the source lock should be held during the query")
	}
	unlock()
	if ctx.Err() == nil {
		t.Error("releasing the lock should end the query context")
	}
	if !b.sourcesMu.TryLock() {
		t.Error("releasing should free the source lock")
	} else {
		b.sourcesMu.Unlock()
	}
}
