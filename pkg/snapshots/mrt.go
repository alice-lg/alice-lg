package snapshots

import (
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/osrg/gobgp/v3/pkg/packet/bgp"
	"github.com/osrg/gobgp/v3/pkg/packet/mrt"

	"github.com/alice-lg/alice-lg/pkg/api"
)

// Path attribute from RFC 9234, not known by gobgp.
const attrTypeOTC bgp.BGPAttrType = 35

// Encodes a table as MRT TABLE_DUMP_V2 (RFC 6396).
type mrtWriter struct {
	out  io.Writer
	time time.Time
}

func (w *mrtWriter) write(
	subtype mrt.MRTSubTypeTableDumpv2,
	body mrt.Body,
) error {
	msg, err := mrt.NewMRTMessage(
		uint32(w.time.Unix()), mrt.TABLE_DUMPv2, subtype, body)
	if err != nil {
		return err
	}
	buf, err := msg.Serialize()
	if err != nil {
		return err
	}
	_, err = w.out.Write(buf)
	return err
}

// writeMRT encodes ordered paths. All peers are part of the
// peer index table, even if there is no path. If the backend always
// has a LOCAL_PREF, a value of 0 is encoded as well.
func writeMRT(
	out io.Writer,
	at time.Time,
	collectorID string,
	viewName string,
	peers []*peer,
	paths []ribPath,
	zeroLocalPref bool,
) error {
	w := &mrtWriter{out: out, time: at}

	if collectorID == "" {
		collectorID = "0.0.0.0"
	}
	table := make([]*mrt.Peer, 0, len(peers))
	for _, p := range peers {
		// The router ID is not known for all backends
		routerID := p.neighbor.RouterID
		if id, err := netip.ParseAddr(routerID); err != nil || !id.Is4() {
			routerID = "0.0.0.0"
		}
		table = append(table, mrt.NewPeer(
			routerID, p.addr.String(), uint32(p.neighbor.ASN), true))
	}
	if err := w.write(
		mrt.PEER_INDEX_TABLE,
		mrt.NewPeerIndexTable(collectorID, viewName, table),
	); err != nil {
		return fmt.Errorf("peer index table: %w", err)
	}

	seq := uint32(0)
	for len(paths) > 0 {
		// Take all paths for the next prefix
		prefix := paths[0].prefix
		n := 1
		for n < len(paths) && paths[n].prefix == prefix {
			n++
		}

		entries := make([]*mrt.RibEntry, 0, n)
		for _, p := range paths[:n] {
			originated := at.Add(-p.route.Age).Unix()
			entries = append(entries, mrt.NewRibEntry(
				uint16(p.peer),
				uint32(max(0, min(originated, at.Unix()))),
				0,
				pathAttributes(prefix, p.route.BGP, zeroLocalPref),
				false))
		}

		subtype := mrt.RIB_IPV4_UNICAST
		var nlri bgp.AddrPrefixInterface = bgp.NewIPAddrPrefix(
			uint8(prefix.Bits()), prefix.Addr().String())
		if prefix.Addr().Is6() {
			subtype = mrt.RIB_IPV6_UNICAST
			nlri = bgp.NewIPv6AddrPrefix(
				uint8(prefix.Bits()), prefix.Addr().String())
		}
		if err := w.write(subtype, mrt.NewRib(seq, nlri, entries)); err != nil {
			return fmt.Errorf("prefix %s: %w", prefix, err)
		}

		paths = paths[n:]
		seq++
	}
	return nil
}

// pathAttributes encodes the BGP info. Values which can not be
// encoded are left out, and never replaced by something else.
func pathAttributes(
	prefix netip.Prefix,
	info *api.BGPInfo,
	zeroLocalPref bool,
) []bgp.PathAttributeInterface {
	attrs := []bgp.PathAttributeInterface{
		bgp.NewPathAttributeOrigin(originAttribute(info.Origin)),
		bgp.NewPathAttributeAsPath(asPathSegments(info.AsPath)),
	}

	nextHop, linkLocal := parseNextHop(info.NextHop)
	if nextHop.Is4() && prefix.Addr().Is4() {
		attrs = append(attrs, bgp.NewPathAttributeNextHop(nextHop.String()))
	}
	// The model does not tell an absent MED from 0
	if info.Med > 0 && info.Med <= math.MaxUint32 {
		attrs = append(attrs, bgp.NewPathAttributeMultiExitDisc(uint32(info.Med)))
	}
	// 0 is common for GRACEFUL_SHUTDOWN (RFC 8326). When left out,
	// readers would assume the default.
	if (info.LocalPref > 0 || (info.LocalPref == 0 && zeroLocalPref)) &&
		info.LocalPref <= math.MaxUint32 {
		attrs = append(attrs, bgp.NewPathAttributeLocalPref(uint32(info.LocalPref)))
	}
	if info.AtomicAggregate {
		attrs = append(attrs, bgp.NewPathAttributeAtomicAggregate())
	}
	if agg := info.Aggregator; agg != nil && isUint32(agg.ASN) {
		if addr, err := netip.ParseAddr(agg.Address); err == nil && addr.Is4() {
			attrs = append(attrs, bgp.NewPathAttributeAggregator(
				uint32(agg.ASN), agg.Address))
		}
	}
	if comms := standardCommunities(info.Communities); len(comms) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeCommunities(comms))
	}
	if nextHop.IsValid() && !(nextHop.Is4() && prefix.Addr().Is4()) {
		// In a RIB entry the attribute only has the next hop and
		// the NLRI is left out when encoding. The address family
		// is taken from the prefix: IPv4 with an IPv6 next
		// hop is RFC 8950.
		var nlri bgp.AddrPrefixInterface = bgp.NewIPAddrPrefix(
			uint8(prefix.Bits()), prefix.Addr().String())
		if prefix.Addr().Is6() {
			nlri = bgp.NewIPv6AddrPrefix(
				uint8(prefix.Bits()), prefix.Addr().String())
		}
		reach := bgp.NewPathAttributeMpReachNLRI(
			nextHop.String(), []bgp.AddrPrefixInterface{nlri})
		if linkLocal.IsValid() {
			reach.LinkLocalNexthop = net.IP(linkLocal.AsSlice())
		}
		attrs = append(attrs, reach)
	}
	if comms := extendedCommunities(info.ExtCommunities); len(comms) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeExtendedCommunities(comms))
	}
	if comms := largeCommunities(info.LargeCommunities); len(comms) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeLargeCommunities(comms))
	}
	if info.OTC != nil && isUint32(*info.OTC) {
		asn := uint32(*info.OTC)
		attrs = append(attrs, bgp.NewPathAttributeUnknown(
			bgp.BGP_ATTR_FLAG_OPTIONAL|bgp.BGP_ATTR_FLAG_TRANSITIVE,
			attrTypeOTC,
			[]byte{byte(asn >> 24), byte(asn >> 16), byte(asn >> 8), byte(asn)}))
	}
	return attrs
}

