/*
Copyright 2017 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package zfs

import (
	"bufio"
	"bytes"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"

	"fmt"
	"maps"
	"os"
	"time"

	"strings"

	"github.com/openebs/lib-csi/pkg/btrfs"
	"github.com/openebs/lib-csi/pkg/xfs"
	apis "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/klog/v2"
)

// zfs related constants
const (
	ZFSDevPath = "/dev/zvol/"
	FSTypeZFS  = "zfs"
)

// zfs command related constants
const (
	ZFSVolCmd      = "zfs"
	ZFSCreateArg   = "create"
	ZFSCloneArg    = "clone"
	ZFSDestroyArg  = "destroy"
	ZFSSetArg      = "set"
	ZFSGetArg      = "get"
	ZFSListArg     = "list"
	ZFSSnapshotArg = "snapshot"
	ZFSSendArg     = "send"
	ZFSRecvArg     = "recv"
)

// constants to define volume type
const (
	VolTypeDataset = "DATASET"
	VolTypeZVol    = "ZVOL"
)

// NetCatCmd streams backup/restore data to/from the remote endpoint.
const NetCatCmd = "nc"

// runCmd executes cmd, logs the invocation at V(4) and full output at V(5),
// and returns combined stdout+stderr. Use this instead of cmd.CombinedOutput()
// throughout this package so verbosity can be tuned with --v.
func runCmd(cmd *exec.Cmd, dataset string) ([]byte, error) {
	klog.V(4).Infof("zfs: executing %v on %q", cmd.Args, dataset)
	out, err := cmd.CombinedOutput()
	if err != nil {
		klog.V(5).Infof("zfs: command %v on %q output: %s", cmd.Args, dataset, strings.TrimSpace(string(out)))
	}
	return out, err
}

// runPipe connects src stdout to dst stdin. Both children must succeed.
// Returned bytes are src stderr followed by dst stdout and stderr.
func runPipe(src, dst *exec.Cmd, dataset string) ([]byte, error) {
	klog.V(4).Infof("zfs: executing %v | %v on %q", src.Args, dst.Args, dataset)

	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// The parent owns both ends. A retained writer prevents EOF at dst, and
	// a retained reader prevents EPIPE when dst exits before src finishes.
	defer reader.Close()
	defer writer.Close()
	src.Stdout = writer
	dst.Stdin = reader

	// Separate buffers: os/exec only serializes concurrent writes when Stdout
	// and Stderr of the same Cmd are the identical writer.
	var srcErr, dstOut bytes.Buffer
	src.Stderr = &srcErr
	dst.Stdout = &dstOut
	dst.Stderr = &dstOut

	if err := src.Start(); err != nil {
		return nil, fmt.Errorf("zfs: pipe source start %v: %w", src.Args, err)
	}
	_ = writer.Close()
	if err := dst.Start(); err != nil {
		// Nothing will read src's stdout now; kill it so it can't block on a
		// full pipe buffer forever.
		_ = reader.Close()
		_ = src.Process.Kill()
		_ = src.Wait()
		return srcErr.Bytes(), fmt.Errorf("zfs: pipe destination start %v: %w", dst.Args, err)
	}
	_ = reader.Close()

	// Observe both children independently: on failure cancel the peer even if
	// it is idle rather than blocked on pipe IO. A successful source exit must
	// not interrupt the destination's draining/finalization.
	type exitResult struct {
		side      string
		cmd, peer *exec.Cmd
		err       error
	}
	exits := make(chan exitResult, 2)
	go func() { exits <- exitResult{"source", src, dst, src.Wait()} }()
	go func() { exits <- exitResult{"destination", dst, src, dst.Wait()} }()

	var waitErrors []error
	for range 2 {
		exit := <-exits
		if exit.err != nil {
			_ = exit.peer.Process.Kill()
			// Keep failures in observation order, ahead of peer cancellation.
			waitErrors = append(waitErrors, fmt.Errorf("zfs: pipe %s %v: %w", exit.side, exit.cmd.Args, exit.err))
		}
	}

	// All os/exec copying goroutines have completed before buffers are read.
	out := append(srcErr.Bytes(), dstOut.Bytes()...)
	err = errors.Join(waitErrors...)
	if err != nil {
		klog.V(5).Infof("zfs: pipe %v | %v on %q error: %v; output: %s", src.Args, dst.Args, dataset, err, strings.TrimSpace(string(out)))
	}
	return out, err
}

// PropertyChanged return whether volume property is changed
func PropertyChanged(oldVol *apis.ZFSVolume, newVol *apis.ZFSVolume) bool {
	if oldVol.Spec.VolumeType == VolTypeDataset &&
		newVol.Spec.VolumeType == VolTypeDataset &&
		(oldVol.Spec.RecordSize != newVol.Spec.RecordSize ||
			oldVol.Spec.ATime != newVol.Spec.ATime) {
		return true
	}

	return oldVol.Spec.Compression != newVol.Spec.Compression ||
		oldVol.Spec.Dedup != newVol.Spec.Dedup ||
		oldVol.Spec.LogBias != newVol.Spec.LogBias ||
		!maps.Equal(oldVol.Spec.UserProperties, newVol.Spec.UserProperties)
}

// GetVolumeType returns the volume type
// whether it is a zvol or dataset
func GetVolumeType(fstype string) string {
	/*
	 * if fstype is provided as zfs then a zfs dataset will be created
	 * otherwise a zvol will be created
	 */
	switch fstype {
	case FSTypeZFS:
		return VolTypeDataset
	default:
		return VolTypeZVol
	}
}

