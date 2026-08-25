SHELL := /bin/sh

.PHONY: fmt fmt-check vet test test-race test-cover test-contract test-legacy test-skill test-delivery-validation test-cd-scripts test-ci-release-gate test-release-gate-docs test-release-packaging release-gate-status test-cli-audit toolchain-check \
	build build-linux-amd64 release release-artifacts release-darwin-arm64 \
	build-linux-amd64-test release-linux-amd64 release-linux-arm64 release-bootstrap release-checksums release-smoke clean check

BINARY ?= bin/upmctl
DIST_DIR ?= dist
RELEASE_VERSION := $(shell ./scripts/build-metadata.sh release-version)
CHECKSUMS ?=
CANDIDATE_MANIFEST ?=
BUILDINFO_PACKAGE := github.com/upmio/kubespray-upm/upmctl/internal/buildinfo
GO_FILES := $(shell find . -path './vendor' -prune -o -name '*.go' -type f -print)

VERSION ?= $(shell ./scripts/build-metadata.sh version)
GIT_COMMIT ?= $(shell ./scripts/build-metadata.sh commit)
SOURCE_DATE_EPOCH ?= $(shell ./scripts/build-metadata.sh epoch)
BUILD_DATE ?= $(shell SOURCE_DATE_EPOCH='$(SOURCE_DATE_EPOCH)' ./scripts/build-metadata.sh date)

LDFLAGS := -s -w \
	-X $(BUILDINFO_PACKAGE).Version=$(VERSION) \
	-X $(BUILDINFO_PACKAGE).GitCommit=$(GIT_COMMIT) \
	-X $(BUILDINFO_PACKAGE).BuildDate=$(BUILD_DATE)
GO_BUILD_FLAGS := -trimpath -buildvcs=false -ldflags "$(LDFLAGS)"

fmt:
	gofmt -w $(GO_FILES)

fmt-check:
	@test -z "$$(gofmt -l $(GO_FILES))"

vet:
	go vet ./...

test:
	go test ./...

test-race:
	go test -race ./...

test-cover:
	go test -coverprofile=coverage.out ./...

test-contract:
	go test ./internal/output ./internal/cli ./internal/contract -run 'JSON|Error|Contract|Capabilities|Timeout|Schema'

test-legacy:
	bash ../vagrant_setup_scripts/tests/test_network_wizard.sh
	bash ../vagrant_setup_scripts/tests/test_kubespray_core_integration.sh

# Separately runnable source gate for the packaged Codex Skill. The validator
# is provided by the official skill-creator bundled with the local Codex SDK.
test-skill:
	./scripts/validate-skill.sh ./skills/upmctl-environment

test-delivery-validation:
	./scripts/tests/test_validate_test_environment.sh

test-cd-scripts:
	./scripts/tests/test_cd_scripts.sh

test-ci-release-gate:
	./scripts/tests/test_gitlab_release_gate.sh
	./scripts/tests/test_release_artifact_pipeline.sh
	./scripts/tests/test_release_evidence_commit.sh

test-release-gate-docs:
	./scripts/tests/test-release-gate-docs.sh

test-release-packaging:
	./scripts/tests/test_build_metadata.sh
	./scripts/tests/test_release_amd64_baseline.sh
	./scripts/tests/test_test_candidate_partition.sh
	./scripts/tests/test_bootstrap_release.sh
	./scripts/tests/test_release_smoke_companion.sh
	./scripts/tests/test_release_candidate.sh

release-gate-status:
	./scripts/tests/evaluate-release-gate.sh $(if $(filter 1 true yes,$(REQUIRE_COMPLETE)),--require-complete) $(if $(CHECKSUMS),--checksums '$(CHECKSUMS)') $(if $(CANDIDATE_MANIFEST),--candidate-manifest '$(CANDIDATE_MANIFEST)') \
		--expected-version '$(if $(CI_COMMIT_TAG),$(patsubst upmctl-v%,%,$(CI_COMMIT_TAG)),$(RELEASE_VERSION))' \
		--expected-commit '$(if $(CI_COMMIT_SHA),$(CI_COMMIT_SHA),$(shell git rev-parse HEAD))'

test-cli-audit: build
	sh -n ./scripts/tests/audit-cli-contract.sh ./scripts/tests/test_audit_cli_contract.sh ./scripts/tests/host-safe-cli-coverage.sh
	UPMCTL_BIN='$(abspath $(BINARY))' ./scripts/tests/test_audit_cli_contract.sh

toolchain-check:
	./scripts/check-go-toolchain.sh

build:
	mkdir -p $$(dirname $(BINARY))
	CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -o $(BINARY) ./cmd/upmctl

build-linux-amd64:
	mkdir -p $$(dirname $(BINARY))
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 go build $(GO_BUILD_FLAGS) -o $(BINARY)-linux-amd64 ./cmd/upmctl

# Test candidate only: the upmctl_test build tag compiles the explicit,
# environment-gated non-interactive Approval path. It is not part of release
# archives and must never replace the normal binary in production.
build-linux-amd64-test:
	mkdir -p $$(dirname $(BINARY))
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 go build -tags upmctl_test $(GO_BUILD_FLAGS) -o $(BINARY)-linux-amd64-test ./cmd/upmctl

# Build release archives through a recursive target so dist is cleaned exactly
# once before the platform targets are allowed to run in parallel.
release:
	$(MAKE) toolchain-check
	rm -rf $(DIST_DIR)
	$(MAKE) release-artifacts VERSION='$(VERSION)' GIT_COMMIT='$(GIT_COMMIT)' SOURCE_DATE_EPOCH='$(SOURCE_DATE_EPOCH)' BUILD_DATE='$(BUILD_DATE)'
	./scripts/write-checksums.sh '$(DIST_DIR)' '$(DIST_DIR)/SHA256SUMS'
	./scripts/release-smoke.sh '$(DIST_DIR)' '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)'

release-artifacts: release-darwin-arm64 release-linux-amd64 release-linux-arm64 release-bootstrap

release-darwin-arm64:
	./scripts/build-release.sh darwin arm64 '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)' '$(SOURCE_DATE_EPOCH)' '$(DIST_DIR)'

release-linux-amd64:
	./scripts/build-release.sh linux amd64 '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)' '$(SOURCE_DATE_EPOCH)' '$(DIST_DIR)'

release-linux-arm64:
	./scripts/build-release.sh linux arm64 '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)' '$(SOURCE_DATE_EPOCH)' '$(DIST_DIR)'

release-bootstrap:
	./scripts/build-bootstrap-release.sh '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)' '$(SOURCE_DATE_EPOCH)' '$(DIST_DIR)'

release-checksums: release-artifacts
	./scripts/write-checksums.sh '$(DIST_DIR)' '$(DIST_DIR)/SHA256SUMS'

release-smoke: release-checksums
	./scripts/release-smoke.sh '$(DIST_DIR)' '$(VERSION)' '$(GIT_COMMIT)' '$(BUILD_DATE)'

clean:
	rm -rf bin dist coverage.out

check: fmt-check vet test test-race test-contract test-legacy test-delivery-validation test-cd-scripts test-ci-release-gate test-release-gate-docs test-release-packaging release-gate-status build
