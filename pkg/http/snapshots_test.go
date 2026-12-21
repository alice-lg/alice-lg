package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/julienschmidt/httprouter"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/snapshots"
	"github.com/alice-lg/alice-lg/pkg/store"
)

func makeSnapshotsRouter(t *testing.T, urlBase string) (*httprouter.Router, string) {
	t.Helper()
	cfg := &config.Config{
		Snapshots: config.SnapshotsConfig{
			Enabled:   true,
			Directory: t.TempDir(),
			URLBase:   urlBase,
			Schedule:  []time.Duration{0},
			Formats:   []string{config.SnapshotFormatMRT},
		},
		Sources: []*config.SourceConfig{{ID: "rs1", Name: "rs1", Snapshot: true}},
	}
	manager, err := snapshots.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id, nextHop := "n1", "192.0.2.1"
	manager.HandleRoutesDump(context.Background(), &store.RoutesDump{
		SourceID:  "rs1",
		Neighbors: map[string]*api.Neighbor{id: {ID: id, Address: nextHop, ASN: 65001}},
		Imported: api.Routes{{
			NeighborID: &id, Network: "203.0.113.0/24",
			BGP: &api.BGPInfo{NextHop: &nextHop},
		}},
		FetchStarted: time.Now(),
	})

	server := NewServer(cfg, nil, nil, nil)
	server.UseSnapshots(manager)
	router := httprouter.New()
	router.GET("/data", func(
		res http.ResponseWriter, _ *http.Request, _ httprouter.Params,
	) {
		res.WriteHeader(http.StatusTeapot) // The client
	})
	server.snapshotsRegister(router)
	return router, cfg.Snapshots.Directory
}

func TestSnapshotsDownload(t *testing.T) {
	router, dir := makeSnapshotsRouter(t, "/data/")
	get := func(method, path string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(method, path, nil))
		return res
	}

	res := get(http.MethodGet, "/api/v1/snapshots")
	manifest := snapshots.Manifest{}
	if err := json.Unmarshal(res.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	file := manifest.Sources[0].Latest.Files[0]

	if err := os.WriteFile(
		filepath.Join(dir, "rs1", ".tmp-1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{
		"/data":                 http.StatusTeapot,
		"/data/":                http.StatusFound,
		"/data/manifest.json":   http.StatusOK,
		"/data/rs1/index.json":  http.StatusOK,
		"/data/" + file.Path:    http.StatusOK,
		"/data/rs1/":            http.StatusNotFound,
		"/data/rs1/.tmp-1":      http.StatusNotFound,
		"/data/../../etc/hosts": http.StatusNotFound,
	} {
		if res := get(http.MethodGet, path); res.Code != want {
			t.Errorf("expected status %d for %s, got %d", want, path, res.Code)
		}
	}

	res = get(http.MethodHead, "/data/"+file.Path)
	if res.Code != http.StatusOK || res.Header().Get("Content-Encoding") != "" ||
		res.Header().Get("Content-Type") != "application/gzip" {
		t.Error("unexpected response:", res.Code, res.Header())
	}
}

func TestSnapshotsExternalURL(t *testing.T) {
	router, _ := makeSnapshotsRouter(t, "https://data.example.com/")
	res := httptest.NewRecorder()
	router.ServeHTTP(res,
		httptest.NewRequest(http.MethodGet, "/data/manifest.json", nil))
	if res.Code != http.StatusNotFound {
		t.Error("files should not be served, got:", res.Code)
	}
}
