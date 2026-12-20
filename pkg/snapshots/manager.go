// Package snapshots publishes periodic snapshots of the routes
// known by the sources as static files.
//
// The snapshots are made from the routes dump fetched while
// refreshing the routes store. There are no additional requests
// to the route servers.
package snapshots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store"
)

// Reasons for not publishing a snapshot. These are shown in the
// public status, so they do not contain any details.
var (
	ErrIncomplete = errors.New("routes dump is incomplete")
	ErrEmpty      = errors.New("routes dump has no accepted routes")
	ErrTooSmall   = errors.New("routes dump is much smaller than the previous snapshot")
	ErrWrite      = errors.New("snapshot could not be written")
)

const (
	manifestFile = "manifest.json"
	indexFile    = "index.json"
	tmpPrefix    = ".tmp-"
)

// For these backends a LOCAL_PREF of 0 might also be no LOCAL_PREF
const omitsLocalPrefZero = "local_pref_zero"

// The omissions are limitations of the API or decoder of the
// backend. See the documentation in doc/snapshots.md
var backendOmits = map[string][]string{
	config.SourceBackendBirdwatcher: {
		"as_set", "atomic_aggregate", "med_zero", "other_ext_communities",
		"path_id", "unknown_attributes",
	},
	config.SourceBackendGoBGP: {
		"as_set", omitsLocalPrefZero, "med_zero", "other_ext_communities",
		"otc", "path_id", "unknown_attributes",
	},
	config.SourceBackendOpenBGPDBgplgd: {
		"as_set", "med_zero", "other_ext_communities",
		"path_id", "unknown_attributes",
	},
	config.SourceBackendOpenBGPDStateServer: {
		"as_set", "med_zero", "other_ext_communities",
		"path_id", "unknown_attributes",
	},
}

// Status of the snapshots of all sources
type Status struct {
	Sources []SourceStatus `json:"sources"`
}

// SourceStatus shows the latest snapshot. If there is an error the
// snapshot is overdue and retried with the next refresh.
type SourceStatus struct {
	ID        string     `json:"id"`
	Latest    *time.Time `json:"latest"`
	Due       bool       `json:"due"`
	LastError string     `json:"last_error,omitempty"`
}

// The Manager makes and publishes snapshots
type Manager struct {
	cfg     config.SnapshotsConfig
	ui      config.UIConfig // For annotating routes
	sources []*config.SourceConfig

	// Protects everything below, and writing the manifest.
	mu      sync.Mutex
	indices map[string]*Index
	errs    map[string]error
}

// NewManager prepares the directory and restores the state
// from what was already published.
func NewManager(cfg *config.Config) (*Manager, error) {
	m := &Manager{
		cfg:     cfg.Snapshots,
		ui:      cfg.UI,
		indices: map[string]*Index{},
		errs:    map[string]error{},
	}

	if err := os.MkdirAll(m.cfg.Directory, 0o755); err != nil {
		return nil, err
	}
	for _, src := range cfg.Sources {
		if !src.Snapshot {
			continue
		}
		idx, err := m.readIndex(src.ID)
		if err != nil {
			return nil, fmt.Errorf("index of %s: %w", src.ID, err)
		}
		m.sources = append(m.sources, src)
		m.indices[src.ID] = idx
	}
	if len(m.sources) == 0 {
		log.Println("[snapshots] there is no source with `snapshot = true`")
	}

	m.removeTemporaryFiles()

	// The configuration might have changed
	if err := m.writeManifest(); err != nil {
		return nil, err
	}
	return m, nil
}

// Manifest gets the current manifest
func (m *Manager) Manifest() *Manifest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.manifest()
}

// Status gets the status of all sources
func (m *Manager) Status() *Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	status := &Status{Sources: []SourceStatus{}}
	for _, src := range m.sources {
		s := SourceStatus{
			ID:  src.ID,
			Due: m.isDue(src.ID, now),
		}
		if latest := m.indices[src.ID].Latest(); latest != nil {
			s.Latest = &latest.Time
		}
		if err := m.errs[src.ID]; err != nil {
			s.LastError = publicError(err)
		}
		status.Sources = append(status.Sources, s)
	}
	return status
}

