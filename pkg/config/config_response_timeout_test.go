package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceResponseTimeout(t *testing.T) {
	config, err := LoadConfig("testdata/alice.conf")
	if err != nil {
		t.Fatal("Could not load test config:", err)
	}

	want := map[string]time.Duration{
		"rs0-example-v4":     90 * time.Second, // birdwatcher, set
		"rs1-example-v6":     0,                // birdwatcher, default
		"rs4-example-bgplgd": 45 * time.Second, // openbgpd-bgplgd, set
	}
	seen := 0
	for _, src := range config.Sources {
		expected, ok := want[src.ID]
		if !ok {
			continue
		}
		seen++
		got := src.Birdwatcher.ResponseTimeout
		if src.Backend == SourceBackendOpenBGPDBgplgd {
			got = src.OpenBGPD.ResponseTimeout
		}
		if got != expected {
			t.Errorf("%s: expected response timeout %s, got %s", src.ID, expected, got)
		}
	}
	if seen != len(want) {
		t.Fatalf("fixture: expected %d sources from testdata/alice.conf, found %d", len(want), seen)
	}
}

func TestSourceResponseTimeoutParsing(t *testing.T) {
	backends := map[string]string{
		"birdwatcher":           "api = http://192.0.2.1:29184/\ntype = multi_table",
		"openbgpd-bgplgd":       "api = http://192.0.2.1/bgplgd",
		"openbgpd-state-server": "api = http://192.0.2.1:29111/api",
	}
	for backend, settings := range backends {
		t.Run(backend, func(t *testing.T) {
			for value, expected := range map[string]time.Duration{
				"0":  0,
				"30": 30 * time.Second,
			} {
				config, err := LoadConfig(writeSourceConfig(t, backend, settings, value))
				if err != nil {
					t.Fatalf("response_timeout = %s rejected: %v", value, err)
				}
				if len(config.Sources) != 1 {
					t.Fatalf("fixture: expected 1 source, got %d", len(config.Sources))
				}
				src := config.Sources[0]
				got := src.OpenBGPD.ResponseTimeout
				if src.Backend == SourceBackendBirdwatcher {
					got = src.Birdwatcher.ResponseTimeout
				}
				if got != expected {
					t.Errorf("response_timeout = %s: expected %s, got %s", value, expected, got)
				}
			}
			for _, value := range []string{"-1", "30s"} {
				_, err := LoadConfig(writeSourceConfig(t, backend, settings, value))
				if !errors.Is(err, ErrInvalidResponseTimeout) {
					t.Errorf("response_timeout = %s not rejected as invalid: %v", value, err)
				}
			}
		})
	}
}

func writeSourceConfig(t *testing.T, backend, settings, value string) string {
	t.Helper()
	conf := fmt.Sprintf("[source.rs1]\nname = rs1\n[source.rs1.%s]\n%s\nresponse_timeout = %s\n",
		backend, settings, value)
	path := filepath.Join(t.TempDir(), "alice.conf")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
