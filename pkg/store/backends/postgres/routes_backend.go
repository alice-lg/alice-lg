package postgres

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources"

	pgx "github.com/jackc/pgx/v4"
	"github.com/jackc/pgx/v4/pgxpool"
)

// dropTableTimeout bounds how long removing a source waits for
// PostgreSQL to drop its routes table; a variable so tests can wait less.
var dropTableTimeout = 30 * time.Second

// lockedQueryTimeout bounds a query that holds the source lock, so a
// query stuck on a table lock cannot hold up a removal, or the lookups
// that queue behind the removal, for longer; a variable so tests can
// wait less.
var lockedQueryTimeout = 30 * time.Second

// RoutesBackend implements a postgres store for routes.
type RoutesBackend struct {
	pool    *pgxpool.Pool
	sources []*config.SourceConfig
	// sourcesMu guards sources, which is mutated by
	// AddSource and RemoveSource during a reload while
	// FindByPrefix and Init read it.
	sourcesMu sync.RWMutex

	// dropTable drops a routes table; a func so tests can watch it.
	dropTable func(ctx context.Context, tbl string) error
}

// NewRoutesBackend creates a new instance with a postgres
// connection pool.
func NewRoutesBackend(
	pool *pgxpool.Pool,
	sources []*config.SourceConfig,
) *RoutesBackend {
	b := &RoutesBackend{
		pool:    pool,
		sources: sources,
	}
	b.dropTable = b.execDropTable
	return b
}

// sourceIDs returns a snapshot of the registered source IDs.
func (b *RoutesBackend) sourceIDs() []string {
	b.sourcesMu.RLock()
	defer b.sourcesMu.RUnlock()
	return b.sourceIDsLocked()
}

// sourceIDsLocked lists the registered source IDs; the caller
// holds sourcesMu.
func (b *RoutesBackend) sourceIDsLocked() []string {
	ids := make([]string, 0, len(b.sources))
	for _, src := range b.sources {
		ids = append(ids, src.ID)
	}
	return ids
}

