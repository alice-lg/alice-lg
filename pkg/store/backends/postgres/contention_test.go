//go:build pgstore

package postgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v4/pgxpool"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
)

// giveUpWithin is how long a test lets a wait that is limited to one
// second take before it calls the wait unbounded.
const giveUpWithin = 10 * time.Second

// shortWaits limits the database waits of a test to one second.
func shortWaits(t *testing.T) {
	t.Helper()
	lockWait, lockedQuery, dropTable := lockWaitTimeout, lockedQueryTimeout, dropTableTimeout
	lockWaitTimeout, lockedQueryTimeout, dropTableTimeout = time.Second, time.Second, time.Second
	t.Cleanup(func() {
		lockWaitTimeout, lockedQueryTimeout, dropTableTimeout = lockWait, lockedQuery, dropTable
	})
}

// holdLock runs lockSQL in a transaction of another session, and
// returns a func that ends the transaction and so releases the lock.
func holdLock(t *testing.T, pool *pgxpool.Pool, lockSQL string) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, lockSQL); err != nil {
		tx.Rollback(ctx)
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			tx.Rollback(ctx)
		}
	}
	t.Cleanup(release)
	return release
}

// assertGivesUp fails unless op returns a lock timeout error within
// giveUpWithin.
func assertGivesUp(t *testing.T, what string, op func() error) {
	t.Helper()
	start := time.Now()
	err := op()
	if err == nil {
		t.Fatalf("%s: expected it to give up on the held lock", what)
	}
	if took := time.Since(start); took > giveUpWithin {
		t.Errorf("%s: gave up after %v, expected about a second", what, took)
	}
	if !strings.Contains(err.Error(), "lock timeout") &&
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("%s: expected a lock or deadline error, got %v", what, err)
	}
}

// TestSetRoutesGivesUpOnLockedTable proves a refresh write gives up
// on a routes table that another session holds locked, and succeeds
// once the lock is released.
func TestSetRoutesGivesUpOnLockedTable(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	pool := ConnectTest()
	b := NewRoutesBackend(pool, nil)
	if err := b.AddSource(ctx, "rs_locked"); err != nil {
		t.Fatal(err)
	}
	defer b.RemoveSource(ctx, "rs_locked")

	release := holdLock(t, pool, "LOCK TABLE routes_rs_locked IN ACCESS EXCLUSIVE MODE")
	assertGivesUp(t, "SetRoutes", func() error {
		return b.SetRoutes(ctx, "rs_locked", api.LookupRoutes{})
	})
	release()
	if err := b.SetRoutes(ctx, "rs_locked", api.LookupRoutes{}); err != nil {
		t.Fatal("expected the write to succeed once the lock is released:", err)
	}
}

// TestAddSourceGivesUpOnLockedTable proves registering a source gives
// up on a leftover table of the same name that another session holds
// locked, as after a drop that timed out, and leaves it unregistered.
func TestAddSourceGivesUpOnLockedTable(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	pool := ConnectTest()
	b := NewRoutesBackend(pool, nil)
	if _, err := pool.Exec(ctx, "CREATE TABLE IF NOT EXISTS routes_rs_relock ( LIKE routes INCLUDING ALL )"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP TABLE IF EXISTS routes_rs_relock")

	release := holdLock(t, pool, "LOCK TABLE routes_rs_relock IN ACCESS EXCLUSIVE MODE")
	assertGivesUp(t, "AddSource", func() error {
		return b.AddSource(ctx, "rs_relock")
	})
	if b.hasSource("rs_relock") {
		t.Error("a source whose table could not be created should stay unregistered")
	}
	release()
	if err := b.AddSource(ctx, "rs_relock"); err != nil {
		t.Fatal("expected the registration to succeed once the lock is released:", err)
	}
}

// TestRemoveSourceGivesUpOnLockedTable proves removing a source gives
// up on a table that another session holds locked, after it has
// unregistered the source, so lookups stop reading it.
func TestRemoveSourceGivesUpOnLockedTable(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	pool := ConnectTest()
	b := NewRoutesBackend(pool, nil)
	if err := b.AddSource(ctx, "rs_droplock"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP TABLE IF EXISTS routes_rs_droplock")

	release := holdLock(t, pool, "LOCK TABLE routes_rs_droplock IN ACCESS EXCLUSIVE MODE")
	assertGivesUp(t, "RemoveSource", func() error {
		return b.RemoveSource(ctx, "rs_droplock")
	})
	if b.hasSource("rs_droplock") {
		t.Error("the source should be unregistered even when the drop times out")
	}
	release()
	if err := b.RemoveSource(ctx, "rs_droplock"); err != nil {
		t.Fatal("expected a retried removal to drop the table:", err)
	}
}

// TestLookupGivesUpOnLockedTable proves a lookup gives up on a table
// that another session holds locked, returns the error instead of a
// partial result, and releases the source lock so a removal can run.
func TestLookupGivesUpOnLockedTable(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	pool := ConnectTest()
	b := NewRoutesBackend(pool, nil)
	if err := b.AddSource(ctx, "rs_lookuplock"); err != nil {
		t.Fatal(err)
	}
	defer b.RemoveSource(ctx, "rs_lookuplock")

	release := holdLock(t, pool, "LOCK TABLE routes_rs_lookuplock IN ACCESS EXCLUSIVE MODE")
	defer release()
	assertGivesUp(t, "FindByPrefix", func() error {
		_, err := b.FindByPrefix(ctx, "198.51.100.", api.NewSearchFilters(), 0)
		return err
	})
	if !b.sourcesMu.TryLock() {
		t.Error("a lookup that gave up should release the source lock")
	} else {
		b.sourcesMu.Unlock()
	}
}

// TestNeighborsRemoveSourceGivesUpOnLockedRows proves purging the
// neighbors of a source gives up on rows that another session holds
// locked, and succeeds once they are released.
func TestNeighborsRemoveSourceGivesUpOnLockedRows(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	pool := ConnectTest()
	b := NewNeighborsBackend(pool)
	if err := b.SetNeighbors(ctx, "rs_nlock", api.Neighbors{&api.Neighbor{ID: "n1", ASN: 65000}}); err != nil {
		t.Fatal(err)
	}
	defer b.RemoveSource(ctx, "rs_nlock")

	release := holdLock(t, pool, "SELECT * FROM neighbors WHERE rs_id = 'rs_nlock' FOR UPDATE")
	assertGivesUp(t, "RemoveSource", func() error {
		return b.RemoveSource(ctx, "rs_nlock")
	})
	release()
	if err := b.RemoveSource(ctx, "rs_nlock"); err != nil {
		t.Fatal("expected the purge to succeed once the rows are released:", err)
	}
}

// TestBeginWriteGivesUpOnFullPool proves a write gives up when every
// connection of the pool is taken, and succeeds once one is free.
func TestBeginWriteGivesUpOnFullPool(t *testing.T) {
	shortWaits(t)
	ctx := context.Background()
	url := os.Getenv("ALICE_TEST_DB_URL")
	if url == "" {
		url = "postgres://alice:alice@localhost:5432/alice_test"
	}
	pool, err := Connect(ctx, &config.PostgresConfig{URL: url, MinConns: 1, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertGivesUp(t, "beginWrite", func() error {
		tx, err := beginWrite(ctx, pool)
		if err == nil {
			tx.Rollback(ctx)
		}
		return err
	})
	conn.Release()
	tx, err := beginWrite(ctx, pool)
	if err != nil {
		t.Fatal("expected a write to start once a connection is free:", err)
	}
	tx.Rollback(ctx)
}
