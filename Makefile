VERSION   ?= dev
LDFLAGS   := -X github.com/agentkourier/provider-claude-managed-agents/internal/version.Version=$(VERSION)
LINT      := go tool golangci-lint
TOOLS_BIN := $(CURDIR)/.cache/bin

# The Terraform version config/schema.json is dumped with (hack/schema.sh refuses any other). Terraform runs only
# here, at generation time; the provider never runs it.
export TERRAFORM_VERSION ?= 1.9.7

.DEFAULT_GOAL := help
.PHONY: help generate generate-check fmt lint test build

# A rule line `target: ... ## text` gives the target a line.
help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-15s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# Upjet's generator runs `goimports` from PATH; it is built from the version go.mod pins into .cache/bin.
generate: ## Regenerate the schema (needs terraform $(TERRAFORM_VERSION)), the API types, controllers and CRDs
	hack/schema.sh
	GOBIN=$(TOOLS_BIN) go install golang.org/x/tools/cmd/goimports
	cd apis && PATH="$(TOOLS_BIN):$$PATH" go generate -tags generate .

generate-check: generate ## Regenerate and fail if anything generated differs from what is committed
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "generated code is stale; run make generate and commit:"; git status --porcelain; git --no-pager diff --stat; exit 1; \
	fi

fmt: ## Format code (gofmt and goimports rules from .golangci.yml)
	$(LINT) fmt ./...

lint: ## Run golangci-lint
	$(LINT) run ./...

test: ## Run the unit tests with the race detector
	go test -race ./...

build: ## Build the provider binary into bin/
	go build -ldflags '$(LDFLAGS)' -o bin/provider ./cmd/provider
