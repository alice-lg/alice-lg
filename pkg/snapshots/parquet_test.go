package snapshots

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
)

func TestSnapshotParquet(t *testing.T) {
	cfg := testConfig(t)
	cfg.Snapshots.Formats = []string{config.SnapshotFormatParquet}
	cfg.UI.Rpki = config.RpkiConfig{
		Enabled: true,
		Valid:   [][]string{{"65520", "1", "2"}},
	}
	cfg.UI.RoutesRejections.Reasons = api.BGPCommunityMap{}
	cfg.UI.RoutesRejections.Reasons.Set("65520:9:1", "Bogon prefix")

	dump := testDump(testTime)
	dump.Filtered[1].BGP.LargeCommunities = api.Communities{{65520, 9, 1}}
	details := json.RawMessage(`{"some": "detail"}`)
	dump.Imported[3].Details = &details

	m := testManager(t, cfg)
	m.HandleRoutesDump(context.Background(), dump)
	snapshot := m.Manifest().Sources[0].Latest
	if snapshot == nil {
		t.Fatal("no snapshot was made:", m.errs)
	}
	file := fileByContent(t, snapshot, ContentAll)
	if file.Path != "rs1/2026.12/routes.20261218.0005.parquet" ||
		file.Paths != 5 || file.Prefixes != 4 || file.Peers != 2 {
		t.Error("unexpected file:", *file)
	}

	rows, err := parquet.ReadFile[parquetRow](
		filepath.Join(cfg.Snapshots.Directory, file.Path))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatal("unexpected number of rows:", len(rows))
	}
	for _, r := range rows {
		// From the hidden neighbor
		if strings.HasPrefix(r.Prefix, "198.18.") || r.PeerAddress == "198.51.100.66" {
			t.Error("unexpected row:", r)
		}
	}

	r := rows[1]
	if r.Prefix != "203.0.113.0/24" || r.State != "accepted" || r.AddressFamily != 4 ||
		r.PeerASN != 65001 || r.PeerDescription != "Peer One" || r.Origin != "IGP" {
		t.Errorf("unexpected row: %+v", r)
	}
	if len(r.ASPath) != 2 || *r.OriginASN != 4200000001 || *r.Med != 50 ||
		*r.NextHop != "198.51.100.1" || *r.OTC != 65001 || *r.AggregatorASN != 4200000001 {
		t.Errorf("unexpected attributes: %+v", r)
	}
	if strings.Join(r.Communities, " ") != "65535:666 70000:1" ||
		r.ExtendedCommunities[0] != "rt:65001:42" {
		t.Errorf("unexpected communities: %+v", r)
	}
	if *r.RPKIState != rpkiValid || *r.Details != string(details) ||
		!r.OriginatedAt.Equal(testTime.Add(-time.Hour)) {
		t.Errorf("unexpected annotations: %+v", r)
	}

	if r := rows[0]; r.Med != nil || r.OTC != nil || r.RPKIState != nil || r.Details != nil {
		t.Errorf("values should not be present: %+v", r)
	}
	if r := rows[4]; r.State != "filtered" ||
		len(r.RejectReasons) != 1 || r.RejectReasons[0] != "Bogon prefix" {
		t.Errorf("unexpected filtered row: %+v", r)
	}
}

func TestRpkiState(t *testing.T) {
	rpki := config.RpkiConfig{
		Enabled:    true,
		Valid:      [][]string{{"1", "1000", "1"}},
		Unknown:    [][]string{{"1", "1000", "2"}},
		NotChecked: [][]string{{"1", "1000", "3"}},
		Invalid:    [][]string{{"1", "1000", "4", "*"}, {"2", "1000", "4", "6"}},
	}
	for want, coms := range map[string][]api.Community{
		rpkiValid:      {{1, 1000, 1}},
		rpkiUnknown:    {{1, 1000, 2}},
		rpkiNotChecked: {{1, 1000, 3}},
		rpkiInvalid:    {{1, 1000, 4}, {1, 1000, 99}, {2, 1000, 6}},
		"":             {{2, 1000, 7}, {2, 1000, 3}, {1, 1000}, {}},
	} {
		for _, com := range coms {
			if got := rpkiState(rpki, api.Communities{com}); got != want {
				t.Errorf("expected %q for %s, got: %q", want, com, got)
			}
		}
	}
	rpki.Enabled = false
	if got := rpkiState(rpki, api.Communities{{1, 1000, 1}}); got != "" {
		t.Error("unexpected state:", got)
	}
}
