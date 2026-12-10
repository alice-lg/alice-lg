package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
	"github.com/alice-lg/alice-lg/pkg/store"
	"github.com/alice-lg/alice-lg/pkg/store/backends/memory"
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

// TestHandleReloadSignalsReloadsOnSIGHUP proves a SIGHUP sent to the
// process reloads the sources from the configuration file.
func TestHandleReloadSignalsReloadsOnSIGHUP(t *testing.T) {
	one := "[source.rs1]\nname = rs1\n[source.rs1.birdwatcher]\n" +
		"api = http://198.51.100.1:29184/\ntype = multi_table\n"
	two := one + "[source.rs2]\nname = rs2\n[source.rs2.birdwatcher]\n" +
		"api = http://198.51.100.2:29184/\ntype = multi_table\n"

	file := filepath.Join(t.TempDir(), "alice.conf")
	if err := os.WriteFile(file, []byte(two), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	registry := store.NewSourcesRegistry(cfg)
	neighbors := store.NewNeighborsStore(cfg, memory.NewNeighborsBackend())
	routes := store.NewRoutesStore(neighbors, cfg, memory.NewRoutesBackend())
	reloader := store.NewReloader(cfg, registry, routes, neighbors)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	defer signal.Stop(signals)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		handleReloadSignals(ctx, signals, reloader)
		close(stopped)
	}()

	if err := os.WriteFile(file, []byte(one), 0644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for registry.SourceByID("rs2") != nil {
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not reload the sources")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if registry.SourceByID("rs1") == nil {
		t.Error("rs1 should still be served after the reload")
	}

	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the signal handler did not stop with its context")
	}
}
