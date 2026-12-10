package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeConfig writes a test configuration file and returns its path.
func writeConfig(t *testing.T, data string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "alice.conf")
	if err := os.WriteFile(file, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestLoadConfigReturnsErrorForUnknownBirdwatcherType proves a bad
// birdwatcher type comes back as an error instead of exiting.
func TestLoadConfigReturnsErrorForUnknownBirdwatcherType(t *testing.T) {
	file := writeConfig(t, `
[source.rs1-ipv4]
name = rs1 (IPv4)
[source.rs1-ipv4.birdwatcher]
api = http://192.0.2.1:29184/
type = bogus_table
`)
	_, err := LoadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "unknown birdwatcher type") {
		t.Fatalf("expected an unknown birdwatcher type error, got %v", err)
	}
}

// TestLoadConfigReturnsErrorForUnexpandableExpression proves an
// expansion failure comes back as an error instead of exiting.
func TestLoadConfigReturnsErrorForUnexpandableExpression(t *testing.T) {
	file := writeConfig(t, `
[source.rs1-ipv4]
name = {UNDEFINED} (IPv4)
`)
	_, err := LoadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "error expanding expression") {
		t.Fatalf("expected an expansion error, got %v", err)
	}
}

// TestLoadConfigReturnsErrorForUnexpandableDeclaration proves a
// declaration that fails to expand fails the load instead of being
// dropped.
func TestLoadConfigReturnsErrorForUnexpandableDeclaration(t *testing.T) {
	file := writeConfig(t, `
$BROKEN = {UNDEFINED}

[source.rs1-ipv4]
name = rs1 (IPv4)
[source.rs1-ipv4.birdwatcher]
api = http://198.51.100.1:29184/
type = multi_table
`)
	_, err := LoadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "error expanding declaration") {
		t.Fatalf("expected a declaration expansion error, got %v", err)
	}
}

// TestLoadConfigRefusesBadGoBGPSource proves a GoBGP source whose
// client cannot be built, for its certificate or its host, fails
// the load.
func TestLoadConfigRefusesBadGoBGPSource(t *testing.T) {
	section := "[source.rs1]\nname = rs1.example.com\n\n[source.rs1.gobgp]\n"
	host := "host = rs1.example.com:50051\n"
	missing := filepath.Join(t.TempDir(), "missing.crt")

	if _, err := LoadConfig(writeConfig(t, section+host+"tls_crt = "+missing+"\n")); err == nil {
		t.Error("expected an error for an unreadable certificate")
	}
	if _, err := LoadConfig(writeConfig(t, section+host)); err == nil {
		t.Error("expected an error for a source with no certificate")
	}
	if _, err := LoadConfig(writeConfig(t, section+"insecure = true\n")); err == nil {
		t.Error("expected an error for a source with no host")
	}
	if _, err := LoadConfig(writeConfig(t, section+host+"insecure = true\n")); err != nil {
		t.Error("an insecure source needs no certificate, got", err)
	}
}

// TestCheckLoadsValidConfig proves Check returns the loaded
// configuration of a valid file.
func TestCheckLoadsValidConfig(t *testing.T) {
	cfg, err := Check("testdata/alice.conf")
	if err != nil {
		t.Fatal("expected the test config to pass the check:", err)
	}
	if cfg.File != "testdata/alice.conf" {
		t.Error("expected the requested file, got", cfg.File)
	}
	if len(cfg.Sources) == 0 {
		t.Error("expected the sources of the test config")
	}
}

// TestCheckRefusesMissingFile proves a missing file is an error.
func TestCheckRefusesMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "alice.conf")
	if _, err := Check(missing); err == nil {
		t.Error("expected an error for a missing file")
	}
}

