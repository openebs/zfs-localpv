FROM registry.access.redhat.com/ubi9/ubi-micro:9.9@sha256:dbd325b96bcd432dd42816d31412bdf1dc0fb973b79ed310344bc23c76c068db AS micro

# ubi-micro has no package manager: install into a copy of it from ubi, then copy back what changed.
FROM registry.access.redhat.com/ubi9/ubi:9.9@sha256:e45746866f611d164042b961cd83f1093c4fdb422d9b99fcf23ff951626044f8 AS build
COPY --from=micro / /rootfs
COPY almalinux.repo /etc/yum.repos.d/
# The removed packages are only pulled in via systemd/pam and are never used by the driver.
RUN dnf -y -q --installroot /rootfs --setopt reposdir=/etc/yum.repos.d --setopt install_weak_deps=0 --nodocs install \
      util-linux ca-certificates xfsprogs e2fsprogs btrfs-progs netcat openssl-fips-provider \
 && rpm --root /rootfs -e --nodeps --noscripts systemd systemd-pam systemd-rpm-macros dbus dbus-broker dbus-common \
      pam libpwquality cracklib cracklib-dicts shadow-utils libsemanage libdb \
 && rm -f /rootfs/usr/bin/login /rootfs/usr/bin/su /rootfs/usr/sbin/runuser \
 && dnf -q --installroot /rootfs clean all

# Load only the FIPS (+ base) provider, so non-FIPS algorithms can't be fetched even explicitly.
RUN sed -i -e 's/^default = default_sect$/fips = fips_sect\nbase = base_sect/' \
      -e 's/^\[default_sect\]$/[fips_sect]\nactivate = 1\n\n[base_sect]/' \
      -e 's/^\[ evp_properties \]$/&\ndefault_properties = fips=yes/' /rootfs/etc/pki/tls/openssl.cnf

# Rewriting ubi-micro's own files in a new layer fails the Red Hat certification (preflight HasModifiedFiles).
RUN --mount=from=micro,target=/micro dnf -y -q --setopt install_weak_deps=0 install rsync \
 && rsync -aH --checksum --compare-dest=/micro/ /rootfs/ /delta/

FROM micro
COPY --from=build /delta /
ENV OPENSSL_FORCE_FIPS_MODE=1

ARG DBUILD_DATE
ARG DBUILD_REPO_URL
ARG DBUILD_SITE_URL
ARG IMAGE_TAG

COPY LICENSE /licenses/
COPY zfs-driver /usr/local/bin/

# Labels required by Red Hat (OpenShift) container certification.
LABEL name="openebs/zfs-driver" \
      vendor="OpenEBS" \
      maintainer="OpenEBS Maintainers" \
      version="${IMAGE_TAG:-develop}" \
      release="${IMAGE_TAG:-develop}" \
      summary="OpenEBS ZFS LocalPV CSI Driver" \
      description="CSI driver that provisions local persistent volumes from ZFS pools" \
      url="${DBUILD_SITE_URL}" \
      io.k8s.display-name="OpenEBS ZFS LocalPV Driver" \
      io.k8s.description="CSI driver that provisions local persistent volumes from ZFS pools"
LABEL org.label-schema.name="zfs-driver"
LABEL org.label-schema.description="OpenEBS ZFS LocalPV Driver"
LABEL org.label-schema.schema-version="1.0"
LABEL org.label-schema.build-date=$DBUILD_DATE
LABEL org.label-schema.vcs-url=$DBUILD_REPO_URL
LABEL org.label-schema.url=$DBUILD_SITE_URL

ENTRYPOINT ["/usr/local/bin/zfs-driver"]
EXPOSE 7676 7777
