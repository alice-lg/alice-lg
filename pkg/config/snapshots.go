package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-ini/ini"

	"github.com/alice-lg/alice-lg/pkg/decoders"
)

const (
	// SnapshotFormatMRT are MRT TABLE_DUMP_V2 files: one for
	// accepted and one for filtered routes.
	SnapshotFormatMRT = "mrt"

	// SnapshotFormatParquet is a Parquet file with all routes, and
	// annotations like the RPKI state.
	SnapshotFormatParquet = "parquet"

	// DefaultSnapshotsMinSizeRatio is the size relative to the
	// previous snapshot, below which a new one is refused.
	DefaultSnapshotsMinSizeRatio = 0.5
)

var snapshotFormats = []string{
	SnapshotFormatMRT,
	SnapshotFormatParquet,
}

// The source ID is used as a directory name and is part of
// the URL.
var reSnapshotSourceID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// SnapshotsConfig configures publishing periodic snapshots of
// the routes of all sources with `snapshot = true`.
type SnapshotsConfig struct {
	Enabled   bool   `ini:"enabled"`
	Directory string `ini:"directory"`

	// URLBase is the public location of the directory. If this is
	// a path, the files are served by alice.
	URLBase string `ini:"url_base"`

	// Schedule contains the times of the day (UTC), as the
	// duration since midnight in ascending order.
	Schedule []time.Duration `ini:"-"`
	Formats  []string        `ini:"-"`

	// RetentionDays is the maximum age of a snapshot. Nothing
	// is removed if this is 0.
	RetentionDays int `ini:"retention_days"`

	// MinSizeRatio guards against publishing a broken dump: It
	// is the minimum of paths and peers relative to the
	// previous snapshot.
	MinSizeRatio float64 `ini:"min_size_ratio"`

	License    string `ini:"license"`
	LicenseURL string `ini:"license_url"`
	Contact    string `ini:"contact"`

	PublisherName string `ini:"publisher_name"`
	PublisherURL  string `ini:"publisher_url"`
	PublisherASN  int    `ini:"publisher_asn"`
}

// ServesFiles is true if the snapshots are served by alice, and
// not from an external location.
func (c SnapshotsConfig) ServesFiles() bool {
	return c.Enabled && strings.HasPrefix(c.URLBase, "/")
}

// Get the configuration of the snapshots
func getSnapshotsConfig(
	config *ini.File,
	server ServerConfig,
	sources []*SourceConfig,
) (SnapshotsConfig, error) {
	section := config.Section("snapshots")
	cfg := SnapshotsConfig{
		URLBase:      "/data/",
		MinSizeRatio: DefaultSnapshotsMinSizeRatio,
		PublisherASN: server.DefaultAsn,
	}
	if err := section.MapTo(&cfg); err != nil {
		return cfg, fmt.Errorf("snapshots: %w", err)
	}
	if !cfg.Enabled {
		return cfg, nil
	}

	if cfg.Directory == "" {
		return cfg, errors.New("snapshots.directory is required")
	}
	if !server.EnablePrefixLookup {
		return cfg, errors.New(
			"snapshots are made from the routes store and " +
				"require server.enable_prefix_lookup")
	}
	if cfg.RetentionDays < 0 {
		return cfg, errors.New("snapshots.retention_days can not be negative")
	}
	if cfg.MinSizeRatio < 0 || cfg.MinSizeRatio > 1 {
		return cfg, errors.New("snapshots.min_size_ratio must be between 0 and 1")
	}

	if !strings.HasSuffix(cfg.URLBase, "/") {
		cfg.URLBase += "/"
	}
	if cfg.URLBase == "/" || !(strings.HasPrefix(cfg.URLBase, "/") ||
		strings.HasPrefix(cfg.URLBase, "https://") ||
		strings.HasPrefix(cfg.URLBase, "http://")) {
		return cfg, fmt.Errorf(
			"snapshots.url_base must be a path or an URL: %s", cfg.URLBase)
	}

	schedule, err := parseSnapshotsSchedule(
		section.Key("schedule").MustString("00:00"))
	if err != nil {
		return cfg, err
	}
	cfg.Schedule = schedule

	cfg.Formats = decoders.TrimmedCSVStringList(
		section.Key("formats").MustString(strings.Join(snapshotFormats, ",")))
	if len(cfg.Formats) == 0 {
		return cfg, errors.New("snapshots.formats must not be empty")
	}
	for _, format := range cfg.Formats {
		if !slices.Contains(snapshotFormats, format) {
			return cfg, fmt.Errorf("unknown format in snapshots.formats: %s", format)
		}
	}

	for _, src := range sources {
		if !src.Snapshot {
			continue
		}
		if !reSnapshotSourceID.MatchString(src.ID) {
			return cfg, fmt.Errorf(
				"source ID can not be used for snapshots: %s", src.ID)
		}
		if src.SnapshotBGPID == "" {
			continue
		}
		addr, err := netip.ParseAddr(src.SnapshotBGPID)
		if err != nil || !addr.Is4() {
			return cfg, fmt.Errorf(
				"snapshot_bgp_id of source %s is not an IPv4 address: %s",
				src.ID, src.SnapshotBGPID)
		}
	}

	return cfg, nil
}

// Parse a list of comma separated times of the day
func parseSnapshotsSchedule(s string) ([]time.Duration, error) {
	schedule := []time.Duration{}
	for _, v := range decoders.TrimmedCSVStringList(s) {
		t, err := time.Parse("15:04", v)
		if err != nil {
			return nil, fmt.Errorf("invalid time in snapshots.schedule: %s", v)
		}
		schedule = append(schedule,
			time.Duration(t.Hour())*time.Hour+
				time.Duration(t.Minute())*time.Minute)
	}
	if len(schedule) == 0 {
		return nil, errors.New("snapshots.schedule must not be empty")
	}
	slices.Sort(schedule)
	return slices.Compact(schedule), nil
}