// TestCheckRefusesFallbackFile proves Check reports a missing file
// even when LoadConfig would fall back to another filename.
func TestCheckRefusesFallbackFile(t *testing.T) {
	data, err := os.ReadFile("testdata/alice.conf")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	// LoadConfig tries ".." + filename after the requested file.
	if err := os.Mkdir("..x", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("..x", "alice.conf"), data, 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := Check(filepath.Join("x", "alice.conf")); err == nil {
		t.Error("expected an error when only a fallback file exists")
	}
	if _, err := Check(filepath.Join("..x", "alice.conf")); err != nil {
		t.Error("the requested file should pass the check:", err)
	}
}

// TestCheckRefusesMissingFileWithBrokenFallback proves Check reports
// a missing file instead of the load error of a fallback file.
func TestCheckRefusesMissingFileWithBrokenFallback(t *testing.T) {
	t.Chdir(t.TempDir())
	// LoadConfig tries ".." + filename after the requested file.
	if err := os.Mkdir("..x", 0755); err != nil {
		t.Fatal(err)
	}
	broken := []byte("[source.rs1-ipv4]\nname = {UNDEFINED} (IPv4)\n")
	if err := os.WriteFile(filepath.Join("..x", "alice.conf"), broken, 0644); err != nil {
		t.Fatal(err)
	}

	_, err := Check(filepath.Join("x", "alice.conf"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected a missing file error, got %v", err)
	}
}

// TestCheckRefusesConfigWithoutSources proves a configuration
// with no sources is refused with ErrNoSources.
func TestCheckRefusesConfigWithoutSources(t *testing.T) {
	file := writeConfig(t, "[server]\nlisten_http = 127.0.0.1:7340\n")
	if _, err := Check(file); !errors.Is(err, ErrNoSources) {
		t.Errorf("expected ErrNoSources, got %v", err)
	}
}

// TestCheckRefusesUnparseableConfig proves a file that does not
// parse is refused.
func TestCheckRefusesUnparseableConfig(t *testing.T) {
	file := writeConfig(t, "[source.rs1-ipv4\nname = broken section header\n")
	if _, err := Check(file); err == nil {
		t.Error("expected a parse error")
	}
}

// TestRoutesTableName proves a source ID maps to its Postgres
// routes table with every character other than a letter or a
// digit replaced by an underscore.
func TestRoutesTableName(t *testing.T) {
	if got := RoutesTableName("rs-1.v4"); got != "routes_rs_1_v4" {
		t.Errorf("expected routes_rs_1_v4, got %s", got)
	}
	if got := RoutesTableName("RS1"); got != "routes_rs1" {
		t.Errorf("expected the name folded to routes_rs1, got %s", got)
	}
	long := RoutesTableName(strings.Repeat("a", 80))
	if len(long) != 63 || long != "routes_"+strings.Repeat("a", 56) {
		t.Errorf("expected the name cut to 63 bytes, got %d bytes: %s", len(long), long)
	}
}

// TestLoadConfigRefusesCollidingRoutesTables proves a configuration
// for the Postgres store fails to load when two source IDs map to
// the same routes table, and loads with the memory store.
func TestLoadConfigRefusesCollidingRoutesTables(t *testing.T) {
	sources := `
[source.rs-1]
name = rs-1
[source.rs-1.birdwatcher]
api = http://198.51.100.1:29184/
type = multi_table

[source.rs_1]
name = rs_1
[source.rs_1.birdwatcher]
api = http://198.51.100.2:29184/
type = multi_table
`
	_, err := LoadConfig(writeConfig(t, "[server]\nstore_backend = postgres\n"+sources))
	if err == nil || !strings.Contains(err.Error(), "routes_rs_1") {
		t.Errorf("expected a shared routes table error, got %v", err)
	}
	if _, err := LoadConfig(writeConfig(t, "[server]\nstore_backend = memory\n"+sources)); err != nil {
		t.Errorf("the memory store should accept the sources: %v", err)
	}
}

// TestCheckRoutesTablesComparesStoredNames proves IDs that differ
// only in case, or only past the 63 bytes PostgreSQL keeps, are
// refused as sharing a routes table.
func TestCheckRoutesTablesComparesStoredNames(t *testing.T) {
	long := strings.Repeat("a", 60)
	for _, ids := range [][2]string{
		{"RS1", "rs1"},
		{long + "x", long + "y"},
	} {
		err := CheckRoutesTables([]*SourceConfig{{ID: ids[0]}, {ID: ids[1]}})
		if err == nil {
			t.Errorf("expected %s and %s to share a routes table", ids[0], ids[1])
		}
	}
	if err := CheckRoutesTables([]*SourceConfig{{ID: "rs1"}, {ID: "rs2"}}); err != nil {
		t.Errorf("rs1 and rs2 should not share a routes table: %v", err)
	}
}
