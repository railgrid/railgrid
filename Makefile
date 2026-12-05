SHELL := /bin/bash

.PHONY: all build build-hub build-hub-portal build-portal dev-portal test test-portal e2e lint fix-lint vet \
	boilerplate verify-boilerplate codegen verify-codegen verify tools certs clean \
	docker-build-dex run-dex run-kcp run-hub run-hub-oidc run-hub-external docker-build-hub ldflags \
	build-cli build-edges build-edges-portal build-agent docker-build-edges edges-init edges-dev-init run-edges \
	build-code build-code-portal docker-build-code code-init code-dev-init run-code \
	build-infrastructure build-infrastructure-portal docker-build-infrastructure infrastructure-init infrastructure-dev-init run-infrastructure \
	dev-kro-up dev-kro-down dev-kro-apps

# Single module, no Go workspace. Pinned off so a go.work in a parent
# directory (e.g. when this checkout is a nested git worktree) is not picked up.
GOWORK ?= off
export GOWORK

# Go 1.27 enables jsonv2 by default, which breaks kube-openapi's vendored
# marshalling (kcp builtin.init panics with "$root has invalid property:
# Extensions"). Pin the toolchain go.mod was written for.
GOTOOLCHAIN ?= go1.26.10
export GOTOOLCHAIN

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

build: build-hub build-cli build-edges build-agent build-code build-infrastructure ## Build all binaries

build-hub: ## Build the hub (no portal embedded; use --portal-dev-url or build-hub-portal)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-hub ./cmd/railgrid-hub/

# The edges micro-frontend is embedded in the edges binary. It is rebuilt when
# its sources, or the console's UI kit it is built from, change.
EDGES_PORTAL := pkg/addons/edges/portal
EDGES_PORTAL_SOURCES := $(shell find $(EDGES_PORTAL)/src portal/src/portalkit portal/src/addons -type f 2>/dev/null) \
	$(EDGES_PORTAL)/package.json $(EDGES_PORTAL)/package-lock.json $(EDGES_PORTAL)/vite.config.ts $(EDGES_PORTAL)/tsconfig.json

