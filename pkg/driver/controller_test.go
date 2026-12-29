/*
Copyright 2020 The OpenEBS Authors.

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

package driver

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	zfsapi "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
	"github.com/openebs/zfs-localpv/v2/pkg/zfs"
)

func TestRoundOff(t *testing.T) {

	tests := map[string]struct {
		input    int64
		expected int64
	}{
		"Minimum allocatable is 1Mi": {input: 1, expected: Mi},
		"roundOff to same Mi size":   {input: Mi, expected: Mi},
		"roundOff to nearest Mi":     {input: Mi + 1, expected: Mi * 2},
		"roundOff to same Gi size":   {input: Gi, expected: Gi},
		"roundOff to nearest Gi":     {input: Gi + 1, expected: Gi * 2},
		"roundOff MB size":           {input: 5 * MB, expected: 5 * Mi},
		"roundOff GB size":           {input: 5 * GB, expected: 5 * Gi},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, getRoundedCapacity(test.input))
		})
	}
}

func TestVerifyExpandCapacity(t *testing.T) {
	pools := []zfsapi.Pool{
		{Name: "zpool", Free: *resource.NewQuantity(10*Gi, resource.BinarySI)},
		{Name: "other", Free: *resource.NewQuantity(100*Gi, resource.BinarySI)},
	}
	newVol := func(pool, vtype, thin string) *zfsapi.ZFSVolume {
		return &zfsapi.ZFSVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pvc-1"},
			Spec:       zfsapi.VolumeInfo{PoolName: pool, VolumeType: vtype, ThinProvision: thin},
		}
	}
	zvol, dataset := zfs.VolTypeZVol, zfs.VolTypeDataset

	tests := map[string]struct {
		vol        *zfsapi.ZFSVolume
		additional int64
		code       codes.Code
	}{
		"fits in the pool":                       {vol: newVol("zpool", zvol, "no"), additional: 5 * Gi, code: codes.OK},
		"exceeds the free capacity":              {vol: newVol("zpool", zvol, "no"), additional: 10*Gi + 1, code: codes.ResourceExhausted},
		"dataset below the pool":                 {vol: newVol("zpool/k8s", zvol, "no"), additional: 20 * Gi, code: codes.ResourceExhausted},
		"thick dataset is checked":               {vol: newVol("zpool", dataset, "no"), additional: 20 * Gi, code: codes.ResourceExhausted},
		"zvol with default thinprovision":        {vol: newVol("zpool", zvol, ""), additional: 20 * Gi, code: codes.ResourceExhausted},
		"dataset with default thinprovision":     {vol: newVol("zpool", dataset, ""), additional: 20 * Gi, code: codes.OK},
		"thin provisioned zvol is not checked":   {vol: newVol("zpool", zvol, "yes"), additional: 20 * Gi, code: codes.OK},
		"thin provisioned dataset isn't checked": {vol: newVol("zpool", dataset, "yes"), additional: 20 * Gi, code: codes.OK},
		"unknown pool is not checked":            {vol: newVol("missing", zvol, "no"), additional: 20 * Gi, code: codes.OK},
		"nothing additional is not checked":      {vol: newVol("zpool", zvol, "no"), additional: 0, code: codes.OK},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			err := verifyExpandCapacity(pools, test.vol, test.additional)
			assert.Equal(t, test.code, status.Code(err))
		})
	}
}

func TestPVCEncryptionSecretName(t *testing.T) {
	key := zfs.PVCEncryptionSecretAnnotation
	tests := map[string]struct {
		annotations map[string]string
		want        string
		wantErr     bool
	}{
		"no annotations":                {annotations: nil},
		"annotation not set":            {annotations: map[string]string{"other": "x"}},
		"annotation set":                {annotations: map[string]string{key: "db-key"}, want: "db-key"},
		"annotation set but empty":      {annotations: map[string]string{key: ""}, wantErr: true},
		"annotation set to whitespaces": {annotations: map[string]string{key: "  "}, wantErr: true},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := pvcEncryptionSecretName(test.annotations)
			if test.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestCloneKeyConflict(t *testing.T) {
	key := zfs.PVCEncryptionSecretAnnotation
	src := &zfsapi.EncryptionKeyReference{Name: "abc", Namespace: "apps"}
	tests := map[string]struct {
		src         *zfsapi.EncryptionKeyReference
		annotations map[string]string
		wantErr     bool
	}{
		"no annotation":                                        {src: src},
		"annotation naming the source's key":                   {src: src, annotations: map[string]string{key: "abc"}},
		"annotation naming another key":                        {src: src, annotations: map[string]string{key: "def"}, wantErr: true},
		"empty annotation":                                     {src: src, annotations: map[string]string{key: ""}, wantErr: true},
		"annotation on a clone of a non-per-volume-key source": {annotations: map[string]string{key: "abc"}, wantErr: true},
		"no annotation, source without per-volume key":         {},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			err := cloneKeyConflict(test.src, test.annotations, "apps")
			if test.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestCloneAutoKeyConflict(t *testing.T) {
	src := &zfsapi.EncryptionKeyReference{Name: "abc", Namespace: "apps"}
	assert.NoError(t, cloneAutoKeyConflict(src, true), "auto on a source with a per-volume key: shares it")
	assert.NoError(t, cloneAutoKeyConflict(nil, false), "no auto, source without key: unchanged")
	assert.NoError(t, cloneAutoKeyConflict(src, false))
	assert.Error(t, cloneAutoKeyConflict(nil, true), "auto on a source without per-volume key: refused")
}

func TestAutoCreateEncryptionKey(t *testing.T) {
	tests := map[string]struct {
		params  map[string]string
		want    bool
		wantErr bool
	}{
		"unset":          {params: map[string]string{}},
		"true":           {params: map[string]string{"autoCreateEncryptionKey": "true"}, want: true},
		"lower-case key": {params: map[string]string{"autocreateencryptionkey": "true"}, want: true},
		"false":          {params: map[string]string{"autoCreateEncryptionKey": "false"}},
		"not a boolean":  {params: map[string]string{"autoCreateEncryptionKey": "yes"}, wantErr: true},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := autoCreateEncryptionKey(test.params)
			if test.wantErr {
				assert.Equal(t, codes.InvalidArgument, status.Code(err))
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestGetPVC(t *testing.T) {
	const uid = "0f3a8c2e-6b1d-4e57-9a40-2d6c5b7e8f91"
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	cached := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "cached", Namespace: "apps", UID: uid}}
	assert.NoError(t, indexer.Add(cached))

	var fromAPI []string
	origLister, origAPI := pvcLister, getPVCFromAPI
	defer func() { pvcLister, getPVCFromAPI = origLister, origAPI }()
	pvcLister = corelisters.NewPersistentVolumeClaimLister(indexer)
	getPVCFromAPI = func(_ context.Context, namespace, name string) (*corev1.PersistentVolumeClaim, error) {
		fromAPI = append(fromAPI, namespace+"/"+name)
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}, nil
	}

	pvc, err := getPVC(context.Background(), "apps", "cached", "pvc-"+uid)
	assert.NoError(t, err)
	assert.Same(t, cached, pvc, "the cached PVC the volume is named after is read from the cache")
	assert.Empty(t, fromAPI)

	pvc, err = getPVC(context.Background(), "apps", "new", "pvc-"+uid)
	assert.NoError(t, err)
	assert.Equal(t, "new", pvc.Name)
	assert.Equal(t, []string{"apps/new"}, fromAPI, "a PVC missing from the cache is read from the API")

	fromAPI = nil
	pvc, err = getPVC(context.Background(), "apps", "cached", "pvc-7c1e9b54-3d2a-4f86-b0e7-5a9d8c6f4b23")
	assert.NoError(t, err)
	assert.NotSame(t, cached, pvc)
	assert.Equal(t, []string{"apps/cached"}, fromAPI,
		"a cached PVC with another UID, deleted and recreated, is read from the API")
}

func TestPVCMatchesVolume(t *testing.T) {
	const uid = "0f3a8c2e-6b1d-4e57-9a40-2d6c5b7e8f91"
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{UID: uid}}
	tests := map[string]struct {
		volName string
		want    bool
	}{
		"default name":          {"pvc-" + uid, true},
		"custom prefix":         {"my-vol-" + uid, true},
		"truncated uid":         {"pvc-0f3a8c2e6b1d", true},
		"full uid without dash": {"pvc-0f3a8c2e6b1d4e579a402d6c5b7e8f91", true},
		"other uid":             {"pvc-7c1e9b54-3d2a-4f86-b0e7-5a9d8c6f4b23", false},
		"other truncated uid":   {"pvc-7c1e9b543d2a", false},
		"not derived":           {"my-volume", false},
		"trailing dash":         {"pvc-", false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.want, pvcMatchesVolume(pvc, test.volName))
		})
	}
	assert.False(t, pvcMatchesVolume(&corev1.PersistentVolumeClaim{}, "pvc-"), "a PVC without UID")
}

func TestVolumeKeySource(t *testing.T) {
	const uid = "0f3a8c2e-6b1d-4e57-9a40-2d6c5b7e8f91"
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	assert.NoError(t, indexer.Add(&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "keyed", Namespace: "apps", UID: uid,
		Annotations: map[string]string{zfs.PVCEncryptionSecretAnnotation: "k1"}}}))
	assert.NoError(t, indexer.Add(&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "plain", Namespace: "apps", UID: uid}}))

	origLister, origValidate := pvcLister, validateEncryptionSecret
	defer func() { pvcLister, validateEncryptionSecret = origLister, origValidate }()
	pvcLister = corelisters.NewPersistentVolumeClaimLister(indexer)
	validateEncryptionSecret = func(_ context.Context, name, namespace string) error {
		if name != "k1" || namespace != "apps" {
			return errors.New("unexpected Secret")
		}
		return nil
	}

	origKeysNs := zfs.EncryptionKeysNamespace
	defer func() { zfs.EncryptionKeysNamespace = origKeysNs }()

	zfs.EncryptionKeysNamespace = zfs.DefaultEncryptionKeysNamespace
	auto := volumeKey{"zfs-enc-pvc-" + uid, zfs.DefaultEncryptionKeysNamespace, "on"}
	tests := map[string]struct {
		encryption, pvc string
		autoCreate      bool
		want            volumeKey
		code            codes.Code
	}{
		"key, encryption unset: enabled":  {"", "keyed", false, volumeKey{"k1", "apps", "on"}, codes.OK},
		"key, cipher kept":                {"aes-128-gcm", "keyed", false, volumeKey{"k1", "apps", "aes-128-gcm"}, codes.OK},
		"key, encryption off: refused":    {"off", "keyed", false, volumeKey{}, codes.InvalidArgument},
		"no key":                          {"", "plain", false, volumeKey{encryption: ""}, codes.OK},
		"no key, encrypted":               {"on", "plain", false, volumeKey{encryption: "on"}, codes.OK},
		"typo":                            {"offf", "plain", false, volumeKey{}, codes.InvalidArgument},
		"unknown PVC, encrypted: refused": {"aes-256-gcm", "", false, volumeKey{}, codes.FailedPrecondition},
		"unknown PVC, not encrypted":      {"off", "", false, volumeKey{encryption: "off"}, codes.OK},
		"auto, encryption unset: enabled": {"", "plain", true, auto, codes.OK},
		"auto, encryption off: refused":   {"off", "plain", true, volumeKey{}, codes.InvalidArgument},
		"auto and key: the key wins":      {"on", "keyed", true, volumeKey{"k1", "apps", "on"}, codes.OK},
		"auto, unknown PVC: refused":      {"", "", true, volumeKey{}, codes.FailedPrecondition},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			ns := "apps"
			if test.pvc == "" {
				ns = ""
			}
			key, err := volumeKeySource(context.Background(), "pvc-"+uid, test.encryption, test.autoCreate,
				types.NamespacedName{Namespace: ns, Name: test.pvc})
			assert.Equal(t, test.code, status.Code(err), "%v", err)
			if err == nil {
				assert.Equal(t, test.want, key)
			}
		})
	}

	// generated keys disabled: the auto mode is refused, a user Secret still works
	zfs.EncryptionKeysNamespace = ""
	pvcRef := types.NamespacedName{Namespace: "apps", Name: "plain"}
	_, err := volumeKeySource(context.Background(), "pvc-"+uid, "", true, pvcRef)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	pvcRef.Name = "keyed"
	key, err := volumeKeySource(context.Background(), "pvc-"+uid, "", true, pvcRef)
	assert.NoError(t, err)
	assert.Equal(t, volumeKey{"k1", "apps", "on"}, key)
}
