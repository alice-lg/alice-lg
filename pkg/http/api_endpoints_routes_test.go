package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/julienschmidt/httprouter"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/sources/birdwatcher"
	"github.com/alice-lg/alice-lg/pkg/store"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
)

const testAPIStatus = `"api": {"Version": "2.0.0", "result_from_cache": false},
	"ttl": "2030-01-01T00:00:00Z"`

const testProtocols = `{` + testAPIStatus + `, "protocols": {
	"AS64496_1": {"neighbor_address": "192.0.2.1", "neighbor_as": 64496,
		"state": "up", "routes": {}},
	"AS64497_1": {"neighbor_address": "198.51.100.1", "neighbor_as": 64497,
		"state": "up", "routes": {}}
}}`

// Make a server with a birdwatcher source and count all
// requests for routes the birdwatcher receives.
func makeTestRoutesAPI(
	t *testing.T,
	hidden ...string,
) (http.Handler, *atomic.Int32) {
	t.Helper()

	routesRequests := &atomic.Int32{}
	bird := httptest.NewServer(http.HandlerFunc(
		func(res http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.Path, "/protocols/") {
				res.Write([]byte(testProtocols))
				return
			}
			routesRequests.Add(1)
			res.Write([]byte(`{` + testAPIStatus + `, "routes": []}`))
		}))
	t.Cleanup(bird.Close)

	filter, err := api.NeighborFilterFromPatterns(hidden)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Sources: []*config.SourceConfig{{
			ID:              "rs1",
			Name:            "rs1",
			Backend:         config.SourceBackendBirdwatcher,
			HiddenNeighbors: filter,
			Birdwatcher: birdwatcher.Config{
				ID:              "rs1",
				Type:            "single_table",
				API:             bird.URL,
				Timezone:        "UTC",
				ServerTime:      "2006-01-02T15:04:05.999999999Z07:00",
				ServerTimeShort: "2006-01-02",
				ServerTimeExt:   "Mon, 02 Jan 2006 15:04:05 -0700",
				HiddenNeighbors: filter,
			},
		}},
	}

	s := NewServer(cfg, nil, nil,
		store.NewNeighborsStore(cfg, memory.NewNeighborsBackend()))
	router := httprouter.New()
	if err := s.apiRegisterEndpoints(router); err != nil {
		t.Fatal(err)
	}
	return router, routesRequests
}

func TestRoutesHiddenNeighbor(t *testing.T) {
	get := func(h http.Handler, neighborID, routes string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(http.MethodGet,
			"/api/v1/routeservers/rs1/neighbors/"+neighborID+"/routes/"+routes, nil))
		return res
	}

	for _, routes := range []string{"received", "filtered", "not-exported"} {
		t.Run(routes, func(t *testing.T) {
			// Hidden by address: The ID does not match the filter.
			h, routesRequests := makeTestRoutesAPI(t, "192.0.2.1")

			hidden := get(h, "AS64496_1", routes)
			if hidden.Code != http.StatusNotFound {
				t.Error("hidden neighbor: unexpected status", hidden.Code)
			}
			unknown := get(h, "AS64500_1", routes)
			if hidden.Code != unknown.Code ||
				hidden.Body.String() != unknown.Body.String() {
				t.Error("hidden neighbor is distinguishable from unknown:",
					hidden.Body, unknown.Body)
			}
			if n := routesRequests.Load(); n != 0 {
				t.Error("routes of a hidden neighbor were requested:", n)
			}

			if res := get(h, "AS64497_1", routes); res.Code != http.StatusOK {
				t.Error("visible neighbor: unexpected status", res.Code, res.Body)
			}

			// Without hidden neighbors everything is passed to the source
			h, _ = makeTestRoutesAPI(t)
			if res := get(h, "AS64496_1", routes); res.Code != http.StatusOK {
				t.Error("nothing hidden: unexpected status", res.Code, res.Body)
			}
		})
	}
}
