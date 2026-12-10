VERSION   ?= dev
LDFLAGS   := -X github.com/agentkourier/provider-claude-managed-agents/internal/version.Version=$(VERSION)
LINT      := go tool golangci-lint
TOOLS_BIN := $(CURDIR)/.cache/bin

# The Terraform version config/schema.json is dumped with (hack/schema.sh refuses any other). Terraform runs only
# here, at generation time; the provider never runs it. Set with := under its own name, so a TERRAFORM_VERSION in the
# environment cannot change the dump.
# A bump needs make generate and the regenerated files committed with it (generate-check fails otherwise).
# renovate: datasource=github-releases depName=hashicorp/terraform extractVersion=^v(?<version>.*)$
export SCHEMA_TERRAFORM_VERSION := 1.9.7

# What make generate writes. generate-check compares only these, so local files elsewhere cannot fail it.
GENERATED := apis internal/controller package/crds examples-generated config/schema.json config/provider-metadata.yaml

.DEFAULT_GOAL := help
.PHONY: help generate generate-check apidocs apidocs-check fmt lint test reviewable build

# A rule line `target: ... ## text` gives the target a line.
help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-15s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# Upjet's generator runs `goimports` from PATH; it is built from the version go.mod pins into .cache/bin.
generate: ## Regenerate the schema (needs terraform $(SCHEMA_TERRAFORM_VERSION)), the API types, controllers and CRDs
	hack/schema.sh
	GOBIN=$(TOOLS_BIN) go install golang.org/x/tools/cmd/goimports
	cd apis && PATH="$(TOOLS_BIN):$$PATH" go generate -tags generate .

generate-check: generate ## Regenerate and fail if anything generated differs from what is committed
	@if [ -n "$$(git status --porcelain -- $(GENERATED))" ]; then \
		echo "generated code is stale; run make generate and commit:"; git status --porcelain -- $(GENERATED); \
		git --no-pager diff --stat -- $(GENERATED); exit 1; \
	fi

apidocs: ## Regenerate docs/api-reference.md from package/crds
	go run ./cmd/apidocs

apidocs-check: ## Fail if docs/api-reference.md differs from package/crds
	go run ./cmd/apidocs -check

# test/livecheck is a module of its own, which ./... leaves out: fmt, lint and test run in it too, with the
# golangci-lint the provider's go.mod pins (-modfile builds it from there; the config is the root's .golangci.yml).
# Its tests are offline: they never call the real API.
LIVECHECK_DIR := test/livecheck
LIVECHECK_LINT := go tool -modfile=$(CURDIR)/go.mod golangci-lint

fmt: ## Format code (gofmt and goimports rules from .golangci.yml), the livecheck module's too
	$(LINT) fmt ./...
	cd $(LIVECHECK_DIR) && $(LIVECHECK_LINT) fmt ./...

lint: ## Run golangci-lint on the provider and the livecheck module
	$(LINT) run ./...
	cd $(LIVECHECK_DIR) && $(LIVECHECK_LINT) run ./...

test: ## Run the unit tests with the race detector, the livecheck's offline tests too
	go test -race ./...
	cd $(LIVECHECK_DIR) && go test -race ./...

reviewable: generate fmt lint test ## Run generate, fmt, lint and test before opening a PR

CRDDIFF_BASE ?=
.PHONY: crddiff

crddiff: ## Check package/crds for backward-incompatible changes against the latest v* release tag (CRDDIFF_BASE overrides)
	go run ./hack/ci/crddiff $(if $(CRDDIFF_BASE),-base-ref $(CRDDIFF_BASE))

build: ## Build the provider binary into bin/
	go build -ldflags '$(LDFLAGS)' -o bin/provider ./cmd/provider

# --- e2e (kind) ---------------------------------------------------------------------------------------------------
# The e2e runs the provider and a fake API on the host against a kind cluster that holds only the CRDs; it needs kind,
# kubectl and a container runtime for kind, and no image of the provider. It touches no cluster but this one.
# kind writes the cluster's context to a kubeconfig under the artifacts directory, never to ~/.kube/config, and leaves
# the current context alone. -parallel fits every leaf subtest of the parallel group at once (68 today; a parent gives
# up its slot while its subtests run); the timeout stays under CI's 45 minutes.
E2E_CLUSTER := provider-cma-e2e
E2E_ARTIFACTS ?= $(CURDIR)/.cache/e2e
E2E_KUBECONFIG := $(E2E_ARTIFACTS)/kubeconfig
.PHONY: e2e e2e-cluster e2e-down

e2e-cluster: ## Create the e2e kind cluster (provider-cma-e2e) if it is missing
	@mkdir -p $(E2E_ARTIFACTS)
	@kind get clusters 2>/dev/null | grep -qx '$(E2E_CLUSTER)' || \
		kind create cluster --name $(E2E_CLUSTER) --wait 120s --kubeconfig $(E2E_KUBECONFIG)