// publicError strips details like paths or API addresses
func publicError(err error) string {
	for _, e := range []error{ErrIncomplete, ErrEmpty, ErrTooSmall} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ErrWrite.Error()
}

// HandleRoutesDump makes a snapshot if one is due. Nothing in here
// may interfere with the refresh of the routes store.
func (m *Manager) HandleRoutesDump(
	_ context.Context,
	dump *store.RoutesDump,
) {
	src := m.source(dump.SourceID)
	if src == nil {
		return // Not opted in
	}

	m.mu.Lock()
	due := m.isDue(src.ID, dump.FetchStarted)
	m.mu.Unlock()
	if !due {
		return
	}

	err := m.safePublish(src, dump)
	if err != nil {
		log.Println("[snapshots] no snapshot was made for", src.ID, "error:", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.errs[src.ID] = err
}

func (m *Manager) safePublish(
	src *config.SourceConfig,
	dump *store.RoutesDump,
) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("recovered from panic: %v", r)
		}
	}()
	return m.publish(src, dump)
}

func (m *Manager) source(id string) *config.SourceConfig {
	for _, src := range m.sources {
		if src.ID == id {
			return src
		}
	}
	return nil
}

// isDue checks if there was a scheduled time since the latest
// snapshot.
func (m *Manager) isDue(sourceID string, now time.Time) bool {
	latest := m.indices[sourceID].Latest()
	if latest == nil {
		return true
	}
	return latest.Time.Before(lastScheduled(m.cfg.Schedule, now))
}

// lastScheduled gets the most recent scheduled time
func lastScheduled(schedule []time.Duration, now time.Time) time.Time {
	now = now.UTC()
	today := now.Truncate(24 * time.Hour)
	for _, offset := range slices.Backward(schedule) {
		if t := today.Add(offset); !t.After(now) {
			return t
		}
	}
	// Nothing today: It was the last one from yesterday
	return today.AddDate(0, 0, -1).Add(schedule[len(schedule)-1])
}

// checkDump refuses dumps, where something is likely broken.
func (m *Manager) checkDump(counts Counts, previous *Snapshot) error {
	if counts.Accepted == 0 {
		return ErrEmpty
	}
	if previous == nil {
		return nil
	}
	ratio := m.cfg.MinSizeRatio
	if float64(counts.Accepted) < ratio*float64(previous.Counts.Accepted) ||
		float64(counts.Peers) < ratio*float64(previous.Counts.Peers) {
		return fmt.Errorf(
			"%w: %d paths from %d peers, previously %d from %d",
			ErrTooSmall, counts.Accepted, counts.Peers,
			previous.Counts.Accepted, previous.Counts.Peers)
	}
	return nil
}

// publish writes the files of the snapshot, then the index and
// the manifest. So everything referenced is always present.
func (m *Manager) publish(
	src *config.SourceConfig,
	dump *store.RoutesDump,
) error {
	if dump.Err != nil {
		return fmt.Errorf("%w: %w", ErrIncomplete, dump.Err)
	}

	start := time.Now()
	rib, err := newRIB(dump)
	if err != nil {
		return err
	}
	counts := rib.counts()

	m.mu.Lock()
	previous := m.indices[src.ID].Latest()
	m.mu.Unlock()
	if err := m.checkDump(counts, previous); err != nil {
		return err
	}

	at := dump.FetchStarted.UTC().Truncate(time.Second)
	snapshot := &Snapshot{
		Time:          at,
		FetchStarted:  at,
		FetchFinished: dump.FetchFinished.UTC().Truncate(time.Second),
		Producer:      "alice-lg/" + config.Version,
		Omits:         backendOmits[src.Backend],
		Counts:        counts,
	}
	if snapshot.Omits == nil {
		snapshot.Omits = []string{}
	}

	files := newFileSet(m.cfg.Directory,
		filepath.Join(src.ID, at.Format("2006.01")))
	defer files.discard()
	if err := m.writeFiles(files, src, at, rib); err != nil {
		return err
	}
	if err := files.commit(); err != nil {
		return err
	}
	snapshot.Files = files.files

	if err := m.addSnapshot(src.ID, snapshot); err != nil {
		return err
	}

	log.Println(
		"[snapshots] published snapshot of", src.ID, "with",
		counts.Accepted, "accepted and", counts.Filtered, "filtered paths from",
		counts.Peers, "peers in", time.Since(start).Round(time.Millisecond))
	if counts.Skipped > 0 || rib.unknown > 0 {
		log.Println(
			"[snapshots] left out paths from", src.ID, "- invalid:",
			counts.Skipped, "without a visible neighbor:", rib.unknown)
	}
	return nil
}

