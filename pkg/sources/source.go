// Package sources provides the base interface for all
// route server data source implementations.
package sources

import (
	"context"
	"errors"
	"fmt"

	"github.com/alice-lg/alice-lg/pkg/api"
)

// Source Errors
var (
	// SourceNotFound indicates that a source could
	// not be resolved by an identifier.
	ErrSourceNotFound = errors.New("route server unknown")

	// ErrSourceBusy is returned when a refresh is
	// already in progress.
	ErrSourceBusy = errors.New("source is busy")

	// ErrRoutesIncomplete is returned by AllRoutes along with a
	// routes dump that misses the routes of some neighbors,
	// because fetching them failed.
	ErrRoutesIncomplete = errors.New("routes dump is incomplete")
)

// IncompleteRoutes returns nil when no fetch failed. Otherwise it
// returns an error that wraps ErrRoutesIncomplete and every error
// of a failed fetch.
func IncompleteRoutes(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRoutesIncomplete, errors.Join(errs...))
}

// Source is a generic datasource for alice.
// All route server adapters implement this interface.
type Source interface {
	ExpireCaches() int

	Status(context.Context) (*api.StatusResponse, error)
	Neighbors(context.Context) (*api.NeighborsResponse, error)
	NeighborsSummary(context.Context) (*api.NeighborsResponse, error)
	NeighborsStatus(context.Context) (*api.NeighborsStatusResponse, error)
	Routes(ctx context.Context, neighborID string) (*api.RoutesResponse, error)
	RoutesReceived(ctx context.Context, neighborID string) (*api.RoutesResponse, error)
	RoutesFiltered(ctx context.Context, neighborID string) (*api.RoutesResponse, error)
	RoutesNotExported(ctx context.Context, neighborID string) (*api.RoutesResponse, error)

	// Returns the routes dump of the source. When fetching the
	// routes of some neighbors fails, the rest of the dump comes
	// back with an error that wraps ErrRoutesIncomplete.
	AllRoutes(context.Context) (*api.RoutesResponse, error)
}
