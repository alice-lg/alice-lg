package snapshots

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/osrg/gobgp/v3/pkg/packet/bgp"
	"github.com/osrg/gobgp/v3/pkg/packet/mrt"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store"
)

var testTime = time.Date(2026, 12, 18, 0, 5, 7, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Snapshots: config.SnapshotsConfig{
			Enabled:      true,
			Directory:    t.TempDir(),
			URLBase:      "/data/",
			Schedule:     []time.Duration{0},
			Formats:      []string{config.SnapshotFormatMRT},
			MinSizeRatio: 0.5,
			License:      "CC-BY-4.0",
		},
		Sources: []*config.SourceConfig{
			{
				ID: "rs1", Name: "Route Server 1", Snapshot: true,
				Backend:       config.SourceBackendOpenBGPDBgplgd,
				SnapshotBGPID: "192.0.2.254",
			},
			{ID: "quarantine", Name: "Quarantine"},
		},
	}
}

func testManager(t *testing.T, cfg *config.Config) *Manager {
	t.Helper()
	m, err := NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func testRoute(neighborID, network, nextHop string) *api.Route {
	return &api.Route{
		NeighborID: &neighborID,
		Network:    network,
		Age:        time.Hour,
		BGP: &api.BGPInfo{
			Origin:    ptr("IGP"),
			AsPath:    []int{65001, 4200000001},
			NextHop:   &nextHop,
			LocalPref: 100,
		},
	}
}

// The dump includes routes from a hidden peer (198.51.100.66), which
// is not present in the neighbors.
func testDump(at time.Time) *store.RoutesDump {
	full := testRoute("n1", "203.0.113.0/24", "198.51.100.1")
	full.BGP.Med = 50
	full.BGP.AtomicAggregate = true
	full.BGP.Aggregator = &api.Aggregator{ASN: 4200000001, Address: "192.0.2.9"}
	full.BGP.OTC = ptr(65001)
	full.BGP.Communities = api.Communities{{65535, 666}, {}, {70000, 1}}
	full.BGP.LargeCommunities = api.Communities{{65520, 1, 2}}
	full.BGP.ExtCommunities = api.ExtCommunities{
		{"rt", 65001, 42}, {"soo", 4200000001, 7}, {"generic", 1, 2}, {"rt", 0, 0}}

	return &store.RoutesDump{
		SourceID: "rs1",
		Neighbors: map[string]*api.Neighbor{
			"n1": {
				ID: "n1", Address: "198.51.100.1", ASN: 65001, State: "up",
				RouterID: "192.0.2.1", Description: "Peer One",
			},
			"n2": {ID: "n2", Address: "2001:db8::2", ASN: 4200000002, State: "up"},
			"n3": {ID: "n3", Address: "198.51.100.3", ASN: 65003, State: "down"},
		},
		Imported: api.Routes{
			testRoute("n2", "2001:db8:2::/48", "2001:db8::2 fe80::2"),
			testRoute("hidden", "203.0.113.0/24", "198.51.100.66"),
			testRoute("n2", "203.0.113.0/24", "2001:db8::2"),
			full,
			testRoute("hidden", "198.18.66.0/24", "198.51.100.66"),
			testRoute("n1", "not a prefix", "198.51.100.1"),
			testRoute("n1", "10.0.0.0/8", "198.51.100.1"),
		},
		Filtered: api.Routes{
			testRoute("hidden", "198.18.67.0/24", "198.51.100.66"),
			testRoute("n1", "192.168.0.0/16", "198.51.100.1"),
		},
		FetchStarted:  at,
		FetchFinished: at.Add(38 * time.Second),
	}
}

func readFile(t *testing.T, m *Manager, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(m.cfg.Directory, path))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fileByContent(t *testing.T, s *Snapshot, content string) *File {
	t.Helper()
	for _, f := range s.Files {
		if f.Content == content {
			return f
		}
	}
	t.Fatal("no file for", content)
	return nil
}

// Decode the file using the MRT parser from gobgp
func readMRT(
	t *testing.T, data []byte,
) (*mrt.PeerIndexTable, map[string]*mrt.Rib) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}

	var table *mrt.PeerIndexTable
	ribs := map[string]*mrt.Rib{}
	for len(data) > 0 {
		header := &mrt.MRTHeader{}
		if err := header.DecodeFromBytes(data); err != nil {
			t.Fatal(err)
		}
		if !header.GetTime().Equal(testTime) {
			t.Error("unexpected time:", header.GetTime())
		}
		end := mrt.MRT_COMMON_HEADER_LEN + header.Len
		msg, err := mrt.ParseMRTBody(
			header, data[mrt.MRT_COMMON_HEADER_LEN:end])
		if err != nil {
			t.Fatal(err)
		}
		switch body := msg.Body.(type) {
		case *mrt.PeerIndexTable:
			table = body
		case *mrt.Rib:
			ribs[body.Prefix.String()] = body
		}
		data = data[end:]
	}
	return table, ribs
}

