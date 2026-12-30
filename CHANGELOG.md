v2.12.0 / yyyy-mm-dd
========================

New Features and Enhancements

 - FIPS 140-3 zfs-driver image on UBI 9
The zfs-driver image is now based on Red Hat UBI 9 (ubi-micro). OpenSSL only
loads the RHEL FIPS provider and the driver is built with the Go FIPS 140-3
module. The image carries the OpenShift certification labels and passes Red
Hat's preflight checks, run in CI and by `make openshift-preflight`.
The chart runs it in FIPS mode only when `security.fips.enabled` is set: by
default it sets `GODEBUG=fips140=off` and the stock OpenSSL config, as before.
`security.fips.enforced` additionally sets `GODEBUG=fips140=only`.
With FIPS mode, the chart also passes `--supports-fips=true`, so the driver fails
to start if it isn't in FIPS mode, e.g. with an older image which doesn't
support it. `zfs-driver --fips-info` prints its FIPS mode and Go Cryptographic
Module.
See [FIPS 140-3](docs/fips.md).

 - Configurable container log verbosity
The Helm chart now accepts a common `logLevel` for the ZFS controller, node
plugin and all CSI sidecars, with optional per-component overrides.
Unset levels preserve existing defaults; explicit `0` is supported.
The ZFS driver now registers its klog flags so `--v` can control verbosity.

 - Chart update strategies
The Helm chart now renders `zfsNode.updateStrategy` on the node DaemonSet and
`zfsController.updateStrategy` on the controller Deployment. Both values were
documented but ignored. The defaults render the same strategies as before.

 - Chart service account names
The chart now names the controller and node ServiceAccounts, and the
RoleBindings and pods that use them, through the `serviceAccountName` helpers.
Leaving `serviceAccount.zfsController.name` or `serviceAccount.zfsNode.name`
empty generates `<fullname>-controller` and `<fullname>-node`, as the values
comments describe, instead of rendering objects with an empty name. With
`create: false` and no name, the pods use the `default` ServiceAccount. The
default values render the same names as before.

 - Chart existing priority classes
With `zfsController.priorityClass.create` or `zfsNode.priorityClass.create` set
to `false`, the chart now sets `priorityClass.name` as the pods'
`priorityClassName`, so an existing class such as `system-node-critical` can
be used. Before, the name was ignored and the pods got no priority class. The
default values render the same as before.

 - Chart extra volumeMounts for the ZFS plugin
