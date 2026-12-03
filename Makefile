SHELL := /bin/bash

.PHONY: all build build-hub build-hub-portal build-portal dev-portal test test-portal e2e lint fix-lint vet \
	boilerplate verify-boilerplate codegen verify-codegen verify tools certs clean \
	docker-build-dex run-dex run-kcp run-hub run-hub-oidc run-hub-external docker-build-hub ldflags

# Single module, no Go workspace. Pinned off so a go.work in a parent
# directory (e.g. when this checkout is a nested git worktree) is not picked up.
GOWORK ?= off
export GOWORK

BINDIR ?= bin
GOFLAGS ?=
TOOLSDIR := hack/tools
TOOLS_GOBIN_DIR := $(abspath $(TOOLSDIR))
GO_INSTALL := ./hack/go-install.sh

# --- Tool versions ---
# The Dex image with the Railgrid login pages, built from hack/dex.
DEX_IMAGE ?= ghcr.io/railgrid/railgrid-dex:dev

KCP_VER := v0.33.0
KCP := $(TOOLSDIR)/kcp-$(KCP_VER)

CONTROLLER_GEN_VER := v0.16.5
CONTROLLER_GEN_BIN := controller-gen
CONTROLLER_GEN := $(TOOLSDIR)/$(CONTROLLER_GEN_BIN)-$(CONTROLLER_GEN_VER)
export CONTROLLER_GEN

KCP_APIGEN_VER := v0.33.0
KCP_APIGEN_BIN := apigen
KCP_APIGEN_GEN := $(TOOLSDIR)/$(KCP_APIGEN_BIN)-$(KCP_APIGEN_VER)
export KCP_APIGEN_GEN

GOLANGCI_LINT_VER := v2.11.4
GOLANGCI_LINT_BIN := golangci-lint
GOLANGCI_LINT := $(TOOLSDIR)/$(GOLANGCI_LINT_BIN)-$(GOLANGCI_LINT_VER)

# --- Version info ---
VERSION ?= $(shell git describe --tags --always --dirty --match 'v*' 2>/dev/null || echo dev)
GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE := $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS_PKG := github.com/railgrid/railgrid/pkg/version
LDFLAGS := -s -w -X $(LDFLAGS_PKG).Version=$(VERSION) -X $(LDFLAGS_PKG).GitCommit=$(GIT_COMMIT) -X $(LDFLAGS_PKG).BuildDate=$(BUILD_DATE)

ldflags: ## Print ldflags
	@echo "$(LDFLAGS)"

all: build

# --- Build ---

build: build-hub ## Build all binaries

build-hub: ## Build the hub (no portal embedded; use --portal-dev-url or build-hub-portal)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-hub ./cmd/railgrid-hub/

build-portal: ## Build the portal Vue.js SPA
	cd portal && npm ci && npm run build

build-hub-portal: build-portal ## Build the hub with the portal embedded
	rm -rf pkg/virtual-workspaces/portal/dist
	cp -r portal/dist pkg/virtual-workspaces/portal/dist
	go build $(GOFLAGS) -tags portal_embed -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-hub ./cmd/railgrid-hub/

dev-portal: ## Run the portal Vite dev server (http://localhost:3000)
	cd portal && npm run dev -- $(ARGS)

docker-build-hub: ## Build the railgrid-hub container image
	docker build -f deploy/Dockerfile.hub \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t ghcr.io/railgrid/railgrid-hub:$(VERSION) .

# --- Test / lint ---

test: ## Run Go unit tests
	go test $(GOFLAGS) ./...

test-portal: ## Run portal unit tests
	cd portal && npm test

# The suite starts the hub binary itself, on ports the kernel picks, with an
# embedded kcp in a temporary directory: no Docker, and safe next to `tilt up`.
E2E_TIMEOUT ?= 20m
E2E_FLAGS ?=

e2e: build-hub ## Run the end-to-end suite against the hub binary (embedded kcp)
	RAILGRID_HUB_BIN=$(abspath $(BINDIR))/railgrid-hub go test $(GOFLAGS) -tags e2e -count=1 -timeout $(E2E_TIMEOUT) $(E2E_FLAGS) ./test/e2e/...

lint: $(GOLANGCI_LINT) ## Run golangci-lint
	$(GOLANGCI_LINT) run ./...

fix-lint: $(GOLANGCI_LINT) ## Run golangci-lint with auto-fix (also formats)
	$(GOLANGCI_LINT) run --fix ./...

vet: ## Run go vet
	go vet ./...

# --- Code generation ---

boilerplate: ## Ensure license boilerplate on all Go files
	./hack/ensure-boilerplate.sh

verify-boilerplate: ## Verify license boilerplate on all Go files
	./hack/ensure-boilerplate.sh --verify

codegen: $(CONTROLLER_GEN) $(KCP_APIGEN_GEN) ## Generate deepcopy, CRDs and kcp APIResourceSchemas/APIExports
	./hack/update-codegen.sh
	./hack/ensure-boilerplate.sh

verify-codegen: codegen ## Verify codegen is up to date
	@if ! git diff --quiet HEAD -- apis config; then \
		echo "ERROR: codegen produced a diff. Run 'make codegen' and commit the result."; \
		git diff --stat HEAD -- apis config; \
		exit 1; \
	fi

verify: verify-boilerplate verify-codegen vet lint build test ## Run all checks

# --- Tools ---

tools: $(CONTROLLER_GEN) $(KCP_APIGEN_GEN) $(GOLANGCI_LINT) ## Install all dev tools

