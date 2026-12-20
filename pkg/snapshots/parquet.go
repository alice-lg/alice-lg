package snapshots

import (
	"fmt"
	"io"
	"net/netip"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/zstd"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
)

// parquetRow is a path with the annotations from alice. Renaming or
// removing columns is a breaking change.
type parquetRow struct {
	Prefix        string `parquet:"prefix"`
	AddressFamily int32  `parquet:"address_family,dict"` // 4 or 6
	State         string `parquet:"state,dict"`          // accepted or filtered
	Primary       bool   `parquet:"primary"`

	PeerAddress     string `parquet:"peer_address,dict"`
	PeerASN         int64  `parquet:"peer_asn,dict"`
	PeerDescription string `parquet:"peer_description,dict"`

	Origin    string  `parquet:"origin,dict"`
	ASPath    []int64 `parquet:"as_path,list"`
	OriginASN *int64  `parquet:"origin_asn,optional"`
	NextHop   *string `parquet:"next_hop,optional,dict"`
	Med       *int64  `parquet:"med,optional"`
	LocalPref int64   `parquet:"local_pref,dict"`

	Communities         []string `parquet:"communities,list"`
	LargeCommunities    []string `parquet:"large_communities,list"`
	ExtendedCommunities []string `parquet:"extended_communities,list"`

	AtomicAggregate   bool    `parquet:"atomic_aggregate"`
	AggregatorASN     *int64  `parquet:"aggregator_asn,optional"`
	AggregatorAddress *string `parquet:"aggregator_address,optional"`
	OTC               *int64  `parquet:"otc,optional"`

	OriginatedAt time.Time `parquet:"originated_at,timestamp(millisecond)"`
	AgeSeconds   int64     `parquet:"age_seconds"`

	RPKIState     *string  `parquet:"rpki_state,optional,dict"`
	RejectReasons []string `parquet:"reject_reasons,list"`

	// The route as JSON from the backend, if available
	Details *string `parquet:"details,optional"`
}

const (
	parquetBatchSize    = 1024
	parquetRowGroupSize = 100_000
)

// writeParquet encodes accepted and filtered paths
func writeParquet(
	out io.Writer,
	at time.Time,
	rib *rib,
	ui config.UIConfig,
) error {
	w := parquet.NewGenericWriter[parquetRow](out,
		parquet.Compression(&zstd.Codec{Level: zstd.SpeedDefault}),
		parquet.MaxRowsPerRowGroup(parquetRowGroupSize),
		parquet.CreatedBy("alice-lg", config.Version, ""))

	rows := make([]parquetRow, 0, parquetBatchSize)
	for _, s := range []struct {
		state string
		paths []ribPath
	}{
		{ContentAccepted, rib.accepted},
		{ContentFiltered, rib.filtered},
	} {
		for _, p := range s.paths {
			row := makeParquetRow(at, rib.peers[p.peer], p, ui)
			row.State = s.state
			rows = append(rows, row)
			if len(rows) < parquetBatchSize {
				continue
			}
			if _, err := w.Write(rows); err != nil {
				return err
			}
			rows = rows[:0]
		}
	}
	if _, err := w.Write(rows); err != nil {
		return err
	}
	return w.Close()
}

func makeParquetRow(
	at time.Time,
	peer *peer,
	p ribPath,
	ui config.UIConfig,
) parquetRow {
	info := p.route.BGP
	row := parquetRow{
		Prefix:        p.prefix.String(),
		AddressFamily: 4,
		Primary:       p.route.Primary,

		PeerAddress:     peer.addr.String(),
		PeerASN:         int64(peer.neighbor.ASN),
		PeerDescription: peer.neighbor.Description,

		Origin:    originName(info.Origin),
		ASPath:    make([]int64, 0, len(info.AsPath)),
		LocalPref: int64(info.LocalPref),

		Communities:         communityStrings(info.Communities, 2),
		LargeCommunities:    communityStrings(info.LargeCommunities, 3),
		ExtendedCommunities: make([]string, 0, len(info.ExtCommunities)),

		AtomicAggregate: info.AtomicAggregate,

		OriginatedAt: at.Add(-p.route.Age),
		AgeSeconds:   int64(p.route.Age.Seconds()),

		RejectReasons: rejectReasons(
			ui.RoutesRejections.Reasons, info.LargeCommunities),
	}
	if p.prefix.Addr().Is6() {
		row.AddressFamily = 6
	}
	for _, asn := range info.AsPath {
		row.ASPath = append(row.ASPath, int64(asn))
	}
	if n := len(row.ASPath); n > 0 {
		row.OriginASN = &row.ASPath[n-1]
	}
	if nextHop, _ := parseNextHop(info.NextHop); nextHop != (netip.Addr{}) {
		s := nextHop.String()
		row.NextHop = &s
	}
	if info.Med > 0 {
		med := int64(info.Med)
		row.Med = &med
	}
	for _, com := range info.ExtCommunities {
		row.ExtendedCommunities = append(
			row.ExtendedCommunities, extCommunityString(com))
	}
	if agg := info.Aggregator; agg != nil {
		asn := int64(agg.ASN)
		row.AggregatorASN = &asn
		row.AggregatorAddress = &agg.Address
	}
	if info.OTC != nil {
		otc := int64(*info.OTC)
		row.OTC = &otc
	}
	if state := rpkiState(ui.Rpki, info.LargeCommunities); state != "" {
		row.RPKIState = &state
	}
	if p.route.Details != nil && len(*p.route.Details) > 0 {
		details := string(*p.route.Details)
		row.Details = &details
	}
	return row
}

// originName has the same values as the origin in the MRT files
func originName(origin *string) string {
	return []string{"IGP", "EGP", "INCOMPLETE"}[originAttribute(origin)]
}

// communityStrings encodes all communities with n parts
func communityStrings(communities api.Communities, n int) []string {
	res := make([]string, 0, len(communities))
	for _, com := range communities {
		if len(com) == n {
			res = append(res, com.String())
		}
	}
	return res
}

func extCommunityString(com api.ExtCommunity) string {
	s := ""
	for i, v := range com {
		if i > 0 {
			s += ":"
		}
		s += fmt.Sprint(v)
	}
	return s
}
