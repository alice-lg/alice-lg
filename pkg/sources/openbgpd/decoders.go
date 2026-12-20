package openbgpd

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/decoders"
	"github.com/alice-lg/alice-lg/pkg/pools"
)

// Decode the api status response from the openbgpd
// state server.
func decodeAPIStatus(res map[string]any) api.Status {
	now := time.Now().UTC()
	uptime := decoders.Duration(res["server_uptime"], 0)

	// This is an approximation and maybe wrong
	lastReboot := now.Add(-uptime)
	s := api.Status{
		ServerTime:   decoders.TimeUTC(res["server_time_utc"], time.Time{}),
		LastReboot:   lastReboot,
		LastReconfig: time.Time{},
		Message:      "openbgpd up and running",
		Version:      "",
		Backend:      "openbgpd",
	}
	return s
}

// decodeNeighbor decodes a single neighbor in a
// bgpctl response.
func decodeNeighbor(n any) (*api.Neighbor, error) {
	nb, ok := n.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("decode neighbor failed, interface is not a map")
	}

	stats := decoders.MapGet(nb, "stats", map[string]any{})
	prefixes := decoders.MapGet(stats, "prefixes", map[string]any{})

	neighbor := &api.Neighbor{
		ID:             decoders.MapGetString(nb, "remote_addr", "invalid_id"),
		Address:        decoders.MapGetString(nb, "remote_addr", "invalid_address"),
		ASN:            decoders.IntFromString(decoders.MapGetString(nb, "remote_as", ""), -1),
		State:          decodeState(decoders.MapGetString(nb, "state", "unknown")),
		Description:    describeNeighbor(nb),
		RouterID:       decoders.String(decoders.MapGet(nb, "bgpid", nil), ""),
		RoutesReceived: int(decoders.MapGet(prefixes, "received", -1).(float64)),
		// TODO: RoutesFiltered
		RoutesExported: int(decoders.MapGet(prefixes, "sent", -1).(float64)),
		// TODO: RoutesPreferred
		// TODO: RoutesAccepted
		Uptime: decoders.DurationTimeframe(decoders.MapGet(nb, "last_updown", ""), 0),
	}
	return neighbor, nil
}

// describeNeighbor creates a neighbor description
func describeNeighbor(nb any) string {
	desc := decoders.MapGetString(nb, "description", "")
	if desc != "" {
		return desc
	}

	addr := decoders.MapGetString(nb, "remote_addr", "invalid_address")
	asn := decoders.MapGetString(nb, "remote_as", "")
	return fmt.Sprintf("PEER AS%s %s", asn, addr)
}

// decodeNeighbors retrieves neighbors data from
// the bgpctl response. Hidden neighbors are skipped.
func decodeNeighbors(
	res map[string]any,
	hidden *api.NeighborFilter,
) (api.Neighbors, error) {
	nbs := decoders.MapGet(res, "neighbors", nil)
	if nbs == nil {
		return nil, fmt.Errorf("missing neighbors in response body")
	}
	neighbors, ok := nbs.([]any)
	if !ok {
		return nil, fmt.Errorf("no a list of neighbors")
	}
	all := make(api.Neighbors, 0, len(neighbors))
	for _, nb := range neighbors {
		n, err := decodeNeighbor(nb)
		if err != nil {
			return nil, err
		}
		if hidden.Match(n) {
			continue
		}
		all = append(all, n)
	}
	return all, nil
}

// decodeNeighborsStatus retrieves a neighbors summary
// and decodes the status. Hidden neighbors are skipped.
func decodeNeighborsStatus(
	res map[string]any,
	hidden *api.NeighborFilter,
) (api.NeighborsStatus, error) {
	nbs := decoders.MapGet(res, "neighbors", nil)
	if nbs == nil {
		return nil, fmt.Errorf("missing neighbors in response body")
	}
	neighbors, ok := nbs.([]any)
	if !ok {
		return nil, fmt.Errorf("no a list of interfaces")
	}

	all := make(api.NeighborsStatus, 0, len(neighbors))
	for _, nb := range neighbors {
		status := decodeNeighborStatus(nb)
		if hidden.Match(status) {
			continue
		}
		all = append(all, status)
	}

	return all, nil
}

// decodeNeighborStatus decodes a single status from a
// list of neighbor summaries.
func decodeNeighborStatus(nb any) *api.NeighborStatus {
	id := decoders.MapGetString(nb, "bgpid", "undefined")
	state := decodeState(decoders.MapGetString(nb, "state", "Down"))
	uptime := decoders.DurationTimeframe(decoders.MapGet(nb, "last_updown", ""), 0)
	return &api.NeighborStatus{
		ID:      id,
		Address: decoders.MapGetString(nb, "remote_addr", ""),
		State:   state,
		Since:   uptime,
	}
}

// decodeRoutes decodes a response with a rib query.
// The toplevel element is expected to be "rib".
func decodeRoutes(res any) (api.Routes, error) {
	r := decoders.MapGet(res, "rib", nil)
	if r == nil {
		// The response was a valid json but empty. So no
		// routes are present.
		return api.Routes{}, nil
	}
	rib, ok := r.([]any)
	if !ok {
		return nil, fmt.Errorf("not a list of interfaces")
	}
	routes := make(api.Routes, 0, len(rib))
	for _, details := range rib {
		route, err := decodeRoute(details.(map[string]any))
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}

	return routes, nil
}

