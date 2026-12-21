package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const snapshotsTestSource = `
[source.rs1]
name = rs1
snapshot = true
snapshot_bgp_id = 192.0.2.254
[source.rs1.openbgpd-bgplgd]
api = http://rs1.example.com/

[source.quarantine]
name = quarantine
[source.quarantine.openbgpd-bgplgd]
api = http://quarantine.example.com/
`

func loadSnapshotsConfig(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "alice.conf")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(path)
}

func TestSnapshotsConfig(t *testing.T) {
	cfg, err := loadSnapshotsConfig(t, `
[server]
asn = 64500
enable_prefix_lookup = true
[snapshots]
enabled = true
directory = /var/lib/alice/snapshots ; output root
url_base = /ribs
schedule = 18:30, 06:00              ; UTC
retention_days = 30
license = CC-BY-4.0
`+snapshotsTestSource)
	if err != nil {
		t.Fatal(err)
	}

	s := cfg.Snapshots
	if s.Directory != "/var/lib/alice/snapshots" || s.URLBase != "/ribs/" ||
		s.RetentionDays != 30 || s.MinSizeRatio != 0.5 || s.PublisherASN != 64500 {
		t.Errorf("unexpected config: %+v", s)
	}
	if len(s.Schedule) != 2 || s.Schedule[0] != 6*time.Hour ||
		s.Schedule[1] != 18*time.Hour+30*time.Minute {
		t.Error("unexpected schedule:", s.Schedule)
	}
	if !s.ServesFiles() {
		t.Error("the files should be served")
	}

	src := cfg.SourceByID("rs1")
	if !src.Snapshot || src.SnapshotBGPID != "192.0.2.254" {
		t.Errorf("unexpected source: %+v", src)
	}
	if cfg.SourceByID("quarantine").Snapshot {
		t.Error("sources must be opt in")
	}
}

func TestSnapshotsConfigDisabled(t *testing.T) {
	cfg, err := loadSnapshotsConfig(t, snapshotsTestSource)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Snapshots.Enabled || cfg.Snapshots.ServesFiles() {
		t.Error("snapshots should be disabled by default")
	}
}

func TestSnapshotsConfigInvalid(t *testing.T) {
	server := "[server]\nenable_prefix_lookup = true\n"
	base := "[snapshots]\nenabled = true\ndirectory = /tmp/x\n"
	for want, body := range map[string]string{
		"directory":            server + "[snapshots]\nenabled = true\n",
		"enable_prefix_lookup": base,
		"schedule":             server + base + "schedule = 25:00\n",
		"formats":              server + base + "formats = mrt, csv\n",
		"url_base":             server + base + "url_base = data\n",
		"min_size_ratio":       server + base + "min_size_ratio = 2\n",
		"retention_days":       server + base + "retention_days = -1\n",
	} {
		_, err := loadSnapshotsConfig(t, body+snapshotsTestSource)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("expected an error for %s, got: %v", want, err)
		}
	}

	_, err := loadSnapshotsConfig(t, server+base+strings.Replace(
		snapshotsTestSource, "192.0.2.254", "2001:db8::1", 1))
	if err == nil || !strings.Contains(err.Error(), "snapshot_bgp_id") {
		t.Error("expected an error for the BGP ID, got:", err)
	}
}