$(EDGES_PORTAL)/node_modules: $(EDGES_PORTAL)/package-lock.json
	cd $(EDGES_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(EDGES_PORTAL)/dist/main.js: $(EDGES_PORTAL_SOURCES) | $(EDGES_PORTAL)/node_modules
	cd $(EDGES_PORTAL) && npm run build

build-edges-portal: $(EDGES_PORTAL)/dist/main.js ## Build the edges add-on's micro-frontend

build-edges: build-edges-portal ## Build the edges add-on (init + serve in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-edges ./pkg/addons/edges/

# The code add-on, built the same way.
CODE_PORTAL := pkg/addons/code/portal
CODE_PORTAL_SOURCES := $(shell find $(CODE_PORTAL)/src portal/src/portalkit portal/src/addons -type f 2>/dev/null) \
	$(CODE_PORTAL)/package.json $(CODE_PORTAL)/package-lock.json $(CODE_PORTAL)/vite.config.ts $(CODE_PORTAL)/tsconfig.json

$(CODE_PORTAL)/node_modules: $(CODE_PORTAL)/package-lock.json
	cd $(CODE_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(CODE_PORTAL)/dist/main.js: $(CODE_PORTAL_SOURCES) | $(CODE_PORTAL)/node_modules
	cd $(CODE_PORTAL) && npm run build

build-code-portal: $(CODE_PORTAL)/dist/main.js ## Build the code add-on's micro-frontend

build-code: build-code-portal ## Build the code add-on (init + serve in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-code ./pkg/addons/code/

# The infrastructure add-on, built the same way.
INFRASTRUCTURE_PORTAL := pkg/addons/infrastructure/portal
INFRASTRUCTURE_PORTAL_SOURCES := $(shell find $(INFRASTRUCTURE_PORTAL)/src $(INFRASTRUCTURE_PORTAL)/public portal/src/portalkit portal/src/addons -type f 2>/dev/null) \
	$(INFRASTRUCTURE_PORTAL)/package.json $(INFRASTRUCTURE_PORTAL)/package-lock.json $(INFRASTRUCTURE_PORTAL)/vite.config.ts $(INFRASTRUCTURE_PORTAL)/tsconfig.json

$(INFRASTRUCTURE_PORTAL)/node_modules: $(INFRASTRUCTURE_PORTAL)/package-lock.json
	cd $(INFRASTRUCTURE_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(INFRASTRUCTURE_PORTAL)/dist/main.js: $(INFRASTRUCTURE_PORTAL_SOURCES) | $(INFRASTRUCTURE_PORTAL)/node_modules
	cd $(INFRASTRUCTURE_PORTAL) && npm run build

build-infrastructure-portal: $(INFRASTRUCTURE_PORTAL)/dist/main.js ## Build the infrastructure add-on's micro-frontend

build-infrastructure: build-infrastructure-portal ## Build the infrastructure add-on (init + serve in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-infrastructure ./pkg/addons/infrastructure/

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

docker-build-edges: ## Build the edges add-on container image
	docker build -f deploy/Dockerfile.edges -t ghcr.io/railgrid/railgrid-edges:$(VERSION) .

docker-build-code: ## Build the code add-on container image
	docker build -f deploy/Dockerfile.code -t ghcr.io/railgrid/railgrid-code:$(VERSION) .

docker-build-infrastructure: ## Build the infrastructure add-on container image
	docker build -f deploy/Dockerfile.infrastructure -t ghcr.io/railgrid/railgrid-infrastructure:$(VERSION) .

# --- Test / lint ---

test: ## Run Go unit tests
	go test $(GOFLAGS) ./...

test-portal: ## Run portal unit tests
	cd portal && npm test

# The suite starts the hub binary itself, on ports the kernel picks, with an
# embedded kcp in a temporary directory: no Docker, and safe next to `tilt up`.
E2E_TIMEOUT ?= 20m
E2E_FLAGS ?=

e2e: build-hub build-cli build-edges build-agent build-code build-infrastructure ## Run the end-to-end suite against the hub binary (embedded kcp)
	RAILGRID_HUB_BIN=$(abspath $(BINDIR))/railgrid-hub RAILGRID_EDGES_BIN=$(abspath $(BINDIR))/railgrid-edges RAILGRID_AGENT_BIN=$(abspath $(BINDIR))/railgrid-agent RAILGRID_CODE_BIN=$(abspath $(BINDIR))/railgrid-code RAILGRID_INFRASTRUCTURE_BIN=$(abspath $(BINDIR))/railgrid-infrastructure RAILGRID_CLI_BIN=$(abspath $(BINDIR))/railgrid go test $(GOFLAGS) -tags e2e -count=1 -timeout $(E2E_TIMEOUT) $(E2E_FLAGS) ./test/e2e/...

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
	@if ! git diff --quiet HEAD -- apis config pkg/addons/*/apis pkg/addons/*/assets; then \
		echo "ERROR: codegen produced a diff. Run 'make codegen' and commit the result."; \
		git diff --stat HEAD -- apis config pkg/addons/*/apis pkg/addons/*/assets; \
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
# The add-ons the dev hub runs for every organization (see "The edges add-on").
CORE_ADDONS ?= edges,code,infrastructure

HUB_FLAGS_BASE := \
	--serving-cert-file=certs/apiserver.crt \
	--serving-key-file=certs/apiserver.key \
	--backend-url=$(HUB_BACKEND_URL) \
	--external-url=$(DEV_URL) \
	--portal-dev-url=$(PORTAL_DEV_URL) \
	--core-addons=$(CORE_ADDONS) \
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

run-dex: certs docker-build-dex ## Run the dev Dex OIDC server in Docker (admin@example.com / password); its keys and tokens are kept in $(KCP_DATA_DIR)/dex
	@docker rm -f railgrid-dex >/dev/null 2>&1 || true
	@mkdir -p $(KCP_DATA_DIR)/dex
	docker run --rm --name railgrid-dex -p 5554:5554 -w /work \
		--user $(shell id -u):$(shell id -g) \
		-v $(abspath $(KCP_DATA_DIR))/dex:/work/data \
		-v $(CURDIR)/certs:/work/certs:ro \
		-v $(CURDIR)/hack/dev/dex-config.yaml:/work/dex-config.yaml:ro \
		$(DEX_IMAGE) dex serve /work/dex-config.yaml

run-kcp: $(KCP) build-hub certs ## Run a standalone kcp that trusts the dev Dex and forwards /services to the hub (for run-hub-external)
	@mkdir -p $(KCP_DATA_DIR)
	$(BINDIR)/railgrid-hub mappings --backend-url=$(HUB_BACKEND_URL) > $(KCP_MAPPINGS)
	$(KCP) start --root-directory=$(KCP_DATA_DIR) \
		--miniproxy-mapping-file=$(KCP_MAPPINGS) \
		--feature-gates=CacheAPIs=true \
		--tls-cert-file=certs/apiserver.crt \
		--tls-private-key-file=certs/apiserver.key \
		--oidc-issuer-url=https://localhost:5554/dex \
		--oidc-client-id=railgrid \
		--oidc-ca-file=certs/apiserver.crt \
		--oidc-username-claim=email \
		'--oidc-username-prefix=railgrid:' \
		--oidc-groups-claim=groups \
		'--oidc-groups-prefix=railgrid:'

# --- The edges add-on ---
#
# An add-on runs beside the hub and reaches it only through kcp. Edges is a
# core add-on: the hub (--core-addons) keeps one workspace for it,
# EDGES_WORKSPACE, and every organization's workspaces bind the one APIExport
# installed there. Point ADDON_KUBECONFIG at a kubeconfig for that workspace
# (kcp's admin), then:
#
#   make edges-init ADDON_KUBECONFIG=addon.kubeconfig
#   make run-edges
#
# In the dev loop `make edges-dev-init` derives that kubeconfig from kcp's
# admin one and binds the add-on in the dev user's workspaces. Tilt runs both
# (Tiltfile, "Add-ons").
EDGES_URL ?= http://localhost:8088
EDGES_KUBECONFIG ?= $(KCP_DATA_DIR)/edges.kubeconfig
EDGES_WORKSPACE := root:railgrid:system:addons:edges

edges-init: build-edges ## Install the edges add-on into the add-on workspace of ADDON_KUBECONFIG and write the server's kubeconfig
	@test -n "$(ADDON_KUBECONFIG)" || { echo "set ADDON_KUBECONFIG to your kubeconfig for the add-on workspace"; exit 1; }
	KUBECONFIG=$(ADDON_KUBECONFIG) $(BINDIR)/railgrid-edges init --url=$(EDGES_URL) --write-kubeconfig=$(EDGES_KUBECONFIG)

edges-dev-init: build-edges ## Dev loop: install the edges core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/$(EDGES_WORKSPACE)|' > $(KCP_DATA_DIR)/edges-admin.kubeconfig
	$(MAKE) edges-init ADDON_KUBECONFIG=$(KCP_DATA_DIR)/edges-admin.kubeconfig
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind edges

run-edges: build-edges ## Run the edges add-on server with the kubeconfig edges-init wrote
	RAILGRID_PROVIDER_KUBECONFIG=$(EDGES_KUBECONFIG) RAILGRID_HUB_EXTERNAL_URL=$(DEV_URL) $(BINDIR)/railgrid-edges serve

# --- The code add-on ---
#
# Same shape as edges: a core add-on with one workspace, CODE_WORKSPACE.
# `make code-init ADDON_KUBECONFIG=...` installs it, `make run-code` runs it;
# the dev loop's `make code-dev-init` does the first with kcp's admin
# kubeconfig and binds the add-on in the dev user's workspaces.
#
# `make run-code` sources pkg/addons/code/.env when it exists (gitignored):
# GITHUB_OAUTH_* turns "Connect with GitHub" on, CODE_BUNDLE_STORE and
# CODE_S3_* pick the transient store. See pkg/addons/code/README.md.
CODE_URL ?= http://localhost:8083
CODE_KUBECONFIG ?= $(KCP_DATA_DIR)/code.kubeconfig
CODE_WORKSPACE := root:railgrid:system:addons:code
CODE_ENV := pkg/addons/code/.env
CODE_BUNDLE_DIR ?= $(abspath $(KCP_DATA_DIR))/code-bundles

code-init: build-code ## Install the code add-on into the add-on workspace of ADDON_KUBECONFIG and write the server's kubeconfig
	@test -n "$(ADDON_KUBECONFIG)" || { echo "set ADDON_KUBECONFIG to your kubeconfig for the add-on workspace"; exit 1; }
	KUBECONFIG=$(ADDON_KUBECONFIG) $(BINDIR)/railgrid-code init --url=$(CODE_URL) --write-kubeconfig=$(CODE_KUBECONFIG)

code-dev-init: build-code ## Dev loop: install the code core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/$(CODE_WORKSPACE)|' > $(KCP_DATA_DIR)/code-admin.kubeconfig
	$(MAKE) code-init ADDON_KUBECONFIG=$(KCP_DATA_DIR)/code-admin.kubeconfig
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind code

run-code: build-code ## Run the code add-on server with the kubeconfig code-init wrote
	@set -a; [ -f $(CODE_ENV) ] && . ./$(CODE_ENV); set +a; \
	RAILGRID_PROVIDER_KUBECONFIG=$(CODE_KUBECONFIG) RAILGRID_HUB_EXTERNAL_URL=$(DEV_URL) CODE_COMMIT_BUNDLE_DIR=$(CODE_BUNDLE_DIR) \
		$(BINDIR)/railgrid-code serve

# --- The infrastructure add-on ---
#
# Same shape as edges and code: a core add-on with one workspace,
# INFRASTRUCTURE_WORKSPACE. `make infrastructure-init ADDON_KUBECONFIG=...`
# installs it, `make run-infrastructure` runs it; the dev loop's
# `make infrastructure-dev-init` does the first with kcp's admin kubeconfig.
#
# Instances run on a kro runtime cluster: set INFRASTRUCTURE_KRO_KUBECONFIG
# to its kubeconfig. Without one the catalog is published, Instances wait and
# every verb answers 503. `make dev-kro-up` makes one for the dev loop: a kind
# cluster (DEV_KRO_KIND_CLUSTER) with upstream kro, whose kubeconfig is
# DEV_KRO_KUBECONFIG; Tilt starts it and runs the add-on against it.
INFRASTRUCTURE_URL ?= http://localhost:8084
INFRASTRUCTURE_KUBECONFIG ?= $(KCP_DATA_DIR)/infrastructure.kubeconfig
INFRASTRUCTURE_WORKSPACE := root:railgrid:system:addons:infrastructure
INFRASTRUCTURE_KRO_KUBECONFIG ?=
# The zone an Instance's app is served under (RAILGRID_APP_BASE_DOMAIN). An
# Instance that exposes an app cannot be reconciled without one.
INFRASTRUCTURE_APP_BASE_DOMAIN ?=
# The Gateway an Instance's HTTPRoutes attach to, and the port its apps are
# reached on when it is not 443. Unset, the add-on's production defaults.
INFRASTRUCTURE_GATEWAY_NAME ?=
INFRASTRUCTURE_GATEWAY_NAMESPACE ?=
INFRASTRUCTURE_APP_PUBLIC_PORT ?=
DEV_KRO_KIND_CLUSTER ?= railgrid-kro
DEV_KRO_KUBECONFIG ?= $(KCP_DATA_DIR)/kro-kind.kubeconfig
KRO_CHART ?= oci://registry.k8s.io/kro/charts/kro
KRO_CHART_VERSION ?= 0.9.3
KRO_NAMESPACE ?= kro-system
# Templates that expose an app declare HTTPRoutes, which kro cannot accept
# on a cluster without the Gateway API.
GATEWAY_API_VERSION ?= v1.5.1
# The dev runtime cluster's Gateway (Envoy Gateway), serving
# https://<app>.DEV_APPS_DOMAIN:DEV_APPS_PORT through `make dev-kro-apps`.
DEV_APPS_DOMAIN ?= apps.127.0.0.1.sslip.io
DEV_APPS_GATEWAY ?= railgrid-apps
DEV_APPS_GATEWAY_NAMESPACE ?= envoy-gateway-system
DEV_APPS_PORT ?= 10443

infrastructure-init: build-infrastructure ## Install the infrastructure add-on into the add-on workspace of ADDON_KUBECONFIG and write the server's kubeconfig
	@test -n "$(ADDON_KUBECONFIG)" || { echo "set ADDON_KUBECONFIG to your kubeconfig for the add-on workspace"; exit 1; }
	KUBECONFIG=$(ADDON_KUBECONFIG) $(BINDIR)/railgrid-infrastructure init --url=$(INFRASTRUCTURE_URL) --write-kubeconfig=$(INFRASTRUCTURE_KUBECONFIG)

infrastructure-dev-init: build-infrastructure ## Dev loop: install the infrastructure core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/$(INFRASTRUCTURE_WORKSPACE)|' > $(KCP_DATA_DIR)/infrastructure-admin.kubeconfig
	$(MAKE) infrastructure-init ADDON_KUBECONFIG=$(KCP_DATA_DIR)/infrastructure-admin.kubeconfig
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind infrastructure

run-infrastructure: build-infrastructure ## Run the infrastructure add-on server with the kubeconfig infrastructure-init wrote
	RAILGRID_PROVIDER_KUBECONFIG=$(INFRASTRUCTURE_KUBECONFIG) $(if $(INFRASTRUCTURE_KRO_KUBECONFIG),KRO_KUBECONFIG=$(INFRASTRUCTURE_KRO_KUBECONFIG)) \
		$(if $(INFRASTRUCTURE_APP_BASE_DOMAIN),RAILGRID_APP_BASE_DOMAIN=$(INFRASTRUCTURE_APP_BASE_DOMAIN)) \
		$(if $(INFRASTRUCTURE_GATEWAY_NAME),RAILGRID_GATEWAY_NAME=$(INFRASTRUCTURE_GATEWAY_NAME)) \
		$(if $(INFRASTRUCTURE_GATEWAY_NAMESPACE),RAILGRID_GATEWAY_NAMESPACE=$(INFRASTRUCTURE_GATEWAY_NAMESPACE)) \
		$(if $(INFRASTRUCTURE_APP_PUBLIC_PORT),RAILGRID_APP_PUBLIC_PORT=$(INFRASTRUCTURE_APP_PUBLIC_PORT)) \
		$(BINDIR)/railgrid-infrastructure serve

.PHONY: dev-kro-up dev-kro-down dev-kro-apps
dev-kro-up: ## Dev loop: a kind cluster with upstream kro and a Gateway (Envoy) for the infrastructure add-on's Instances (kubeconfig: DEV_KRO_KUBECONFIG)
	hack/dev/kind.sh $(DEV_KRO_KIND_CLUSTER) $(DEV_KRO_KUBECONFIG)
	kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) apply --server-side \
		-f https://github.com/kubernetes-sigs/gateway-api/releases/download/$(GATEWAY_API_VERSION)/standard-install.yaml
	@# helm installs a chart's CRDs only the first time; apply them so a
	@# version bump upgrades them too.
	helm show crds $(KRO_CHART) --version $(KRO_CHART_VERSION) | kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) apply --server-side -f -
	helm upgrade --install kro $(KRO_CHART) --version $(KRO_CHART_VERSION) \
		--kubeconfig=$(DEV_KRO_KUBECONFIG) --namespace $(KRO_NAMESPACE) --create-namespace --wait --timeout 5m
	hack/dev/gateway.sh $(DEV_KRO_KUBECONFIG) $(DEV_APPS_GATEWAY_NAMESPACE) $(DEV_APPS_GATEWAY) \
		$(DEV_APPS_DOMAIN) $(DEV_APPS_PORT) $(KCP_DATA_DIR)/apps-gateway-tls

# The Gateway's Service on localhost, for as long as it runs: an app is at
# https://<host>.$(DEV_APPS_DOMAIN):$(DEV_APPS_PORT) (self-signed). The forward
# is restarted when it drops, as it does when the Envoy pod is replaced.
dev-kro-apps: ## Dev loop: forward the kro cluster's Gateway to localhost:DEV_APPS_PORT
	@while true; do \
		svc=$$(kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) -n $(DEV_APPS_GATEWAY_NAMESPACE) get svc \
			-l gateway.envoyproxy.io/owning-gateway-name=$(DEV_APPS_GATEWAY) -o jsonpath='{.items[0].metadata.name}' 2>/dev/null); \
		if [ -n "$$svc" ]; then \
			kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) -n $(DEV_APPS_GATEWAY_NAMESPACE) \
				port-forward --address 127.0.0.1 svc/$$svc $(DEV_APPS_PORT):$(DEV_APPS_PORT); \
		fi; \
		sleep 2; \
	done