e2e: e2e-cluster ## Run the e2e tests against the fake API (E2E_KINDS=agent,vault,... picks kinds)
	E2E_ARTIFACTS=$(E2E_ARTIFACTS) go test -tags e2e ./test/e2e/... -v -count=1 -parallel 72 -timeout 35m

e2e-down: ## Delete the e2e kind cluster (provider-cma-e2e) only
	kind delete cluster --name $(E2E_CLUSTER) --kubeconfig $(E2E_KUBECONFIG)

# --- xpkg-e2e (kind, Crossplane package install) ------------------------------------------------------------------
# Installs Crossplane and the built .xpkg in a dedicated kind cluster (provider-cma-xpkg-e2e) against an in-cluster
# fake API, verifying SafeStart MRDs/CRDs, RBAC-manager grants, DeploymentRuntimeConfig, ProviderRevision upgrade
# rollover with leader election, and Vault/Agent lifecycle with zero duplicate resources.
.PHONY: xpkg-e2e xpkg-e2e-down

xpkg-e2e: ## Install the built .xpkg in Crossplane (kind) and reconcile against fakeapi (Docker, kind, kubectl, helm)
	hack/ci/xpkg-e2e.sh

xpkg-e2e-down: ## Delete the xpkg-e2e kind cluster (provider-cma-xpkg-e2e) and its local test images
	hack/ci/xpkg-e2e.sh --down

# --- livecheck (test/livecheck/README.md) ------------------------------------------------------------------------
# The real API, owner-run, never in CI: make test runs only the livecheck's offline tests. The livecheck reads .env at
# the root of the checkout itself, when there is one (NAME=value lines; it runs and expands nothing), so a key kept
# there is never typed or printed. .env fills only what the environment leaves unset: an exported variable, even an
# empty one, wins, and the run's first line says which the key came from. The livecheck is built and then run from the
# root, so its exit code is its own and relative paths resolve against the root. It refuses to start, exit code 2,
# unless ANTHROPIC_API_KEY and LIVECHECK_CLUSTER_CONTEXT are set (the context alone with LIVECHECK_FLAGS=--fake), or
# when .env has a line it cannot parse.
LIVECHECK_BIN := $(CURDIR)/.cache/livecheck/livecheck
LIVECHECK_FLAGS ?=
.PHONY: livecheck

livecheck: ## Run the livecheck against the real API (needs ANTHROPIC_API_KEY, LIVECHECK_CLUSTER_CONTEXT; reads .env)
	@mkdir -p $(dir $(LIVECHECK_BIN)) && go build -C $(LIVECHECK_DIR) -o $(LIVECHECK_BIN) .
	@$(LIVECHECK_BIN) $(LIVECHECK_FLAGS)

# --- demo (kind, real workspace) ----------------------------------------------------------------------------------
# hack/demo.sh says what it makes and needs. Its cluster, provider-cma-demo, is its own: never the e2e's.
.PHONY: demo demo-down

demo: ## Run the provider from its package in a kind cluster (provider-cma-demo) against a real workspace (ANTHROPIC_API_KEY; Docker)
	hack/demo.sh

demo-down: ## Delete the demo's objects from the workspace, then its kind cluster (provider-cma-demo)
	hack/demo.sh --down

# --- packaging, workflow lint and release (hack/release, hack/security; RELEASING.md) ---------------------------------
# The crossplane CLI is a tool of its own module, tools/go.mod: in the provider's go.mod its dependencies (Helm v3,
# kubectl) need k8s.io/api packages that the provider's Kubernetes version no longer has.
CROSSPLANE := go tool -modfile=$(CURDIR)/tools/go.mod crossplane
IMAGE      ?= provider-claude-managed-agents:dev
XPKG_FILE  := _output/provider-claude-managed-agents-$(VERSION).xpkg

.PHONY: image xpkg lint-workflows test-scripts release-dry-run

image: ## Build the controller image for this host's platform, tagged IMAGE (default provider-claude-managed-agents:dev; Docker)
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

xpkg: image ## Build the Crossplane package from package/ with that image embedded as its runtime, to _output/
	@mkdir -p _output
	$(CROSSPLANE) xpkg build --package-root=package --examples-root=examples --embed-runtime-image=$(IMAGE) \
		--package-file=$(XPKG_FILE)

lint-workflows: ## Lint .github/workflows with zizmor after proving its policy fails each unsafe fixture (pinned zizmor unless ZIZMOR_BIN is set)
	hack/security/lint-workflows.sh

test-scripts: ## Test the release, security and CI scripts against fakes, and check .trivyignore.yaml
	hack/release/test.sh
	hack/security/test-trivyignore.sh
	hack/ci/test-xpkg-e2e.sh

release-dry-run: ## Build, check, scan and SBOM the multi-arch image and packages as a release would, push and sign nothing (VERSION=vX.Y.Z; Docker, jq)
	DRY_RUN=1 VERSION="$(VERSION)" hack/release/release.sh
# --- end of packaging, workflow lint and release ------------------------------------------------------------------
