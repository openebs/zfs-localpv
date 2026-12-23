package zfs

import (
	"os"
	"path/filepath"
	"testing"

	apis "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
	"k8s.io/mount-utils"
)

// bindMounter records mounts like FakeMounter and makes target resolve to the
// same file as source, as a bind mount of a device node does.
type bindMounter struct {
	*mount.FakeMounter
}

func (m *bindMounter) Mount(source, target, fstype string, options []string) error {
	if err := os.Remove(target); err != nil {
		return err
	}
	if err := os.Link(source, target); err != nil {
		return err
	}
	return m.FakeMounter.Mount(source, target, fstype, options)
}

func newFakeDevice(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "zvol")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	device := filepath.Join(dir, name)
	if err := os.WriteFile(device, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return device
}

// TestMountBlockIdempotent checks that publishing a block volume again at a
// target which is already bind mounted does not mount it a second time.
func TestMountBlockIdempotent(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pvc-1")
	mounter := &bindMounter{mount.NewFakeMounter(nil)}
	device := newFakeDevice(t, "pvc-1")

	for i := range 2 {
		if err := mountBlock(mounter, device, target); err != nil {
			t.Fatalf("publish %d: unexpected error: %v", i+1, err)
		}
	}

	mounts, err := mounter.List()
	if err != nil {
		t.Fatalf("list mounts: %v", err)
	}
	if len(mounts) != 1 {
		t.Fatalf("expected 1 mount at %s, got %d: %v", target, len(mounts), mounts)
	}
	if mounts[0].Device != device {
		t.Errorf("expected device %s, got %s", device, mounts[0].Device)
	}
	if got := mounter.GetLog(); len(got) != 1 || got[0].Action != mount.FakeActionMount {
		t.Errorf("expected a single mount action, got %v", got)
	}
}

// TestMountBlockIdempotentSymlink checks that a device path given through a
// symlink, like /dev/zvol/<pool>/<vol>, matches the device mounted at target.
func TestMountBlockIdempotentSymlink(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pvc-1")
	mounter := &bindMounter{mount.NewFakeMounter(nil)}
	device := newFakeDevice(t, "zd0")
	link := filepath.Join(t.TempDir(), "pvc-1")
	if err := os.Symlink(device, link); err != nil {
		t.Fatal(err)
	}

	if err := mountBlock(mounter, link, target); err != nil {
		t.Fatalf("first publish: unexpected error: %v", err)
	}
	if err := mountBlock(mounter, device, target); err != nil {
		t.Fatalf("second publish: unexpected error: %v", err)
	}
	if got := mounter.GetLog(); len(got) != 1 {
		t.Errorf("expected a single mount action, got %v", got)
	}
}

// TestMountBlockOtherDevice checks that publishing at a target which is
// already bind mounted with another device fails instead of reporting success.
func TestMountBlockOtherDevice(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pvc-1")
	mounter := &bindMounter{mount.NewFakeMounter(nil)}
	deviceA := newFakeDevice(t, "pvc-a")
	deviceB := newFakeDevice(t, "pvc-b")

	if err := mountBlock(mounter, deviceA, target); err != nil {
		t.Fatalf("publish volume A: unexpected error: %v", err)
	}
	if err := mountBlock(mounter, deviceB, target); err == nil {
		t.Fatal("publish volume B at the target of volume A: expected an error")
	}
	if got := mounter.GetLog(); len(got) != 1 {
		t.Errorf("expected only the mount of volume A, got %v", got)
	}
}

// TestUmountVolumeTargetNotRemoved checks that unpublishing a volume whose
// target path survives the unmount reports the failure instead of success.
func TestUmountVolumeTargetNotRemoved(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "pvc-1")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// Content left under the target keeps it from being removed, the way a
	// file written while the volume was not mounted does on a node.
	if err := os.WriteFile(filepath.Join(target, "shadowed"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	device := newFakeDevice(t, "zd0")
	mounter := mount.NewFakeMounter([]mount.MountPoint{{Device: device, Path: target}})
	vol := &apis.ZFSVolume{}
	vol.Name = "pvc-1"

	if err := umountVolume(mounter, vol, target); err == nil {
		t.Error("expected an error when the target path could not be removed")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("target path is expected to be left behind: %v", err)
	}
}

// TestUmountVolumeRemovesTarget checks the ordinary unpublish: the volume is
// unmounted and its target path is gone.
func TestUmountVolumeRemovesTarget(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "pvc-1")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	device := newFakeDevice(t, "zd0")
	mounter := mount.NewFakeMounter([]mount.MountPoint{{Device: device, Path: target}})
	vol := &apis.ZFSVolume{}
	vol.Name = "pvc-1"

	if err := umountVolume(mounter, vol, target); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target path %s should have been removed, stat err: %v", target, err)
	}
	if mounts, err := mounter.List(); err != nil {
		t.Fatalf("list mounts: %v", err)
	} else if len(mounts) != 0 {
		t.Errorf("expected no mounts left, got %v", mounts)
	}
}

// TestUmountVolumeRemovesTargetWhenAlreadyUnmounted checks the unpublish retry
// that arrives once the volume is no longer mounted at the target: the target
// path is still part of the unpublish and has to be removed.
func TestUmountVolumeRemovesTargetWhenAlreadyUnmounted(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "pvc-1")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	// Nothing is mounted at the target, which is what the mount table shows
	// after the unmount has landed and the removal of the target has not.
	mounter := mount.NewFakeMounter(nil)
	vol := &apis.ZFSVolume{}
	vol.Name = "pvc-1"

	if err := umountVolume(mounter, vol, target); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target path %s should have been removed, stat err: %v", target, err)
	}
	if got := mounter.GetLog(); len(got) != 0 {
		t.Errorf("expected no unmount of a volume that is not mounted, got %v", got)
	}
}