// writeFiles writes all configured formats
func (m *Manager) writeFiles(
	files *fileSet,
	src *config.SourceConfig,
	at time.Time,
	rib *rib,
) error {
	stamp := at.Format("20060102.1504")

	if slices.Contains(m.cfg.Formats, config.SnapshotFormatMRT) {
		for _, f := range []struct {
			name    string
			content string
			paths   []ribPath
		}{
			{"rib", ContentAccepted, rib.accepted},
			{"filtered", ContentFiltered, rib.filtered},
		} {
			file := &File{
				Format:     FormatMRT,
				Content:    f.content,
				PathCounts: countPaths(f.paths),
			}
			if err := files.writeGzip(
				fmt.Sprintf("%s.%s.mrt.gz", f.name, stamp), file,
				func(w io.Writer) error {
					return writeMRT(
						w, at, src.SnapshotBGPID, src.ID, rib.peers, f.paths,
						!slices.Contains(
							backendOmits[src.Backend], omitsLocalPrefZero))
				}); err != nil {
				return err
			}
		}
	}

	if slices.Contains(m.cfg.Formats, config.SnapshotFormatParquet) {
		all := slices.Concat(rib.accepted, rib.filtered)
		slices.SortFunc(all, compareRIBPaths)
		file := &File{
			Format:     FormatParquet,
			Content:    ContentAll,
			PathCounts: countPaths(all),
		}
		if err := files.write(
			fmt.Sprintf("routes.%s.parquet", stamp), file,
			func(w io.Writer) error {
				return writeParquet(w, at, rib, m.ui)
			}); err != nil {
			return err
		}
	}

	neighbors, err := encodeJSON(&Neighbors{
		Version:   ManifestVersion,
		Source:    src.ID,
		Time:      at,
		Neighbors: rib.neighbors(),
	})
	if err != nil {
		return err
	}
	return files.write(
		fmt.Sprintf("neighbors.%s.json", stamp),
		&File{Format: FormatNeighbors, Content: ContentNeighbors},
		func(w io.Writer) error {
			_, err := w.Write(neighbors)
			return err
		})
}

// addSnapshot updates the index and manifest, and then
// removes expired snapshots.
func (m *Manager) addSnapshot(sourceID string, snapshot *Snapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	snapshots := append(
		[]*Snapshot{snapshot}, m.indices[sourceID].Snapshots...)
	keep, expired := m.splitExpired(snapshots)

	idx := &Index{
		Version:   ManifestVersion,
		Source:    sourceID,
		Snapshots: keep,
	}
	if err := m.writeJSON(filepath.Join(sourceID, indexFile), idx); err != nil {
		return err
	}
	m.indices[sourceID] = idx
	if err := m.writeManifest(); err != nil {
		return err
	}

	for _, s := range expired {
		m.removeSnapshot(sourceID, s)
	}
	return nil
}