dev-kro-down: ## Dev loop: delete the kro kind cluster
	-kind delete cluster --name $(DEV_KRO_KIND_CLUSTER)
	rm -f $(DEV_KRO_KUBECONFIG)

build-cli: ## Build the railgrid command line
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid ./cmd/railgrid/

# TOKEN signs in with a static token instead of the browser, for a hub
# started with `make run-hub`: make dev-login TOKEN=$(STATIC_AUTH_TOKEN)
.PHONY: dev-login
dev-login: build-cli ## Dev loop: sign the railgrid command line in to the dev stack (browser; TOKEN=<token> for a static-token hub)
	$(BINDIR)/railgrid login --server=$(DEV_URL) --insecure-skip-tls-verify $(if $(TOKEN),--token=$(TOKEN))

build-agent: ## Build the edge agent (what runs on an edge and dials the edges add-on)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-agent ./pkg/addons/edges/cmd/agent/

# --- Dev edges ---
#
# Two edges to try the add-on with, each connected by a real agent running on
# this machine. EDGE picks one:
#
#   kubernetes   a kind cluster (DEV_EDGE_KIND_CLUSTER), served with its admin
#                kubeconfig
#   server       an sshd in a container (DEV_EDGE_SSHD), reached on
#                DEV_EDGE_SSH_PORT as railgrid / password
#
#   make dev-edge-create EDGE=server   the edge, in the dev user's workspace
#   make dev-edge-run EDGE=server      its target and its agent
#   make dev-edge-down                 remove both targets
#
# Tilt has one resource for each (Tiltfile, "Edges"). The agent runs with the
# edge's own credential, which dev-edge-create writes to DEV_EDGE_ENV.
EDGE ?= kubernetes
DEV_EDGE_NAME ?= dev-$(EDGE)
DEV_EDGE_ENV = $(KCP_DATA_DIR)/edge-$(EDGE).env
DEV_EDGE_KIND_CLUSTER ?= railgrid-edge
DEV_EDGE_KUBECONFIG ?= $(KCP_DATA_DIR)/edge-kind.kubeconfig
DEV_EDGE_SSHD ?= railgrid-edge-sshd
DEV_EDGE_SSH_PORT ?= 2222
DEV_AGENT = set -a; . ./$(DEV_EDGE_ENV); set +a; exec $(BINDIR)/railgrid-agent \
	--state-dir=$(KCP_DATA_DIR) --insecure-skip-tls-verify

