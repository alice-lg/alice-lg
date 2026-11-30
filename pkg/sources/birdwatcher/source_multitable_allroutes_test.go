package birdwatcher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/sources"
)

const (
	dumpAPIMeta = `"api": {"Version": "2.2.4", "result_from_cache": false,
		"cache_status": {"cached_at": {"date": "2026-11-23T00:00:00Z"}}},
		"ttl": "2026-11-23T00:05:00Z"`
	dumpProtocols = `"protocols": {
		"R192_0_2_1": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.1", "table": "T192_0_2_1"},
		"R192_0_2_2": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.2", "table": "T192_0_2_2"}}`
	dumpServerTime = "2006-01-02T15:04:05.999999999Z07:00"
)

// Routes served per path by the fake birdwatcher, as network and gateway.
var dumpRoutes = map[string][][2]string{
	"/routes/filtered/R192_0_2_1":             {{"203.0.113.0/25", "192.0.2.1"}},
	"/routes/filtered/R192_0_2_2":             {{"203.0.113.128/25", "192.0.2.2"}},
	"/routes/pipe/filtered":                   {},
	"/routes/table/T192_0_2_1/peer/192.0.2.1": {{"198.51.100.0/25", "192.0.2.1"}},
	"/routes/table/T192_0_2_2/peer/192.0.2.2": {{"198.51.100.128/25", "192.0.2.2"}},
	"/routes/table/master4":                   {{"198.51.100.0/24", "192.0.2.1"}},
}

// A multi table birdwatcher with two BGP protocols. The path in
// failing answers with an internal server error.
type dumpServer struct {
	failing string
}

func (s *dumpServer) ServeHTTP(res http.ResponseWriter, req *http.Request) {
	if req.URL.Path == s.failing {
		http.Error(res, "internal error", http.StatusInternalServerError)
		return
	}
	res.Header().Set("Content-Type", "application/json")
	if req.URL.Path == "/protocols" {
		fmt.Fprintf(res, "{%s, %s}", dumpAPIMeta, dumpProtocols)
		return
	}
	routes, ok := dumpRoutes[req.URL.Path]
	if !ok {
		http.NotFound(res, req)
		return
	}
	entries := make([]string, 0, len(routes))
	for _, route := range routes {
		entries = append(entries, fmt.Sprintf(
			`{"network": %q, "gateway": %q}`, route[0], route[1]))
	}
	fmt.Fprintf(res, `{%s, "routes": [%s]}`, dumpAPIMeta, strings.Join(entries, ", "))
}

func TestMultiTableAllRoutesWithFailedFetch(t *testing.T) {
	cases := []struct {
		name          string
		peerTableOnly bool
		failing       string
		wantErr       string
		wantImported  int
		wantFiltered  int
	}{
		{
			name:         "all filtered routes answer",
			wantImported: 1,
			wantFiltered: 2,
		},
		{
			name:         "filtered routes of one protocol fail",
			failing:      "/routes/filtered/R192_0_2_2",
			wantErr:      "filtered routes of R192_0_2_2",
			wantImported: 1,
			wantFiltered: 1,
		},
		{
			name:          "all received routes answer from peer tables",
			peerTableOnly: true,
			wantImported:  2,
		},
		{
			name:          "received routes of one peer table fail",
			peerTableOnly: true,
			failing:       "/routes/table/T192_0_2_2/peer/192.0.2.2",
			wantErr:       "received routes of R192_0_2_2",
			wantImported:  1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(&dumpServer{failing: tc.failing})
			t.Cleanup(server.Close)
			src := NewBirdwatcher(Config{
				API:           server.URL,
				MainTable:     "master4",
				PeerTableOnly: tc.peerTableOnly,
				ServerTime:    dumpServerTime,
				Type:          "multi_table",
			})

			res, err := src.AllRoutes(context.Background())

			if tc.wantErr == "" && err != nil {
				t.Fatalf("expected a complete dump, got error: %v", err)
			}
			if tc.wantErr != "" {
				if !errors.Is(err, sources.ErrRoutesIncomplete) {
					t.Fatalf("expected an error wrapping ErrRoutesIncomplete, got: %v", err)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error does not name the failed fetch %q: %v", tc.wantErr, err)
				}
			}
			if res == nil {
				t.Fatal("no routes dump returned")
			}
			if len(res.Imported) != tc.wantImported {
				t.Errorf("expected %d imported routes, got %d", tc.wantImported, len(res.Imported))
			}
			if len(res.Filtered) != tc.wantFiltered {
				t.Errorf("expected %d filtered routes, got %d", tc.wantFiltered, len(res.Filtered))
			}
		})
	}
}