// buildZvolCreateArgs returns zfs create command for zvol along with attributes as a string array
func buildZvolCreateArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSCreateArg)

	if vol.Spec.ThinProvision == "yes" {
		ZFSVolArg = append(ZFSVolArg, "-s")
	}
	if len(vol.Spec.Capacity) != 0 {
		ZFSVolArg = append(ZFSVolArg, "-V", vol.Spec.Capacity)
	}
	if len(vol.Spec.VolBlockSize) != 0 {
		ZFSVolArg = append(ZFSVolArg, "-b", vol.Spec.VolBlockSize)
	}
	if len(vol.Spec.Dedup) != 0 {
		dedupProperty := "dedup=" + vol.Spec.Dedup
		ZFSVolArg = append(ZFSVolArg, "-o", dedupProperty)
	}
	if len(vol.Spec.Compression) != 0 {
		compressionProperty := "compression=" + vol.Spec.Compression
		ZFSVolArg = append(ZFSVolArg, "-o", compressionProperty)
	}
	if len(vol.Spec.LogBias) != 0 {
		logbiasProperty := "logbias=" + vol.Spec.LogBias
		ZFSVolArg = append(ZFSVolArg, "-o", logbiasProperty)
	}
	if len(vol.Spec.Encryption) != 0 {
		encryptionProperty := "encryption=" + vol.Spec.Encryption
		ZFSVolArg = append(ZFSVolArg, "-o", encryptionProperty)
	}
	// a managed key is piped to zfs create on stdin
	if UsesManagedKey(vol) {
		ZFSVolArg = append(ZFSVolArg, "-o", "keylocation=prompt")
	} else if len(vol.Spec.KeyLocation) != 0 {
		keyLocation := "keylocation=" + vol.Spec.KeyLocation
		ZFSVolArg = append(ZFSVolArg, "-o", keyLocation)
	}
	if len(vol.Spec.KeyFormat) != 0 {
		keyFormat := "keyformat=" + vol.Spec.KeyFormat
		ZFSVolArg = append(ZFSVolArg, "-o", keyFormat)
	}
	for name, value := range vol.Spec.UserProperties {
		ZFSVolArg = append(ZFSVolArg, "-o", fmt.Sprintf("%s=%s", name, value))
	}

	ZFSVolArg = append(ZFSVolArg, volume)

	return ZFSVolArg
}

// buildCloneCreateArgs returns zfs clone commands for zfs volume/dataset along with attributes as a string array
func buildCloneCreateArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name
	snapshot := vol.Spec.PoolName + "/" + vol.Spec.SnapName

	ZFSVolArg = append(ZFSVolArg, ZFSCloneArg)

	if vol.Spec.VolumeType == VolTypeDataset {
		if len(vol.Spec.Capacity) != 0 {
			quotaProperty := quotaProperty(vol.Spec.QuotaType) + "=" + vol.Spec.Capacity
			ZFSVolArg = append(ZFSVolArg, "-o", quotaProperty)
		}
		if len(vol.Spec.RecordSize) != 0 {
			recordsizeProperty := "recordsize=" + vol.Spec.RecordSize
			ZFSVolArg = append(ZFSVolArg, "-o", recordsizeProperty)
		}
		if len(vol.Spec.ATime) != 0 {
			atimeProperty := "atime=" + vol.Spec.ATime
			ZFSVolArg = append(ZFSVolArg, "-o", atimeProperty)
		}
		if vol.Spec.ThinProvision == "no" {
			ZFSVolArg = append(ZFSVolArg, "-o", reservationProperty(vol.Spec.QuotaType, vol.Spec.Capacity))
		}
		ZFSVolArg = append(ZFSVolArg, "-o", "mountpoint=legacy")
	}

	if len(vol.Spec.Dedup) != 0 {
		dedupProperty := "dedup=" + vol.Spec.Dedup
		ZFSVolArg = append(ZFSVolArg, "-o", dedupProperty)
	}
	if len(vol.Spec.Compression) != 0 {
		compressionProperty := "compression=" + vol.Spec.Compression
		ZFSVolArg = append(ZFSVolArg, "-o", compressionProperty)
	}
	if len(vol.Spec.LogBias) != 0 {
		logbiasProperty := "logbias=" + vol.Spec.LogBias
		ZFSVolArg = append(ZFSVolArg, "-o", logbiasProperty)
	}
	for name, value := range vol.Spec.UserProperties {
		ZFSVolArg = append(ZFSVolArg, "-o", fmt.Sprintf("%s=%s", name, value))
	}
	// Note: Encryption parameters (encryption, keylocation, keyformat) are NOT set when cloning.
	// ZFS clones automatically inherit encryption settings from the parent snapshot.
	// The encryption property is read-only on clones and attempting to set it will fail with
	// "encryption is readonly" error. This is expected ZFS behavior.
	ZFSVolArg = append(ZFSVolArg, snapshot, volume)
	return ZFSVolArg
}

// buildZFSSnapCreateArgs returns zfs create command for zfs snapshot
// zfs snapshot <poolname>/<volname>@<snapname>
func buildZFSSnapCreateArgs(snap *apis.ZFSSnapshot) []string {
	var ZFSSnapArg []string

	volname := snap.Labels[ZFSVolKey]
	snapDataset := snap.Spec.PoolName + "/" + volname + "@" + snap.Name

	ZFSSnapArg = append(ZFSSnapArg, ZFSSnapshotArg)

	for name, value := range snap.Spec.UserProperties {
		ZFSSnapArg = append(ZFSSnapArg, "-o", fmt.Sprintf("%s=%s", name, value))
	}

	ZFSSnapArg = append(ZFSSnapArg, snapDataset)

	return ZFSSnapArg
}

