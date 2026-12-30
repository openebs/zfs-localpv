# Volume Encryption

zfs-localpv supports [ZFS native encryption](https://openzfs.github.io/openzfs-docs/man/master/8/zfs-load-key.8.html)
per PersistentVolume. Two families are available:

- **StorageClass-level key (legacy)** — one static key for all volumes of a
  StorageClass, via a `keylocation` file present on every node. See the
  `encryption`, `keyformat`, `keylocation` parameters in
  [storageclasses.md](./storageclasses.md).
- **Per-volume key** — each PV gets its own key, sourced either from a Kubernetes
  Secret referenced by the PVC (bring your own key), or generated automatically
  by the driver and stored in a managed Secret.

With per-volume keys, the key material (a 32-byte key encoded as 64 hex
characters) is **never stored in the ZFSVolume CR or on the node disk**, and is
fed to `zfs create` / `zfs load-key` over stdin. The key is kept in a Kubernetes
Secret, typically in **etcd** (base64, plaintext unless etcd encryption-at-rest is
enabled). See *Security notes*. The dataset is created with `keylocation=prompt`,
so the node reloads the key at mount time (via `zfs load-key`), which lets
encrypted volumes survive node reboots.

Volumes encrypted by the driver carry `openebs.io/encrypted` in the PV's
`spec.csi.volumeAttributes` (never the key), so you can tell how a PV is
encrypted without inspecting the `ZFSVolume` CR:
`kubectl get pv <name> -o jsonpath='{.spec.csi.volumeAttributes.openebs\.io/encrypted}'`.

| Value | Meaning |
|---|---|
| `volume` | per-volume key (Secret referenced by the PVC, or generated) |
| `storageclass` | StorageClass-level key (`keylocation`), shared by every volume of the class |
| *(absent)* | not encrypted by the driver; the volume may still be encrypted by its pool or parent dataset |

The authoritative source remains the `ZFSVolume` CR (`spec.encryption`,
`spec.encryptionKeyRef`).

## Prerequisites

- A ZFS pool that supports encryption (OpenZFS >= 0.8).
- The external-provisioner runs with `--extra-create-metadata=true` (default in
  the shipped manifests) so the controller learns the PVC name/namespace.
  Without it, an encrypted volume is refused, since its PVC could name a key.
  So is a volume on a StorageClass with `autoCreateEncryptionKey: "true"`.
  The annotation of a PVC on a StorageClass that leaves `encryption` unset is
  not seen: its volume is not encrypted.
- RBAC (already included in the Helm chart / operator YAML): the controller and
  node components can `get` Secrets cluster-wide (the referenced Secret can live
  in any PVC namespace). For the auto mode, once enabled, the node agent can also
  `create`/`delete` Secrets, only in the namespace of the generated keys
  (chosen at install).

---

## Key from a Kubernetes Secret (per PVC)

The user brings their own key. The PVC references a Secret in its own namespace
via an annotation.

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: openebs-zfspv-encrypted
parameters:
  poolname: "zfspv-pool"
  fstype: "ext4"
  encryption: "aes-256-gcm"
provisioner: zfs.csi.openebs.io
```

Create the key Secret (64 hex chars = 32 bytes) in the PVC namespace:

```bash
openssl rand -hex 32 |
  kubectl create secret generic csi-encryption-key --from-file=key=/dev/stdin
```

The key is piped rather than passed with `--from-literal`, which would expose it
in the process arguments of `kubectl`. The trailing newline is ignored.

Reference it from the PVC:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: csi-zfspv-encrypted
  annotations:
    encryption.openebs.io/secret-name: "csi-encryption-key"
spec:
  storageClassName: openebs-zfspv-encrypted
  accessModes: ["ReadWriteOnce"]
  resources:
    requests:
      storage: 4Gi
```

Notes:
- The Secret must be in the **same namespace** as the PVC.
- Set the annotation **when the PVC is created**: it is read once, when the
  volume is provisioned. See *The annotation is immutable* below.
- The annotation also works on a StorageClass that leaves `encryption` unset:
  the volume is then encrypted with the default cipher (`on`, i.e.
  `aes-256-gcm`). A StorageClass with `encryption: off` refuses it.
- The Secret data key is `key`; the value must be 64 hex characters.
- Deleting the PV does **not** delete your Secret.
- A CSI clone, or a restore from a `VolumeSnapshot`, always uses its source's
  key: if its PVC carries the annotation naming another Secret, provisioning
  fails with `InvalidArgument`. Velero is not supported, see *Backup and
  restore (Velero): not supported*.
- The annotation cannot name a generated key (a Secret labelled
  `encryption.openebs.io/auto-managed=true`): it belongs to its own volume, and
  is deleted with it. Provisioning fails with `InvalidArgument`.

If the annotation is empty, or references a Secret that is missing or does not
contain a valid 64-char hex key, provisioning fails immediately with a clear
`InvalidArgument` error rather than deferring the failure to the node. So does
an `encryption` value that ZFS does not know (e.g. `offf`).
A PVC that cannot be read also fails the provisioning (it is retried), since it
may name its own key.
Likewise, if a key stops matching its dataset (an altered Secret, or a wrong
key), `zfs load-key` is rejected and the mount fails with an error naming the
Secret and giving the reason from ZFS (`Incorrect key provided`), rather than
silently mounting nothing.

Full example: [`deploy/sample/encrypted-pvc.yaml`](../deploy/sample/encrypted-pvc.yaml).

### The annotation is immutable

The controller reads the annotation when it provisions the volume, from its
cache of PVCs. An annotation added or changed on an existing PVC could be missed
by a provisioning already under way, for example when the volume of a
`WaitForFirstConsumer` PVC is provisioned while the annotation is being added:
the volume would then not use the key the PVC names, or, on a StorageClass that
leaves `encryption` unset, would not be encrypted at all.

To close that window, the Helm chart installs a ValidatingAdmissionPolicy,
`openebs-zfs-immutable-encryption-annotation`, which refuses adding, changing or
removing the annotation on an existing PVC:

```text
$ kubectl annotate pvc my-pvc encryption.openebs.io/secret-name=my-key
The persistentvolumeclaims "my-pvc" is invalid: : ValidatingAdmissionPolicy
'openebs-zfs-immutable-encryption-annotation' with binding
'openebs-zfs-immutable-encryption-annotation' denied request: the
encryption.openebs.io/secret-name annotation can only be set when the PVC is
created: ...
```

To encrypt the volume of a PVC created without the annotation, or to use another
key, delete the PVC and create it again with the annotation (once the volume
holds data, move it to a new PVC instead). The key of an existing volume is
changed by rotating it, see *Key rotation*. Other annotations of the PVC can be
changed as usual.

- The policy needs Kubernetes >= 1.30. On older clusters, or with
  `encryptionPolicies.enabled=false`, it is not installed and setting the
  annotation at creation is up to you.
- The operator YAML is rendered without a cluster, so it does not include the
  policy. Apply it from the chart:

  ```bash
  helm template openebs-zfs deploy/helm/charts \
    --show-only templates/encryption-policies.yaml \
    --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy |
    kubectl apply -f -
  ```

---

## Auto-generated key (driver-managed)

The driver can also generate the key itself and store it in a Secret it
manages, in a namespace of its own (see *The namespace of the generated keys*).
This is the recommended mode for operators and StatefulSets that create PVCs on
their own (via `volumeClaimTemplates`): each PVC gets its own unique key with
**nothing to configure per PVC**.

The auto mode is disabled by default, since it gives the node agent write access
to Secrets. Enable it when installing the driver, with the namespace that will
hold the generated keys (see *The namespace of the generated keys*):

```bash
helm upgrade --install zfs-localpv openebs-zfslocalpv/zfs-localpv -n openebs \
  --set encryptionKeys.enabled=true \
  --set encryptionKeys.namespace=openebs-zfs-encryption-keys
```

Without it, a PVC on an auto StorageClass stays `Pending`, refused with
`FailedPrecondition`. Keys from a PVC annotation work either way. With the
operator YAML, see *Without Helm*.

Then opt in on the StorageClass with `autoCreateEncryptionKey: "true"`:

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: openebs-zfspv-encrypted-auto
parameters:
  poolname: "zfspv-pool"
  fstype: "ext4"
  encryption: "aes-256-gcm"
  autoCreateEncryptionKey: "true"
provisioner: zfs.csi.openebs.io
```

Like the annotation, it enables encryption with the default cipher (`on`, i.e.
`aes-256-gcm`) on a StorageClass that leaves `encryption` unset, and is refused
with `encryption: off`.

A StatefulSet then just references the StorageClass — every replica's PVC gets
its own key:

```yaml
  volumeClaimTemplates:
    - metadata: { name: data }
      spec:
        storageClassName: openebs-zfspv-encrypted-auto
        accessModes: ["ReadWriteOnce"]
        resources: { requests: { storage: 10Gi } }
```

Behaviour — the key lives exactly as long as the data:
- The node agent generates a 32-byte hex key right before `zfs create` and stores
  it in an immutable Secret named `zfs-enc-<volume-id>` in the namespace of the
  generated keys,
  labelled `encryption.openebs.io/auto-managed=true`. The Secret holds the key
  under `key`, as in the Secret mode, and the volume name under `volume` (used to
  back the key up, see below). The generation is idempotent across retries, and a
  pre-existing Secret of that name without the label is never adopted.
- The node agent deletes the Secret only after `zfs destroy` succeeded. A
  failed creation keeps the Secret: the provisioner retries, and the retry
  reuses it (see *Leftover generated keys*).
- Deleting a ZFSVolume **without** destroying its dataset (removing its
  `zfs.openebs.io/finalizer` first, see
  [import-existing-volume.md](./import-existing-volume.md)) keeps the key, so the
  dataset can be imported again later. The imported ZFSVolume must then carry the
  same `encryption`, `keyformat: hex` and `encryptionKeyRef` (the Secret
  `zfs-enc-<volume-id>` in the namespace of the generated keys), or the key
  cannot be loaded at mount.
- A clone shares its parent's Secret: it never creates nor deletes it. On an
  auto StorageClass, a clone or a restore of a volume without a per-volume key
  is refused (`InvalidArgument`): it would share its source's encryption, or
  lack of it, instead of getting a key.

**Security trade-off:** the key is stored at rest in a Kubernetes Secret (typically in etcd, base64-encoded). Enable
[etcd encryption at rest](https://kubernetes.io/docs/tasks/administer-cluster/encrypt-data/)
if this matters for your threat model.

### The namespace of the generated keys

The generated keys live in a namespace of their own, set with the Helm value
`encryptionKeys.namespace`. It has no default: the chart refuses
`encryptionKeys.enabled` without it. This page uses
`openebs-zfs-encryption-keys`: replace it with yours in the commands.

The chart creates the namespace, unless `encryptionKeys.createNamespace` is
false. It is kept on `helm uninstall`, like the keys it holds.

The node agent may create and delete Secrets in that namespace. Keep it for the
keys only, without workloads or ServiceAccounts: if it held a privileged
ServiceAccount, the node agent could create a token for it. This is also why it
cannot be the driver namespace.

With the Helm chart on Kubernetes >= 1.30, a ValidatingAdmissionPolicy,
`openebs-zfs-restrict-key-creation`, also limits what the node agent may create
there: only Opaque Secrets named `zfs-enc-<volume-id>`, with the
`encryption.openebs.io/auto-managed=true` label.

Each volume references its key in that namespace. Keep `encryptionKeys.namespace`
unchanged while volumes use generated keys.

#### Reinstalling the chart

`helm uninstall` keeps the namespace of the keys and the policy that protects
them. A new install under the same release name and namespace takes them over.

Under another release name or namespace, Helm refuses them: they belong to the
old release. Hand them over to the new one first:

```bash
for r in namespace/openebs-zfs-encryption-keys \
         validatingadmissionpolicy/openebs-zfs-protect-encryption-keys \
         validatingadmissionpolicybinding/openebs-zfs-protect-encryption-keys; do
  kubectl label --overwrite "$r" app.kubernetes.io/managed-by=Helm
  kubectl annotate --overwrite "$r" meta.helm.sh/release-name=<release> \
    meta.helm.sh/release-namespace=<driver namespace>
done
```

#### Without Helm

The operator YAML (`deploy/zfs-operator.yaml`) is rendered with the defaults, so
it does not enable the auto mode. To use it, render your own copy from the
chart, with the value:

```bash
helm template openebs deploy/helm/charts -n kube-system \
  --set analytics.installerType=zfs-operator \
  --set crds.zfsLocalPv.keep=false --set crds.csi.volumeSnapshots.keep=false \
  --set enableHelmMetaLabels=false \
  --set encryptionKeys.enabled=true \
  --set encryptionKeys.namespace=openebs-zfs-encryption-keys > zfs-operator.yaml
```

That file then holds the namespace of the keys. **`kubectl delete -f` on it would
delete that namespace, and all the generated keys with it**: kubectl ignores
the Helm keep policy. Remove the namespace from the file first, or back the keys
up (see *Keeping keys in an external KMS*).

### Using both modes on one StorageClass

The two per-volume modes are evaluated in precedence order, so a **single
StorageClass can serve both "bring your own key" and "auto" users**: the PVC
annotation (Secret mode) takes precedence, else `autoCreateEncryptionKey: "true"`
auto-generates a key. A developer who sets the annotation overrides the auto
behaviour for their PVC. If the annotation is empty or references a missing or
invalid Secret, or if the PVC cannot be read, provisioning fails (it does
**not** silently fall back to auto-generation).

### Protecting the generated keys

The managed Secret is the only copy of the generated key (unless you back it up
to a KMS, see below), so it is protected two ways:

- **`immutable: true`** blocks an accidental `kubectl edit`/patch that would
  silently corrupt the key and make the volume unmountable.
- A **ValidatingAdmissionPolicy** shipped with the Helm chart (Kubernetes >= 1.30,
  `encryptionPolicies.enabled`, on by default, with `encryptionKeys.enabled`) denies the deletion of these
  Secrets to everyone, cluster-admin included, except the node agent's service
  account, and denies removing their `encryption.openebs.io/auto-managed` label,
  which would bypass the policy. Deleting the namespace of the keys therefore
  fails to remove them as long as the policy is in place. The policy guards against
  mistakes; it is not a security boundary against cluster administrators, who
  can lift it.

To delete such a Secret anyway (break-glass, for instance after destroying a
dataset by hand), annotate it first:

```bash
kubectl -n openebs-zfs-encryption-keys annotate secret zfs-enc-<volume-id> encryption.openebs.io/allow-key-deletion=true
kubectl -n openebs-zfs-encryption-keys delete secret zfs-enc-<volume-id>
```

The policy and its binding carry `helm.sh/resource-policy: keep`, so
`helm uninstall` leaves them in place and the keys stay protected even without
the driver. Delete them by hand once no volume uses a generated key anymore.

The policies are not part of the operator YAML (`deploy/zfs-operator.yaml`).
When installing with it, apply them from the chart as shown in *The annotation
is immutable*, adding `-n <driver namespace>` and
`--set encryptionKeys.enabled=true` and `--set encryptionKeys.namespace=<keys
namespace>`. If you changed it, also set `serviceAccount.zfsNode.name` with
`--set`.

### Leftover generated keys

When the creation of a dataset fails, the node keeps its generated key. The
provisioner retries with the same volume name, maybe on another node, and the
retry reuses the key. Deleting the key then could take it away from a retry
under way.

So a key is only left behind if the PVC is deleted while its provisioning keeps
failing.

Such a key protects no data. To find the generated keys whose volume has no
ZFSVolume:

```bash
for s in $(kubectl -n openebs-zfs-encryption-keys get secret -l encryption.openebs.io/auto-managed=true -o name); do
  v=${s#secret/zfs-enc-}
  kubectl -n <driver namespace> get zfsvolume "$v" >/dev/null 2>&1 || echo "$s"
done
```

A ZFSVolume deleted without destroying its dataset also keeps its key, on
purpose. So check on every node that no dataset of that name exists
(`zfs list -H -o name -r <pool> | grep <volume-id>`), then delete the key with the
break-glass annotation above.

Full example: [`deploy/sample/encrypted-pvc-auto.yaml`](../deploy/sample/encrypted-pvc-auto.yaml).

---

## Keeping keys in an external KMS (External Secrets Operator)

The driver only reads keys from Kubernetes Secrets. To keep the source of truth,
or a copy, of the keys in an external KMS (HashiCorp Vault, OpenBao, a cloud KMS,
…), use the [External Secrets Operator](https://external-secrets.io/) (ESO).

**Pull — the key lives in the KMS (Secret mode).** An `ExternalSecret`
materialises the key as the Secret referenced by the PVC annotation. It must
exist before the PVC is created, and its value must never change while the
volume exists, so sync it once:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: db-0-key
  namespace: apps
spec:
  refreshPolicy: CreatedOnce
  secretStoreRef: { kind: ClusterSecretStore, name: vault }
  target:
    name: db-0-key            # referenced by encryption.openebs.io/secret-name
    creationPolicy: Owner
  data:
    - secretKey: key
      remoteRef: { key: zfs/apps/db-0, property: key }
```

With `creationPolicy: Owner`, deleting the `ExternalSecret` deletes the Secret;
the key itself stays in the KMS.

**Push — back up the generated keys to the KMS (auto mode, key escrow).** A
single `PushSecret` in the namespace of the generated keys selects them by
label and copies each key to its own KMS entry, named after its volume
(`zfs-localpv/<volume-id>` below). ESO applies the same remote reference to every
Secret a label selector matches, so the template builds a per-volume entry from
the `volume` and `key` data of each Secret, and `dataTo` pushes it; the Secrets
themselves are not modified. With `deletionPolicy: None`, the copy stays in the
KMS after the volume, and thus its Secret, is deleted. Example for a Vault KV v2
store:

> **Warning:** do not use `deletionPolicy: Delete` with a label selector. Until
> [external-secrets#7123](https://github.com/external-secrets/external-secrets/issues/7123)
> is fixed (reproduced with ESO 2.12), each reconcile deletes the KMS entries
> pushed for the other Secrets the selector matches, so only one key is kept in
> the KMS at a time.

```yaml
apiVersion: external-secrets.io/v1alpha1
kind: PushSecret
metadata:
  name: zfs-encryption-keys
  namespace: openebs-zfs-encryption-keys
spec:
  refreshInterval: 1m
  deletionPolicy: None
  secretStoreRefs:
    - { kind: ClusterSecretStore, name: vault }
  selector:
    secret:
      selector:
        matchLabels:
          encryption.openebs.io/auto-managed: "true"
  template:
    templateFrom:
      - target: Data
        literal: |
          backup-{{ .volume }}: '{"key":"{{ .key }}"}'
  dataTo:
    - storeRef: { kind: ClusterSecretStore, name: vault }
      match: { regexp: "^backup-" }
      rewrite:
        - regexp: { source: "^backup-(.*)$", target: "zfs-localpv/$1" }
```

With a Vault store, each KMS entry then holds `{"key": "<64 hex>"}`. The layout
depends on the ESO provider: the OVHcloud provider, for instance, nests the
value under the generated entry name, `{"backup-<volume-id>": {"key": "<64 hex>"}}`
(property `backup-<volume-id>.key`). If a driver-managed Secret is lost while
its dataset still exists, recreate it from that copy with the same name, labels
and data (`key`, `volume`) before the volume is mounted again.

Nothing in the driver checks that ESO actually pushed a key, and a `PushSecret`
status can report entries as synced when they are not
([external-secrets#7123](https://github.com/external-secrets/external-secrets/issues/7123)).
Monitor the backup on the KMS side too, for example with a periodic check that
every driver-managed Secret has its entry in the KMS.

To keep the key material out of etcd, enable
[etcd encryption at rest with a KMS provider](https://kubernetes.io/docs/tasks/administer-cluster/kms-provider/).

---

## Backup and restore (Velero): not supported

Backup and restore of volumes that use a per-volume key are **not supported**. In
zfs-localpv, backup and restore are driven by the `ZFSBackup` / `ZFSRestore` CRs,
which the OpenEBS Velero plugin (`openebs/velero-plugin`) creates. Tested with
Velero 1.14 and velero-plugin 3.6.0:

- **Restore fails.** The plugin rebuilds the restored `ZFSVolume` from the saved
  object with its own copy of the zfs-localpv API types, which predates the
  per-volume key fields. The key source is dropped, so the driver has no key to
  hand to `zfs recv`, and the receive fails with `Cannot use 'prompt' keylocation
  because stdin is in use`.
- **Backups are not encrypted.** The backup path streams a non-raw `zfs send`,
  which ZFS decrypts on the fly: the data leaves the node and reaches the object
  store in clear text, and deleting a volume's key does not make its backups
  unreadable. This applies to the legacy StorageClass encryption too.

Supporting it needs changes outside this driver (an updated Velero plugin) and a
design for encrypted backups: a raw `zfs send -w` keeps the stream encrypted,
but restoring it requires the volume's original key, which the auto-generated
key mode deletes together with the volume unless it was backed up to a KMS (see
above). Until then, back up such volumes at the application level.

---

## Key rotation (manual)

Automated rotation is intentionally **not** performed by the driver: there is no
standard CSI trigger for it, and an interrupted rotation can make data
unrecoverable. Rotate manually on the owning node, keeping both keys until the
volumes mount with the new one.

A Secret can be shared by several volumes, and a clone uses the encryption root
of its source (`zfs get encryptionroot`). Re-wrap **every** encryption root that
uses the Secret before updating it, or the others cannot be unlocked anymore:

```bash
# 1. Save the current key and a new one somewhere durable, outside the cluster.
OLDKEY=$(kubectl -n <ns> get secret <name> -o jsonpath='{.data.key}' | base64 -d)
NEWKEY=$(openssl rand -hex 32)

# 2. Re-wrap each encryption root with the new key, loading the current key
#    first if needed. Stops at the first failure.
rewrap() {
  for root in "$@"; do
    if [ "$(zfs get -H -o value keystatus "$root")" != available ]; then
      printf '%s' "$OLDKEY" | zfs load-key "$root" || return 1
    fi
    printf '%s' "$NEWKEY" |
      zfs change-key -o keyformat=hex -o keylocation=prompt "$root" || return 1
  done
}

# 3. Update the Secret only if every root was re-wrapped.
#    The patch is piped (printf is a shell builtin), so the key never appears
#    in the process arguments of kubectl.
rewrap <pool>/<pv-a> <pool>/<pv-b> &&
  printf '{"stringData":{"key":"%s"}}' "$NEWKEY" |
  kubectl -n <ns> patch secret <name> --patch-file=/dev/stdin
```

`zfs change-key` re-wraps the dataset master key; existing data is not
re-encrypted. If the rotation is interrupted, or a `change-key` fails, leave the
Secret as it is: check which saved key each root accepts
(`printf '%s' "$KEY" | zfs load-key -n <pool>/<pv-name>`), re-wrap the roots
still on the old key, and only then put the new key in the Secret. The driver-managed Secrets
of the auto mode are immutable and are not meant to be rotated.

---

## Upgrade and downgrade

- **Upgrading** adds the optional `encryptionKeyRef` field to the `ZFSVolume`,
  `ZFSSnapshot` and `ZFSRestore` CRDs: apply the new CRDs together with the new
  driver (`helm upgrade` does it, and the operator YAML includes them). Existing
  volumes, including those encrypted with a StorageClass `keylocation`, are not
  changed.
- **Downgrading** to a release without per-volume keys is **not supported** once
  a volume uses one: the older CRD schema prunes the unknown `encryptionKeyRef`
  field from the `ZFSVolume` objects, so the driver no longer knows where the key
  is and those volumes cannot be unlocked at mount. Move their data to other
  volumes before downgrading.
- The auto mode is off by default. Enabled (`encryptionKeys.enabled`), it adds
  to the chart the namespace of the generated keys, a Role for the node agent
  in it, and two ValidatingAdmissionPolicies. With the operator YAML, see
  *Without Helm*. Keep `encryptionKeys.namespace` unchanged across upgrades
  while volumes use generated keys.

---

## Security notes

- Key material is never written to the ZFSVolume CR or the node disk, and is fed
  to `zfs` over stdin. **The key is stored in a Kubernetes Secret, typically in etcd**
  (base64) — enable
  [etcd encryption at rest](https://kubernetes.io/docs/tasks/administer-cluster/encrypt-data/)
  when key custody matters.
- gRPC request/response logging strips secrets, and the key is passed to `zfs`
  on stdin, so it never appears in process arguments or logs. The commands in
  this document pipe keys to `kubectl` for the same reason.
- The `encryption.openebs.io/secret-name` annotation of a PVC is immutable
  (Kubernetes >= 1.30, Helm chart), so a volume cannot be provisioned while the
  annotation of its PVC changes. See *The annotation is immutable*.
- The node is granted cluster-wide `get` (not `list`) on Secrets, because a
  referenced Secret can live in any PVC namespace. The controller already has
  `get`/`list` on Secrets (the CSI sidecars need it) and only reads them.
- The auto mode is off by default: the node agent then writes no Secret.
  Enabled, its `create`/`delete` on Secrets is granted to the node agent
  only, and only in the namespace of the generated keys
  (`openebs-zfs-node-secrets-role`). That namespace holds no privileged
  ServiceAccount, so the node cannot create a token for one. On Kubernetes
  >= 1.30, the chart also limits it to Opaque Secrets named `zfs-enc-<volume-id>`
  with the auto-managed label.
- The node never deletes a Secret without the
  `encryption.openebs.io/auto-managed=true` label.

## Limitations

- The managed per-volume key is always `hex` (a 32-byte key as 64 hex chars).
  The legacy StorageClass `keyformat` (`passphrase`/`raw`/`hex`) is unaffected.
- Key rotation is manual (see above) — the driver performs no automatic rotation
  for either the per-volume or the legacy StorageClass encryption.
- Each volume references its generated key in `encryptionKeys.namespace`. Do
  not delete that namespace, or change the value, while volumes use generated
  keys: back the keys up first (see *Keeping keys in an external KMS*).
- Disabling the auto mode while volumes use generated keys keeps them usable,
  but the node no longer deletes their keys with them.
- **Backup and restore through Velero are not supported** — see *Backup and
  restore (Velero): not supported*.

The legacy `keylocation`-file StorageClass encryption continues to work unchanged
alongside per-volume keys.
