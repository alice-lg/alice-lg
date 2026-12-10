package config

import (
	"sync"
	"testing"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/sources/birdwatcher"
)

func birdwatcherSource(id string) *SourceConfig {
	return &SourceConfig{
		ID:      id,
		Name:    id,
		Backend: SourceBackendBirdwatcher,
		Birdwatcher: birdwatcher.Config{
			ID:   id,
			Name: id,
			API:  "http://192.0.2.1:29184/",
			Type: "multi_table",
		},
	}
}

// TestSourceConfigEqualIgnoresDerivedFields proves a moved source,
// or a new stream parser throttle, is not marked as changed, while
// an edited API URL is.
func TestSourceConfigEqualIgnoresDerivedFields(t *testing.T) {
	held := birdwatcherSource("rs1")
	moved := birdwatcherSource("rs1")
	moved.Order = held.Order + 4
	moved.Birdwatcher.StreamParserThrottle = 10
	if !held.Equal(moved) {
		t.Error("a moved source should compare equal")
	}

	edited := birdwatcherSource("rs1")
	edited.Birdwatcher.API = "http://192.0.2.2:29184/"
	if held.Equal(edited) {
		t.Error("an edited API URL should compare different")
	}
}

// TestSourceConfigEqualIgnoresRejectCommunities proves a change to
// the rejection reasons does not mark an OpenBGPD source changed.
func TestSourceConfigEqualIgnoresRejectCommunities(t *testing.T) {
	held := &SourceConfig{ID: "rs1", Backend: SourceBackendOpenBGPDStateServer}
	desired := &SourceConfig{ID: "rs1", Backend: SourceBackendOpenBGPDStateServer}
	desired.OpenBGPD.RejectCommunities = api.Communities{{65000, 1}}
	if !held.Equal(desired) {
		t.Error("a new rejection reason should not mark the source changed")
	}
}

// TestSourceConfigEqualIgnoresInstance proves a source whose client
// was built still equals a fresh copy of its definition.
func TestSourceConfigEqualIgnoresInstance(t *testing.T) {
	held := birdwatcherSource("rs1")
	if held.GetInstance() == nil {
		t.Fatal("the test source has no instance")
	}
	if !held.Equal(birdwatcherSource("rs1")) {
		t.Error("a built client should not mark the source changed")
	}
}

// TestSourceConfigWithOrderSharesInstance proves a moved source
// keeps its client.
func TestSourceConfigWithOrderSharesInstance(t *testing.T) {
	held := birdwatcherSource("rs1")
	instance := held.GetInstance()
	if instance == nil {
		t.Fatal("the test source has no instance")
	}

	moved := held.WithOrder(7)
	if moved.Order != 7 || held.Order != 0 {
		t.Errorf("expected order 7 on the copy and 0 on the original, got %d and %d",
			moved.Order, held.Order)
	}
	if moved.GetInstance() != instance {
		t.Error("the moved copy should share the memoized instance")
	}
}

// TestSourceConfigWithOrderBeforeInstanceSharesClient proves a source
// moved before its client exists still ends up with one client.
func TestSourceConfigWithOrderBeforeInstanceSharesClient(t *testing.T) {
	held := birdwatcherSource("rs1")
	moved := held.WithOrder(7)

	instance := moved.GetInstance()
	if instance == nil {
		t.Fatal("the test source has no instance")
	}
	if held.GetInstance() != instance {
		t.Error("the original and the moved copy built separate clients")
	}
}

// TestSourceConfigEqualDoesNotRaceGetInstance runs Equal while the
// instance is memoized; under -race it fails on an unguarded read.
func TestSourceConfigEqualDoesNotRaceGetInstance(t *testing.T) {
	for i := 0; i < 50; i++ {
		held := birdwatcherSource("rs1")
		desired := birdwatcherSource("rs1")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			held.GetInstance()
		}()
		go func() {
			defer wg.Done()
			held.Equal(desired)
		}()
		wg.Wait()
	}
}