// splitExpired separates expired snapshots. The latest one
// is always kept.
func (m *Manager) splitExpired(
	snapshots []*Snapshot,
) ([]*Snapshot, []*Snapshot) {
	if m.cfg.RetentionDays == 0 {
		return snapshots, nil
	}
	oldest := snapshots[0].Time.AddDate(0, 0, -m.cfg.RetentionDays)
	for i, s := range snapshots {
		if s.Time.Before(oldest) {
			return snapshots[:i], snapshots[i:]
		}
	}
	return snapshots, nil
}

// removeSnapshot deletes the files of a snapshot. Only files in the
// directory of the source are touched, whatever the index says.
func (m *Manager) removeSnapshot(sourceID string, snapshot *Snapshot) {
	for _, file := range snapshot.Files {
		path := filepath.FromSlash(file.Path)
		if !filepath.IsLocal(path) ||
			!strings.HasPrefix(filepath.Clean(path), sourceID+string(filepath.Separator)) {
			log.Println("[snapshots] not removing unexpected path:", file.Path)
			continue
		}
		path = filepath.Join(m.cfg.Directory, path)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Println("[snapshots] could not remove expired file:", err)
			continue
		}
		// This only succeeds if the directory is empty
		_ = os.Remove(filepath.Dir(path))
	}
}

// removeTemporaryFiles cleans up after an interrupted run
func (m *Manager) removeTemporaryFiles() {
	for _, pattern := range []string{
		tmpPrefix + "*",
		filepath.Join("*", tmpPrefix+"*"),
		filepath.Join("*", "*", tmpPrefix+"*"),
	} {
		paths, _ := filepath.Glob(filepath.Join(m.cfg.Directory, pattern))
		for _, path := range paths {
			_ = os.Remove(path)
		}
	}
}

func (m *Manager) manifest() *Manifest {
	manifest := &Manifest{
		Version:     ManifestVersion,
		GeneratedAt: time.Now().UTC().Truncate(time.Second),
		Publisher: Publisher{
			Name: m.cfg.PublisherName,
			ASN:  m.cfg.PublisherASN,
			URL:  m.cfg.PublisherURL,
		},
		Contact: m.cfg.Contact,
		Sources: []*ManifestSource{},
	}
	if m.cfg.License != "" {
		manifest.License = &License{ID: m.cfg.License, URL: m.cfg.LicenseURL}
	}
	for _, src := range m.sources {
		manifest.Sources = append(manifest.Sources, &ManifestSource{
			ID:      src.ID,
			Name:    src.Name,
			Backend: src.Backend,
			Index:   src.ID + "/" + indexFile,
			Latest:  m.indices[src.ID].Latest(),
		})
	}
	return manifest
}

func (m *Manager) writeManifest() error {
	// There must be an index for every source in the manifest
	for _, src := range m.sources {
		path := filepath.Join(src.ID, indexFile)
		if _, err := os.Stat(filepath.Join(m.cfg.Directory, path)); err == nil {
			continue
		}
		if err := m.writeJSON(path, m.indices[src.ID]); err != nil {
			return err
		}
	}
	return m.writeJSON(manifestFile, m.manifest())
}

func (m *Manager) writeJSON(path string, v any) error {
	data, err := encodeJSON(v)
	if err != nil {
		return err
	}
	files := newFileSet(m.cfg.Directory, filepath.Dir(path))
	defer files.discard()
	if err := files.write(
		filepath.Base(path), &File{}, func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		}); err != nil {
		return err
	}
	return files.commit()
}

func (m *Manager) readIndex(sourceID string) (*Index, error) {
	idx := &Index{
		Version:   ManifestVersion,
		Source:    sourceID,
		Snapshots: []*Snapshot{},
	}
	data, err := os.ReadFile(
		filepath.Join(m.cfg.Directory, sourceID, indexFile))
	if errors.Is(err, fs.ErrNotExist) {
		return idx, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, idx); err != nil {
		return nil, err
	}
	if idx.Version != ManifestVersion {
		return nil, fmt.Errorf("unsupported version: %d", idx.Version)
	}
	return idx, nil
}
