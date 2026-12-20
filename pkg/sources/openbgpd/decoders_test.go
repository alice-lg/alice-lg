package openbgpd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/api"
)

func readTestData(filename string) map[string]any {
	data, _ := os.ReadFile(filepath.Join("testdata", filename))
	payload := make(map[string]any)
	_ = json.Unmarshal(data, &payload)
	return payload
}

func TestDecodeAPIStatus(t *testing.T) {
	res := readTestData("status.json")
	s := decodeAPIStatus(res)
	t.Log(s.ServerTime)
	t.Log(s.LastReboot)
}

func TestDecodeNeighbors(t *testing.T) {
	res := readTestData("show.neighbor.json")
	n, err := decodeNeighbors(res, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(n[0])
	if n[0].RouterID != "206.100.25.7" {
		t.Error("unexpected router ID:", n[0].RouterID)
	}
}

func TestDecodeNeighborsStatus(t *testing.T) {
	res := readTestData("show.summary.json")
	n, err := decodeNeighborsStatus(res, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(n) != 3 {
		t.Error("unexpected length:", len(n))
	}
	t.Log(*n[0])
}

func TestDecodeNeighborsHidden(t *testing.T) {
	hidden, err := api.NeighborFilterFromPatterns([]string{"200.100.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}

	neighbors, err := decodeNeighbors(readTestData("show.neighbor.json"), hidden)
	if err != nil {
		t.Fatal(err)
	}
	if len(neighbors) != 1 || neighbors[0].Address != "2000:1:2::3" {
		t.Error("unexpected neighbors:", neighbors)
	}

	// The status must be matched by the neighbor's address,
	// not by the router ID.
	status, err := decodeNeighborsStatus(readTestData("show.summary.json"), hidden)
	if err != nil {
		t.Fatal(err)
	}
	if len(status) != 1 || status[0].Address != "fd23:42:1::23:1" {
		t.Error("unexpected status:", status)
	}
}

func TestDecodeRoutes(t *testing.T) {
	res := readTestData("rib.json")
	routes, err := decodeRoutes(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 {
		t.Error("unexpected length:", len(routes))
	}

	// Check first route
	r := routes[0]
	ip := "23.42.1.0/24"
	if r.Network != ip {
		t.Error("unexpected network:", r.Network)
	}
	// Community decoding
	if r.BGP.Communities[0][0] != 20119 {
		t.Error("unexpected community:", r.BGP.Communities[0])
	}
	if r.BGP.Communities[0][1] != 3 {
		t.Error("unexpected community:", r.BGP.Communities[0])
	}
	if r.BGP.ExtCommunities[1][0] != "rt" {
		t.Error("unexpected community:", r.BGP.ExtCommunities[0])
	}
	if r.BGP.ExtCommunities[1][1] != 65000 {
		t.Error("unexpected community:", r.BGP.ExtCommunities[0])
	}
	if r.BGP.ExtCommunities[1][2] != 11000 {
		t.Error("unexpected community:", r.BGP.ExtCommunities[0])
	}
	t.Log(r.BGP.ExtCommunities)

	if r.BGP.AsPath[0] != 1111 {
		t.Error("unexpected as_path:", r.BGP.AsPath)
	}
	t.Log(r.Age)
}

func TestDecodeExtendedCommunities(t *testing.T) {
	data := []any{"rt 123:456", "error invalid community"}
	comms := decodeExtendedCommunities(data)
	if len(comms) != 1 {
		t.Fatal("expected 1 valid community")
	}
	if comms[0][0] != "rt" && comms[0][1] != 123 && comms[0][2] != 456 {
		t.Fatal("unexpected result:", comms[0])
	}
}

func TestDecodeMalformedExtendedCommunities(t *testing.T) {
	data := []any{
		"0x8000000000000000",
		"8000000000000000",
		"rt 1239", "generic :123", "generic ro-23:123",
		"generic 123123192399281398193489:asd",
		"[0] 0x8000000000000000",
		"[0] 0x800000000:0000000",
		"foo bar:23:42",
		"foo 2342:bar",
		"foo 23:bar:42",
		"foo",
		"b 9223372036854775808",
		922337203685477580,
		"ro  2::42",
		"generic rt a:b"}
	comms := decodeExtendedCommunities(data)
	t.Log(comms)
	if len(comms) > 0 {
		t.Error("expected empty communities")
	}
}

func TestDecodeCommunities(t *testing.T) {
	comms := decodeCommunities([]any{
		"BLACKHOLE", "65001:1", "NO_EXPORT", "SOMETHING_NEW", "65001:x"})

	expected := api.Communities{{65535, 666}, {65001, 1}, {65535, 65281}}
	if len(comms) != len(expected) {
		t.Fatal("unexpected communities:", comms)
	}
	for i, c := range expected {
		if comms[i].String() != c.String() {
			t.Error("expected", c, "got:", comms[i])
		}
	}
}

func TestDecodeRouteAttributes(t *testing.T) {
	details := map[string]any{}
	if err := json.Unmarshal([]byte(`{
		"prefix": "203.0.113.0/24",
		"aspath": "65001 65002",
		"metric": 50,
		"localpref": 100,
		"origin": "IGP",
		"attributes": [
			{"type": "Atomic Aggregate", "length": 0},
			{"type": "Aggregator", "length": 8, "AS": 65002, "router_id": "192.0.2.1"},
			{"type": "OTC", "length": 4, "as": 65001},
			{"type": "Aggregator", "error": "bad length"}
		]
	}`), &details); err != nil {
		t.Fatal(err)
	}

	route, err := decodeRoute(details)
	if err != nil {
		t.Fatal(err)
	}
	if route.BGP.Med != 50 {
		t.Error("unexpected MED:", route.BGP.Med)
	}
	if agg := route.BGP.Aggregator; agg == nil ||
		agg.ASN != 65002 || agg.Address != "192.0.2.1" {
		t.Error("unexpected aggregator:", agg)
	}
	if !route.BGP.AtomicAggregate {
		t.Error("atomic aggregate should be set")
	}
	if route.BGP.OTC == nil || *route.BGP.OTC != 65001 {
		t.Error("unexpected OTC:", route.BGP.OTC)
	}
}