// buildZFSSnapDestroyArgs returns zfs destroy command for zfs snapshot
// zfs destroy <poolname>/<volname>@<snapname>
func buildZFSSnapDestroyArgs(snap *apis.ZFSSnapshot) []string {
	var ZFSSnapArg []string

	volname := snap.Labels[ZFSVolKey]
	snapDataset := snap.Spec.PoolName + "/" + volname + "@" + snap.Name

	ZFSSnapArg = append(ZFSSnapArg, ZFSDestroyArg, snapDataset)

	return ZFSSnapArg
}

// buildDatasetCreateArgs returns zfs create command for dataset along with attributes as a string array
func buildDatasetCreateArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSCreateArg)

	if len(vol.Spec.Capacity) != 0 {
		quotaProperty := quotaProperty(vol.Spec.QuotaType) + "=" + vol.Spec.Capacity
		ZFSVolArg = append(ZFSVolArg, "-o", quotaProperty)
	}
	if len(vol.Spec.RecordSize) != 0 {
		recordsizeProperty := "recordsize=" + vol.Spec.RecordSize
		ZFSVolArg = append(ZFSVolArg, "-o", recordsizeProperty)
	}
	if len(vol.Spec.ATime) != 0 {
		atimeProperty := "atime=" + vol.Spec.ATime
		ZFSVolArg = append(ZFSVolArg, "-o", atimeProperty)
	}
	if vol.Spec.ThinProvision == "no" {
		ZFSVolArg = append(ZFSVolArg, "-o", reservationProperty(vol.Spec.QuotaType, vol.Spec.Capacity))
	}
	if len(vol.Spec.Dedup) != 0 {
		dedupProperty := "dedup=" + vol.Spec.Dedup
		ZFSVolArg = append(ZFSVolArg, "-o", dedupProperty)
	}
	if len(vol.Spec.Compression) != 0 {
		compressionProperty := "compression=" + vol.Spec.Compression
		ZFSVolArg = append(ZFSVolArg, "-o", compressionProperty)
	}
	if len(vol.Spec.LogBias) != 0 {
		logbiasProperty := "logbias=" + vol.Spec.LogBias
		ZFSVolArg = append(ZFSVolArg, "-o", logbiasProperty)
	}
	if len(vol.Spec.Encryption) != 0 {
		encryptionProperty := "encryption=" + vol.Spec.Encryption
		ZFSVolArg = append(ZFSVolArg, "-o", encryptionProperty)
	}
	// a managed key is piped to zfs create on stdin
	if UsesManagedKey(vol) {
		ZFSVolArg = append(ZFSVolArg, "-o", "keylocation=prompt")
	} else if len(vol.Spec.KeyLocation) != 0 {
		keyLocation := "keylocation=" + vol.Spec.KeyLocation
		ZFSVolArg = append(ZFSVolArg, "-o", keyLocation)
	}
	if len(vol.Spec.KeyFormat) != 0 {
		keyFormat := "keyformat=" + vol.Spec.KeyFormat
		ZFSVolArg = append(ZFSVolArg, "-o", keyFormat)
	}
	for name, value := range vol.Spec.UserProperties {
		ZFSVolArg = append(ZFSVolArg, "-o", fmt.Sprintf("%s=%s", name, value))
	}

	// set the mount path to none, by default zfs mounts it to the default dataset path
	ZFSVolArg = append(ZFSVolArg, "-o", "mountpoint=legacy", volume)

	return ZFSVolArg
}

// buildVolumeSetArgs returns volume set command along with attributes as a string array
// TODO(pawan) need to find a way to identify which property has changed
func buildVolumeSetArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSSetArg)

	if vol.Spec.VolumeType == VolTypeDataset &&
		len(vol.Spec.RecordSize) != 0 {
		recordsizeProperty := "recordsize=" + vol.Spec.RecordSize
		ZFSVolArg = append(ZFSVolArg, recordsizeProperty)
	}

	if vol.Spec.VolumeType == VolTypeDataset &&
		len(vol.Spec.ATime) != 0 {
		atimeProperty := "atime=" + vol.Spec.ATime
		ZFSVolArg = append(ZFSVolArg, atimeProperty)
	}

	if len(vol.Spec.Dedup) != 0 {
		dedupProperty := "dedup=" + vol.Spec.Dedup
		ZFSVolArg = append(ZFSVolArg, dedupProperty)
	}
	if len(vol.Spec.Compression) != 0 {
		compressionProperty := "compression=" + vol.Spec.Compression
		ZFSVolArg = append(ZFSVolArg, compressionProperty)
	}
	if len(vol.Spec.LogBias) != 0 {
		logbiasProperty := "logbias=" + vol.Spec.LogBias
		ZFSVolArg = append(ZFSVolArg, logbiasProperty)
	}
	for name, value := range vol.Spec.UserProperties {
		ZFSVolArg = append(ZFSVolArg, fmt.Sprintf("%s=%s", name, value))
	}

	ZFSVolArg = append(ZFSVolArg, volume)

	return ZFSVolArg
}

// buildVolumeResizeArgs returns volume set command for resizing the zfs volume
func buildVolumeResizeArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSSetArg)

	if vol.Spec.VolumeType == VolTypeDataset {
		quotaProperty := quotaProperty(vol.Spec.QuotaType) + "=" + vol.Spec.Capacity
		ZFSVolArg = append(ZFSVolArg, quotaProperty)
	} else {
		volsizeProperty := "volsize=" + vol.Spec.Capacity
		ZFSVolArg = append(ZFSVolArg, volsizeProperty)
	}

	if vol.Spec.ThinProvision == "no" {
		ZFSVolArg = append(ZFSVolArg, reservationProperty(vol.Spec.QuotaType, vol.Spec.Capacity))
	}

	ZFSVolArg = append(ZFSVolArg, volume)

	return ZFSVolArg
}

