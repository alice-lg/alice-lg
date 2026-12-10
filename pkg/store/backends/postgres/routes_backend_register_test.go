package postgres

import (
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/config"
)

// TestRegisterKnownSourceDoesNotWaitForLookups proves registering
// a source that is already registered, as every refresh does, does
// not wait for a lookup that holds the source lock.
func TestRegisterKnownSourceDoesNotWaitForLookups(t *testing.T) {
	b := &RoutesBackend{sources: []*config.SourceConfig{{ID: "rs1"}}}

	b.sourcesMu.RLock() // a lookup is running
	defer b.sourcesMu.RUnlock()

	registered := make(chan struct{})
	go func() {
		b.register("rs1")
		close(registered)
	}()
	select {
	case <-registered:
	case <-time.After(time.Second):
		t.Fatal("register waited for the running lookup")
	}
}
