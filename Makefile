# list only csi source code directories
PACKAGES = $(shell go list ./... | grep -v 'pkg/generated')

# Lint our code. Reference: https://golang.org/cmd/vet/
VETARGS?=-asmdecl -atomic -bool -buildtags -copylocks -methods \
         -nilfunc -printf -rangeloops -shift -structtags -unsafeptr

GOLANGCI_LINT_VERSION = 2.14.0
GOLANGCI_LINT_ARGS = -E dupl,revive,bodyclose,goconst,misspell --timeout 5m0s

# Tools required for different make
# targets or for development purposes
EXTERNAL_TOOLS=\
	golang.org/x/tools/cmd/cover@v0.1.0-deprecated \
	golang.org/x/lint/golint@v0.0.0-20241112194109-818c5a804067 \
	github.com/axw/gocov/gocov@v1.2.1 \
	github.com/matm/gocov-html/cmd/gocov-html@v1.4.0 \
	github.com/onsi/ginkgo/v2/ginkgo@v2.28.3

# The images can be pushed to any docker/image registeries
# like docker hub, quay. The registries are specified in
# the `build/push` script.
#
# The images of a project or company can then be grouped
# or hosted under a unique organization key like `openebs`
#
# Each component (container) will be pushed to a unique
# repository under an organization.
# Putting all this together, an unique uri for a given
# image comprises of:
#   <registry url>/<image org>/<image repo>:<image-tag>
#
# IMAGE_ORG can be used to customize the organization
# under which images should be pushed.
# By default the organization name is `openebs`.

ifeq (${IMAGE_ORG}, )
  IMAGE_ORG="openebs"
  export IMAGE_ORG
endif

# Specify the date of build
DBUILD_DATE=$(shell date -u +'%Y-%m-%dT%H:%M:%SZ')

# Specify the docker arg for repository url
ifeq (${DBUILD_REPO_URL}, )
  DBUILD_REPO_URL="https://github.com/openebs/zfs-localpv"
  export DBUILD_REPO_URL
endif

# Specify the docker arg for website url
ifeq (${DBUILD_SITE_URL}, )
  DBUILD_SITE_URL="https://openebs.io"
  export DBUILD_SITE_URL
endif


# Set the path to the Chart.yaml file
ROOT_DIR:=$(dir $(realpath $(firstword $(MAKEFILE_LIST))))
CHART_YAML:=${ROOT_DIR}/deploy/helm/charts/Chart.yaml

ifeq (${IMAGE_TAG}, )
  IMAGE_TAG := $(shell awk -F': ' '/^version:/ {print $$2}' $(CHART_YAML))
  export IMAGE_TAG
endif

# Determine the arch/os
ifeq (${XC_OS}, )
  XC_OS:=$(shell go env GOOS)
endif
export XC_OS
ifeq (${XC_ARCH}, )
  XC_ARCH:=$(shell go env GOARCH)
endif
export XC_ARCH
ARCH:=${XC_OS}_${XC_ARCH}
export ARCH

export DBUILD_ARGS=--build-arg DBUILD_DATE=${DBUILD_DATE} --build-arg DBUILD_REPO_URL=${DBUILD_REPO_URL} --build-arg DBUILD_SITE_URL=${DBUILD_SITE_URL} --build-arg BRANCH=${BRANCH} --build-arg RELEASE_TAG=${RELEASE_TAG} --build-arg IMAGE_TAG=${IMAGE_TAG}

# Specify the name for the binary
CSI_DRIVER=zfs-driver

.PHONY: all
all: test manifests zfs-driver-image

