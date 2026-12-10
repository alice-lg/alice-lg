package gobgp

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

// TestCheckRefusesWhatNewGoBGPExitsOn proves Check reports the
// configurations that make NewGoBGP exit the process.
func TestCheckRefusesWhatNewGoBGPExitsOn(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.crt")
	configs := map[string]Config{
		"no certificate":         {Host: "192.0.2.1:50051"},
		"unreadable certificate": {Host: "192.0.2.1:50051", TLSCert: missing},
		"no host":                {Insecure: true},
		"empty passthrough host": {Host: "passthrough:///", Insecure: true},
		"unescaped zone in host": {Host: "[fe80::1%eth0]:50051", Insecure: true},
	}
	for name, config := range configs {
		if err := Check(config); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	for _, host := range []string{"192.0.2.1:50051", "passthrough:///192.0.2.1:50051"} {
		if err := Check(Config{Host: host, Insecure: true}); err != nil {
			t.Errorf("an insecure source with host %s should pass, got %v", host, err)
		}
	}
}

// TestCheckDoesNotConnect proves Check builds the client without
// opening a connection to the daemon.
func TestCheckDoesNotConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			conn.Close()
			accepted <- struct{}{}
		}
	}()

	if err := Check(Config{Host: ln.Addr().String(), Insecure: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-accepted:
		t.Error("Check opened a connection to the daemon")
	case <-time.After(time.Second):
	}
}