// buildVolumeBackupArgs returns the argv vectors for the `zfs send` and `nc`
// processes of the backup pipeline, connected via runPipe.
func buildVolumeBackupArgs(bkp *apis.ZFSBackup, vol *apis.ZFSVolume) (sendArgs []string, ncArgs []string, err error) {
	backupDest := bkp.Spec.BackupDest

	bkpAddr := strings.Split(backupDest, ":")
	if len(bkpAddr) != 2 {
		return nil, nil, fmt.Errorf("zfs: invalid backup server address %s", backupDest)
	}

	curSnap := vol.Spec.PoolName + "/" + vol.Name + "@" + bkp.Spec.SnapName

	sendArgs = []string{ZFSSendArg}
	if len(bkp.Spec.PrevSnapName) > 0 {
		prevSnap := vol.Spec.PoolName + "/" + vol.Name + "@" + bkp.Spec.PrevSnapName
		// do incremental send
		sendArgs = append(sendArgs, "-i", prevSnap, curSnap)
	} else {
		sendArgs = append(sendArgs, curSnap)
	}

	ncArgs = []string{"-w", "3", bkpAddr[0], bkpAddr[1]}

	return sendArgs, ncArgs, nil
}

// buildVolumeRestoreArgs returns the argv vectors for the `nc` and `zfs recv`
// processes of the restore pipeline, connected via runPipe. Each
// `-o property=value` pair is two separate argv elements.
func buildVolumeRestoreArgs(rstr *apis.ZFSRestore) (ncArgs []string, recvArgs []string, err error) {
	restoreSrc := rstr.Spec.RestoreSrc

	volume := rstr.VolSpec.PoolName + "/" + rstr.Spec.VolumeName

	rstrAddr := strings.Split(restoreSrc, ":")
	if len(rstrAddr) != 2 {
		return nil, nil, fmt.Errorf("zfs: invalid restore server address %s", restoreSrc)
	}

	ncArgs = []string{"-w", "3", rstrAddr[0], rstrAddr[1]}

	recvArgs = []string{ZFSRecvArg}

	if rstr.VolSpec.VolumeType == VolTypeDataset {
		if len(rstr.VolSpec.Capacity) != 0 {
			recvArgs = append(recvArgs, "-o", quotaProperty(rstr.VolSpec.QuotaType)+"="+rstr.VolSpec.Capacity)
		}
		if len(rstr.VolSpec.RecordSize) != 0 {
			recvArgs = append(recvArgs, "-o", "recordsize="+rstr.VolSpec.RecordSize)
		}
		if len(rstr.VolSpec.ATime) != 0 {
			recvArgs = append(recvArgs, "-o", "atime="+rstr.VolSpec.ATime)
		}
		if rstr.VolSpec.ThinProvision == "no" {
			recvArgs = append(recvArgs, "-o", reservationProperty(rstr.VolSpec.QuotaType, rstr.VolSpec.Capacity))
		}
		recvArgs = append(recvArgs, "-o", "mountpoint=legacy")
	}

	if len(rstr.VolSpec.Dedup) != 0 {
		recvArgs = append(recvArgs, "-o", "dedup="+rstr.VolSpec.Dedup)
	}
	if len(rstr.VolSpec.Compression) != 0 {
		recvArgs = append(recvArgs, "-o", "compression="+rstr.VolSpec.Compression)
	}
	if len(rstr.VolSpec.LogBias) != 0 {
		recvArgs = append(recvArgs, "-o", "logbias="+rstr.VolSpec.LogBias)
	}
	if len(rstr.VolSpec.Encryption) != 0 {
		recvArgs = append(recvArgs, "-o", "encryption="+rstr.VolSpec.Encryption)
	}
	if len(rstr.VolSpec.KeyLocation) != 0 {
		recvArgs = append(recvArgs, "-o", "keylocation="+rstr.VolSpec.KeyLocation)
	}
	if len(rstr.VolSpec.KeyFormat) != 0 {
		recvArgs = append(recvArgs, "-o", "keyformat="+rstr.VolSpec.KeyFormat)
	}

	recvArgs = append(recvArgs, "-F", volume)

	return ncArgs, recvArgs, nil
}

// buildVolumeDestroyArgs returns volume destroy command along with attributes as a string array
func buildVolumeDestroyArgs(vol *apis.ZFSVolume) []string {
	var ZFSVolArg []string

	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSDestroyArg, "-r", volume)

	return ZFSVolArg
}

func getVolume(volume string) error {
	var ZFSVolArg []string

	ZFSVolArg = append(ZFSVolArg, ZFSListArg, volume)

	cmd := exec.Command(ZFSVolCmd, ZFSVolArg...)
	out, err := runCmd(cmd, volume)
	return NewZFSError("zfs list", volume, err, out)
}