.PHONY: clean
clean:
	@echo "--> Cleaning Directory" ;
	go clean -testcache
	rm -rf bin
	./ci/ci-test.sh clean
	chmod -R u+w ${GOPATH}/bin/${CSI_DRIVER} 2>/dev/null || true
	chmod -R u+w ${GOPATH}/pkg/* 2>/dev/null || true
	rm -rf ${GOPATH}/bin/${CSI_DRIVER}
	rm -rf ${GOPATH}/pkg/*

.PHONY: format
format:
	@echo "--> Running go fmt"
	@go fmt $(PACKAGES)

.PHONY: test
test: format
	@echo "--> Running go test" ;
	@./buildscripts/test-cov.sh


.PHONY: deps
deps:
	@echo "--> Tidying up submodules"
	@go mod tidy
	@echo "--> Verifying submodules"
	@go mod verify

.PHONY: verify-deps
verify-deps: deps
	@if !(git diff --quiet HEAD -- go.sum go.mod); then \
		echo "go module files are out of date, please commit the changes to go.mod and go.sum"; exit 1; \
	fi

# Bootstrap downloads tools required
# during build
.PHONY: bootstrap
bootstrap: controller-gen install-golangci-lint
	@for tool in  $(EXTERNAL_TOOLS) ; do \
		echo "+ Installing $$tool" ; \
		GO111MODULE=on go install -mod=mod $$tool; \
	done

## golangci-lint tool used to check linting tools in codebase
## Example: golangci-lint document is not recommending
##			to use `go get <path>`. For more info:
##          https://golangci-lint.run/usage/install/#install-from-source
##
## Install golangci-lint only if tool doesn't exist in system
.PHONY: install-golangci-lint
install-golangci-lint:
	$(if $(shell which golangci-lint), echo "golangci-lint already exist in system", (curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/v$(GOLANGCI_LINT_VERSION)/install.sh | sh -s -- -b "$(shell go env GOPATH)/bin" v$(GOLANGCI_LINT_VERSION)))

.PHONY: golangci-lint-version
golangci-lint-version:
	@echo $(GOLANGCI_LINT_VERSION)

.PHONY: golangci-lint-args
golangci-lint-args:
	@printf '%s\n' '$(GOLANGCI_LINT_ARGS)'

.PHONY: controller-gen
controller-gen:
	@go install -mod=mod sigs.k8s.io/controller-tools/cmd/controller-gen@v0.21.0

# SRC_PKG is the path of code files
SRC_PKG := github.com/openebs/zfs-localpv/v2/pkg

# code generation for custom resources
.PHONY: kubegen
kubegen: kubegendelete deepcopy-install clientset-install lister-install informer-install
	@GEN_SRC=openebs.io/zfs/v1 make deepcopy clientset lister informer

# deletes generated code by codegen
.PHONY: kubegendelete
kubegendelete:
	@rm -rf pkg/generated/clientset
	@rm -rf pkg/generated/lister
	@rm -rf pkg/generated/informer

# Install generators (v0.34.1)
.PHONY: deepcopy-install
deepcopy-install:
	@go install -mod=mod k8s.io/code-generator/cmd/deepcopy-gen@v0.35.4

.PHONY: clientset-install
clientset-install:
	@go install -mod=mod k8s.io/code-generator/cmd/client-gen@v0.35.4

.PHONY: lister-install
lister-install:
	@go install -mod=mod k8s.io/code-generator/cmd/lister-gen@v0.35.4

.PHONY: informer-install
informer-install:
	@go install -mod=mod k8s.io/code-generator/cmd/informer-gen@v0.35.4

# Generate deepcopy (positional input package)
.PHONY: deepcopy
deepcopy:
	@echo "+ Generating deepcopy funcs for $(GEN_SRC)"
	@deepcopy-gen \
		--output-file zz_generated.deepcopy.go \
		$(SRC_PKG)/apis/$(GEN_SRC)

# Generate clientset (versioned)
.PHONY: clientset
clientset:
	@echo "+ Generating clientsets for $(GEN_SRC)"
	@client-gen \
		--fake-clientset=true \
		--input $(GEN_SRC) \
		--input-base $(SRC_PKG)/apis \
		--clientset-name versioned \
		--output-dir pkg/generated/clientset \
		--output-pkg $(SRC_PKG)/generated/clientset

# Generate listers (positional input package, explicit outputs)
.PHONY: lister
lister:
	@echo "+ Generating lister for $(GEN_SRC)"
	@lister-gen \
		--output-dir pkg/generated/lister \
		--output-pkg $(SRC_PKG)/generated/lister \
		$(SRC_PKG)/apis/$(GEN_SRC)

# Generate informers (positional input package, explicit outputs)
.PHONY: informer
informer:
	@echo "+ Generating informer for $(GEN_SRC)"
	@informer-gen \
		--versioned-clientset-package $(SRC_PKG)/generated/clientset/versioned \
		--listers-package $(SRC_PKG)/generated/lister \
		--output-dir pkg/generated/informer \
		--output-pkg $(SRC_PKG)/generated/informer \
		$(SRC_PKG)/apis/$(GEN_SRC)

manifests:
	@echo "+ Generating zfs localPV crds"
	./buildscripts/generate-manifests.sh

.PHONY: zfs-driver
zfs-driver: format
	@echo "--------------------------------"
	@echo "--> Building ${CSI_DRIVER}        "
	@echo "--------------------------------"
	@PNAME=${CSI_DRIVER} CTLNAME=${CSI_DRIVER} sh -c "'./buildscripts/build.sh'"

.PHONY: zfs-driver-image
zfs-driver-image: zfs-driver
	@echo "--------------------------------"
	@echo "+ Generating ${CSI_DRIVER} image"
	@echo "--------------------------------"
	@cp bin/${CSI_DRIVER}/${CSI_DRIVER} LICENSE buildscripts/${CSI_DRIVER}/
	cd buildscripts/${CSI_DRIVER} && docker build -t ${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG} ${DBUILD_ARGS} . && docker tag ${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG} quay.io/${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG}
	@rm buildscripts/${CSI_DRIVER}/${CSI_DRIVER} buildscripts/${CSI_DRIVER}/LICENSE

# Red Hat container certification checks on the zfs-driver-image build, with linux-utils' openshift-preflight.sh from shell.nix.
# RunAsNonRoot is allowed to fail as the node plugin must run as root.
.PHONY: openshift-preflight
openshift-preflight: zfs-driver-image
	OPENSHIFT_PREFLIGHT_ALLOWED_FAILURES=RunAsNonRoot openshift-preflight.sh docker-daemon:${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG}

# FIPS 140-3 checks on the zfs-driver-image build, with linux-utils' fips-check.sh from shell.nix.
.PHONY: fips-check
fips-check: zfs-driver-image
	FIPS_CHECK_GO_BINARIES=/usr/local/bin/${CSI_DRIVER} fips-check.sh ${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG}

.PHONY: image-tag
image-tag:
	@echo ${IMAGE_TAG}

.PHONY: image-repo
image-repo:
	@echo ${IMAGE_ORG}/${CSI_DRIVER}

.PHONY: image-ref
image-ref:
	@echo ${IMAGE_ORG}/${CSI_DRIVER}:${IMAGE_TAG}

.PHONY: ci
profile ?= regular
ci:
	@echo "--> Running ci test with profile: $(profile)"
	./ci/ci-test.sh run --profile "$(profile)"

.PHONY: helm-install
helm-install:
	./ci/ci-test.sh install

.PHONY: sanity
sanity:
	@echo "--> Running CSI Sanity test";
	./ci/sanity.sh

# Push images
deploy-images:
	@DIMAGE="${IMAGE_ORG}/zfs-driver" ./buildscripts/push

.PHONY: golint
golint:
	@echo "--> Running golint"
	CGO_ENABLED=0 golangci-lint run $(GOLANGCI_LINT_ARGS)
	@echo "Completed golangci-lint no recommendations !!"
	@echo "--------------------------------"
	@echo ""

.PHONY: verify-manifests
verify-manifests: bootstrap manifests
	@./buildscripts/check-diff.sh
	@echo "Completed verify-manifests no changes detected !!"

.PHONY: verify-kubegen
verify-kubegen: bootstrap kubegen
	@./buildscripts/check-diff.sh
	@echo "Completed verify-codegen no changes detected !!"

.PHONY: verify-go-version
verify-go-version:
	@./buildscripts/check-go-version.sh

include Makefile.buildx.mk