// Init will initialize all the route tables
func (b *RoutesBackend) Init(ctx context.Context) error {
	// Snapshot before taking a connection, so the lock is never
	// awaited while holding one.
	ids := b.sourceIDs()

	tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	for _, id := range ids {
		if err := b.initTable(ctx, tx, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// AddSource creates the (empty) routes table for a source and
// registers it once the table exists, so lookups succeed before
// the first refresh and never query a missing table.
func (b *RoutesBackend) AddSource(
	ctx context.Context,
	sourceID string,
) error {
	if b.hasSource(sourceID) {
		return nil // already registered
	}
	if err := b.refuseSharedTable(sourceID); err != nil {
		return err
	}

	tx, err := beginWrite(ctx, b.pool)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := b.initTable(ctx, tx, sourceID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	b.register(sourceID)
	return nil
}

// register adds a source whose table exists to the lookups.
func (b *RoutesBackend) register(sourceID string) {
	// Checked under the read lock first, so a refresh of a
	// registered source does not wait for running lookups.
	if b.hasSource(sourceID) {
		return
	}
	b.sourcesMu.Lock()
	defer b.sourcesMu.Unlock()
	if b.hasSourceLocked(sourceID) {
		return
	}
	// FindByPrefix and Init only read the ID from this slice.
	b.sources = append(b.sources, &config.SourceConfig{ID: sourceID})
}

// hasSource reports whether a source is registered.
func (b *RoutesBackend) hasSource(sourceID string) bool {
	b.sourcesMu.RLock()
	defer b.sourcesMu.RUnlock()
	return b.hasSourceLocked(sourceID)
}

// hasSourceLocked reports whether a source is registered; the
// caller holds sourcesMu.
func (b *RoutesBackend) hasSourceLocked(sourceID string) bool {
	for _, src := range b.sources {
		if src.ID == sourceID {
			return true
		}
	}
	return false
}

// RemoveSource deregisters a source and drops its routes table.
func (b *RoutesBackend) RemoveSource(
	ctx context.Context,
	sourceID string,
) error {
	// The write lock waits for running lookups. Later lookups skip
	// the unregistered source, so the drop does not hold the lock.
	b.sourcesMu.Lock()
	kept := make([]*config.SourceConfig, 0, len(b.sources))
	for _, src := range b.sources {
		if src.ID != sourceID {
			kept = append(kept, src)
		}
	}
	b.sources = kept
	shared := b.sharedTableLocked(sourceID) != ""
	b.sourcesMu.Unlock()

	// Another source can still use a table of the same name.
	if shared {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, dropTableTimeout)
	defer cancel()
	return b.dropTable(ctx, b.routesTable(sourceID))
}

// rlockSources takes the source lock for a query, and returns a context
// that ends within lockedQueryTimeout and a func that releases both.
func (b *RoutesBackend) rlockSources(ctx context.Context) (context.Context, func()) {
	b.sourcesMu.RLock()
	ctx, cancel := context.WithTimeout(ctx, lockedQueryTimeout)
	return ctx, func() {
		cancel()
		b.sourcesMu.RUnlock()
	}
}

// execDropTable drops a routes table in the database.
func (b *RoutesBackend) execDropTable(ctx context.Context, tbl string) error {
	_, err := b.pool.Exec(ctx, "DROP TABLE IF EXISTS "+tbl)
	return err
}

// sharedTableLocked returns a registered source other than sourceID
// whose routes table has the same name, or an empty string. The
// caller holds sourcesMu.
func (b *RoutesBackend) sharedTableLocked(sourceID string) string {
	tbl := b.routesTable(sourceID)
	for _, src := range b.sources {
		if src.ID != sourceID && b.routesTable(src.ID) == tbl {
			return src.ID
		}
	}
	return ""
}

// refuseSharedTable returns an error when another registered source
// uses the routes table of sourceID, so neither overwrites the other.
func (b *RoutesBackend) refuseSharedTable(sourceID string) error {
	b.sourcesMu.RLock()
	other := b.sharedTableLocked(sourceID)
	b.sourcesMu.RUnlock()
	if other == "" {
		return nil
	}
	return fmt.Errorf("source %s would share the routes table %s with %s",
		sourceID, b.routesTable(sourceID), other)
}

// SetRoutes implements the RoutesStoreBackend interface
// function for setting all routes of a source identified
// by ID.
func (b *RoutesBackend) SetRoutes(
	ctx context.Context,
	sourceID string,
	routes api.LookupRoutes,
) error {
	if err := b.refuseSharedTable(sourceID); err != nil {
		return err
	}
	now := time.Now().UTC()

	tx, err := beginWrite(ctx, b.pool)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Create table from template
	if err := b.initTable(ctx, tx, sourceID); err != nil {
		return err
	}

	// persist all routes
	for _, r := range routes {
		if err := b.persist(ctx, tx, sourceID, r, now); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	// SetRoutes recreates the table, so a source whose AddSource
	// failed becomes visible to lookups on its next refresh.
	b.register(sourceID)
	return nil
}

// Private routesTable returns the name of the routes table
// for a sourceID
func (b *RoutesBackend) routesTable(sourceID string) string {
	return config.RoutesTableName(sourceID)
}

// Private initTable recreates the routes table
// for a single sourceID
func (b *RoutesBackend) initTable(
	ctx context.Context,
	tx pgx.Tx,
	sourceID string,
) error {
	tbl := b.routesTable(sourceID)
	qry := `
		DROP TABLE IF EXISTS ` + tbl + `;
		CREATE TABLE ` + tbl + ` ( LIKE routes INCLUDING ALL )
	`
	_, err := tx.Exec(ctx, qry)
	return err
}

// Private persist route in database
func (b *RoutesBackend) persist(
	ctx context.Context,
	tx pgx.Tx,
	sourceID string,
	route *api.LookupRoute,
	now time.Time,
) error {
	tbl := b.routesTable(sourceID)
	qry := `
		INSERT INTO ` + tbl + ` (
				id,
				rs_id,
				neighbor_id,
				network,
				route,
				updated_at
			) VALUES (
				$1, $2, $3, $4, $5, $6
			)
	`
	_, err := tx.Exec(
		ctx,
		qry,
		route.Route.Network,
		sourceID,
		route.Neighbor.ID,
		route.Route.Network,
		route,
		now)
	return err
}

// Private clear removes all routes.
/*
func (b *RoutesBackend) clear(
	ctx context.Context,
	tx pgx.Tx,
	sourceID string,
) error {
	qry := `
	  DELETE FROM routes WHERE rs_id = $1
	`
	_, err := tx.Exec(ctx, qry, sourceID)
	return err
}
*/

// Private queryCountByState will query routes and filter
// by state
func (b *RoutesBackend) queryCountByState(
	ctx context.Context,
	tx pgx.Tx,
	sourceID string,
	state string,
) pgx.Row {
	tbl := b.routesTable(sourceID)
	qry := `SELECT COUNT(1) FROM ` + tbl + ` 
			 WHERE route -> 'state' = $1`

	return tx.QueryRow(ctx, qry, "\""+state+"\"")
}

// CountRoutesAt returns the number of filtered and imported
// routes and implements the RoutesStoreBackend interface.
func (b *RoutesBackend) CountRoutesAt(
	ctx context.Context,
	sourceID string,
) (uint, uint, error) {
	// Held for the query and taken before the connection, as in the
	// lookups, so RemoveSource cannot drop the table mid-count.
	ctx, unlock := b.rlockSources(ctx)
	defer unlock()
	if !b.hasSourceLocked(sourceID) {
		return 0, 0, sources.ErrSourceNotFound
	}

	tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)

	var (
		imported uint
		filtered uint
	)
	err = b.queryCountByState(ctx, tx, sourceID, api.RouteStateFiltered).
		Scan(&filtered)
	if err != nil {
		return 0, 0, err
	}
	err = b.queryCountByState(ctx, tx, sourceID, api.RouteStateImported).
		Scan(&imported)
	if err != nil {
		return 0, 0, err
	}
	return imported, filtered, nil
}

// FindByNeighbors will return the prefixes for a
// list of neighbors identified by ID.
func (b *RoutesBackend) FindByNeighbors(
	ctx context.Context,
	neighbors []*api.NeighborQuery,
	filters *api.SearchFilters,
) (api.LookupRoutes, error) {
	// Held for the query, so RemoveSource cannot drop a table
	// this query reads. Taken before the connection, the order
	// RemoveSource uses, so neither can wait on the other.
	ctx, unlock := b.rlockSources(ctx)
	defer unlock()

	tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	vals := make([]any, 0, len(neighbors))
	vars := 0

	qrys := []string{}

	for _, neighborQuery := range neighbors {
		if !b.hasSourceLocked(*neighborQuery.SourceID) {
			continue // the source was removed, so its table is gone
		}
		tbl := b.routesTable(*neighborQuery.SourceID)
		param := fmt.Sprintf("$%d", vars+1)
		vals = append(vals, *neighborQuery.NeighborID)

		qry := `
			SELECT route FROM ` + tbl + `
			 WHERE neighbor_id = ` + param
		qrys = append(qrys, qry)

		vars++
	}

	if len(qrys) == 0 {
		return api.LookupRoutes{}, nil
	}
	qry := strings.Join(qrys, " UNION ")

	rows, err := tx.Query(ctx, qry, vals...)
	if err != nil {
		return nil, err
	}

	return fetchRoutes(rows, filters, 0)
}

// FindByPrefix will return the prefixes matching a pattern
func (b *RoutesBackend) FindByPrefix(
	ctx context.Context,
	prefix string,
	filters *api.SearchFilters,
	limit uint,
) (api.LookupRoutes, error) {
	// Held for the query, so RemoveSource cannot drop a table
	// this query reads. Taken before the connection, the order
	// RemoveSource uses, so neither can wait on the other.
	ctx, unlock := b.rlockSources(ctx)
	defer unlock()

	tx, err := b.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// We are searching route.Network
	qrys := []string{}
	for _, id := range b.sourceIDsLocked() {
		tbl := b.routesTable(id)
		qry := `
			SELECT route FROM ` + tbl + `
			 WHERE network ILIKE $1
		`
		qrys = append(qrys, qry)
	}
	if len(qrys) == 0 {
		return api.LookupRoutes{}, nil // no source is registered, for example mid-reload
	}
	qry := strings.Join(qrys, " UNION ")
	rows, err := tx.Query(ctx, qry, prefix+"%")
	if err != nil {
		return nil, err
	}
	return fetchRoutes(rows, filters, limit)
}

// Private fetchRoutes will load the queried result set
func fetchRoutes(
	rows rowScanner,
	filters *api.SearchFilters,
	limit uint,
) (api.LookupRoutes, error) {
	var count uint
	results := api.LookupRoutes{}
	for rows.Next() {
		route := &api.LookupRoute{}
		if err := rows.Scan(&route); err != nil {
			return nil, err
		}
		if !filters.MatchRoute(route) {
			continue
		}
		results = append(results, route)
		count++
		if limit > 0 && count >= limit {
			return nil, api.ErrTooManyRoutes
		}
	}
	// A query that ends early, for example at its deadline, stops
	// the rows without an error from Next.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// rowScanner is the part of pgx.Rows that reading results needs.
type rowScanner interface {
	Next() bool
	Scan(dest ...interface{}) error
	Err() error
}