func attribute[T bgp.PathAttributeInterface](entry *mrt.RibEntry) T {
	var none T
	for _, attr := range entry.PathAttributes {
		if a, ok := attr.(T); ok {
			return a
		}
	}
	return none
}

// Routes with GRACEFUL_SHUTDOWN have a LOCAL_PREF of 0
func TestSnapshotLocalPrefZero(t *testing.T) {
	for backend, want := range map[string]bool{
		config.SourceBackendBirdwatcher:    true,
		config.SourceBackendOpenBGPDBgplgd: true,
		config.SourceBackendGoBGP:          false,
	} {
		cfg := testConfig(t)
		cfg.Sources[0].Backend = backend
		m := testManager(t, cfg)
		dump := testDump(testTime)
		for _, r := range dump.Imported {
			r.BGP.LocalPref = 0
		}
		m.HandleRoutesDump(context.Background(), dump)

		file := fileByContent(t, m.Manifest().Sources[0].Latest, ContentAccepted)
		_, ribs := readMRT(t, readFile(t, m, file.Path))
		pref := attribute[*bgp.PathAttributeLocalPref](
			ribs["203.0.113.0/24"].Entries[0])
		if (pref != nil) != want || (pref != nil && pref.Value != 0) {
			t.Error("unexpected LOCAL_PREF for", backend, ":", pref)
		}
	}
}

