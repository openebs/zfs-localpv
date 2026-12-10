FROM registry.access.redhat.com/ubi9/ubi-micro:9.9@sha256:dbd325b96bcd432dd42816d31412bdf1dc0fb973b79ed310344bc23c76c068db AS micro

# ubi-micro has no package manager: install into a copy of it from ubi, then copy back what changed.
FROM registry.access.redhat.com/ubi9/ubi:9.9@sha256:e45746866f611d164042b961cd83f1093c4fdb422d9b99fcf23ff951626044f8 AS build
COPY --from=micro / /rootfs
COPY almalinux.repo /etc/yum.repos.d/
# The FIPS provider is the CMVP validated one (#5573): the UBI repos' metadata only lists the latest build, which isn't
# validated yet, but the validated packages are still on the UBI CDN (localpkg_gpgcheck checks their signature).
# The removed packages are only pulled in via systemd/pam and are never used by the driver.
RUN arch=$(uname -m) && fips=https://cdn-ubi.redhat.com/content/public/ubi/dist/ubi9/9/$arch/baseos/os/Packages/o \
 && dnf -y -q --installroot /rootfs --setopt reposdir=/etc/yum.repos.d --setopt install_weak_deps=0 \
      --setopt localpkg_gpgcheck=1 --nodocs install \
      util-linux ca-certificates xfsprogs e2fsprogs btrfs-progs netcat \
      $fips/openssl-fips-provider-3.0.7-8.el9.$arch.rpm $fips/openssl-fips-provider-so-3.0.7-8.el9.$arch.rpm \
 && rpm --root /rootfs -e --nodeps --noscripts systemd systemd-pam systemd-rpm-macros dbus dbus-broker dbus-common \
      pam libpwquality cracklib cracklib-dicts shadow-utils libsemanage libdb \
 && rm -f /rootfs/usr/bin/login /rootfs/usr/bin/su /rootfs/usr/sbin/runuser \
 && dnf -q --installroot /rootfs clean all

# The OpenSSL config only loads the FIPS (+ base) provider, so non-FIPS algorithms can't be fetched even explicitly.
# The stock config is kept as openssl-no-fips.cnf, used via OPENSSL_CONF when the chart disables FIPS mode.
RUN cp /rootfs/etc/pki/tls/openssl.cnf /rootfs/etc/pki/tls/openssl-no-fips.cnf \
 && sed -i -e 's/^default = default_sect$/fips = fips_sect\nbase = base_sect/' \
      -e 's/^\[default_sect\]$/[fips_sect]\nactivate = 1\n\n[base_sect]/' \
      -e 's/^\[ evp_properties \]$/&\ndefault_properties = fips=yes/' \
      /rootfs/etc/pki/tls/openssl.cnf

# Rewriting ubi-micro's own files in a new layer fails the Red Hat certification (preflight HasModifiedFiles).
RUN --mount=from=micro,target=/micro dnf -y -q --setopt install_weak_deps=0 install rsync \
 && rsync -aH --checksum --compare-dest=/micro/ /rootfs/ /delta/

# Chainguard's openssl-fips-test, to check OpenSSL's FIPS mode in the image (e.g. with linux-utils' fips-check). It
# dlopens libcrypto, and is built on the same UBI as the image's packages, so it tests the image's glibc and OpenSSL.
FROM registry.access.redhat.com/ubi9/ubi:9.9@sha256:e45746866f611d164042b961cd83f1093c4fdb422d9b99fcf23ff951626044f8 AS openssl-fips-test
ADD https://github.com/chainguard-sandbox/openssl-fips-test.git#fd36cce97e189a876dfbf4a6cc2a4b581bfea967 /src
# linux-utils' patch adds RHEL 9's validated FIPS provider (CMVP #5573) to the certificates it reports.
ADD https://github.com/openebs/linux-utils.git#97371518f9997785298deb06c1425d1ced6186f0 /linux-utils
RUN dnf -y -q install gcc make openssl-devel patch \
 && patch -d /src -p1 < /linux-utils/.github/actions/fips-check/openssl-fips-test-rhel.patch \
 && make -s -C /src

FROM micro
COPY --from=build /delta /

ARG DBUILD_DATE
ARG DBUILD_REPO_URL
ARG DBUILD_SITE_URL
ARG IMAGE_TAG

COPY LICENSE /licenses/
COPY --from=openssl-fips-test /src/openssl-fips-test /usr/local/bin/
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