func isUint16(v int) bool {
	return v >= 0 && v <= math.MaxUint16
}

func isUint32(v int) bool {
	return v >= 0 && v <= math.MaxUint32
}

// originAttribute encodes the origin, which is mandatory. If it
// is not known this is incomplete.
func originAttribute(origin *string) uint8 {
	if origin != nil {
		switch strings.ToUpper(*origin) {
		case "IGP":
			return bgp.BGP_ORIGIN_ATTR_TYPE_IGP
		case "EGP":
			return bgp.BGP_ORIGIN_ATTR_TYPE_EGP
		}
	}
	return bgp.BGP_ORIGIN_ATTR_TYPE_INCOMPLETE
}

// asPathSegments makes AS_SEQUENCE segments, which are limited
// to 255 ASNs.
func asPathSegments(asPath []int) []bgp.AsPathParamInterface {
	segments := []bgp.AsPathParamInterface{}
	for len(asPath) > 0 {
		n := min(len(asPath), math.MaxUint8)
		asns := make([]uint32, 0, n)
		for _, asn := range asPath[:n] {
			asns = append(asns, uint32(asn))
		}
		segments = append(segments,
			bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, asns))
		asPath = asPath[n:]
	}
	return segments
}

// parseNextHop gets the next hop, and for IPv6 the optional link
// local next hop: Bird shows both separated by a space.
func parseNextHop(nextHop *string) (netip.Addr, netip.Addr) {
	global, linkLocal := netip.Addr{}, netip.Addr{}
	if nextHop == nil {
		return global, linkLocal
	}
	for i, token := range strings.Fields(*nextHop) {
		addr, err := netip.ParseAddr(token)
		if err != nil {
			continue
		}
		addr = addr.WithZone("").Unmap()
		if i == 0 {
			global = addr
		} else if addr.Is6() && addr.IsLinkLocalUnicast() {
			linkLocal = addr
		}
	}
	return global, linkLocal
}

func standardCommunities(communities api.Communities) []uint32 {
	comms := make([]uint32, 0, len(communities))
	for _, c := range communities {
		if len(c) != 2 || !isUint16(c[0]) || !isUint16(c[1]) {
			continue
		}
		comms = append(comms, uint32(c[0])<<16|uint32(c[1]))
	}
	return comms
}

func largeCommunities(communities api.Communities) []*bgp.LargeCommunity {
	comms := make([]*bgp.LargeCommunity, 0, len(communities))
	for _, c := range communities {
		if len(c) != 3 || !isUint32(c[0]) || !isUint32(c[1]) || !isUint32(c[2]) {
			continue
		}
		comms = append(comms, bgp.NewLargeCommunity(
			uint32(c[0]), uint32(c[1]), uint32(c[2])))
	}
	return comms
}

// extendedCommunities encodes AS specific route targets and
// origins. The type of any other community is not preserved by
// the sources.
func extendedCommunities(
	communities api.ExtCommunities,
) []bgp.ExtendedCommunityInterface {
	comms := make([]bgp.ExtendedCommunityInterface, 0, len(communities))
	for _, c := range communities {
		if len(c) != 3 {
			continue
		}
		name, _ := c[0].(string)
		asn, okASN := c[1].(int)
		value, okValue := c[2].(int)
		// The ASN is 0 if the community could not be decoded.
		if !okASN || !okValue || asn <= 0 || !isUint32(asn) || !isUint32(value) {
			continue
		}

		var subtype bgp.ExtendedCommunityAttrSubType
		switch name {
		case "rt":
			subtype = bgp.EC_SUBTYPE_ROUTE_TARGET
		case "ro", "soo":
			subtype = bgp.EC_SUBTYPE_ROUTE_ORIGIN
		default:
			continue
		}

		if isUint16(asn) {
			comms = append(comms, bgp.NewTwoOctetAsSpecificExtended(
				subtype, uint16(asn), uint32(value), true))
		} else if isUint16(value) {
			comms = append(comms, bgp.NewFourOctetAsSpecificExtended(
				subtype, uint32(asn), uint16(value), true))
		}
	}
	return comms
}