$(CONTROLLER_GEN):
	GOBIN=$(TOOLS_GOBIN_DIR) $(GO_INSTALL) sigs.k8s.io/controller-tools/cmd/controller-gen $(CONTROLLER_GEN_BIN) $(CONTROLLER_GEN_VER)

$(KCP_APIGEN_GEN):
	GOBIN=$(TOOLS_GOBIN_DIR) $(GO_INSTALL) github.com/kcp-dev/sdk/cmd/apigen $(KCP_APIGEN_BIN) $(KCP_APIGEN_VER)

$(GOLANGCI_LINT):
	GOBIN=$(TOOLS_GOBIN_DIR) $(GO_INSTALL) github.com/golangci/golangci-lint/v2/cmd/golangci-lint $(GOLANGCI_LINT_BIN) $(GOLANGCI_LINT_VER)

$(KCP):
	GOBIN=$(TOOLS_GOBIN_DIR) $(GO_INSTALL) github.com/kcp-dev/kcp/cmd/kcp kcp $(KCP_VER)

# --- Local development ---
#
# kcp is the entry point: open DEV_URL, never the hub's own port. The hub is a
# backend that kcp forwards /services/{authentication,tenancy,portal} to.
#
# Public DNS answers every *.127.0.0.1.sslip.io name with 127.0.0.1, so the
# default address needs no /etc/hosts entry.
DEV_URL ?= https://console.127.0.0.1.sslip.io:6443
HUB_BACKEND_URL ?= https://127.0.0.1:9443
PORTAL_DEV_URL ?= http://localhost:3000
STATIC_AUTH_TOKEN ?= dev-token
KCP_DATA_DIR ?= .kcp
KCP_MAPPINGS := $(abspath $(KCP_DATA_DIR))/hub-mappings.yaml

HUB_FLAGS_BASE := \
	--serving-cert-file=certs/apiserver.crt \
	--serving-key-file=certs/apiserver.key \
	--backend-url=$(HUB_BACKEND_URL) \
	--external-url=$(DEV_URL) \
	--portal-dev-url=$(PORTAL_DEV_URL) \
	--dev-mode -v 2

HUB_FLAGS_KCP_EMBEDDED := --embedded-kcp --kcp-root-dir=$(KCP_DATA_DIR) \
	--kcp-tls-cert-file=certs/apiserver.crt --kcp-tls-key-file=certs/apiserver.key
HUB_FLAGS_KCP_EXTERNAL := --external-kcp-kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig
HUB_FLAGS_STATIC := --static-auth-token=$(STATIC_AUTH_TOKEN)
HUB_FLAGS_OIDC := \
	--idp-issuer-url=https://localhost:5554/dex \
	--idp-client-id=railgrid \
	--idp-ca-file=certs/apiserver.crt

certs: ## Generate the self-signed dev serving certificate
	@mkdir -p certs
	@if [ -s certs/apiserver.crt ] && [ -s certs/apiserver.key ] && \
		openssl x509 -in certs/apiserver.crt -noout -checkend 86400 >/dev/null 2>&1; then \
		exit 0; \
	fi; \
	openssl req -x509 -newkey rsa:2048 -nodes \
		-keyout certs/apiserver.key -out certs/apiserver.crt \
		-days 365 -subj "/CN=localhost" \
		-addext "subjectAltName=DNS:localhost,DNS:*.127.0.0.1.sslip.io,IP:127.0.0.1"

run-hub: build-hub certs ## Hub with embedded kcp + static token login (run `make dev-portal` alongside, open $(DEV_URL)/services/portal/)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EMBEDDED) $(HUB_FLAGS_STATIC)

run-hub-oidc: build-hub certs ## Hub with embedded kcp + OIDC login via Dex (needs `make run-dex`)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EMBEDDED) $(HUB_FLAGS_OIDC)

run-hub-external: build-hub certs ## Hub against an external kcp + OIDC (needs `make run-kcp` and `make run-dex`)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EXTERNAL) $(HUB_FLAGS_OIDC)

docker-build-dex: ## Build the Dex image with the Railgrid login pages
	docker build -t $(DEX_IMAGE) hack/dex

run-dex: certs docker-build-dex ## Run the dev Dex OIDC server in Docker (admin@example.com / password)
	@docker rm -f railgrid-dex >/dev/null 2>&1 || true
	docker run --rm --name railgrid-dex -p 5554:5554 -w /work \
		-v $(CURDIR)/certs:/work/certs:ro \
		-v $(CURDIR)/hack/dev/dex-config.yaml:/work/dex-config.yaml:ro \
		$(DEX_IMAGE) dex serve /work/dex-config.yaml

run-kcp: $(KCP) build-hub certs ## Run a standalone kcp that trusts the dev Dex and forwards /services to the hub (for run-hub-external)
	@mkdir -p $(KCP_DATA_DIR)
	$(BINDIR)/railgrid-hub mappings --backend-url=$(HUB_BACKEND_URL) > $(KCP_MAPPINGS)
	$(KCP) start --root-directory=$(KCP_DATA_DIR) \
		--miniproxy-mapping-file=$(KCP_MAPPINGS) \
		--tls-cert-file=certs/apiserver.crt \
		--tls-private-key-file=certs/apiserver.key \
		--oidc-issuer-url=https://localhost:5554/dex \
		--oidc-client-id=railgrid \
		--oidc-ca-file=certs/apiserver.crt \
		--oidc-username-claim=email \
		'--oidc-username-prefix=railgrid:' \
		--oidc-groups-claim=groups \
		'--oidc-groups-prefix=railgrid:'

clean: ## Remove build output and local dev state
	rm -rf $(BINDIR) $(KCP_DATA_DIR) pkg/virtual-workspaces/portal/dist

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-22s %s\n", $$1, $$2}'
