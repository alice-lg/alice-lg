package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
)

// runMainEnv makes the test binary run main instead of the tests,
// so a test can run the command with its own arguments.
const runMainEnv = "ALICE_LG_TEST_RUN_MAIN"

// testConfigFile is a valid configuration shared with the config tests.
const testConfigFile = "../../pkg/config/testdata/alice.conf"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runAliceLG runs the command with args and returns its stdout
// and exit code. A command still running after the timeout is
// killed, so a check that starts the server fails the test.
func runAliceLG(t *testing.T, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("alice-lg %v did not exit: %s", args, stderr.String())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return stdout.String(), 0
}

// TestCheckFlagAcceptsValidConfig proves -check prints the file and
// its source count and exits zero for a valid configuration.
func TestCheckFlagAcceptsValidConfig(t *testing.T) {
	cfg, err := config.LoadConfig(testConfigFile)
	if err != nil {
		t.Fatal(err)
	}

	out, code := runAliceLG(t, "-check", "-config", testConfigFile)
	if code != 0 {
		t.Fatalf("expected exit status 0, got %d", code)
	}
	want := fmt.Sprintf("%s: ok, %d sources\n", testConfigFile, len(cfg.Sources))
	if out != want {
		t.Errorf("expected %q, got %q", want, out)
	}
}

// TestCheckFlagRefusesMissingFile proves -check exits non-zero for
// a file that does not exist.
func TestCheckFlagRefusesMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "alice.conf")
	out, code := runAliceLG(t, "-check", "-config", missing)
	if code == 0 {
		t.Errorf("expected a non-zero exit status, got 0 with %q", out)
	}
}

// TestCheckFlagRefusesConfigWithoutSources proves -check exits
// non-zero for a configuration that defines no sources.
func TestCheckFlagRefusesConfigWithoutSources(t *testing.T) {
	file := filepath.Join(t.TempDir(), "alice.conf")
	data := []byte("[server]\nlisten_http = 127.0.0.1:7340\n")
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatal(err)
	}
	out, code := runAliceLG(t, "-check", "-config", file)
	if code == 0 {
		t.Errorf("expected a non-zero exit status, got 0 with %q", out)
	}
}
