package volbuilder

import (
	"testing"

	apis "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
)

// TestWithVolumeError checks that the error that failed a volume creation is
// recorded in the volume status, and cleared once the volume is created.
func TestWithVolumeError(t *testing.T) {
	volErr := &apis.VolumeError{
		Code:    apis.VolumeErrorInsufficientCapacity,
		Message: `zfs create on "tank/pvc-1": cannot create 'tank/pvc-1': out of space`,
	}

	vol, err := NewBuilder().
		WithName("pvc-1").
		WithVolumeStatus("Failed").
		WithVolumeError(volErr).
		Build()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vol.Status.Error == nil {
		t.Fatalf("status error not set")
	}
	if *vol.Status.Error != *volErr {
		t.Errorf("status error = %+v, want %+v", *vol.Status.Error, *volErr)
	}

	vol, err = BuildFrom(vol).
		WithVolumeStatus("Ready").
		WithVolumeError(nil).
		Build()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vol.Status.Error != nil {
		t.Errorf("status error = %+v, want it cleared", vol.Status.Error)
	}
}