// CreateVolume creates the zvol/dataset as per
// info provided in ZFSVolume object
func CreateVolume(vol *apis.ZFSVolume) error {
	volume := vol.Spec.PoolName + "/" + vol.Name

	if err := getVolume(volume); err != nil {
		var args []string
		if vol.Spec.VolumeType == VolTypeDataset {
			args = buildDatasetCreateArgs(vol)
		} else {
			args = buildZvolCreateArgs(vol)
		}
		cmd := exec.Command(ZFSVolCmd, args...)

		// the key is fed on stdin, never written to the CR or the node disk
		if UsesManagedKey(vol) {
			if kerr := checkManagedKeySpec(vol); kerr != nil {
				klog.Errorf("zfs: could not create volume %v error: %s", volume, kerr)
				return kerr
			}
			// auto mode: the node creates the key right before the dataset
			if kerr := EnsureAutoKeySecret(vol); kerr != nil {
				klog.Errorf("zfs: could not create the encryption key secret for %v error: %s", volume, kerr)
				return kerr
			}
			ctx, cancel := apiContext()
			key, kerr := FetchEncryptionKey(ctx, vol)
			cancel()
			if kerr != nil {
				klog.Errorf("zfs: could not resolve encryption key for %v error: %s", volume, kerr)
				discardAutoKeySecret(vol, volume)
				return kerr
			}
			cmd.Stdin = strings.NewReader(key + "\n")
		}

		out, err := runCmd(cmd, volume)

		if err != nil {
			zerr := NewZFSError("zfs create", volume, err, out)
			klog.Errorf("zfs: could not create volume %v cmd %v error: %s", volume, args, zerr)
			discardAutoKeySecret(vol, volume)
			return zerr
		}
		klog.Infof("created volume %s", volume)
	} else {
		klog.Infof("using existing volume %v", volume)
	}

	return nil
}

// discardAutoKeySecret deletes the generated key of a volume whose dataset could
// not be created: its ZFSVolume has no finalizer, so the destroy path never runs.
// The key is kept unless its pool can be listed and the dataset is not in it,
// and unless the ZFSVolume was replaced: after a timeout, the controller deletes
// it and the retry, maybe on another node, reuses the same key.
func discardAutoKeySecret(vol *apis.ZFSVolume, volume string) {
	if !ownsAutoKeySecret(vol) {
		return
	}
	current, err := GetZFSVolume(vol.Name)
	if err != nil {
		klog.Warningf("zfs: keeping the encryption key secret of %v after a failed creation, "+
			"cannot read its ZFSVolume, a retry may use the key: %s", volume, err)
		return
	}
	if current.UID != vol.UID {
		klog.Warningf("zfs: keeping the encryption key secret of %v after a failed creation, "+
			"its ZFSVolume was replaced by a retry, which may use the key", volume)
		return
	}
	// the pool, not the parent: the parent may be the reason of the failure
	pool := strings.SplitN(vol.Spec.PoolName, "/", 2)[0]
	missing, err := datasetMissing(pool, volume)
	if err != nil {
		klog.Warningf("zfs: keeping the encryption key secret of %v after a failed creation, cannot confirm that its dataset does not exist: %s", volume, err)
		return
	}
	if !missing {
		return
	}
	if err := deleteAutoKeySecret(vol); err != nil {
		klog.Errorf("zfs: could not delete the encryption key secret of %v after a failed creation, error: %s", volume, err)
	}
}

// CreateClone creates clone for the zvol/dataset as per
// info provided in ZFSVolume object
func CreateClone(vol *apis.ZFSVolume) error {
	volume := vol.Spec.PoolName + "/" + vol.Name

	if srcVol, ok := vol.Labels[ZFSSrcVolKey]; ok {
		// datasource is volume, create the snapshot first
		snap := &apis.ZFSSnapshot{}
		snap.Name = vol.Name // use volname as snapname
		snap.Spec = vol.Spec
		// add src vol name
		snap.Labels = map[string]string{ZFSVolKey: srcVol}

		klog.Infof("creating snapshot %s@%s for the clone %s", srcVol, snap.Name, volume)

		err := CreateSnapshot(snap)

		if err != nil {
			klog.Errorf(
				"zfs: could not create snapshot for the clone vol %s snap %s err %v", volume, snap.Name, err,
			)
			return err
		}
	}

	if err := getVolume(volume); err != nil {
		args := buildCloneCreateArgs(vol)
		cmd := exec.Command(ZFSVolCmd, args...)
		out, err := runCmd(cmd, volume)

		if err != nil {
			zerr := NewZFSError("zfs clone", volume, err, out)
			klog.Errorf("zfs: could not clone volume %v cmd %v error: %s", volume, args, zerr)
			return zerr
		}
		klog.Infof("created clone %s", volume)
	} else {
		klog.Infof("using existing clone volume %v", volume)
	}

	if vol.Spec.FsType == fsTypeXFS {
		device := ZFSDevPath + volume
		return xfs.GenerateUUID(device)
	}
	if vol.Spec.FsType == fsTypeBtrfs {
		device := ZFSDevPath + volume
		return btrfs.GenerateUUID(device)
	}
	return nil
}

// SetDatasetMountProp sets mountpoint for the volume
func SetDatasetMountProp(volume string, mountpath string) error {
	var ZFSVolArg []string

	mountProperty := "mountpoint=" + mountpath
	ZFSVolArg = append(ZFSVolArg, ZFSSetArg, mountProperty, volume)

	cmd := exec.Command(ZFSVolCmd, ZFSVolArg...)
	out, err := runCmd(cmd, volume)
	if err != nil {
		zerr := NewZFSError("zfs set mountpoint", volume, err, out)
		klog.Errorf("zfs: could not set mountpoint on dataset %v cmd %v error: %s",
			volume, ZFSVolArg, zerr)
		return zerr
	}
	return nil
}

// MountZFSDataset mounts the dataset to the given mountpoint
func MountZFSDataset(vol *apis.ZFSVolume, mountpath string) error {
	volume := vol.Spec.PoolName + "/" + vol.Name

	// set the mountpoint to the path where this volume should be mounted
	err := SetDatasetMountProp(volume, mountpath)
	if err != nil {
		return err
	}

	/*
	 * see if we should attempt to mount the dataset.
	 * Setting the mountpoint is sufficient to mount the zfs dataset,
	 * but if dataset has been unmounted, then setting the mountpoint
	 * is not sufficient, we have to mount the dataset explicitly
	 */
	mounted, err := GetVolumeProperty(vol, "mounted")
	if err != nil {
		return err
	}

	if mounted == "no" {
		var MountVolArg []string
		MountVolArg = append(MountVolArg, "mount", volume)
		cmd := exec.Command(ZFSVolCmd, MountVolArg...)
		out, err := runCmd(cmd, volume)
		if err != nil {
			zerr := NewZFSError("zfs mount", volume, err, out)
			klog.Errorf("zfs: could not mount the dataset %v cmd %v error: %s",
				volume, MountVolArg, zerr)
			return zerr
		}
	}

	return nil
}

