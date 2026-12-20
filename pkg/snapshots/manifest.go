package snapshots

import (
	"encoding/json"
	"time"
)

// ManifestVersion is the version of the manifest and index
// format. It is increased with incompatible changes.
const ManifestVersion = 1

// File formats
const (
	FormatMRT       = "mrt-table-dump-v2"
	FormatParquet   = "parquet"
	FormatNeighbors = "json"
)

// File contents
const (
	ContentAccepted  = "accepted"
	ContentFiltered  = "filtered"
	ContentNeighbors = "neighbors"
	ContentAll       = "all"
)

// Manifest describes the sources and the latest snapshots
// published by this installation.
type Manifest struct {
	Version     int               `json:"version"`
	GeneratedAt time.Time         `json:"generated_at"`
	Publisher   Publisher         `json:"publisher"`
	License     *License          `json:"license,omitempty"`
	Contact     string            `json:"contact,omitempty"`
	Sources     []*ManifestSource `json:"sources"`
}

// Publisher is the operator of the alice installation
type Publisher struct {
	Name string `json:"name,omitempty"`
	ASN  int    `json:"asn,omitempty"`
	URL  string `json:"url,omitempty"`
}

// License of the published data
type License struct {
	ID  string `json:"id"`
	URL string `json:"url,omitempty"`
}

// ManifestSource is a source with published snapshots.
// All paths are relative to the manifest.
type ManifestSource struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Backend string    `json:"backend"`
	Index   string    `json:"index"`
	Latest  *Snapshot `json:"latest"`
}

// Index lists all snapshots of a source, latest first.
type Index struct {
	Version   int         `json:"version"`
	Source    string      `json:"source"`
	Snapshots []*Snapshot `json:"snapshots"`
}

// Latest gets the most recent snapshot, or nil
func (idx *Index) Latest() *Snapshot {
	if len(idx.Snapshots) == 0 {
		return nil
	}
	return idx.Snapshots[0]
}

// Snapshot is a set of files made from a single routes dump.
type Snapshot struct {
	// Time is the nominal time of the snapshot. All routes were
	// fetched between fetch started and finished.
	Time          time.Time `json:"time"`
	FetchStarted  time.Time `json:"fetch_started"`
	FetchFinished time.Time `json:"fetch_finished"`

	Producer string `json:"producer"`

	// Omits lists what is not captured from this source.
	Omits []string `json:"omits"`

	Counts Counts  `json:"counts"`
	Files  []*File `json:"files"`
}

// Counts are the totals of a snapshot
type Counts struct {
	Accepted int `json:"accepted"`
	Filtered int `json:"filtered"`
	// Peers with at least one accepted path
	Peers int `json:"peers"`
	// Skipped paths could not be encoded, e.g. because the
	// prefix is not valid.
	Skipped int `json:"skipped"`
}

// File is a single file of a snapshot
type File struct {
	Path    string `json:"path"`
	Format  string `json:"format"`
	Content string `json:"content"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256"`

	// Only present for files with routes, but then also if
	// there are none.
	*PathCounts
}

// PathCounts are the number of paths, distinct prefixes and
// peers with at least one path in a file.
type PathCounts struct {
	Paths    int `json:"paths"`
	Prefixes int `json:"prefixes"`
	Peers    int `json:"peers"`
}

// Neighbors are the sessions at the time of the snapshot
type Neighbors struct {
	Version   int         `json:"version"`
	Source    string      `json:"source"`
	Time      time.Time   `json:"time"`
	Neighbors []*Neighbor `json:"neighbors"`
}

// Neighbor is a session with the number of paths in
// the snapshot.
type Neighbor struct {
	Address       string `json:"address"`
	ASN           int    `json:"asn"`
	RouterID      string `json:"router_id,omitempty"`
	Description   string `json:"description"`
	State         string `json:"state"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	PathsAccepted int    `json:"paths_accepted"`
	PathsFiltered int    `json:"paths_filtered"`
}

func encodeJSON(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
