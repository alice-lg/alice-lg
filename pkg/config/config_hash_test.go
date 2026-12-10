package config

import (
	"crypto/sha256"
	"os"
	"testing"
)

// TestLoadConfigRecordsFileHash proves the loaded configuration
// carries the sha256 of the file as it was read.
func TestLoadConfigRecordsFileHash(t *testing.T) {
	data, err := os.ReadFile("testdata/alice.conf")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig("testdata/alice.conf")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hash != sha256.Sum256(data) {
		t.Error("expected the sha256 of the file")
	}
}