// SetDatasetLegacyMount sets the dataset mountpoint to legacy if not set
func SetDatasetLegacyMount(vol *apis.ZFSVolume) error {
	if vol.Spec.VolumeType != VolTypeDataset {
		return nil
	}

	prop, err := GetVolumeProperty(vol, "mountpoint")
	if err != nil {
		return err
	}

	if prop != "legacy" {
		// set the mountpoint to legacy
		volume := vol.Spec.PoolName + "/" + vol.Name
		err = SetDatasetMountProp(volume, "legacy")
	}

	return err
}

// GetVolumeProperty gets zfs properties for the volume
func GetVolumeProperty(vol *apis.ZFSVolume, prop string) (string, error) {
	var ZFSVolArg []string
	volume := vol.Spec.PoolName + "/" + vol.Name

	ZFSVolArg = append(ZFSVolArg, ZFSGetArg, "-pH", "-o", "value", prop, volume)

	cmd := exec.Command(ZFSVolCmd, ZFSVolArg...)
	out, err := runCmd(cmd, volume)
	if err != nil {
		zerr := NewZFSError(fmt.Sprintf("zfs get %s", prop), volume, err, out)
		klog.Errorf("zfs: could not get %s on dataset %v cmd %v error: %s",
			prop, volume, ZFSVolArg, zerr)
		return "", zerr
	}
	val := out[:len(out)-1]
	return string(val), nil
}

// SetVolumeProp sets the volume property
func SetVolumeProp(vol *apis.ZFSVolume) error {
	var err error
	volume := vol.Spec.PoolName + "/" + vol.Name

	if len(vol.Spec.Compression) == 0 &&
		len(vol.Spec.Dedup) == 0 &&
		len(vol.Spec.LogBias) == 0 &&
		len(vol.Spec.UserProperties) == 0 &&
		(vol.Spec.VolumeType != VolTypeDataset ||
			(len(vol.Spec.RecordSize) == 0 &&
				len(vol.Spec.ATime) == 0)) {
		//nothing to set, just return
		return nil
	}
	/* Case: Restart =>
	 * In this case we get the add event but here we don't know which
	 * property has changed when we were down, so firing the zfs set
	 * command with the all property present on the ZFSVolume.

	 * Case: Property Change =>
	 * TODO(pawan) When we get the update event, we make sure at least
	 * one property has changed before adding it to the event queue for
	 * handling. At this stage, since we haven't stored the
	 * ZFSVolume object as it will be too heavy, we are firing the set
	 * command with the all property preset in the ZFSVolume object since
	 * it is guaranteed that at least one property has changed.
	 */

	args := buildVolumeSetArgs(vol)
	cmd := exec.Command(ZFSVolCmd, args...)
	out, err := runCmd(cmd, volume)

	if err != nil {
		zerr := NewZFSError("zfs set", volume, err, out)
		klog.Errorf("zfs: could not set property on volume %v cmd %v error: %s", volume, args, zerr)
		return zerr
	}
	klog.Infof("property set on volume %s", volume)

	return nil
}

// DestroyVolume deletes the zfs volume
func DestroyVolume(vol *apis.ZFSVolume) error {
	volume := vol.Spec.PoolName + "/" + vol.Name
	parentDataset := vol.Spec.PoolName

	// check if parent dataset is present or not before attempting to delete the volume
	if err := getVolume(parentDataset); err != nil {
		klog.Errorf(
			"destroy: parent dataset %v is not present, error: %s", parentDataset, err.Error(),
		)
		return err
	}

	if err := getVolume(volume); err != nil {
		klog.Errorf(
			"destroy: volume %v is not present, error: %s", volume, err.Error(),
		)
		return nil
	}

	args := buildVolumeDestroyArgs(vol)
	cmd := exec.Command(ZFSVolCmd, args...)
	out, err := runCmd(cmd, volume)

	if err != nil {
		zerr := NewZFSError("zfs destroy", volume, err, out)
		klog.Errorf("zfs: could not destroy volume %v cmd %v error: %s", volume, args, zerr)
		return zerr
	}

	if srcVol, ok := vol.Labels[ZFSSrcVolKey]; ok {
		// datasource is volume, delete the dependent snapshot
		snap := &apis.ZFSSnapshot{}
		snap.Name = vol.Name // snapname is same as volname
		snap.Spec = vol.Spec
		// add src vol name
		snap.Labels = map[string]string{ZFSVolKey: srcVol}

		klog.Infof("destroying snapshot %s@%s for the clone %s", srcVol, snap.Name, volume)

		err := DestroySnapshot(snap)

		if err != nil {
			// no need to reconcile as volume has already been deleted
			klog.Errorf(
				"zfs: could not destroy snapshot for the clone vol %s snap %s err %v", volume, snap.Name, err,
			)
		}
	}

	klog.Infof("destroyed volume %s", volume)

	return nil
}

