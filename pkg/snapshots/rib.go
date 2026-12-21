package snapshots

import (
	"cmp"
	"errors"
	"math"
	"net/netip"
	"slices"
	"strings"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/store"
)

// A peer is a visible neighbor of the source
type peer struct {
	neighbor *api.Neighbor
	addr     netip.Addr
	accepted int
	filtered int
}

// A ribPath is a route from a peer, where the prefix is valid.
type ribPath struct {
	prefix netip.Prefix
	peer   int // Index of the peer
	route  *api.Route
}

// The rib contains everything from a routes dump, that can
// be published.
type rib struct {
	// peers are ordered by address
	peers []*peer

	// accepted and filtered paths are ordered by address
	// family, prefix and peer.
	accepted []ribPath
	filtered []ribPath

	// Number of paths from visible neighbors, which can
	// not be represented.
	skipped int

	// Number of paths without a visible neighbor. These might be
	// from hidden neighbors, and must not be published:
	// not even the number of paths.
	unknown int
}

var errTooManyPeers = errors.New("too many peers for a peer index table")

// newRIB selects and orders all peers and paths.
//
// The neighbors of the dump are the allow list for what is made
// public: Paths are dropped if their neighbor is not present.
func newRIB(dump *store.RoutesDump) (*rib, error) {
	r := &rib{}

	ids := make([]string, 0, len(dump.Neighbors))
	for id := range dump.Neighbors {
		ids = append(ids, id)
	}
	addrs := make(map[string]netip.Addr, len(ids))
	for _, id := range ids {
		addr, err := netip.ParseAddr(dump.Neighbors[id].Address)
		if err != nil {
			continue // Can not be represented as a peer
		}
		addrs[id] = addr.WithZone("").Unmap()
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(addrs[a].Compare(addrs[b]), strings.Compare(a, b))
	})

	index := make(map[string]int, len(ids))
	for _, id := range ids {
		addr, ok := addrs[id]
		if !ok {
			continue
		}
		index[id] = len(r.peers)
		r.peers = append(r.peers, &peer{
			neighbor: dump.Neighbors[id],
			addr:     addr,
		})
	}
	if len(r.peers) > math.MaxUint16 {
		return nil, errTooManyPeers
	}

	r.accepted = r.selectPaths(dump, dump.Imported, index)
	r.filtered = r.selectPaths(dump, dump.Filtered, index)
	for _, p := range r.accepted {
		r.peers[p.peer].accepted++
	}
	for _, p := range r.filtered {
		r.peers[p.peer].filtered++
	}

	return r, nil
}

func (r *rib) selectPaths(
	dump *store.RoutesDump,
	routes api.Routes,
	index map[string]int,
) []ribPath {
	paths := make([]ribPath, 0, len(routes))
	for _, route := range routes {
		if route.NeighborID == nil {
			r.unknown++
			continue
		}
		if _, ok := dump.Neighbors[*route.NeighborID]; !ok {
			r.unknown++
			continue
		}
		peer, ok := index[*route.NeighborID]
		if !ok {
			r.skipped++ // The address of the neighbor is not valid
			continue
		}
		prefix, err := netip.ParsePrefix(route.Network)
		if err != nil || route.BGP == nil {
			r.skipped++
			continue
		}
		paths = append(paths, ribPath{
			prefix: prefix.Masked(),
			peer:   peer,
			route:  route,
		})
	}

	// IPv4 is sorted before IPv6
	slices.SortStableFunc(paths, compareRIBPaths)
	return paths
}

func compareRIBPaths(a, b ribPath) int {
	return cmp.Or(
		a.prefix.Addr().Compare(b.prefix.Addr()),
		cmp.Compare(a.prefix.Bits(), b.prefix.Bits()),
		cmp.Compare(a.peer, b.peer))
}

// counts of all paths and peers in the rib
func (r *rib) counts() Counts {
	peers := countPaths(r.accepted).Peers
	return Counts{
		Accepted: len(r.accepted),
		Filtered: len(r.filtered),
		Peers:    peers,
		Skipped:  r.skipped,
	}
}

// neighbors makes the list of sessions
func (r *rib) neighbors() []*Neighbor {
	neighbors := make([]*Neighbor, 0, len(r.peers))
	for _, p := range r.peers {
		neighbors = append(neighbors, &Neighbor{
			Address:       p.addr.String(),
			ASN:           p.neighbor.ASN,
			RouterID:      p.neighbor.RouterID,
			Description:   p.neighbor.Description,
			State:         p.neighbor.State,
			UptimeSeconds: int64(p.neighbor.Uptime.Seconds()),
			PathsAccepted: p.accepted,
			PathsFiltered: p.filtered,
		})
	}
	return neighbors
}

// countPaths counts ordered paths, and their distinct
// prefixes and peers.
func countPaths(paths []ribPath) *PathCounts {
	prefixes := 0
	peers := map[int]struct{}{}
	for i, p := range paths {
		if i == 0 || p.prefix != paths[i-1].prefix {
			prefixes++
		}
		peers[p.peer] = struct{}{}
	}
	return &PathCounts{
		Paths:    len(paths),
		Prefixes: prefixes,
		Peers:    len(peers),
	}
}