// Empty files have counts, files without routes do not
func TestSnapshotEmptyFile(t *testing.T) {
	m := testManager(t, testConfig(t))
	dump := testDump(testTime)
	dump.Filtered = nil
	m.HandleRoutesDump(context.Background(), dump)
	latest := m.Manifest().Sources[0].Latest

	for content, want := range map[string]bool{
		ContentFiltered:  true,
		ContentNeighbors: false,
	} {
		data, err := json.Marshal(fileByContent(t, latest, content))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"paths":0`) != want {
			t.Error("unexpected counts:", string(data))
		}
	}
}

func TestSnapshotMRT(t *testing.T) {
	m := testManager(t, testConfig(t))
	m.HandleRoutesDump(context.Background(), testDump(testTime))

	snapshot := m.Manifest().Sources[0].Latest
	if snapshot == nil {
		t.Fatal("no snapshot was made:", m.errs)
	}
	if snapshot.Counts != (Counts{Accepted: 4, Filtered: 1, Peers: 2, Skipped: 1}) {
		t.Error("unexpected counts:", snapshot.Counts)
	}

	file := fileByContent(t, snapshot, ContentAccepted)
	if file.Path != "rs1/2026.12/rib.20261218.0005.mrt.gz" {
		t.Error("unexpected path:", file.Path)
	}
	if file.Paths != 4 || file.Prefixes != 3 || file.Peers != 2 {
		t.Error("unexpected counts:", *file)
	}
	data := readFile(t, m, file.Path)
	sum := sha256.Sum256(data)
	if file.SHA256 != hex.EncodeToString(sum[:]) || file.Bytes != int64(len(data)) {
		t.Error("checksum or size does not match")
	}

	table, ribs := readMRT(t, data)
	if table.CollectorBgpId.String() != "192.0.2.254" || table.ViewName != "rs1" {
		t.Error("unexpected peer index table:", table)
	}
	peers := fmt.Sprint(table.Peers)
	if len(table.Peers) != 3 || table.Peers[0].BgpId.String() != "192.0.2.1" ||
		table.Peers[2].AS != 4200000002 {
		t.Error("unexpected peers:", peers)
	}

	entries := ribs["203.0.113.0/24"].Entries
	if len(ribs) != 3 || len(entries) != 2 {
		t.Fatal("unexpected ribs:", ribs)
	}
	e := entries[0]
	if e.PeerIndex != 0 || int64(e.OriginatedTime) != testTime.Unix()-3600 {
		t.Error("unexpected entry:", e)
	}

	for want, got := range map[string]fmt.Stringer{
		"{Origin: i}":             attribute[*bgp.PathAttributeOrigin](e),
		"{Nexthop: 198.51.100.1}": attribute[*bgp.PathAttributeNextHop](e),
		"{Med: 50}":               attribute[*bgp.PathAttributeMultiExitDisc](e),
		"{LocalPref: 100}":        attribute[*bgp.PathAttributeLocalPref](e),
		"{AtomicAggregate}":       attribute[*bgp.PathAttributeAtomicAggregate](e),
		"{Aggregate: {AS: 4200000001, Address: 192.0.2.9}}": attribute[*bgp.PathAttributeAggregator](e),
		"{Communities: blackhole}":                          attribute[*bgp.PathAttributeCommunities](e),
		"{LargeCommunity: [ 65520:1:2]}":                    attribute[*bgp.PathAttributeLargeCommunities](e),
	} {
		if got.String() != want {
			t.Errorf("expected %s, got: %s", want, got)
		}
	}
	if path := attribute[*bgp.PathAttributeAsPath](e); path.Value[0].String() != "65001 4200000001" {
		t.Error("unexpected as path:", path)
	}
	ext := attribute[*bgp.PathAttributeExtendedCommunities](e)
	if len(ext.Value) != 2 || ext.Value[0].String() != "65001:42" {
		t.Error("unexpected ext communities:", ext.Value)
	}
	otc := attribute[*bgp.PathAttributeUnknown](e)
	if otc == nil || otc.Type != 35 || !bytes.Equal(otc.Value, []byte{0, 0, 0xfd, 0xe9}) {
		t.Error("unexpected OTC:", otc)
	}

	// IPv4 prefix with an IPv6 next hop
	reach := attribute[*bgp.PathAttributeMpReachNLRI](entries[1])
	if reach == nil || reach.Nexthop.String() != "2001:db8::2" {
		t.Error("unexpected next hop:", reach)
	}
	// IPv6 with global and link local next hop
	reach = attribute[*bgp.PathAttributeMpReachNLRI](ribs["2001:db8:2::/48"].Entries[0])
	if reach == nil || reach.Nexthop.String() != "2001:db8::2" ||
		reach.LinkLocalNexthop.String() != "fe80::2" {
		t.Error("unexpected next hop:", reach)
	}

	_, ribs = readMRT(t, readFile(
		t, m, fileByContent(t, snapshot, ContentFiltered).Path))
	if len(ribs) != 1 || ribs["192.168.0.0/16"] == nil {
		t.Error("unexpected filtered routes:", ribs)
	}

	neighbors := Neighbors{}
	if err := json.Unmarshal(readFile(
		t, m, fileByContent(t, snapshot, ContentNeighbors).Path), &neighbors,
	); err != nil {
		t.Fatal(err)
	}
	if n := neighbors.Neighbors; len(n) != 3 || n[0].Description != "Peer One" ||
		n[0].PathsAccepted != 2 || n[0].PathsFiltered != 1 || n[1].State != "down" {
		t.Error("unexpected neighbors:", neighbors.Neighbors)
	}
}

// Routes from hidden neighbors are part of the dump. Nothing about
// them may be found in any of the files.
func TestSnapshotHiddenNeighbor(t *testing.T) {
	cfg := testConfig(t)
	m := testManager(t, cfg)
	m.HandleRoutesDump(context.Background(), testDump(testTime))

	n := 0
	err := filepath.WalkDir(cfg.Snapshots.Directory, func(
		path string, d fs.DirEntry, err error,
	) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".gz") {
			gz, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return err
			}
			if data, err = io.ReadAll(gz); err != nil {
				return err
			}
		}
		for _, secret := range []string{
			"hidden", "quarantine", "198.51.100.66", "198.18.",
			"\xc6\x33\x64\x42", // 198.51.100.66
			"\x18\xc6\x12",     // 198.18.x.0/24
		} {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("found %q in %s", secret, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Error("expected manifest, index and three files, got:", n)
	}
}

func TestSnapshotSchedule(t *testing.T) {
	schedule := []time.Duration{6 * time.Hour, 18 * time.Hour}
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	for now, want := range map[time.Duration]time.Duration{
		0:                         -6 * time.Hour,
		6*time.Hour - time.Second: -6 * time.Hour,
		6 * time.Hour:             6 * time.Hour,
		17 * time.Hour:            6 * time.Hour,
		23 * time.Hour:            18 * time.Hour,
	} {
		if got := lastScheduled(schedule, day.Add(now)); !got.Equal(day.Add(want)) {
			t.Errorf("at %s expected %s, got %s", now, day.Add(want), got)
		}
	}

	cfg := testConfig(t)
	m := testManager(t, cfg)
	ctx := context.Background()
	for _, at := range []time.Time{
		testTime,
		testTime.Add(5 * time.Minute), // Already done
		testTime.Add(23 * time.Hour),  // Not yet
		testTime.Add(24 * time.Hour),
	} {
		m.HandleRoutesDump(ctx, testDump(at))
	}
	if n := len(m.indices["rs1"].Snapshots); n != 2 {
		t.Error("expected 2 snapshots, got:", n)
	}

	// The state is kept after a restart
	m = testManager(t, cfg)
	m.HandleRoutesDump(ctx, testDump(testTime.Add(25*time.Hour)))
	if n := len(m.indices["rs1"].Snapshots); n != 2 {
		t.Error("expected 2 snapshots after restart, got:", n)
	}
	if s := m.Manifest().Sources[0].Latest; s.Counts.Accepted != 4 {
		t.Error("unexpected latest snapshot:", s)
	}
}

func TestSnapshotNotOptedIn(t *testing.T) {
	cfg := testConfig(t)
	m := testManager(t, cfg)
	dump := testDump(testTime)
	dump.SourceID = "quarantine"
	m.HandleRoutesDump(context.Background(), dump)

	if n := len(m.Manifest().Sources); n != 1 {
		t.Error("unexpected number of sources:", n)
	}
	if _, err := os.Stat(
		filepath.Join(cfg.Snapshots.Directory, "quarantine")); err == nil {
		t.Error("there should be no directory for the source")
	}
}

func TestSnapshotRefused(t *testing.T) {
	m := testManager(t, testConfig(t))
	ctx := context.Background()
	m.HandleRoutesDump(ctx, testDump(testTime))
	latest := m.Manifest().Sources[0].Latest

	small := testDump(testTime.Add(24 * time.Hour))
	small.Imported = small.Imported[:1]
	empty := testDump(testTime.Add(24 * time.Hour))
	empty.Imported = nil
	incomplete := testDump(testTime.Add(24 * time.Hour))
	incomplete.Err = errors.New("Get http://10.1.2.3/routes: timeout")
	broken := testDump(testTime.Add(24 * time.Hour))
	broken.Imported[0] = nil // Will panic

	for want, dump := range map[error]*store.RoutesDump{
		ErrTooSmall:   small,
		ErrEmpty:      empty,
		ErrIncomplete: incomplete,
		ErrWrite:      broken,
	} {
		m.HandleRoutesDump(ctx, dump)
		if got := m.Status().Sources[0]; got.LastError != want.Error() {
			t.Errorf("expected error %q, got: %+v", want, got)
		}
		if got := m.Manifest().Sources[0].Latest; got != latest {
			t.Error("latest snapshot should not have changed:", got)
		}
	}

	// Next refresh is fine again
	m.HandleRoutesDump(ctx, testDump(testTime.Add(25*time.Hour)))
	if got := m.Status().Sources[0]; got.LastError != "" ||
		!got.Latest.Equal(testTime.Add(25*time.Hour)) {
		t.Error("unexpected status:", got)
	}
}

func TestSnapshotRetention(t *testing.T) {
	cfg := testConfig(t)
	cfg.Snapshots.RetentionDays = 2
	m := testManager(t, cfg)

	start := time.Date(2026, 11, 29, 0, 1, 0, 0, time.UTC)
	for day := range 5 {
		m.HandleRoutesDump(
			context.Background(), testDump(start.AddDate(0, 0, day)))
	}

	if n := len(m.indices["rs1"].Snapshots); n != 3 {
		t.Error("expected 3 snapshots, got:", n)
	}
	files, _ := filepath.Glob(filepath.Join(cfg.Snapshots.Directory, "rs1/*/*"))
	if len(files) != 9 {
		t.Error("expected 9 files, got:", files)
	}
	if _, err := os.Stat(
		filepath.Join(cfg.Snapshots.Directory, "rs1/2026.11")); err == nil {
		t.Error("the empty directory should be removed")
	}

	// A path in the index must not lead to the outside
	outside := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(cfg.Snapshots.Directory, outside)
	for _, path := range []string{outside, rel, "rs1/../" + rel, "manifest.json"} {
		m.removeSnapshot("rs1", &Snapshot{Files: []*File{{Path: path}}})
	}
	for _, path := range []string{
		outside, filepath.Join(cfg.Snapshots.Directory, "manifest.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Error("file should not be removed:", err)
		}
	}
}