// CreateSnapshot creates the zfs volume snapshot
func CreateSnapshot(snap *apis.ZFSSnapshot) error {

	volume := snap.Labels[ZFSVolKey]
	snapDataset := snap.Spec.PoolName + "/" + volume + "@" + snap.Name

	if err := getVolume(snapDataset); err == nil {
		klog.Infof("snapshot already there %s", snapDataset)
		// snapshot already there just return
		return nil
	}

	args := buildZFSSnapCreateArgs(snap)
	cmd := exec.Command(ZFSVolCmd, args...)
	out, err := runCmd(cmd, snapDataset)

	if err != nil {
		zerr := NewZFSError("zfs snapshot", snapDataset, err, out)
		klog.Errorf("zfs: could not create snapshot %v@%v cmd %v error: %s", volume, snap.Name, args, zerr)
		return zerr
	}
	klog.Infof("created snapshot %s@%s", volume, snap.Name)
	return nil
}

// DestroySnapshot deletes the zfs volume snapshot
func DestroySnapshot(snap *apis.ZFSSnapshot) error {

	volume := snap.Labels[ZFSVolKey]
	snapDataset := snap.Spec.PoolName + "/" + volume + "@" + snap.Name

	parentDataset := snap.Spec.PoolName

	// check if parent dataset is present or not before attempting to delete the snapshot
	if err := getVolume(parentDataset); err != nil {
		klog.Errorf(
			"destroy: snapshot's(%v) parent dataset %v is not present, error: %s",
			snapDataset, parentDataset, err.Error(),
		)
		return err
	}

	if err := getVolume(snapDataset); err != nil {
		klog.Errorf(
			"destroy: snapshot %v is not present, error: %s", volume, err.Error(),
		)
		return nil
	}

	args := buildZFSSnapDestroyArgs(snap)
	cmd := exec.Command(ZFSVolCmd, args...)
	out, err := runCmd(cmd, snapDataset)

	if err != nil {
		zerr := NewZFSError("zfs destroy snapshot", snapDataset, err, out)
		klog.Errorf("zfs: could not destroy snapshot %v@%v cmd %v error: %s", volume, snap.Name, args, zerr)
		return zerr
	}
	klog.Infof("deleted snapshot %s@%s", volume, snap.Name)
	return nil
}

// GetVolumeDevPath returns devpath for the given volume
func GetVolumeDevPath(vol *apis.ZFSVolume) (string, error) {
	volume := vol.Spec.PoolName + "/" + vol.Name
	if vol.Spec.VolumeType == VolTypeDataset {
		return volume, nil
	}

	devicePath := ZFSDevPath + volume

	// evaluate the symlink to get the dev path for zvol
	dev, err := filepath.EvalSymlinks(devicePath)
	if err != nil {
		return "", err
	}

	return dev, nil
}

// ResizeZFSVolume resize volume
func ResizeZFSVolume(vol *apis.ZFSVolume, mountpath string, resizefs bool) error {
	oldReservation, err := GetVolumeProperty(vol, reservationPropertyName(vol.Spec.QuotaType))
	if err != nil {
		return err
	}

	volume := vol.Spec.PoolName + "/" + vol.Name
	args := buildVolumeResizeArgs(vol)
	cmd := exec.Command(ZFSVolCmd, args...)

	out, err := runCmd(cmd, volume)
	if err != nil {
		zerr := NewZFSError("zfs set quota", volume, err, out)
		klog.Errorf("zfs: could not resize the volume %v cmd %v error: %s", volume, args, zerr)
		klog.Infof("zfs: reverting the volume quota to %s", oldReservation)

		revertedVol := vol.DeepCopy()
		revertedVol.Spec.Capacity = oldReservation
		args := buildVolumeResizeArgs(revertedVol)
		cmd := exec.Command(ZFSVolCmd, args...)
		if out, rerr := runCmd(cmd, volume); rerr != nil {
			rzerr := NewZFSError("zfs set quota (revert)", volume, rerr, out)
			klog.Errorf("zfs: could not revert the volume %v quota cmd %v error: %s", volume, args, rzerr)
		}

		return zerr
	}

	if resizefs {
		// resize the filesystem so that applications can use the expanded space
		err = handleVolResize(vol, mountpath)
	}

	return err
}

// CreateBackup creates the backup
func CreateBackup(bkp *apis.ZFSBackup) error {
	vol, err := GetZFSVolume(bkp.Spec.VolumeName)
	if err != nil {
		return err
	}

	volume := vol.Spec.PoolName + "/" + vol.Name

	/* create the snapshot for the backup */
	snap := &apis.ZFSSnapshot{}
	snap.Name = bkp.Spec.SnapName
	snap.Spec.PoolName = vol.Spec.PoolName
	snap.Labels = map[string]string{ZFSVolKey: vol.Name}

	err = CreateSnapshot(snap)

	if err != nil {
		klog.Errorf(
			"zfs: could not create snapshot for the backup vol %s snap %s err %v", volume, snap.Name, err,
		)
		return err
	}

	sendArgs, ncArgs, err := buildVolumeBackupArgs(bkp, vol)
	if err != nil {
		return err
	}
	// zfs send ... | nc <host> <port>
	sendCmd := exec.Command(ZFSVolCmd, sendArgs...)
	ncCmd := exec.Command(NetCatCmd, ncArgs...)
	out, err := runPipe(sendCmd, ncCmd, volume)

	if err != nil {
		zerr := NewZFSError("zfs send (backup)", volume, err, out)
		klog.Errorf("zfs: could not backup the volume %v cmd %v | %v error: %s", volume, sendCmd.Args, ncCmd.Args, zerr)
		return zerr
	}

	return nil
}

