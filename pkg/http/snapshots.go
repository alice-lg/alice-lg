package http

import (
	"context"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/julienschmidt/httprouter"
)

const (
	// The page in the client showing all snapshots
	snapshotsPage = "/data"

	// Downloads may take longer than any other request
	snapshotsWriteTimeout = time.Hour
)

// Show the manifest of the snapshots
func (s *Server) apiSnapshotsShow(
	_ctx context.Context,
	_req *http.Request,
	_params httprouter.Params,
) (response, error) {
	return s.snapshots.Manifest(), nil
}

// Register the manifest and file downloads
func (s *Server) snapshotsRegister(router *httprouter.Router) {
	if s.snapshots == nil {
		return
	}
	router.GET("/api/v1/snapshots", endpoint(s.apiSnapshotsShow))

	if !s.cfg.Snapshots.ServesFiles() {
		log.Println("Snapshots are served from:", s.cfg.Snapshots.URLBase)
		return
	}
	path := s.cfg.Snapshots.URLBase + "*path"
	handler := snapshotsFileHandler(
		s.cfg.Snapshots.URLBase, s.cfg.Snapshots.Directory)
	router.Handler(http.MethodGet, path, handler)
	router.Handler(http.MethodHead, path, handler)
}

// Serve the snapshots directory, without listings and
// temporary files.
func snapshotsFileHandler(base, directory string) http.Handler {
	files := http.StripPrefix(
		strings.TrimSuffix(base, "/"),
		http.FileServer(noDirListFS{http.Dir(directory)}))

	return http.HandlerFunc(func(
		res http.ResponseWriter,
		req *http.Request,
	) {
		if req.URL.Path == snapshotsPage+"/" {
			http.Redirect(res, req, snapshotsPage, http.StatusFound)
			return
		}

		// The server timeout is too short for slow downloads. This might
		// not be supported, in which case it just remains.
		_ = http.NewResponseController(res).SetWriteDeadline(
			time.Now().Add(snapshotsWriteTimeout))

		// This is public data, so allow using it from other sites
		res.Header().Set("Access-Control-Allow-Origin", "*")
		switch filepath.Ext(req.URL.Path) {
		case ".json":
			res.Header().Set("Cache-Control", "no-cache")
		case ".gz":
			res.Header().Set("Content-Type", "application/gzip")
		case ".parquet":
			res.Header().Set("Content-Type", "application/vnd.apache.parquet")
		}
		files.ServeHTTP(res, req)
	})
}