// decodeRoute decodes a single route received from the source
func decodeRoute(details map[string]any) (*api.Route, error) {
	prefix := decoders.MapGetString(details, "prefix", "")
	origin := decoders.MapGetString(details, "origin", "")
	neighbor := decoders.MapGet(details, "neighbor", nil)
	neighborID := "unknown"
	if neighbor != nil {
		neighborID = decoders.MapGetString(neighbor, "remote_addr", neighborID)
	}
	trueNextHop := decoders.MapGetString(details, "true_nexthop", "")
	lastUpdate := decoders.DurationTimeframe(
		decoders.MapGet(details, "last_update", nil), 0)

	asPath := decodeASPath(decoders.MapGetString(details, "aspath", ""))
	localPref := int(decoders.MapGet(details, "localpref", 0).(float64))

	// Decode BGP communities
	communities := decodeCommunities(
		decoders.MapGet(details, "communities", nil))
	largeCommunities := decodeCommunities(
		decoders.MapGet(details, "large_communities", nil))
	extendedCommunities := decodeExtendedCommunities(
		decoders.MapGet(details, "extended_communities", nil))

	// Is preferred route
	isPrimary := decoders.MapGetBool(details, "best", false)

	// Make bgp info
	bgpInfo := &api.BGPInfo{
		Origin:           pools.Origins.Acquire(origin),
		AsPath:           pools.ASPaths.Acquire(asPath),
		NextHop:          pools.Gateways4.Acquire(trueNextHop),
		Communities:      pools.CommunitiesSets.Acquire(communities),
		ExtCommunities:   pools.ExtCommunitiesSets.Acquire(extendedCommunities),
		LargeCommunities: pools.LargeCommunitiesSets.Acquire(largeCommunities),
		LocalPref:        localPref,
		Med:              decoders.Int(decoders.MapGet(details, "metric", nil), 0),
	}
	decodeAttributes(bgpInfo, decoders.MapGet(details, "attributes", nil))

	detailsJSON, err := json.Marshal(details)
	if err != nil {
		log.Println("error while encoding details:", err)
	}
	rawDetails := json.RawMessage(detailsJSON)

	// Determine address family
	var addrFamily uint8 = 1 // Default to IPv4
	if strings.Contains(prefix, ":") {
		addrFamily = 2 // IPv6
	}

	r := &api.Route{
		NeighborID: pools.Neighbors.Acquire(neighborID),
		Network:    prefix,
		Gateway:    pools.Gateways4.Acquire(trueNextHop),
		BGP:        bgpInfo,
		Age:        lastUpdate,
		Type:       pools.Types.Acquire([]string{origin}),
		Primary:    isPrimary,
		AddrFamily: addrFamily,
		Details:    &rawDetails,
	}
	return r, nil
}

// decodeState will decode the state into a canonical form
// used by the looking glass.
func decodeState(s string) string {
	s = strings.ToLower(s) // todo elaborate
	return s
}

// decodeASPath decodes a space separated list of
// string encoded ASNs into a list of integers.
func decodeASPath(path string) []int {
	tokens := strings.Split(path, " ")
	return decoders.IntListFromStrings(tokens)
}

// decodeAttributes adds the path attributes to the BGP info, that
// are only present in the list of additional attributes.
func decodeAttributes(bgp *api.BGPInfo, attributes any) {
	attrs, ok := attributes.([]any)
	if !ok {
		return
	}
	for _, attr := range attrs {
		switch decoders.String(decoders.MapGet(attr, "type", nil), "") {
		case "Aggregator":
			asn := decoders.Int(decoders.MapGet(attr, "AS", nil), -1)
			addr := decoders.String(decoders.MapGet(attr, "router_id", nil), "")
			if asn < 0 || addr == "" {
				continue // The attribute was malformed
			}
			bgp.Aggregator = &api.Aggregator{ASN: asn, Address: addr}
		case "Atomic Aggregate":
			bgp.AtomicAggregate = true
		case "OTC":
			otc := decoders.Int(decoders.MapGet(attr, "as", nil), -1)
			if otc < 0 {
				continue
			}
			bgp.OTC = &otc
		}
	}
}

// namedCommunities are the well-known communities, which bgpctl
// shows by name.
var namedCommunities = map[string]api.Community{
	"GRACEFUL_SHUTDOWN":   {65535, 0},
	"DOWNGRADE":           {65535, 10},
	"BLACKHOLE":           {65535, 666},
	"NO_EXPORT":           {65535, 65281},
	"NO_ADVERTISE":        {65535, 65282},
	"NO_EXPORT_SUBCONFED": {65535, 65283},
	"NO_PEER":             {65535, 65284},
}

// decodeCommunities decodes communities into a list of
// list of ints.
func decodeCommunities(c any) api.Communities {
	details := decoders.StringList(c)
	comms := make(api.Communities, 0, len(details))
	for _, com := range details {
		if named, ok := namedCommunities[com]; ok {
			comms = append(comms, named)
			continue
		}
		tokens := strings.Split(com, ":")
		values := decoders.IntListFromStrings(tokens)
		if len(values) != len(tokens) {
			log.Println("can not decode community:", com)
			continue
		}
		comms = append(comms, values)
	}
	return comms
}

// decodeExtendedCommunities decodes extended communities
// into a list of (str, int, int).
func decodeExtendedCommunities(c any) api.ExtCommunities {
	details := decoders.StringList(c)
	comms := make(api.ExtCommunities, 0, len(details))
	for _, com := range details {
		tokens := strings.SplitN(com, " ", 2)
		if len(tokens) != 2 {
			log.Println("can not decode ext. community:", com)
			continue
		}
		nums := decoders.IntListFromStrings(
			strings.SplitN(tokens[1], ":", 2))
		if len(nums) != 2 {
			log.Println("can not decode ext. community:", com)
			continue
		}
		comms = append(comms, []any{tokens[0], nums[0], nums[1]})
	}
	return comms
}
