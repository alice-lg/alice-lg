package postgres

import (
	"context"
	"fmt"
	"time"

	pgx "github.com/jackc/pgx/v4"
	"github.com/jackc/pgx/v4/pgxpool"
)

// lockWaitTimeout bounds how long a write waits for a connection and
// for each table lock, so a lock held elsewhere fails the write
// instead of keeping a store's reconcile lock held; a variable so
// tests can wait less.
var lockWaitTimeout = 30 * time.Second

// lockTimeoutSQL limits the lock waits of the current transaction to
// lockWaitTimeout.
func lockTimeoutSQL() string {
	return fmt.Sprintf("SET LOCAL lock_timeout = %d", lockWaitTimeout.Milliseconds())
}

// beginWrite starts a write transaction whose connection wait and
// lock waits end within lockWaitTimeout. The writes themselves have
// no limit, so a large refresh takes as long as it needs.
func beginWrite(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	acquireCtx, cancel := context.WithTimeout(ctx, lockWaitTimeout)
	defer cancel()
	tx, err := pool.BeginTx(acquireCtx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, lockTimeoutSQL()); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}