The Helm chart now accepts `zfsNode.additionalVolumeMounts` and
`zfsController.additionalVolumeMounts`, so a volume added through
`additionalVolumes` can be mounted into the `openebs-zfs-plugin` container,
for example an `/etc/selinux` config so that SELinux mount options are kept on
hosts such as Talos (#806). The default values render the same as before.

 - Pool pattern based volume provisioning
StorageClasses may now select the ZFS pool with a regular expression, using the
new `poolpattern` parameter in place of `poolname`, so that a single
StorageClass can serve nodes whose pools are named differently or a node that
has more than one pool. Exactly one of `poolname` and `poolpattern` must be set.
The scheduler picks the pool among the matching pools on the chosen node, and
the resolved pool is recorded on the volume, so clones and restores stay in the
pool of their source.
 - SpaceWeighted scheduler
Added a third scheduling algorithm, `SpaceWeighted`, which orders nodes by the
free space left in their pool rather than by what has already been written into
it. `CapacityWeighted` remains the default.
 - Per-volume encryption keys from a Secret
A PVC can now bring its own ZFS encryption key: the
`encryption.openebs.io/secret-name` annotation names a Secret in the PVC's
namespace holding a 32-byte key as 64 hex characters, under `key`. It enables
encryption, with the default cipher, on a StorageClass that leaves `encryption`
unset, and is refused with `encryption: off`. The key is handed to ZFS on stdin,
never stored in the `ZFSVolume`, and reloaded at mount time, so encrypted
volumes survive node reboots. Provisioning fails fast on an empty annotation, a
missing or invalid key, or an unknown `encryption` value, and an encrypted
volume is refused when its PVC is unknown (no `--extra-create-metadata`). A
clone or a restore whose PVC names another key Secret than its source's is
rejected. Volumes encrypted by the driver carry `openebs.io/encrypted` on their
PV: `volume` for a per-volume key, `storageclass` for the StorageClass
`keylocation`.
The annotation can only be set when the PVC is created: on Kubernetes >= 1.30,
the Helm chart installs a ValidatingAdmissionPolicy that refuses adding,
changing or removing it on an existing PVC (`encryptionPolicies.enabled`).
 - Auto-generated per-volume encryption keys
With `autoCreateEncryptionKey: "true"` on the StorageClass, every volume gets
its own generated key, with nothing to set per PVC, which suits StatefulSets and
operators creating PVCs through `volumeClaimTemplates`. Like a key Secret, it
enables encryption with the default cipher on a StorageClass that leaves
`encryption` unset, and is refused with `encryption: off`. The node agent stores
the key in an immutable Secret `zfs-enc-<volume>` right before creating the
dataset, and deletes it once the dataset is destroyed. The auto mode is
off by default and enabled with `encryptionKeys.enabled`, since it gives the
node agent write access to Secrets. The keys live in a namespace of their own,
set with `encryptionKeys.namespace` (no default), created by the chart and kept
on `helm uninstall`. On Kubernetes 1.30+, two
ValidatingAdmissionPolicies shipped with the chart (`encryptionPolicies.enabled`)
protect these Secrets from deletion and restrict the Secrets the node agent may
create.

Behaviour Changes

 - The `CapacityWeighted` scheduler now weighs a node by the pool's real used
capacity as reported by the node agent, rather than by the summed capacity of
the volumes this driver provisioned, so it also accounts for data written
outside the driver. Node ordering may differ from previous releases for existing
StorageClasses.
 - A volume that reserves space is now placed only where the reservation fits,
and provisioning fails immediately with `ResourceExhausted` when no pool has the
room, or `FailedPrecondition` when no pool matches the StorageClass at all,
instead of repeatedly attempting a create that cannot succeed. Thin volumes are
unaffected.
 - Publishing a raw block volume again at a target which is already mounted
with the same device now succeeds without a second bind mount. The stacked
mount used to stay behind after `NodeUnpublishVolume`. A target mounted with a
different device fails the request.
 - `NodeUnpublishVolume` now fails when the target path cannot be removed after
the unmount, instead of reporting success. Kubelet retries the call only on an
error, so the stale target used to be left on the node and break the next
`NodePublishVolume` for that path.
 - Cloning or restoring outside the pool the StorageClass declares now fails
with `InvalidArgument` rather than `Internal`. A clone lives in the pool of its
source and that pool never changes, so the combination cannot become valid.
 - The controller Deployment now owns the `CSIStorageCapacity` objects
(`--capacity-ownerref-level=2`) instead of its ReplicaSet, so storage capacity
keeps being updated after a rollout of the controller.
 - `CreateZFSVolume`, `CreateVolClone` and `CreateSnapClone` in `pkg/driver`
return the provisioned `ZFSVolume` rather than the node id. These are exported,
so the change is source incompatible for anything importing the package; it has
no effect on the driver as deployed.
 - A retried `ControllerExpandVolume` for a volume whose `ZFSVolume` already
has the requested size now still asks for the node expansion. The quota or
volsize is applied by `NodeExpandVolume`, so the retry used to complete the
resize while the dataset or zvol kept its old size.
 - `MountFilesystem` and `MountBlock` in `pkg/zfs` take a context, which bounds
the wait for an encrypted zvol's device after its key is loaded. These are
exported, so the change is source incompatible for anything importing the
package; it has no effect on the driver as deployed.
 - Backup and restore pipeline failures now stop the peer
When either process exits with an error, the driver stops its peer and marks
the `ZFSBackup` or `ZFSRestore` as `Failed` instead of leaving it in `Init` or
reporting it as `Done`.
 - A thick provisioned dataset restored with the `refquota` quota type now
reserves its space with `refreservation`, as a newly created or cloned volume
does, instead of `reservation`. Volumes restored before this change keep their
`reservation`, and a later resize adds `refreservation` on top of it, so they
reserve their space twice. To clean such a volume up, run
`zfs set reservation=none <dataset>`. If the volume has not been resized since
the restore, also run `zfs set refreservation=<capacity> <dataset>` so it stays
thick provisioned.

 - PVC and VolumeSnapshot identification properties
Newly created ZFS datasets receive the ZFS user properties
`openebs.io:pv-name`, `openebs.io:pvc-name`, and `openebs.io:pvc-namespace` to
help identify which PersistentVolumeClaim and PersistentVolume they are
associated with. Similarly, newly created snapshots identify their associated
VolumeSnapshot and VolumeSnapshotContent with the user properties
`openebs.io:vs-name`, `openebs.io:vs-namespace` and `openebs.io:vsc-name`.

v2.11.0 / 2026-08-18
========================

This release of OpenEBS ZFS-LocalPV adds new StorageClass tuning options, improves Helm chart flexibility, fixes image rendering, and expands CI coverage and release automation.

New Features and Enhancements

 - StorageClass atime and logbias support
Added atime and logbias parameters for controlling ZFS dataset and volume behavior.
by @firecow in PR 723 (https://github.com/openebs/zfs-localpv/pull/723)
 - Helm analytics global overrides
Added global override support for gaid and gakey, consistent with other OpenEBS local engine charts.
by @krishnaGajabi in PR 722 (https://github.com/openebs/zfs-localpv/pull/722)
 - Optional snapshot controller
Added a Helm option to disable the bundled snapshot controller when one is already managed at the cluster level.
by @aclerici38 in PR 742 (https://github.com/openebs/zfs-localpv/pull/742)

Bug Fixes and Improvements

 - Image URL rendering fix
Quoted image URLs in rendered manifests to support registries containing YAML-special characters.
by @krishnaGajabi in PR 724 (https://github.com/openebs/zfs-localpv/pull/724)
 - CSI driver and chart releaser fixes
Corrected the CSI driver Dockerfile location and chart releaser version.
by @Abhinandan-Purkait in PR 718 (https://github.com/openebs/zfs-localpv/pull/718)

Testing and Continuous Integration

 - Expanded volume test coverage
Added CI tests for cloning volumes and provisioning shared volumes.
by @krishnaGajabi in PR 729 (https://github.com/openebs/zfs-localpv/pull/729), PR 732 (https://github.com/openebs/zfs-localpv/pull/732)
 - Pool-pattern provisioning coverage
Added a BDD specification for pool-pattern-based volume provisioning.
by @krishnaGajabi in PR 738 (https://github.com/openebs/zfs-localpv/pull/738)
 - Nightly CI
Enabled nightly CI runs to improve continuous validation.
by @tiagolobocastro in PR 744 (https://github.com/openebs/zfs-localpv/pull/744)

Build and Maintenance

 - Go toolchain and dependency updates
Updated the Go toolchain and refreshed project dependencies.
by @Abhinandan-Purkait in PR 709 (https://github.com/openebs/zfs-localpv/pull/709)
 - Container base image update
Updated the Dockerfile base image to version 3.23.5.
by @Abhinandan-Purkait in PR 745 (https://github.com/openebs/zfs-localpv/pull/745)
 - Security and GitHub Actions updates
Updated GitHub Actions dependencies and security-sensitive Go dependencies, including golang.org/x/net and google.golang.org/grpc.
by @dependabot[bot] in PR 731 (https://github.com/openebs/zfs-localpv/pull/731), PR 733 (https://github.com/openebs/zfs-localpv/pull/733), PR 737 (https://github.com/openebs/zfs-localpv/pull/737), PR 741 (https://github.com/openebs/zfs-localpv/pull/741), PR 747 (https://github.com/openebs/zfs-localpv/pull/747)
 - Dependabot configuration synchronization
Synchronized the repository's Dependabot configuration.
by @openebs-ci in PR 730 (https://github.com/openebs/zfs-localpv/pull/730), PR 746 (https://github.com/openebs/zfs-localpv/pull/746)
 - Documentation and release preparation
Updated the changelog and prepared the development and release branches for v2.11.
by @Abhinandan-Purkait in PR 721 (https://github.com/openebs/zfs-localpv/pull/721), by @github-actions[bot] in PR 711 (https://github.com/openebs/zfs-localpv/pull/711), PR 748 (https://github.com/openebs/zfs-localpv/pull/748)

New Contributors

 - @firecow made their first contribution in PR 723 (https://github.com/openebs/zfs-localpv/pull/723)
 - @aclerici38 made their first contribution in PR 742 (https://github.com/openebs/zfs-localpv/pull/742)

v2.10.0 / 2026-05-19
========================

This release of OpenEBS ZFS-LocalPV focuses on Helm chart flexibility, filesystem shutdown handling, release automation, and CI/CD hardening. It also updates the build toolchain and improves the overall developer and release workflow.

New Features and Enhancements

 - Helm dnsPolicy configurability
Made zfs-node dnsPolicy configurable.
by @michaelbeaumont in PR 690 (https://github.com/openebs/zfs-localpv/pull/690)
 - Helm initContainers as a list
Changed initContainers values to be represented as a list.
by @michaelbeaumont in PR 679 (https://github.com/openebs/zfs-localpv/pull/679)
 - Helm chart OCI publishing
Added OCI publishing support for the zfs-localpv Helm chart.
by @tiagolobocastro in PR 688 (https://github.com/openebs/zfs-localpv/pull/688)

Bug Fixes and Improvements

 - Graceful filesystem shutdown handling
Improved publish/unpublish behavior when the filesystem is shut down.
by @tiagolobocastro in PR 706 (https://github.com/openebs/zfs-localpv/pull/706)
 - Improved ZFS error reporting
Replaced error classification with verbatim stderr propagation for clearer failures.
by @Abhinandan-Purkait in PR 710 (https://github.com/openebs/zfs-localpv/pull/710)
 - Test script update
Updated the test script for the new log fatal behavior.
by @Abhinandan-Purkait in PR 681 (https://github.com/openebs/zfs-localpv/pull/681)

Continuous Integration and Maintenance

 - Go and build environment update
Bumped Go to 1.24.12 and moved the build environment to nixos-25.11.
by @niladrih in PR 694 (https://github.com/openebs/zfs-localpv/pull/694)
 - Release workflow fixes
Fixed registry handling, yq usage, and release workflow behavior.
by @Abhinandan-Purkait in PR 686 (https://github.com/openebs/zfs-localpv/pull/686)
 - Workflow action reuse
Reused actions across workflows to reduce duplication.
by @tiagolobocastro in PR 692 (https://github.com/openebs/zfs-localpv/pull/692)
 - Mergify automation
Enabled Mergify for merge and backport workflows.
by @tiagolobocastro in PR 693 (https://github.com/openebs/zfs-localpv/pull/693)
 - Trivy scanning
Added Trivy scanning to CI.
by @pchandra19 in PR 697 (https://github.com/openebs/zfs-localpv/pull/697)
 - Trivy action update
Updated the Trivy action version.
by @pchandra19 in PR 704 (https://github.com/openebs/zfs-localpv/pull/704)
 - Workflow updates
Upgraded action workflows and related release tooling.
by @tiagolobocastro in PR 707 (https://github.com/openebs/zfs-localpv/pull/707)
 - Minikube workflow fix
Fixed the setup-minikube input parameter name.
by @niladrih in PR 695 (https://github.com/openebs/zfs-localpv/pull/695)
 - Chart releaser fixes
Fixed the appany URL and pointed to the correct chart releaser version.
by @Abhinandan-Purkait in PR 715 (https://github.com/openebs/zfs-localpv/pull/715), by @Abhinandan-Purkait in PR 719 (https://github.com/openebs/zfs-localpv/pull/719)

New Contributors

 - @michaelbeaumont made their first contribution in PR 690 (https://github.com/openebs/zfs-localpv/pull/690)
 - @pchandra19 made their first contribution in PR 697 (https://github.com/openebs/zfs-localpv/pull/697)
 - @mergify[bot] made their first contribution in PR 705 (https://github.com/openebs/zfs-localpv/pull/705)
 - @krishnaGajabi made their first contribution in PR 700 (https://github.com/openebs/zfs-localpv/pull/700)

Full Changelog: v2.9.1...v2.10.0 (https://github.com/openebs/zfs-localpv/compare/v2.9.1...v2.10.0)


v2.9.1 / 2026-02-12
========================
## New Features and Enhancements
- Make zfs-node dnsPolicy configurable by @michaelbeaumont in https://github.com/openebs/zfs-localpv/pull/696

v2.9.0 / 2025-11-18
========================

This release of **OpenEBS ZFS-LocalPV** introduces critical bug fixes, enhancements to CSI spec compliance, improvements in upgrade testing and backup lifecycle management, as well as several documentation and maintenance updates. It builds on the stability delivered in 2.8.x with a focus on upgrade compatibility, developer usability, and operational observability.

## New Features and Enhancements

- Update Go runtime to 1.24.
  Bumps up go runtime and all dependents to their latest available releases by @Abhinandan-Purkait  in https://github.com/openebs/zfs-localpv/pull/678

- Allow users to configure CPU and memory requests/limits for all zfs-node and zfs-controller containers via values.yaml, improving resource management and deployment flexibility by @vishalanarase in https://github.com/openebs/zfs-localpv/pull/674

---

## Bug Fixes and Improvements

- Removes encryption parameter handling from `buildCloneCreateArgs()` since clones automatically inherit encryption from the parent snapshot and the property cannot be set (it's read-only) by @adamcharnock in https://github.com/openebs/zfs-localpv/pull/675

---

## Continuous Integration and Maintenance

- Staging CI
  Introduction of the staging CI, which enables creating a staging build for e2e testing before releasing, the artifacts are then copied over to production build hosts. by @Abhinandan-Purkait
---

## New Contributors
* @adamcharnock made their first contribution in https://github.com/openebs/zfs-localpv/pull/675
* @vishalanarase made their first contribution in https://github.com/openebs/zfs-localpv/pull/674

v2.8.0 / 2025-06-03
========================

This release of **OpenEBS ZFS-LocalPV** introduces critical bug fixes, enhancements to CSI spec compliance, improvements in upgrade testing and backup lifecycle management, as well as several documentation and maintenance updates. It builds on the stability delivered in 2.7.x with a focus on upgrade compatibility, developer usability, and operational observability.

---

## New Features and Enhancements

- **Backup Garbage Collector**  
  Introduced a backup garbage collector in the controller to automatically clean up stale or orphaned backup resources.  
  [#651](https://github.com/openebs/zfs-localpv/pull/651) by @pando85

- **Refactored Helm Chart Labels**  
  Added improved and consistent labeling, including logging-related labels, to enhance Helm chart maintainability and observability.  
  [#653](https://github.com/openebs/zfs-localpv/pull/653) by @Abhinandan-Purkait

- **CSI Spec Upgrade to v1.11**  
  Updated CSI spec and associated sidecar containers to CSI v1.11 to maintain compatibility and benefit from upstream improvements.  
  [#655](https://github.com/openebs/zfs-localpv/pull/655) by @Abhinandan-Purkait

---

## Bug Fixes and Improvements

- **Quota Property Handling**  
  - Fixed an issue where the `quota` property was not correctly retained during upgrades.  
    [#629](https://github.com/openebs/zfs-localpv/pull/629) by @Abhinandan-Purkait  
  - Ensured backward compatibility of `quotatype` values during volume restores.  
    [#642](https://github.com/openebs/zfs-localpv/pull/642) by @Abhinandan-Purkait

- **Controller Crash on CSI NodeGetInfo RPC**  
  Fixed a crash where unhandled errors in the CSI `NodeGetInfo` call could cause the controller to exit unexpectedly.  
  [#656](https://github.com/openebs/zfs-localpv/pull/656) by @plaffitt

- **Graceful gRPC Server Shutdown**  
  The gRPC server now gracefully handles `SIGTERM` and `SIGINT` signals for clean exit.  
  [#647](https://github.com/openebs/zfs-localpv/pull/647) by @dionysius

- **Improved Kubeconfig Loading**  
  The agent now leverages the OpenEBS `lib-csi` Kubernetes client to reliably load kubeconfig from multiple locations.  
  [#645](https://github.com/openebs/zfs-localpv/pull/645) by @dionysius

- **Plugin Flag Validation**  
  The CLI flag `--plugin` now only accepts `controller` and `agent`, disallowing invalid values like `node`.  
  [#638](https://github.com/openebs/zfs-localpv/pull/638) by @dionysius

---

## Testing Enhancements

- **BDD Specs for Upgrade Testing**  
  Introduced automated BDD test specs to validate upgrades and ensure compatibility between versions.  
  [#636](https://github.com/openebs/zfs-localpv/pull/636) by @Abhinandan-Purkait

---

## Documentation and Contributor Workflow

- **Improved Volume Import Guide**  
  The FAQ on importing existing ZFS volumes has been updated with correct and detailed working steps.  
  [#639](https://github.com/openebs/zfs-localpv/pull/639) by @WowSuchRicky

---

## Continuous Integration and Maintenance

- **CODEOWNERS Updates**  
  Added and refined `CODEOWNERS` configuration to better reflect current maintainers and code ownership.  
  [#633](https://github.com/openebs/zfs-localpv/pull/633), [#637](https://github.com/openebs/zfs-localpv/pull/637), [#640](https://github.com/openebs/zfs-localpv/pull/640) by @niladrih

- **BASE Environment Fix in CI**  
  Resolved a configuration bug where the `BASE` env variable was not properly set in CI workflows.  
  [#632](https://github.com/openebs/zfs-localpv/pull/632) by @Abhinandan-Purkait

v2.7.1 / 2025-02-12
========================

The `2.7.1` release of OpenEBS Local PV ZFS focuses fixing a bug which prevented volume clones upon upgrade. This bug got introduced because of a new feature being  added for the selection of the `quota` and `requota`, but the backwards compatibility was not taken care of. This has also highlighted the gaps on upgrade testing, which we would like to work upon in the upcoming releases

---

## Bug Fixes and Stability Improvements
- fix: quota property empty on upgrade to ensure backwards compatibility (#629 by @Abhinandan-Purkait)


v2.7.0 / 2025-02-10
========================

The 2.7.0 release of zfs‑localpv focuses on enhancing the stability, feature set, and developer experience. Key highlights include new configuration options for quota management, support for faster compression algorithms, fixes to race conditions and resource cleanup, and a raft of improvements to tests, CI workflows, and documentation. In addition, several maintenance tasks and dependency updates have been performed to keep the project robust and secure.

**NOTE: The 2.7.0 release of OpenEBS Local PV ZFS has bug which affects the volume clone feature upon upgrade from previous version. It has been fixed via a patch release [2.7.1](https://github.com/openebs/zfs-localpv/releases/tag/v2.7.1). We would recommend users to upgrade directly to 2.7.1, if coming from 2.6.x and below**

---

## New Features

- **Configurable Quota Options**  
  - An option has been added to let users choose between using _refquota_ and _quota_ for ZFS volumes. This change (#542 by @cinapm) gives administrators more flexibility when managing resource limits.

- **Enhanced Compression Support**  
  - Support for the _zstd‑fast_ algorithm has been introduced (#597 by @Abhinandan‑Purkait). This new option improves performance when compression is desired on ZFS volumes.

---

## Bug Fixes and Stability Improvements

- **Volume Provisioning and Controller Fixes**  
  - The plugin now correctly retrieves the owner node id (#549).  
  - A fix ensures that if a ZFS volume already exists, the controller will provision the volume without error (#576 by @AChangFeng).  
  - Several race conditions in the CSI controller have been addressed:
    - A per‑volume mutex was introduced to prevent simultaneous CSI controller calls that might cause the volume CR to be inadvertently deleted (#588 by @Lucaber and #613 by @sinhaashish).  
    - The ZFS timer used during volume creation is now properly stopped after volume creation completes (#600 by @rfyiamcool).

- **YAML and CRD Corrections**  
  - VolumeSnapshot CRDs now have identation fixes (#620 by @nilroy).  
  - Minor formatting adjustments (such as indent fixes for imagePullSecrets in the deployment charts - see #596 by @chris199512).

- **Reservation and Deployment Fixes**  
  - A bug in the reservation logic during volume expansion (with refquota settings) has been resolved (#595 by @abuisine).  
  - Controller fixes prevent accidental deletion of volume CRs when snapshots exist (#613 by @sinhaashish).

---

## Testing Enhancements

- **BDD and Integration Tests**  
  - New BDD tests for CI have been added (#551 and #556 by @sinhaashish), improving confidence in test outcomes.
  
- **Snapshot and Clone Testing**  
  - Snapshot and clone tests for raw block volumes have been introduced (#559, #570 by @sinhaashish).  
  - Thin provision and volume type specific tests (#572 by @sinhaashish).  
  - Additional tests now verify quota and refquota parameters (#608 by @Abhinandan‑Purkait).  
  - Clone tests have been corrected so that the clone deployment uses the proper clone app and volume (#612 by @tiagolobocastro).

- **Local Testing Improvements**  
  - Various enhancements to local testing setups have been applied (#609 by @tiagolobocastro) to help developers run tests without elevated privileges and with more predictable behavior.

---

## Continuous Integration and Deployment

- **Workflow Enhancements**  
  - The pull_request workflow has been enhanced to improve reliability (#557 by @Abhinandan‑Purkait).  
  - The build.yml workflow received improvements for efficiency (#565 by @Abhinandan‑Purkait).  
  - CI now includes branch preparation changes (#567 by @Abhinandan‑Purkait) and explicit namespace settings (#580 by @sinhaashish).

- **New CI Features**  
  - A Fossa CLI workflow has been integrated to automatically check licensing issues (#599 by @Abhinandan‑Purkait).  
  - The CI environment now pins Ubuntu to 22.04 to ensure consistency for minikube (#604 by @Abhinandan‑Purkait).  
  - Updates to the build_and_push action (addressing missing changes) are included (#618 by @tiagolobocastro).

---

## Documentation and Contributor Workflow

- **Documentation Updates**  
  - Typos and minor errors in the README have been fixed (#554 by @druesendieb), and several docs (such as the localpv parameter explanations in docs and backup‑restore guides) have been updated (#563, #585).  
  - A security section now cross‑references relevant security documents (#611 by @tiagolobocastro).

- **Contributor and Release Process Improvements**  
  - The contributor workflow documentation has been improved to provide clearer guidelines on how to contribute (#616 by @tiagolobocastro).  
  - The overall README and additional documentation have been tidied up, and outdated assets have been moved or removed (#619 by @Abhinandan‑Purkait).  
  - Changes to the RBAC configuration were applied (#603 by @d4rkfella) to ensure that all components (including CSI snapshotter) have the correct permissions.

---

## Dependency and Maintenance Updates

- **CRD Generation and Cleanup**  
  - The CRDs have been replaced with an auto‑generated copy (#564 by @niladrih) to reduce manual errors.  
  - Unused scripts have been removed and the make manifests updated (#569 by @Abhinandan‑Purkait).

- **Dependency Bumps**  
  - The analytics dependency has been updated (#578 by @niladrih).  
  - The Go networking package has been bumped from 0.28.0 to 0.33.0 (#610 by dependabot).

- **Chart and Label Adjustments**  
  - A fix was made to move the `app=componentName` label out of the csi‑node matchLabels section to prevent upgrade issues (#605 by @niladrih).
---

v2.6.2 / 2024-09-25
========================
* fix(chart): handle trailing slash (/) in csi plugin kubelet directory ([#532](https://github.com/openebs/zfs-localpv/pull/532),[@w3aman](https://github.com/w3aman))
* fix(chart): remove anti-affinity from csi controller ([#552](https://github.com/openebs/zfs-localpv/pull/552),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))

v2.6.1 / 2024-09-17
========================
* ci: enhance pull_request workflow ([#557](https://github.com/openebs/zfs-localpv/pull/557),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))
* ci: add branch preparation and release CI changes ([#567](https://github.com/openebs/zfs-localpv/pull/567),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))
* chore: cleanup unused scripts, update make manifests ([#569](https://github.com/openebs/zfs-localpv/pull/569),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))
* chore: replace CRD with auto-generated copy ([#564](https://github.com/openebs/zfs-localpv/pull/548),[@niladrih](https://github.com/niladrih))
* chore(deps): update analytics dependency ([#578](https://github.com/openebs/zfs-localpv/pull/578),[@niladrih](https://github.com/niladrih))
* fix: chart.yaml indentation ([#586](https://github.com/openebs/zfs-localpv/pull/586),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))

v2.6.0 / 2024-07-03
========================
* feat(analytics): add heartbeat pinger ([#548](https://github.com/openebs/zfs-localpv/pull/548),[@niladrih](https://github.com/niladrih))
* fix: wrap k8s api error in GetNodeID ([#535](https://github.com/openebs/zfs-localpv/pull/535),[@aep](https://github.com/aep))

v2.5.0 / 2024-03-22
========================
* feat(deploy/helm): move volumesnapshot CRDs to the template dir ([#488](https://github.com/openebs/zfs-localpv/pull/488),[@hrudaya21](https://github.com/hrudaya21))
* fix(plugin): Fix ability to have custom value for openebs.io/nodeid ([#451](https://github.com/openebs/zfs-localpv/pull/451),[@jnels124](https://github.com/jnels124))
* fix(helm): Add extra args to zfsController containers and leader election inteligence ([#492](https://github.com/openebs/zfs-localpv/pull/492),[@trunet](https://github.com/trunet))
* chore(design): adding pv migration proposal ([#336](https://github.com/openebs/zfs-localpv/pull/336),[@pawanpraka1](https://github.com/pawanpraka1))
* fix(charts): correct default chart values ([#506](https://github.com/openebs/zfs-localpv/pull/506),[@jnels124](https://github.com/jnels124))
* chore: update protobuf deps ([#514](https://github.com/openebs/zfs-localpv/pull/514),[@niladrih](https://github.com/niladrih))
* chore: change zfs-controller to a deployment from statefulset ([#513](https://github.com/openebs/zfs-localpv/pull/513),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))

v2.4.0 / 2023-12-12
========================
* fix(localpv): restore size to return as part of snapshot create response ([#480](https://github.com/openebs/zfs-localpv/pull/480),[@hrudaya21](https://github.com/hrudaya21))
* feat(usedcapcity): kubectl describe zfsnode should show the used capacity information ([#485](https://github.com/openebs/zfs-localpv/pull/485),[@hrudaya21](https://github.com/hrudaya21))
* feat(event): update ua to ga4 analytics ([#490](https://github.com/openebs/zfs-localpv/pull/490),[@Abhinandan-Purkait](https://github.com/Abhinandan-Purkait))

v2.3.0 / 2023-07-23
========================
* feat(csi): bump up csi provisioner to v3.5.0 and other updates ([#457](https://github.com/openebs/zfs-localpv/pull/457),[@vharsh](https://github.com/vharsh))
* feat(helm): add support for providing additional volumes and adding init containers ([#455](https://github.com/openebs/zfs-localpv/pull/455),[@jnels124](https://github.com/jnels124))
* fix(helm): Possibility to override zfs encryption keys directory ([#487](https://github.com/openebs/zfs-localpv/pull/487),[@trunet](https://github.com/trunet))

v2.2.0 / 2023-05-29
========================
* perf(zfs): optimise pool listing for pools with many datasets ([#440](https://github.com/openebs/zfs-localpv/pull/440),[@lowjoel](https://github.com/lowjoel))
* feat(deps): Bump golang, k8s and lib-csi versions ([#444](https://github.com/openebs/zfs-localpv/pull/444),[@shubham14bajpai](https://github.com/shubham14bajpai))

v2.0.0 / 2022-01-11
========================
* fix(localpv): fixing CSIStorageCapacity when "poolname" param has child dataset ([#393](https://github.com/openebs/zfs-localpv/pull/393),[@netom](https://github.com/netom))

v1.7.0 / 2021-03-15
========================
* feat(migration): adding support to migrate the PV to a new node ([#304](https://github.com/openebs/zfs-localpv/pull/304),[@pawanpraka1](https://github.com/pawanpraka1))
* fix(topo): support old topology key for backward compatibility ([#320](https://github.com/openebs/zfs-localpv/pull/320),[@pawanpraka1](https://github.com/pawanpraka1))

v1.6.0 / 2021-04-14
========================
* refact(deps): bump k8s and client-go deps to version v0.20.2 ([#294](https://github.com/openebs/zfs-localpv/pull/294),[@prateekpandey14](https://github.com/prateekpandey14))
* remove finalizer that is owned by ZFS-LocalPV ([#303](https://github.com/openebs/zfs-localpv/pull/303),[@pawanpraka1](https://github.com/pawanpraka1))
* try volume creation on all the nodes that satisfy topology contraints ([#270](https://github.com/openebs/zfs-localpv/pull/270),[@pawanpraka1](https://github.com/pawanpraka1))
* With k8s v1.22 the v1beta1 for various resources will no longer be supported. Updating the storage and apiexention version to v1 for better support. ([#299](https://github.com/openebs/zfs-localpv/pull/299),[@shubham14bajpai](https://github.com/shubham14bajpai))

v1.6.0-RC2 / 2021-04-12
========================

v1.6.0-RC1 / 2021-04-06
========================
* refact(deps): bump k8s and client-go deps to version v0.20.2 ([#294](https://github.com/openebs/zfs-localpv/pull/294),[@prateekpandey14](https://github.com/prateekpandey14))
* remove finalizer that is owned by ZFS-LocalPV ([#303](https://github.com/openebs/zfs-localpv/pull/303),[@pawanpraka1](https://github.com/pawanpraka1))
* try volume creation on all the nodes that satisfy topology contraints ([#270](https://github.com/openebs/zfs-localpv/pull/270),[@pawanpraka1](https://github.com/pawanpraka1))
* With k8s v1.22 the v1beta1 for various resources will no longer be supported. Updating the storage and apiexention version to v1 for better support. ([#299](https://github.com/openebs/zfs-localpv/pull/299),[@shubham14bajpai](https://github.com/shubham14bajpai))


v1.5.0 / 2021-03-12
========================
* adding support to restore in an encrypted pool ([#292](https://github.com/openebs/zfs-localpv/pull/292),[@pawanpraka1](https://github.com/pawanpraka1))
* move the bdd test cases to github action ([#293](https://github.com/openebs/zfs-localpv/pull/293),[@shubham14bajpai](https://github.com/shubham14bajpai))

v1.5.0-RC2 / 2021-03-11
========================

v1.5.RC1 / 2021-03-09
========================
* adding support to restore in an encrypted pool ([#292](https://github.com/openebs/zfs-localpv/pull/292),[@pawanpraka1](https://github.com/pawanpraka1))
* move the bdd test cases to github action ([#293](https://github.com/openebs/zfs-localpv/pull/293),[@shubham14bajpai](https://github.com/shubham14bajpai))


v1.4.0 / 2021-02-13
========================

* update k8s sidecar images to gcr ([#284](https://github.com/openebs/zfs-localpv/pull/284),[@shubham14bajpai](https://github.com/shubham14bajpai))
* adding resize support for raw block volumes ([#281](https://github.com/openebs/zfs-localpv/pull/281),[@pawanpraka1](https://github.com/pawanpraka1))

v1.4.0-RC2 / 2021-02-11
========================


v1.4.0-RC1 / 2021-02-08
========================
* update k8s sidecar images to gcr ([#284](https://github.com/openebs/zfs-localpv/pull/284),[@shubham14bajpai](https://github.com/shubham14bajpai))
* adding resize support for raw block volumes ([#281](https://github.com/openebs/zfs-localpv/pull/281),[@pawanpraka1](https://github.com/pawanpraka1))


v1.3.0 / 2021-01-13
========================
* adding capacity weighted scheduler ([#266](https://github.com/openebs/zfs-localpv/pull/266),[@pawanpraka1](https://github.com/pawanpraka1))
* use common lib-csi imports ([#263](https://github.com/openebs/zfs-localpv/pull/263),[@shubham14bajpai](https://github.com/shubham14bajpai))
* Cross Build enviroment bug fixes ([#264](https://github.com/openebs/zfs-localpv/pull/264),[@praveengt](https://github.com/praveengt))
* bump k8s csi to latest stable container images ([#271](https://github.com/openebs/zfs-localpv/pull/271),[@shubham14bajpai](https://github.com/shubham14bajpai))
* creating directory with 0755 permission ([#262](https://github.com/openebs/zfs-localpv/pull/262),[@pawanpraka1](https://github.com/pawanpraka1))

v1.3.0-RC2 / 2021-01-11
========================

v1.3.0-RC1 / 2021-01-09
========================
* adding capacity weighted scheduler ([#266](https://github.com/openebs/zfs-localpv/pull/266),[@pawanpraka1](https://github.com/pawanpraka1))
* use common lib-csi imports ([#263](https://github.com/openebs/zfs-localpv/pull/263),[@shubham14bajpai](https://github.com/shubham14bajpai))
* Cross Build enviroment bug fixes ([#264](https://github.com/openebs/zfs-localpv/pull/264),[@praveengt](https://github.com/praveengt))
* bump k8s csi to latest stable container images ([#271](https://github.com/openebs/zfs-localpv/pull/271),[@shubham14bajpai](https://github.com/shubham14bajpai))
* creating directory with 0755 permission ([#262](https://github.com/openebs/zfs-localpv/pull/262),[@pawanpraka1](https://github.com/pawanpraka1))


v1.2.1 / 2020-12-15
========================
* fixing idempotency check for the mount path ([#260](https://github.com/openebs/zfs-localpv/pull/260),[@pawanpraka1](https://github.com/pawanpraka1))


v1.2.0 / 2020-12-13
========================

* removing quay from kustomization.yaml as we are using multiarch docker images ([#248](https://github.com/openebs/zfs-localpv/pull/248),[@pawanpraka1](https://github.com/pawanpraka1))
* move xfs and mount code out of zfs package ([#245](https://github.com/openebs/zfs-localpv/pull/245),[@pawanpraka1](https://github.com/pawanpraka1))
* move btrfs code out of zfs package ([#244](https://github.com/openebs/zfs-localpv/pull/244),[@pawanpraka1](https://github.com/pawanpraka1))
* add github action for chart test and release ([#250](https://github.com/openebs/zfs-localpv/pull/250),[@shubham14bajpai](https://github.com/shubham14bajpai))
* fixing flaky sanity test case ([#256](https://github.com/openebs/zfs-localpv/pull/256),[@pawanpraka1](https://github.com/pawanpraka1))
* refactor scheduler for ZFS-LocalPV ([#249](https://github.com/openebs/zfs-localpv/pull/249),[@pawanpraka1](https://github.com/pawanpraka1))
* moving to ubuntu bionic(18.04 LTS) docker image ([#255](https://github.com/openebs/zfs-localpv/pull/255),[@pawanpraka1](https://github.com/pawanpraka1))
* fixed the kustomize yaml name to kustomization.yaml ([#243](https://github.com/openebs/zfs-localpv/pull/243),[@pawanpraka1](https://github.com/pawanpraka1))
* adding CSI Sanity test for ZFS-LocalPV ([#232](https://github.com/openebs/zfs-localpv/pull/232),[@pawanpraka1](https://github.com/pawanpraka1))

v1.2.0-RC2 / 2020-12-12
========================

v1.2.0-RC1 / 2020-12-10
========================
* removing quay from kustomization.yaml as we are using multiarch docker images ([#248](https://github.com/openebs/zfs-localpv/pull/248),[@pawanpraka1](https://github.com/pawanpraka1))
* move xfs and mount code out of zfs package ([#245](https://github.com/openebs/zfs-localpv/pull/245),[@pawanpraka1](https://github.com/pawanpraka1))
* move btrfs code out of zfs package ([#244](https://github.com/openebs/zfs-localpv/pull/244),[@pawanpraka1](https://github.com/pawanpraka1))
* add github action for chart test and release ([#250](https://github.com/openebs/zfs-localpv/pull/250),[@shubham14bajpai](https://github.com/shubham14bajpai))
* fixing flaky sanity test case ([#256](https://github.com/openebs/zfs-localpv/pull/256),[@pawanpraka1](https://github.com/pawanpraka1))
* refactor scheduler for ZFS-LocalPV ([#249](https://github.com/openebs/zfs-localpv/pull/249),[@pawanpraka1](https://github.com/pawanpraka1))
* moving to ubuntu bionic(18.04 LTS) docker image ([#255](https://github.com/openebs/zfs-localpv/pull/255),[@pawanpraka1](https://github.com/pawanpraka1))
* fixed the kustomize yaml name to kustomization.yaml ([#243](https://github.com/openebs/zfs-localpv/pull/243),[@pawanpraka1](https://github.com/pawanpraka1))
* adding CSI Sanity test for ZFS-LocalPV ([#232](https://github.com/openebs/zfs-localpv/pull/232),[@pawanpraka1](https://github.com/pawanpraka1))


v1.1.0 / 2020-11-14
========================
* changing the zfs-driver images to multi-arch docker hub ([#237](https://github.com/openebs/zfs-localpv/pull/237),[@w3aman](https://github.com/w3aman))
* Remove MountInfo struct from the api files ([#225](https://github.com/openebs/zfs-localpv/pull/225),[@codegagan](https://github.com/codegagan))
* adding deployment yaml via kustomize ([#231](https://github.com/openebs/zfs-localpv/pull/231),[@pawanpraka1](https://github.com/pawanpraka1))
* add support for creating the Clone from volume as datasource ([#234](https://github.com/openebs/zfs-localpv/pull/234),[@pawanpraka1](https://github.com/pawanpraka1))
* add support for multi arch container image ([#233](https://github.com/openebs/zfs-localpv/pull/233),[@prateekpandey14](https://github.com/prateekpandey14))
* support parallel/faster upgrades for node daemonset ([#230](https://github.com/openebs/zfs-localpv/pull/230),[@pawanpraka1](https://github.com/pawanpraka1))

v1.1.0-RC2 / 2020-11-13
========================

v1.1.0-RC1 / 2020-11-12
========================
* Remove MountInfo struct from the api files ([#225](https://github.com/openebs/zfs-localpv/pull/225),[@codegagan](https://github.com/codegagan))
* adding deployment yaml via kustomize ([#231](https://github.com/openebs/zfs-localpv/pull/231),[@pawanpraka1](https://github.com/pawanpraka1))
* add support for creating the Clone from volume as datasource ([#234](https://github.com/openebs/zfs-localpv/pull/234),[@pawanpraka1](https://github.com/pawanpraka1))
* add support for multi arch container image ([#233](https://github.com/openebs/zfs-localpv/pull/233),[@prateekpandey14](https://github.com/prateekpandey14))
* support parallel/faster upgrades for node daemonset ([#230](https://github.com/openebs/zfs-localpv/pull/230),[@pawanpraka1](https://github.com/pawanpraka1))


v1.0.1 / 2020-10-14
========================
* removing centos yamls from the repo ([#211](https://github.com/openebs/zfs-localpv/pull/211),[@pawanpraka1](https://github.com/pawanpraka1))
* adding validation for backup and restore ([#221](https://github.com/openebs/zfs-localpv/pull/221),[@pawanpraka1](https://github.com/pawanpraka1))


v1.0.1-RC2 / 2020-10-12
========================

v1.0.1-RC1 / 2020-10-08
========================
* removing centos yamls from the repo ([#211](https://github.com/openebs/zfs-localpv/pull/211),[@pawanpraka1](https://github.com/pawanpraka1))
* adding validation for backup and restore ([#221](https://github.com/openebs/zfs-localpv/pull/221),[@pawanpraka1](https://github.com/pawanpraka1))


v1.0.0 / 2020-09-15
========================
* adding velero backup and restore support ([#162](https://github.com/openebs/zfs-localpv/pull/162),[@pawanpraka1](https://github.com/pawanpraka1))
* update go version to 1.14.7 ([#201](https://github.com/openebs/zfs-localpv/pull/201),[@pawanpraka1](https://github.com/pawanpraka1))
* mounting the root filesystem to remove the dependency on the Operating system ([#204](https://github.com/openebs/zfs-localpv/pull/204),[@pawanpraka1](https://github.com/pawanpraka1))
* Add license-check for .go , .sh , Dockerfile and Makefile ([#205](https://github.com/openebs/zfs-localpv/pull/205),[@ajeetrai707](https://github.com/AJEETRAI707))

v1.0.0-RC2 / 2020-09-14
========================

v1.0.0-RC1 / 2020-09-10
========================
* adding velero backup and restore support ([#162](https://github.com/openebs/zfs-localpv/pull/162),[@pawanpraka1](https://github.com/pawanpraka1))
* update go version to 1.14.7 ([#201](https://github.com/openebs/zfs-localpv/pull/201),[@pawanpraka1](https://github.com/pawanpraka1))
* mounting the root filesystem to remove the dependency on the Operating system ([#204](https://github.com/openebs/zfs-localpv/pull/204),[@pawanpraka1](https://github.com/pawanpraka1))
* Add license-check for .go , .sh , Dockerfile and Makefile ([#205](https://github.com/openebs/zfs-localpv/pull/205),[@ajeetrai707](https://github.com/AJEETRAI707))


v0.9.2 / 2020-08-26
========================
* Reverting back to old way of checking the volume status ([#196](https://github.com/openebs/zfs-localpv/pull/196),[@pawanpraka1](https://github.com/pawanpraka1))

v0.9.1 / 2020-08-14
========================
* mounting the volume if it is ready ([#184](https://github.com/openebs/zfs-localpv/pull/184),[@pawanpraka1](https://github.com/pawanpraka1))
* fixed uuid generation issue when mount fails ([#183](https://github.com/openebs/zfs-localpv/pull/183),[@pawanpraka1](https://github.com/pawanpraka1))
* rounding off the volume size to Gi and Mi ([#191](https://github.com/openebs/zfs-localpv/pull/191),[@pawanpraka1](https://github.com/pawanpraka1))
* removing volumeLifecycleModes from the operator yaml ([#186](https://github.com/openebs/zfs-localpv/pull/186),[@pawanpraka1](https://github.com/pawanpraka1))

v0.9.1-RC2 / 2020-08-12
========================

v0.9.1-RC1 / 2020-08-10
========================
* mounting the volume if it is ready ([#184](https://github.com/openebs/zfs-localpv/pull/184),[@pawanpraka1](https://github.com/pawanpraka1))
* fixed uuid generation issue when mount fails ([#183](https://github.com/openebs/zfs-localpv/pull/183),[@pawanpraka1](https://github.com/pawanpraka1))
* rounding off the volume size to Gi and Mi ([#191](https://github.com/openebs/zfs-localpv/pull/191),[@pawanpraka1](https://github.com/pawanpraka1))
* removing volumeLifecycleModes from the operator yaml ([#186](https://github.com/openebs/zfs-localpv/pull/186),[@pawanpraka1](https://github.com/pawanpraka1))


v0.9.0 / 2020-07-14
========================
* fixing xfs mounting issue on centos with ubuntu 20.04 image ([#179](https://github.com/openebs/zfs-localpv/pull/179),[@pawanpraka1](https://github.com/pawanpraka1))
* change logger from Sirupsen/logrus to klog ([#166](https://github.com/openebs/zfs-localpv/pull/166),[@vaniisgh](https://github.com/vaniisgh))
* Add checks to ensure zfs-driver status is running in BDD test ([#171](https://github.com/openebs/zfs-localpv/pull/171),[@vaniisgh](https://github.com/vaniisgh))
* fixing duplicate UUID issue with btrfs ([#172](https://github.com/openebs/zfs-localpv/pull/172),[@pawanpraka1](https://github.com/pawanpraka1))
* adding shared mount support ZFSPV volumes ([#164](https://github.com/openebs/zfs-localpv/pull/164),[@pawanpraka1](https://github.com/pawanpraka1))
* update docs to reflect gomod migration  ([#160](https://github.com/openebs/zfs-localpv/pull/160),[@vaniisgh](https://github.com/vaniisgh))
* add golint target to makefile ([#167](https://github.com/openebs/zfs-localpv/pull/167),[@vaniisgh](https://github.com/vaniisgh))
* adding support to have btrfs filesystem for ZFS-LocalPV ([#170](https://github.com/openebs/zfs-localpv/pull/170),[@pawanpraka1](https://github.com/pawanpraka1))
* adds a filter for grpc logs to reduce the pollution ([#161](https://github.com/openebs/zfs-localpv/pull/161),[@vaniisgh](https://github.com/vaniisgh))
* adding snapshot and clone releated test cases in BDD ([#174](https://github.com/openebs/zfs-localpv/pull/174),[@pawanpraka1](https://github.com/pawanpraka1))
* add golint to travis & fix linting ([#175](https://github.com/openebs/zfs-localpv/pull/175),[@vaniisgh](https://github.com/vaniisgh))


v0.9.0-RC2 / 2020-07-11
========================
* fixing xfs mounting issue on centos with ubuntu 20.04 image ([#179](https://github.com/openebs/zfs-localpv/pull/179),[@pawanpraka1](https://github.com/pawanpraka1))

v0.9.0-RC1 / 2020-07-08
========================
* change logger from Sirupsen/logrus to klog ([#166](https://github.com/openebs/zfs-localpv/pull/166),[@vaniisgh](https://github.com/vaniisgh))
* Add checks to ensure zfs-driver status is running in BDD test ([#171](https://github.com/openebs/zfs-localpv/pull/171),[@vaniisgh](https://github.com/vaniisgh))
* fixing duplicate UUID issue with btrfs ([#172](https://github.com/openebs/zfs-localpv/pull/172),[@pawanpraka1](https://github.com/pawanpraka1))
* adding shared mount support ZFSPV volumes ([#164](https://github.com/openebs/zfs-localpv/pull/164),[@pawanpraka1](https://github.com/pawanpraka1))
* update docs to reflect gomod migration  ([#160](https://github.com/openebs/zfs-localpv/pull/160),[@vaniisgh](https://github.com/vaniisgh))
* add golint target to makefile ([#167](https://github.com/openebs/zfs-localpv/pull/167),[@vaniisgh](https://github.com/vaniisgh))
* adding support to have btrfs filesystem for ZFS-LocalPV ([#170](https://github.com/openebs/zfs-localpv/pull/170),[@pawanpraka1](https://github.com/pawanpraka1))
* adds a filter for grpc logs to reduce the pollution ([#161](https://github.com/openebs/zfs-localpv/pull/161),[@vaniisgh](https://github.com/vaniisgh))
* adding snapshot and clone releated test cases in BDD ([#174](https://github.com/openebs/zfs-localpv/pull/174),[@pawanpraka1](https://github.com/pawanpraka1))
* add golint to travis & fix linting ([#175](https://github.com/openebs/zfs-localpv/pull/175),[@vaniisgh](https://github.com/vaniisgh))


v0.8.0 / 2020-06-13
========================

  * changing image pull policy to IfNotPresent to make it not pull the image again and again ([#124](https://github.com/openebs/zfs-localpv/pull/124),[@pawanpraka1](https://github.com/pawanpraka1))
  * moving to legacy mount ([#151](https://github.com/openebs/zfs-localpv/pull/151),[@pawanpraka1](https://github.com/pawanpraka1))
  * Fixes an issue where volumes meant to be filesystem datasets got created as zvols and generally makes storageclass parameter spelling insensitive to case ([#144](https://github.com/openebs/zfs-localpv/pull/144),[@cruwe](https://github.com/cruwe))
  * include pvc name in volume events ([#150](https://github.com/openebs/zfs-localpv/pull/150),[@pawanpraka1](https://github.com/pawanpraka1))
  * Fixes an issue where PVC was bound to unusable PV created using incorrect values provided in PVC/Storageclass ([#121](https://github.com/openebs/zfs-localpv/pull/121),[@pawanpraka1](https://github.com/pawanpraka1))
  * adding v1 CRD for ZFS-LocalPV  ([#140](https://github.com/openebs/zfs-localpv/pull/140),[@pawanpraka1](https://github.com/pawanpraka1))
  * add contributing checkout list ([#138](https://github.com/openebs/zfs-localpv/pull/138),[@Icedroid](https://github.com/Icedroid))
  * fixing golint warnings ([#133](https://github.com/openebs/zfs-localpv/pull/133),[@Icedroid](https://github.com/Icedroid))
  * removing unnecessary printer columns from ZFSVolume ([#128](https://github.com/openebs/zfs-localpv/pull/128),[@pawanpraka1](https://github.com/pawanpraka1))
  * fixing stale ZFSVolume resource issue when deleting the pvc in pending state ([#145](https://github.com/openebs/zfs-localpv/pull/145),[@pawanpraka1](https://github.com/pawanpraka1))
  * Updated the doc for custom-topology support ([#122](https://github.com/openebs/zfs-localpv/pull/122),[@w3aman](https://github.com/w3aman))
  * adding operator yaml for centos7 and centos8 ([#149](https://github.com/openebs/zfs-localpv/pull/149),[@pawanpraka1](https://github.com/pawanpraka1))
  * honouring readonly flag for ZFS-LocalPV ([#137](https://github.com/openebs/zfs-localpv/pull/137),[@pawanpraka1](https://github.com/pawanpraka1))

v0.8.0-RC2 / 2020-06-12
========================

v0.8.0-RC1 / 2020-06-10
========================

  * changing image pull policy to IfNotPresent to make it not pull the image again and again ([#124](https://github.com/openebs/zfs-localpv/pull/124),[@pawanpraka1](https://github.com/pawanpraka1))
  * moving to legacy mount ([#151](https://github.com/openebs/zfs-localpv/pull/151),[@pawanpraka1](https://github.com/pawanpraka1))
  * Fixes an issue where volumes meant to be filesystem datasets got created as zvols and generally makes storageclass parameter spelling insensitive to case ([#144](https://github.com/openebs/zfs-localpv/pull/144),[@cruwe](https://github.com/cruwe))
  * include pvc name in volume events ([#150](https://github.com/openebs/zfs-localpv/pull/150),[@pawanpraka1](https://github.com/pawanpraka1))
  * Fixes an issue where PVC was bound to unusable PV created using incorrect values provided in PVC/Storageclass ([#121](https://github.com/openebs/zfs-localpv/pull/121),[@pawanpraka1](https://github.com/pawanpraka1))
  * adding v1 CRD for ZFS-LocalPV  ([#140](https://github.com/openebs/zfs-localpv/pull/140),[@pawanpraka1](https://github.com/pawanpraka1))
  * add contributing checkout list ([#138](https://github.com/openebs/zfs-localpv/pull/138),[@Icedroid](https://github.com/Icedroid))
  * fixing golint warnings ([#133](https://github.com/openebs/zfs-localpv/pull/133),[@Icedroid](https://github.com/Icedroid))
  * removing unnecessary printer columns from ZFSVolume ([#128](https://github.com/openebs/zfs-localpv/pull/128),[@pawanpraka1](https://github.com/pawanpraka1))
  * fixing stale ZFSVolume resource issue when deleting the pvc in pending state ([#145](https://github.com/openebs/zfs-localpv/pull/145),[@pawanpraka1](https://github.com/pawanpraka1))
  * Updated the doc for custom-topology support ([#122](https://github.com/openebs/zfs-localpv/pull/122),[@w3aman](https://github.com/w3aman))
  * adding operator yaml for centos7 and centos8 ([#149](https://github.com/openebs/zfs-localpv/pull/149),[@pawanpraka1](https://github.com/pawanpraka1))
  * honouring readonly flag for ZFS-LocalPV ([#137](https://github.com/openebs/zfs-localpv/pull/137),[@pawanpraka1](https://github.com/pawanpraka1))


v0.7.0 / 2020-05-15
=======================

  * feat(grafana): adding basic grafana dashboard ([110](https://github.com/openebs/zfs-localpv/pull/110),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(version): use the travis tag for the version ([114](https://github.com/openebs/zfs-localpv/pull/114),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(README): Fix the link in README file to the raw-block-volume.md file ([109](https://github.com/openebs/zfs-localpv/pull/109),
  [@w3aman](https://github.com/w3aman))
  * chore(import-vol): adding steps to import existing volume to ZFS-LocalPV ([108](https://github.com/openebs/zfs-localpv/pull/108),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding raw block volume details in README ([106](https://github.com/openebs/zfs-localpv/pull/106),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refact(build):trim leading v from image tag ([105](https://github.com/openebs/zfs-localpv/pull/105),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refact(build): make the docker images configurable ([104](https://github.com/openebs/zfs-localpv/pull/104),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(block): adding block volume support for ZFSPV ([102](https://github.com/openebs/zfs-localpv/pull/102),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(topokey): changing topology key to unique name ([101](https://github.com/openebs/zfs-localpv/pull/101),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * docs(project): adding project specific files ([99](https://github.com/openebs/zfs-localpv/pull/99),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(doc , format): Fixed the formatting of ReadME file for upgrade ([98](https://github.com/openebs/zfs-localpv/pull/98),
  [@w3aman](https://github.com/w3aman))
  * feat(topology): adding support for custom topology keys ([94](https://github.com/openebs/zfs-localpv/pull/94),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * added developer environment examples ([#92](https://github.com/openebs/zfs-localpv/pull/92),
  [@filippobosi](https://github.com/filippobosi))

v0.7.0-RC2 / 2020-05-13
=======================


v0.7.0-RC1 / 2020-05-08
=======================

  * fix(README): Fix the link in README file to the raw-block-volume.md file ([109](https://github.com/openebs/zfs-localpv/pull/109),
  [@w3aman](https://github.com/w3aman))
  * chore(import-vol): adding steps to import existing volume to ZFS-LocalPV ([108](https://github.com/openebs/zfs-localpv/pull/108),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding raw block volume details in README ([106](https://github.com/openebs/zfs-localpv/pull/106),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refact(build):trim leading v from image tag ([105](https://github.com/openebs/zfs-localpv/pull/105),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refact(build): make the docker images configurable ([104](https://github.com/openebs/zfs-localpv/pull/104),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(block): adding block volume support for ZFSPV ([102](https://github.com/openebs/zfs-localpv/pull/102),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(topokey): changing topology key to unique name ([101](https://github.com/openebs/zfs-localpv/pull/101),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * docs(project): adding project specific files ([99](https://github.com/openebs/zfs-localpv/pull/99),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(doc , format): Fixed the formatting of ReadME file for upgrade ([98](https://github.com/openebs/zfs-localpv/pull/98),
  [@w3aman](https://github.com/w3aman))
  * feat(topology): adding support for custom topology keys ([94](https://github.com/openebs/zfs-localpv/pull/94),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * added developer environment examples ([#92](https://github.com/openebs/zfs-localpv/pull/92),
  [@filippobosi](https://github.com/filippobosi))

0.6.1 / 2020-04-23
=======================

  * potential data loss in case of pod deletion ([#89](https://github.com/openebs/zfs-localpv/pull/89),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * avoid creation of volumeattachment object to fix slow volume attachment ([#85](https://github.com/openebs/zfs-localpv/pull/85),
  [@pawanpraka1](https://github.com/pawanpraka1))

0.6.0 / 2020-04-14
=======================

  * feat(validation): adding validation for ZFSPV CR parameters ([#66](https://github.com/openebs/zfs-localpv/pull/66),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(zfspv): adding poolname info to the PV volumeattributes ([#80](https://github.com/openebs/zfs-localpv/pull/80),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(zfspv): handling unmounted volume ([#78](https://github.com/openebs/zfs-localpv/pull/78),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(crd-gen): automate the CRDs generation with validations for APIs ([#75](https://github.com/openebs/zfs-localpv/pull/75),
  [@prateekpandey14](https://github.com/prateekpandey14))
  * feat(crd): scripts to help migrating to new CRDs ([#73](https://github.com/openebs/zfs-localpv/pull/73),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refactor(crd): move CR from openebs.io to zfs.openebs.io ([#70](https://github.com/openebs/zfs-localpv/pull/70),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(zfspv): Upgrade the base ubuntu package ([#68](https://github.com/openebs/zfs-localpv/pull/68),
  [@stevefan1999-personal](https://github.com/stevefan1999-personal))
  * fix(test): fixing resize flaky test case ([#71](https://github.com/openebs/zfs-localpv/pull/71),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(xfs): clearing the xfs log before generating UUID ([#64](https://github.com/openebs/zfs-localpv/pull/64),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(readme): adding e2e project link in README ([#65](https://github.com/openebs/zfs-localpv/pull/65),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(xfs): fixing xfs duplicate uuid for cloned volumes ([#63](https://github.com/openebs/zfs-localpv/pull/63),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(version): Makefile and version enhancement ([#62](https://github.com/openebs/zfs-localpv/pull/62),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.6-RC2 / 2020-04-11
=======================

  * feat(zfspv): handling unmounted volume ([#78](https://github.com/openebs/zfs-localpv/pull/78),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.6-RC1 / 2020-04-08
=======================

  * feat(crd-gen): automate the CRDs generation with validations for APIs ([#75](https://github.com/openebs/zfs-localpv/pull/75),
  [@prateekpandey14](https://github.com/prateekpandey14))
  * feat(crd): scripts to help migrating to new CRDs ([#73](https://github.com/openebs/zfs-localpv/pull/73),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refactor(crd): move CR from openebs.io to zfs.openebs.io ([#70](https://github.com/openebs/zfs-localpv/pull/70),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(zfspv): Upgrade the base ubuntu package ([#68](https://github.com/openebs/zfs-localpv/pull/68),
  [@stevefan1999-personal](https://github.com/stevefan1999-personal))
  * fix(test): fixing resize flaky test case ([#71](https://github.com/openebs/zfs-localpv/pull/71),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(xfs): clearing the xfs log before generating UUID ([#64](https://github.com/openebs/zfs-localpv/pull/64),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(readme): adding e2e project link in README ([#65](https://github.com/openebs/zfs-localpv/pull/65),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(xfs): fixing xfs duplicate uuid for cloned volumes ([#63](https://github.com/openebs/zfs-localpv/pull/63),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(version): Makefile and version enhancement ([#62](https://github.com/openebs/zfs-localpv/pull/62),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.5 / 2020-03-14
=======================

  * fix(clone): setting properties on the clone volume ([#57](https://github.com/openebs/zfs-localpv/pull/57),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding resize details in README ([#53](https://github.com/openebs/zfs-localpv/pull/53),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(resize): adding BDD test for Online volume expansion ([#52](https://github.com/openebs/zfs-localpv/pull/52),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(resize): adding Online volume expansion support for ZFSPV ([#51](https://github.com/openebs/zfs-localpv/pull/51),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(analytics): adding google analytics for ZFSPV ([#49](https://github.com/openebs/zfs-localpv/pull/49),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): updating readme with snapshot and clone details ([#48](https://github.com/openebs/zfs-localpv/pull/48),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc):  Adding the list of e2e test cases ([#50](https://github.com/openebs/zfs-localpv/pull/50),
  [@w3aman](https://github.com/w3aman))
  * fix(operator): update provisioner image to support snapshot datasource ([#46](https://github.com/openebs/zfs-localpv/pull/46),
  [@prateekpandey14](https://github.com/prateekpandey14))

v0.5-RC2 / 2020-03-12
=======================

  * fix(clone): setting properties on the clone volume ([#57](https://github.com/openebs/zfs-localpv/pull/57),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.5-RC1 / 2020-03-06
=======================

  * chore(doc): adding resize details in README ([#53](https://github.com/openebs/zfs-localpv/pull/53),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(resize): adding BDD test for Online volume expansion ([#52](https://github.com/openebs/zfs-localpv/pull/52),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(resize): adding Online volume expansion support for ZFSPV ([#51](https://github.com/openebs/zfs-localpv/pull/51),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(analytics): adding google analytics for ZFSPV ([#49](https://github.com/openebs/zfs-localpv/pull/49),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): updating readme with snapshot and clone details ([#48](https://github.com/openebs/zfs-localpv/pull/48),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc):  Adding the list of e2e test cases ([#50](https://github.com/openebs/zfs-localpv/pull/50),
  [@w3aman](https://github.com/w3aman))
  * fix(operator): update provisioner image to support snapshot datasource ([#46](https://github.com/openebs/zfs-localpv/pull/46),
  [@prateekpandey14](https://github.com/prateekpandey14))

v0.4 / 2020-02-13
=======================

  * feat(zfspv): adding snapshot and clone support for ZFSPV ([#39](https://github.com/openebs/zfs-localpv/pull/32),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(zfspv): do not destroy the dataset with -R option ([#40](https://github.com/openebs/zfs-localpv/pull/40),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix(doc): Resolving the typo error in README doc ([#38](https://github.com/openebs/zfs-localpv/pull/38),
  [@w3aman](https://github.com/w3aman))
  * chore(metrics): adding list of zfs metrics exposed by prometheus ([#36](https://github.com/openebs/zfs-localpv/pull/36),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * refactor(version): bumping the version to 0.4 ([#37](https://github.com/openebs/zfs-localpv/pull/37),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding v0.3 changelog in the repo ([#35](https://github.com/openebs/zfs-localpv/pull/35),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.3 / 2020-01-15
=======================

  * feat(alert): adding sample prometheus rules for ZFSPV ([#32](https://github.com/openebs/zfs-localpv/pull/32),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(HA): adding support to have controller in HA  ([#31](https://github.com/openebs/zfs-localpv/pull/31),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding contributing and faq doc ([#29](https://github.com/openebs/zfs-localpv/pull/29),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * feat(stats): adding volume usage stats ([#27](https://github.com/openebs/zfs-localpv/pull/27),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): making zfs-localpv repository CNCF compatible ([#26](https://github.com/openebs/zfs-localpv/pull/26),
  [#28](https://github.com/openebs/zfs-localpv/pull/28), [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding roadmap in the README ([#25](https://github.com/openebs/zfs-localpv/pull/25),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * test(zfspv): adding test cases to verify zfs property update ([#24](https://github.com/openebs/zfs-localpv/pull/24),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * chore(doc): adding changelog in the repo ([#23](https://github.com/openebs/zfs-localpv/pull/23),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.2 / 2019-12-09
=======================

  * making test cases to run on forked repo ([#22](https://github.com/openebs/zfs-localpv/pull/22),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * integration test cases for ZFSPV ([#21](https://github.com/openebs/zfs-localpv/pull/21),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * changing image pull policy to IfNotPresent ([#20](https://github.com/openebs/zfs-localpv/pull/20),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * renamed watcher to mgmt package ([#19](https://github.com/openebs/zfs-localpv/pull/19),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fixing mongo yaml ([#18](https://github.com/openebs/zfs-localpv/pull/18),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * updating readme with latest details ([#17](https://github.com/openebs/zfs-localpv/pull/17),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fix scheduling algorithm doc ([#16](https://github.com/openebs/zfs-localpv/pull/16),
  [@akhilerm](https://github.com/akhilerm))
  * adding support for applications to create "zfs" filesystem ([#15](https://github.com/openebs/zfs-localpv/pull/15),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * fixed a typo for thinprovision json name. ([#14](https://github.com/openebs/zfs-localpv/pull/14),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * updating sample ZFSVolume CR ([#13](https://github.com/openebs/zfs-localpv/pull/13),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * remove unnecessary deploy from travis ([#12](https://github.com/openebs/zfs-localpv/pull/12),
  [@pawanpraka1](https://github.com/pawanpraka1))

v0.1 / 2019-11-07
=======================

  * updating readme with latest details ([#11](https://github.com/openebs/zfs-localpv/pull/11),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * adding xfs filesystem support for zfs-localpv ([#10](https://github.com/openebs/zfs-localpv/pull/10),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * volume count based scheduler for ZFSPV ([#8](https://github.com/openebs/zfs-localpv/pull/8),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * adding topology support for zfspv ([#7](https://github.com/openebs/zfs-localpv/pull/7),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * adding encryption in ZFSVolume CR ([#6](https://github.com/openebs/zfs-localpv/pull/6),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * updating README with volume property usage ([#5](https://github.com/openebs/zfs-localpv/pull/5),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * not able to deploy on rancher with ZFS 0.8 ([#4](https://github.com/openebs/zfs-localpv/pull/4),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * Add license scan report and status ([#3](https://github.com/openebs/zfs-localpv/pull/3),
  [@fossabot](https://github.com/fossabot))
  * adding README for ZFSPV ([#2](https://github.com/openebs/zfs-localpv/pull/2),
  [@pawanpraka1](https://github.com/pawanpraka1))
  * Initial commit for provisioning and deprovisioning the volumes ([#1](https://github.com/openebs/zfs-localpv/pull/1),
  [@pawanpraka1](https://github.com/pawanpraka1))
