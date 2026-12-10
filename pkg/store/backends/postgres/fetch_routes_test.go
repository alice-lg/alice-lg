package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/api"
)

// endedRows is a result set that ends with an error, as a query does
// that reaches its deadline while the rows are read.
type endedRows struct{ err error }

func (r endedRows) Next() bool                     { return false }
func (r endedRows) Scan(dest ...interface{}) error { return nil }
func (r endedRows) Err() error                     { return r.err }

// TestFetchRoutesReturnsRowsError proves a result set that ends with
// an error comes back as that error, not as a short list of routes.
func TestFetchRoutesReturnsRowsError(t *testing.T) {
	_, err := fetchRoutes(endedRows{err: context.DeadlineExceeded}, api.NewSearchFilters(), 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected the rows error, got %v", err)
	}
}

// TestLockTimeoutSQL proves write transactions limit their lock waits
// to lockWaitTimeout.
func TestLockTimeoutSQL(t *testing.T) {
	if got := lockTimeoutSQL(); got != "SET LOCAL lock_timeout = 30000" {
		t.Errorf("unexpected lock timeout statement: %s", got)
	}
}