// DestoryBackup deletes the snapshot created
func DestoryBackup(bkp *apis.ZFSBackup) error {
	vol, err := GetZFSVolume(bkp.Spec.VolumeName)
	if err != nil {
		if k8serrors.IsNotFound(err) {
			// Volume has been deleted, return
			return nil
		}
		return err
	}

	volume := vol.Spec.PoolName + "/" + vol.Name

	/* create the snapshot for the backup */
	snap := &apis.ZFSSnapshot{}
	snap.Name = bkp.Spec.SnapName
	snap.Spec.PoolName = vol.Spec.PoolName
	snap.Labels = map[string]string{ZFSVolKey: vol.Name}

	err = DestroySnapshot(snap)

	if err != nil {
		klog.Errorf(
			"zfs: could not destroy snapshot for the backup vol %s snap %s err %v", volume, snap.Name, err,
		)
	}
	return err
}

// getDevice waits for the device to be created and returns the devpath
func getDevice(volume string) (string, error) {
	device := ZFSDevPath + volume
	// device should be created within 5 seconds
	timeout := time.After(5 * time.Second)
	for {
		select {
		case <-timeout:
			return "", fmt.Errorf("zfs: not able to get the device: %s", device)
		default:
			if _, err := os.Stat(device); err == nil {
				return device, nil
			}
		}
		time.Sleep(1 * time.Second)
	}
}

// CreateRestore creates the restore
func CreateRestore(rstr *apis.ZFSRestore) error {
	if len(rstr.VolSpec.PoolName) == 0 {
		// for backward compatibility, older version of
		// velero will not add spec in the ZFSRestore Object
		// query it here and fill that information
		vol, err := GetZFSVolume(rstr.Spec.VolumeName)
		if err != nil {
			return err
		}
		rstr.VolSpec = vol.Spec
	}
	ncArgs, recvArgs, err := buildVolumeRestoreArgs(rstr)
	if err != nil {
		return err
	}

	volume := rstr.VolSpec.PoolName + "/" + rstr.Spec.VolumeName

	// nc <host> <port> | zfs recv ...
	ncCmd := exec.Command(NetCatCmd, ncArgs...)
	recvCmd := exec.Command(ZFSVolCmd, recvArgs...)
	out, err := runPipe(ncCmd, recvCmd, volume)

	if err != nil {
		zerr := NewZFSError("zfs recv (restore)", volume, err, out)
		klog.Errorf("zfs: could not restore the volume %v cmd %v | %v error: %s", volume, ncCmd.Args, recvCmd.Args, zerr)
		return zerr
	}

	/*
	 * need to generate a new uuid for zfs and btrfs volumes
	 * so that we can mount it.
	 */
	if rstr.VolSpec.FsType == fsTypeXFS {
		device, err := getDevice(volume)
		if err != nil {
			return err
		}
		return xfs.GenerateUUID(device)
	}
	if rstr.VolSpec.FsType == fsTypeBtrfs {
		device, err := getDevice(volume)
		if err != nil {
			return err
		}
		return btrfs.GenerateUUID(device)
	}

	return nil
}

// ListZFSPool invokes `zfs list` to list all the available
// pools in the node.
func ListZFSPool() ([]apis.Pool, error) {
	args := []string{
		ZFSListArg, "-d", "1", "-s", "name",
		"-o", "name,guid,available,used",
		"-H", "-p",
	}
	cmd := exec.Command(ZFSVolCmd, args...)
	output, err := runCmd(cmd, "")
	if err != nil {
		zerr := NewZFSError("zfs list (pools)", "", err, output)
		klog.Errorf("zfs: could not list zpool cmd %v: %s", args, zerr)
		return nil, zerr
	}
	return decodeListOutput(output)
}

// The `zfs list` command will list down all the resources including
// pools and volumes and as the pool names cannot have "/" in the name
// the function below filters out the pools. Sample output of command:
// $ zfs list -s name -o name,guid,available -H -p
// zfspv-pool	4734063099997348493	103498467328
// zfspv-pool/pvc-be02d230-3738-4de9-8968-70f5d10d86dd	3380225606535803752	4294942720
func decodeListOutput(raw []byte) ([]apis.Pool, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	pools := []apis.Pool{}
	for scanner.Scan() {
		items := strings.Split(strings.TrimSpace(scanner.Text()), "\t")
		if !strings.Contains(items[0], "/") {
			var pool apis.Pool
			pool.Name = items[0]
			pool.UUID = items[1]
			sizeBytes, err := strconv.ParseInt(items[2],
				10, 64)
			if err != nil {
				err = fmt.Errorf("cannot get free size for pool %v: %v", pool.Name, err)
				return pools, err
			}
			pool.Free = *resource.NewQuantity(sizeBytes, resource.BinarySI)
			usedBytes, err := strconv.ParseInt(items[3],
				10, 64)
			if err != nil {
				err = fmt.Errorf("cannot get free size for pool %v: %v", pool.Name, err)
				return pools, err
			}
			pool.Used = *resource.NewQuantity(usedBytes, resource.BinarySI)
			pools = append(pools, pool)
		}
	}
	return pools, nil
}

// reservationProperty returns the reservation property based on the quota type.
func reservationProperty(quotaType, capacity string) string {
	return reservationPropertyName(quotaType) + "=" + capacity
}

// The quota types of a volume, which are also the names of their zfs properties.
const (
	quotaTypeQuota    = "quota"
	quotaTypeRefquota = "refquota"
)

// reservationPropertyName returns the reservation property name based on the quota type.
func reservationPropertyName(quotaType string) string {
	validQuotaType := quotaProperty(quotaType)

	reservationProperties := map[string]string{
		quotaTypeQuota:    "reservation",
		quotaTypeRefquota: "refreservation",
	}

	// Return the mapped property or default to "reservation"
	return reservationProperties[validQuotaType]
}

// quotaProperty ensures backwards compatibility for the quota property.
func quotaProperty(quotaType string) string {
	switch quotaType {
	case quotaTypeRefquota:
		return quotaTypeRefquota
	default:
		return quotaTypeQuota
	}
}