.PHONY: dev-edge-create dev-edge-run dev-edge-down
dev-edge-create: ## Dev loop: create the EDGE (kubernetes or server) as the dev user and write what its agent needs
	DEV_URL=$(DEV_URL) hack/dev/edge.sh $(EDGE) $(DEV_EDGE_NAME) $(DEV_EDGE_ENV) $(KCP_DATA_DIR)

dev-edge-run: build-agent ## Dev loop: start the EDGE's target (kind cluster or sshd container) and run its agent
	@test -s $(DEV_EDGE_ENV) || { echo "run 'make dev-edge-create EDGE=$(EDGE)' first (no $(DEV_EDGE_ENV))"; exit 1; }
ifeq ($(EDGE),server)
	@docker rm -f $(DEV_EDGE_SSHD) >/dev/null 2>&1 || true
	@# The container's /config (its host keys among it) lives in KCP_DATA_DIR, so a
	@# restart keeps the host key the edge recorded and SSH sessions keep verifying.
	@mkdir -p $(abspath $(KCP_DATA_DIR))/edge-sshd
	docker run -d --rm --name $(DEV_EDGE_SSHD) -p 127.0.0.1:$(DEV_EDGE_SSH_PORT):2222 \
		-v $(abspath $(KCP_DATA_DIR))/edge-sshd:/config \
		-e PASSWORD_ACCESS=true -e USER_NAME=railgrid -e USER_PASSWORD=password \
		lscr.io/linuxserver/openssh-server:latest >/dev/null
	$(DEV_AGENT) --ssh-port=$(DEV_EDGE_SSH_PORT) --ssh-user=railgrid --ssh-password=password
else
	hack/dev/kind.sh $(DEV_EDGE_KIND_CLUSTER) $(DEV_EDGE_KUBECONFIG)
	$(DEV_AGENT) --kubeconfig=$(DEV_EDGE_KUBECONFIG)
endif

dev-edge-down: ## Dev loop: remove the dev edges' targets (the kind cluster and the sshd container)
	-docker rm -f $(DEV_EDGE_SSHD)
	-kind delete cluster --name $(DEV_EDGE_KIND_CLUSTER)

clean: ## Remove build output and local dev state
	rm -rf $(BINDIR) $(KCP_DATA_DIR) pkg/virtual-workspaces/portal/dist

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-22s %s\n", $$1, $$2}'
