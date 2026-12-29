SHELL := /bin/bash

.PHONY: all build build-hub build-hub-portal build-portal dev-portal preview-portal test test-portal e2e lint fix-lint vet \
	boilerplate verify-boilerplate codegen verify-codegen verify tools certs clean \
	docker-build-dex run-dex run-postgres test-assistant-postgres test-addon-database run-kcp run-hub run-hub-oidc run-hub-external docker-build-hub ldflags \
	build-cli build-edges build-edges-portal build-agent docker-build-edges docker-build-edge-agent lint-edge-agent-chart edges-init edges-dev-init run-edges \
	build-code build-code-portal docker-build-code code-init code-dev-init run-code build-quickstart build-quickstart-portal \
	build-quickstart-database build-quickstart-database-portal build-quickstart-backend build-quickstart-backend-portal test-quickstart-flavour-portals \
	build-infrastructure build-infrastructure-portal docker-build-infrastructure infrastructure-init infrastructure-dev-init run-infrastructure \
	build-dev-agent docker-build-dev-agent docker-build-universal-dev docker-build-addon-dev dev-agent-kind-load addon-dev-kind-load test-dev-agent \
	build-ai build-ai-portal docker-build-ai ai-init ai-dev-init run-ai \
	build-agents build-agents-portal docker-build-agents agents-init agents-dev-init run-agents \
	dev-kro-up dev-kro-down dev-kro-apps \
	build-operator docker-build-operator docker-build-dex-release sync-operator-chart verify-operator-chart lint-operator-chart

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

KCP_VER := v0.34.0
KCP := $(TOOLSDIR)/kcp-$(KCP_VER)

CONTROLLER_GEN_VER := v0.16.5
CONTROLLER_GEN_BIN := controller-gen
CONTROLLER_GEN := $(TOOLSDIR)/$(CONTROLLER_GEN_BIN)-$(CONTROLLER_GEN_VER)
export CONTROLLER_GEN

KCP_APIGEN_VER := v0.34.0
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

build: build-hub build-cli build-edges build-agent build-code build-quickstart build-quickstart-database build-quickstart-backend build-infrastructure build-dev-agent build-ai build-agents build-operator build-access-proxy ## Build all binaries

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

# The quickstart add-on, built the same way. Its micro-frontend is the one an
# exported scaffold carries (hack/export-addon-scaffold.sh), with a copy of
# the portalkit and add-on contract files it imports from portal/src.
QUICKSTART_PORTAL := pkg/addons/quickstart/portal
QUICKSTART_PORTAL_SOURCES := $(shell find $(QUICKSTART_PORTAL)/src portal/src/portalkit portal/src/agentkit portal/src/addons portal/src/lib -type f 2>/dev/null) \
	$(QUICKSTART_PORTAL)/package.json $(QUICKSTART_PORTAL)/package-lock.json $(QUICKSTART_PORTAL)/vite.config.ts $(QUICKSTART_PORTAL)/tsconfig.json

$(QUICKSTART_PORTAL)/node_modules: $(QUICKSTART_PORTAL)/package-lock.json
	cd $(QUICKSTART_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(QUICKSTART_PORTAL)/dist/main.js: $(QUICKSTART_PORTAL_SOURCES) | $(QUICKSTART_PORTAL)/node_modules
	cd $(QUICKSTART_PORTAL) && npm run build

build-quickstart-portal: $(QUICKSTART_PORTAL)/dist/main.js ## Build the quickstart add-on's micro-frontend

build-quickstart: build-quickstart-portal ## Build the quickstart add-on, the one new add-ons start from (init, serve and run in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-quickstart ./pkg/addons/quickstart/

# The quickstart add-on's flavours, which the scaffold's flavours are made of:
# with a database (pkg/addons/quickstart-database, the guestbook add-on) and
# with a backend, a controller and a database (pkg/addons/quickstart-backend,
# the oncall add-on). A flavour's pages are its own views on the quickstart's
# frame, composed into $(QUICKSTART_FLAVOUR_PORTALS)/<flavour> as the
# exported scaffold carries them (hack/compose-addon-portal.sh) and built
# there; the bundle is copied into the add-on's portal/dist, which its binary
# embeds.
QUICKSTART_FLAVOUR_PORTALS := $(abspath $(BINDIR))/addon-portals
QUICKSTART_FRAME_SOURCES := $(shell find $(QUICKSTART_PORTAL)/src portal/src/portalkit portal/src/agentkit portal/src/addons portal/src/lib -type f 2>/dev/null) \
	$(QUICKSTART_PORTAL)/package.json $(QUICKSTART_PORTAL)/package-lock.json $(QUICKSTART_PORTAL)/vite.config.ts $(QUICKSTART_PORTAL)/tsconfig.json \
	hack/compose-addon-portal.sh
# compose-quickstart-portal composes flavour $(1)'s pages and installs their
# dependencies, again only when the lockfile changed.
define compose-quickstart-portal
	./hack/compose-addon-portal.sh $(1) $(QUICKSTART_FLAVOUR_PORTALS)/$(1)
	cd $(QUICKSTART_FLAVOUR_PORTALS)/$(1) && if ! cmp -s package-lock.json node_modules/.composed-lock; then \
		npm ci --no-audit --no-fund && cp package-lock.json node_modules/.composed-lock; fi
endef

pkg/addons/quickstart-database/portal/dist/main.js: $(QUICKSTART_FRAME_SOURCES) $(shell find pkg/addons/quickstart-database/portal/src -type f 2>/dev/null)
	$(call compose-quickstart-portal,database)
	cd $(QUICKSTART_FLAVOUR_PORTALS)/database && npm run build
	cp $(QUICKSTART_FLAVOUR_PORTALS)/database/dist/main.js $@

build-quickstart-database-portal: pkg/addons/quickstart-database/portal/dist/main.js ## Build the guestbook add-on's micro-frontend (the scaffold's database flavour)

build-quickstart-database: build-quickstart-database-portal ## Build the guestbook add-on, the one add-ons with a database start from (micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-quickstart-database ./pkg/addons/quickstart-database/

pkg/addons/quickstart-backend/portal/dist/main.js: $(QUICKSTART_FRAME_SOURCES) $(shell find pkg/addons/quickstart-backend/portal/src -type f 2>/dev/null)
	$(call compose-quickstart-portal,backend)
	cd $(QUICKSTART_FLAVOUR_PORTALS)/backend && npm run build
	cp $(QUICKSTART_FLAVOUR_PORTALS)/backend/dist/main.js $@

build-quickstart-backend-portal: pkg/addons/quickstart-backend/portal/dist/main.js ## Build the oncall add-on's micro-frontend (the scaffold's backend flavour)

build-quickstart-backend: build-quickstart-backend-portal ## Build the oncall add-on, the one add-ons with a backend, a controller and a database start from (micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-quickstart-backend ./pkg/addons/quickstart-backend/

test-quickstart-flavour-portals: ## Run the unit tests of the quickstart flavours' pages, composed as the scaffold carries them
	$(call compose-quickstart-portal,database)
	cd $(QUICKSTART_FLAVOUR_PORTALS)/database && npm test
	$(call compose-quickstart-portal,backend)
	cd $(QUICKSTART_FLAVOUR_PORTALS)/backend && npm test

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

.PHONY: build-release
build-release: ## Build the release-tagging helper (release <platform|auth-node|actions-node|all>)
	go build $(GOFLAGS) -o $(BINDIR)/release ./cmd/release/

.PHONY: build-access-proxy docker-build-access-proxy
build-access-proxy: ## Build the access gate the infrastructure add-on's templates run in front of every app
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-access-proxy ./pkg/addons/infrastructure/access-proxy/

# The dev agent the infrastructure add-on's development sandboxes run
# (pkg/addons/infrastructure/dev-agent). It runs only in Linux containers and
# builds only for Linux: a static binary an init container copies into any
# toolchain image.
build-dev-agent: ## Build the dev agent of the infrastructure add-on's development sandboxes (a static Linux binary)
	CGO_ENABLED=0 GOOS=linux go build $(GOFLAGS) -trimpath -ldflags "-s -w" -o $(BINDIR)/railgrid-dev-agent ./pkg/addons/infrastructure/dev-agent/

# The ai add-on, built the same way.
AI_PORTAL := pkg/addons/ai/portal
AI_PORTAL_SOURCES := $(shell find $(AI_PORTAL)/src $(AI_PORTAL)/public portal/src/portalkit portal/src/addons -type f 2>/dev/null) \
	$(AI_PORTAL)/package.json $(AI_PORTAL)/package-lock.json $(AI_PORTAL)/vite.config.ts $(AI_PORTAL)/tsconfig.json

$(AI_PORTAL)/node_modules: $(AI_PORTAL)/package-lock.json
	cd $(AI_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(AI_PORTAL)/dist/main.js: $(AI_PORTAL_SOURCES) | $(AI_PORTAL)/node_modules
	cd $(AI_PORTAL) && npm run build

build-ai-portal: $(AI_PORTAL)/dist/main.js ## Build the ai add-on's micro-frontend

build-ai: build-ai-portal ## Build the ai add-on (init + serve in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-ai ./pkg/addons/ai/

# The agents add-on, built the same way: its micro-frontend imports the
# console's portalkit and conversation kit (portal/src/agentkit) from source
# and is embedded in the binary.
AGENTS_PORTAL := pkg/addons/agents/portal
AGENTS_PORTAL_SOURCES := $(shell find $(AGENTS_PORTAL)/src $(AGENTS_PORTAL)/public portal/src/portalkit portal/src/agentkit portal/src/addons -type f 2>/dev/null) \
	$(AGENTS_PORTAL)/package.json $(AGENTS_PORTAL)/package-lock.json $(AGENTS_PORTAL)/vite.config.ts $(AGENTS_PORTAL)/tsconfig.json

$(AGENTS_PORTAL)/node_modules: $(AGENTS_PORTAL)/package-lock.json
	cd $(AGENTS_PORTAL) && npm ci --no-audit --no-fund
	@touch $@

$(AGENTS_PORTAL)/dist/main.js: $(AGENTS_PORTAL_SOURCES) | $(AGENTS_PORTAL)/node_modules
	cd $(AGENTS_PORTAL) && npm run build

build-agents-portal: $(AGENTS_PORTAL)/dist/main.js ## Build the agents add-on's micro-frontend

build-agents: build-agents-portal ## Build the agents add-on (init + serve in one binary, micro-frontend embedded)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-agents ./pkg/addons/agents/

build-operator: ## Build the operator (installs and runs Railgrid on a Kubernetes cluster)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-operator ./cmd/railgrid-operator/

build-portal: ## Build the portal Vue.js SPA
	cd portal && npm ci && npm run build

build-hub-portal: build-portal ## Build the hub with the portal embedded
	rm -rf pkg/virtual-workspaces/portal/dist
	cp -r portal/dist pkg/virtual-workspaces/portal/dist
	go build $(GOFLAGS) -tags portal_embed -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-hub ./cmd/railgrid-hub/

portal/node_modules: portal/package-lock.json
	cd portal && npm ci --no-audit --no-fund
	@touch $@

PORTAL_PORT ?= 3000
dev-portal: portal/node_modules ## Run the portal Vite dev server (http://localhost:3000)
	cd portal && npm run dev -- $(ARGS)

preview-portal: portal/node_modules ## Build and serve the production portal bundle with vite preview (127.0.0.1:$(PORTAL_PORT))
	cd portal && npm run build && npx vite preview --host 127.0.0.1 --port $(PORTAL_PORT) --strictPort

docker-build-hub: ## Build the railgrid-hub container image
	docker build -f deploy/Dockerfile.hub \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t ghcr.io/railgrid/railgrid-hub:$(VERSION) .

docker-build-edges: ## Build the edges add-on container image
	docker build -f deploy/Dockerfile.edges -t ghcr.io/railgrid/railgrid-edges:$(VERSION) .

docker-build-edge-agent: ## Build the edge agent container image (a Kubernetes edge's agent, deploy/charts/railgrid-edge-agent)
	docker build -f deploy/Dockerfile.edge-agent -t ghcr.io/railgrid/railgrid-edge-agent:$(VERSION) .

docker-build-code: ## Build the code add-on container image
	docker build -f deploy/Dockerfile.code -t ghcr.io/railgrid/railgrid-code:$(VERSION) .

docker-build-infrastructure: ## Build the infrastructure add-on container image
	docker build -f deploy/Dockerfile.infrastructure -t ghcr.io/railgrid/railgrid-infrastructure:$(VERSION) --build-arg VERSION=$(VERSION) .

docker-build-access-proxy: ## Build the access gate container image (railgrid-access-proxy)
	docker build -f deploy/Dockerfile.access-proxy -t ghcr.io/railgrid/railgrid-access-proxy:$(VERSION) .

# The infrastructure add-on's companion images, released with it under the same
# version: a release build of the add-on defaults RAILGRID_DEV_AGENT_IMAGE to
# ghcr.io/railgrid/railgrid-dev-agent:<its version>. The universal coding
# sandbox's image is selected by digest (RAILGRID_DEV_IMAGE_UNIVERSAL), so a
# release pins UNIVERSAL_DEV_BASE_IMAGE by digest too.
UNIVERSAL_DEV_BASE_IMAGE ?= docker.io/library/node:22-bookworm

docker-build-dev-agent: ## Build the dev agent image the infrastructure add-on's development sandboxes run
	docker build -f deploy/Dockerfile.dev-agent -t ghcr.io/railgrid/railgrid-dev-agent:$(VERSION) .

docker-build-universal-dev: ## Build the universal coding sandbox's toolchain image
	docker build -f deploy/Dockerfile.universal-dev --build-arg BASE_IMAGE=$(UNIVERSAL_DEV_BASE_IMAGE) \
		-t ghcr.io/railgrid/railgrid-universal-dev:$(VERSION) deploy

# The add-on sandbox's toolchain image (Go and Node): the addon Template's
# development component, ${railgrid.devImage.addon}. A release build of the
# infrastructure add-on defaults it to ghcr.io/railgrid/railgrid-addon-dev:<its
# version>, and the addon-database and addon-backend Templates run it too.
# Its Go and npm caches are warmed on the three scaffolds in
# ADDON_DEV_SCAFFOLD_DIR (base/, database/, backend/): the ones the three
# Templates pin as a build that is not a release resolves them, the
# flavours' branches, fetched there (hack/addon-dev-scaffold.sh). A release
# warms them on its own exports (release.yaml).
ADDON_DEV_SCAFFOLD_DIR ?= _output/addon-dev-scaffold
ADDON_DEV_SCAFFOLD_CONTEXTS = $(foreach f,base database backend,--build-context scaffold-$(f)=$(ADDON_DEV_SCAFFOLD_DIR)/$(f))

docker-build-addon-dev: ## Build the add-on sandbox's toolchain image (Go and Node), its caches warmed on ADDON_DEV_SCAFFOLD_DIR
	hack/addon-dev-scaffold.sh fetch $(ADDON_DEV_SCAFFOLD_DIR)
	docker build -f deploy/Dockerfile.addon-dev $(ADDON_DEV_SCAFFOLD_CONTEXTS) \
		-t ghcr.io/railgrid/railgrid-addon-dev:$(VERSION) deploy

docker-build-ai: ## Build the ai add-on container image
	docker build -f deploy/Dockerfile.ai -t ghcr.io/railgrid/railgrid-ai:$(VERSION) .

docker-build-agents: ## Build the agents add-on container image
	docker build -f deploy/Dockerfile.agents -t ghcr.io/railgrid/railgrid-agents:$(VERSION) .

docker-build-operator: ## Build the operator container image
	docker build -f deploy/Dockerfile.operator -t ghcr.io/railgrid/railgrid-operator:$(VERSION) .

# The operator runs the managed Dex from <registry>/railgrid-dex:<version>
# (resources.Image), where docker-build-dex tags the dev loop's $(DEX_IMAGE).
# Same Dockerfile, the release's tag.
docker-build-dex-release: ## Build the Dex image under the name a Platform runs it by (railgrid-dex:$(VERSION))
	$(MAKE) docker-build-dex DEX_IMAGE=ghcr.io/railgrid/railgrid-dex:$(VERSION)

# --- The operator's Helm chart ---
#
# The chart ships the operator's CRDs as a copy of the generated ones:
# sync-operator-chart writes the copy after `make codegen` changed them, and
# verify-operator-chart fails when the two differ.
OPERATOR_CRDS := config/operator/crds
OPERATOR_CHART := deploy/charts/railgrid-operator

sync-operator-chart: ## Copy the operator's generated CRDs into its Helm chart
	rm -rf $(OPERATOR_CHART)/files/crds
	mkdir -p $(OPERATOR_CHART)/files/crds
	cp $(OPERATOR_CRDS)/*.yaml $(OPERATOR_CHART)/files/crds/

verify-operator-chart: ## Verify the Helm chart's CRDs are the generated ones
	@if ! diff -r $(OPERATOR_CRDS) $(OPERATOR_CHART)/files/crds; then \
		echo "ERROR: the chart's CRDs differ from $(OPERATOR_CRDS). Run 'make sync-operator-chart' and commit the result."; \
		exit 1; \
	fi

lint-operator-chart: verify-operator-chart ## Lint the Helm chart and render it cluster-wide and for one namespace (needs helm)
	helm lint $(OPERATOR_CHART)
	helm template railgrid-operator $(OPERATOR_CHART) --namespace railgrid-system >/dev/null
	helm template railgrid-operator $(OPERATOR_CHART) --namespace railgrid-system --set scope=namespace >/dev/null

# The edge agent's chart: a Kubernetes edge runs its agent in the cluster it
# connects. The credential is required, so the renders pass a stand-in.
EDGE_AGENT_CHART := deploy/charts/railgrid-edge-agent

lint-edge-agent-chart: ## Lint the edge agent's Helm chart and render it with an inline and an existing credential (needs helm)
	helm lint $(EDGE_AGENT_CHART) --set credential=lint
	helm template edge $(EDGE_AGENT_CHART) --namespace railgrid-agent --set credential=lint >/dev/null
	helm template edge $(EDGE_AGENT_CHART) --namespace railgrid-agent --set existingSecret=edge-credential --set rbac.clusterRole=view >/dev/null
	@if helm template edge $(EDGE_AGENT_CHART) >/dev/null 2>&1; then echo "ERROR: the chart rendered without a credential"; exit 1; fi

# The operator end to end, on a kind cluster of its own (railgrid-operator-e2e):
# hack/dev/operator-e2e.sh brings the cluster, Gateway API with Envoy Gateway,
# the images and the operator's chart, and test/e2e/operator then drives the
# operator the way an administrator and a tenant would: a Platform with
# embedded kcp behind the Gateway, the edges add-on, a sign-in through the
# public URL (OPERATOR_E2E_PORT, 31443), an operator restart, and deletion.
# The kubeconfig and the Gateway's CA are kept in .kcp/operator-e2e
# (OPERATOR_E2E_STATE), never in ~/.kube/config. The suite needs the
# environment `operator-e2e.sh env` prints; e2e-operator-test runs it alone
# against a cluster that is already there.
E2E_OPERATOR_TIMEOUT ?= 60m
.PHONY: e2e-operator e2e-operator-test e2e-operator-down
e2e-operator: ## Run the operator end to end on a kind cluster of its own (needs kind, helm, docker)
	hack/dev/operator-e2e.sh cluster
	hack/dev/operator-e2e.sh images
	hack/dev/operator-e2e.sh install
	$(MAKE) e2e-operator-test

e2e-operator-test: ## Run test/e2e/operator against the cluster operator-e2e.sh made, building nothing
	eval "$$(hack/dev/operator-e2e.sh env)" && go test $(GOFLAGS) -tags e2e -count=1 -timeout $(E2E_OPERATOR_TIMEOUT) $(E2E_FLAGS) ./test/e2e/operator/...

e2e-operator-down: ## Delete the operator's kind cluster and its state
	hack/dev/operator-e2e.sh down

# A whole railgrid on a kind cluster (railgrid-local), made by the operator
# from this checkout: `railgrid local up` with the images built here under
# LOCAL_VERSION and loaded into the cluster, and the chart of this checkout.
# LOCAL_ADDONS are the add-ons installed. LOCAL_RELEASED_ADDONS are the ones
# of them that are not built here (Worksuite is released from
# railgrid/providers): the cluster pulls their pinned release instead.
# `railgrid local status` says where it is and how to sign in; `make local-down`
# deletes it without asking.
LOCAL_VERSION ?= local
LOCAL_ADDONS ?= edges,code,infrastructure,ai,agents,worksuite
LOCAL_RELEASED_ADDONS = worksuite
LOCAL_FLAGS ?=
comma := ,
.PHONY: local-up local-images local-down
local-up: build-cli local-images ## Run a whole railgrid on a kind cluster, built from this checkout (LOCAL_ADDONS, LOCAL_FLAGS)
	$(BINDIR)/railgrid local up --version $(LOCAL_VERSION) --load-images --chart $(OPERATOR_CHART) --addons $(LOCAL_ADDONS) $(LOCAL_FLAGS)

local-images: ## Build the images local-up loads, tagged LOCAL_VERSION
	$(MAKE) docker-build-operator docker-build-dex-release docker-build-hub \
		$(addprefix docker-build-,$(filter-out $(LOCAL_RELEASED_ADDONS),$(subst $(comma), ,$(LOCAL_ADDONS)))) VERSION=$(LOCAL_VERSION)

local-down: build-cli ## Delete the kind cluster local-up made
	$(BINDIR)/railgrid local down --yes

# --- Test / lint ---

test: ## Run Go unit tests
	go test $(GOFLAGS) ./...

test-portal: ## Run portal unit tests
	cd portal && npm test
	node --test pkg/addons/infrastructure/dev-agent/preview-bridge-plugin.test.mjs

verify-image-portals: ## Build every add-on image's micro-frontend from what its Dockerfile copies, as the image does
	./hack/verify-image-portals.sh
.PHONY: verify-image-portals

# The dev agent builds for Linux only, so on another host `./...` leaves it
# out of test, vet and lint. vet and lint cover it for Linux from any host
# (DEV_AGENT_CROSS); test-dev-agent runs its tests in a Linux container.
DEV_AGENT_CROSS = $(filter-out linux,$(shell go env GOOS 2>/dev/null))
DEV_AGENT_TEST_IMAGE ?= docker.io/library/debian:bookworm

test-dev-agent: ## Run the dev agent's tests in a Linux container (on Linux, `make test` runs them too)
	CGO_ENABLED=0 GOOS=linux go test -c -o $(BINDIR)/railgrid-dev-agent.test ./pkg/addons/infrastructure/dev-agent/
	docker run --rm -u 1000:1000 -e HOME=/tmp -w /tmp -v $(abspath $(BINDIR))/railgrid-dev-agent.test:/railgrid-dev-agent.test:ro \
		$(DEV_AGENT_TEST_IMAGE) /railgrid-dev-agent.test -test.count=1 -test.timeout=10m

# The suite starts the hub binary itself, on ports the kernel picks, with an
# embedded kcp in a temporary directory: no Docker, and safe next to `tilt up`.
# It is the one package test/e2e; test/e2e/operator needs a cluster and is
# e2e-operator's.
E2E_TIMEOUT ?= 20m
E2E_FLAGS ?=

e2e: build-hub build-cli build-edges build-agent build-code build-quickstart build-quickstart-database build-quickstart-backend build-infrastructure build-ai build-agents ## Run the end-to-end suite against the hub binary (embedded kcp); the flavours' tests need RAILGRID_TEST_POSTGRES_URL (make run-postgres)
	$(E2E_BINS) go test $(GOFLAGS) -tags e2e -count=1 -timeout $(E2E_TIMEOUT) $(E2E_FLAGS) ./test/e2e

E2E_BINS = RAILGRID_HUB_BIN=$(abspath $(BINDIR))/railgrid-hub RAILGRID_EDGES_BIN=$(abspath $(BINDIR))/railgrid-edges RAILGRID_AGENT_BIN=$(abspath $(BINDIR))/railgrid-agent RAILGRID_CODE_BIN=$(abspath $(BINDIR))/railgrid-code RAILGRID_QUICKSTART_BIN=$(abspath $(BINDIR))/railgrid-quickstart RAILGRID_QUICKSTART_DATABASE_BIN=$(abspath $(BINDIR))/railgrid-quickstart-database RAILGRID_QUICKSTART_BACKEND_BIN=$(abspath $(BINDIR))/railgrid-quickstart-backend RAILGRID_INFRASTRUCTURE_BIN=$(abspath $(BINDIR))/railgrid-infrastructure RAILGRID_AI_BIN=$(abspath $(BINDIR))/railgrid-ai RAILGRID_AGENTS_BIN=$(abspath $(BINDIR))/railgrid-agents RAILGRID_CLI_BIN=$(abspath $(BINDIR))/railgrid

# The same tests with the hub hosting add-ons in-process (PlatformAddon
# spec.placement Hub): their init registers <hub>/services/<name>, the hub is
# restarted to host them, and kcp forwards to it instead of to a server of the
# add-on's own (test/e2e/main_test.go hostAddons). The hub embeds the hosted
# add-ons' pages, so it is built after their micro-frontends.
E2E_HOSTED_ADDONS ?= edges
E2E_HOSTED_RUN ?= ^TestEdgesAddon$$
.PHONY: e2e-hosted
e2e-hosted: build-cli build-edges build-agent ## Run the e2e tests of the add-ons the hub hosts (E2E_HOSTED_ADDONS) with the hub hosting them
	$(MAKE) build-hub
	RAILGRID_E2E_HOSTED_ADDONS=$(E2E_HOSTED_ADDONS) $(E2E_BINS) go test $(GOFLAGS) -tags e2e -count=1 -timeout $(E2E_TIMEOUT) -run '$(E2E_HOSTED_RUN)' $(E2E_FLAGS) ./test/e2e

lint: $(GOLANGCI_LINT) ## Run golangci-lint
	$(GOLANGCI_LINT) run ./...
	$(if $(DEV_AGENT_CROSS),GOOS=linux $(GOLANGCI_LINT) run ./pkg/addons/infrastructure/dev-agent/...)

fix-lint: $(GOLANGCI_LINT) ## Run golangci-lint with auto-fix (also formats)
	$(GOLANGCI_LINT) run --fix ./...

vet: ## Run go vet
	go vet ./...
	$(if $(DEV_AGENT_CROSS),GOOS=linux go vet ./pkg/addons/infrastructure/dev-agent/...)

# --- Code generation ---

boilerplate: ## Ensure license boilerplate on all Go files
	./hack/ensure-boilerplate.sh

verify-boilerplate: ## Verify license boilerplate on all Go files
	./hack/ensure-boilerplate.sh --verify

codegen: $(CONTROLLER_GEN) $(KCP_APIGEN_GEN) ## Generate deepcopy, CRDs and kcp APIResourceSchemas/APIExports
	./hack/update-codegen.sh
	./hack/ensure-boilerplate.sh
	$(MAKE) sync-operator-chart

verify-codegen: codegen ## Verify codegen is up to date
	@if ! git diff --quiet HEAD -- apis config pkg/addons/*/apis pkg/addons/*/assets; then \
		echo "ERROR: codegen produced a diff. Run 'make codegen' and commit the result."; \
		git diff --stat HEAD -- apis config pkg/addons/*/apis pkg/addons/*/assets; \
		exit 1; \
	fi

.PHONY: verify-addon-scaffold
verify-addon-scaffold: ## Export the add-on scaffold against this checkout; it must build, vet, test and regenerate without a diff
	./hack/verify-addon-scaffold.sh

verify: verify-boilerplate verify-codegen verify-operator-chart verify-addon-scaffold vet lint build test ## Run all checks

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
# Two addresses. DEV_URL is the console: the hub's public listener
# (HUB_WEB_LISTEN_ADDR), and nothing else. API_URL is kcp: every /services
# path, the sign-in included, what kubeconfigs point at and what the console
# calls across origins. The hub's --listen-addr is a backend kcp forwards
# /services to; never open it.
#
# Public DNS answers every *.127.0.0.1.sslip.io name with 127.0.0.1, so the
# default addresses need no /etc/hosts entry.
DEV_URL ?= https://console.127.0.0.1.sslip.io:8443
API_URL ?= https://api.127.0.0.1.sslip.io:6443
HUB_LISTEN_ADDR ?= :9443
HUB_WEB_LISTEN_ADDR ?= :8443
HUB_BACKEND_URL ?= https://127.0.0.1:9443
KCP_SECURE_PORT ?= 6443
KCP_SHARD_URL ?= $(API_URL)
IDP_BROWSER_AUTH_URL ?=
PORTAL_DEV_URL ?= http://localhost:3000
STATIC_AUTH_TOKEN ?= dev-token
KCP_DATA_DIR ?= .kcp
KCP_MAPPINGS := $(abspath $(KCP_DATA_DIR))/hub-mappings.yaml
# The add-ons the dev hub runs for every organization (see "The edges add-on").
CORE_ADDONS ?= edges,code,infrastructure,ai,agents
# The dev runtime cluster's apps (DEV_APPS_*), which the console frames: an
# App Studio project's preview.
PORTAL_FRAME_SOURCE ?= https://*.apps.127.0.0.1.sslip.io:10443

HUB_FLAGS_BASE := \
	--serving-cert-file=certs/apiserver.crt \
	--serving-key-file=certs/apiserver.key \
	--listen-addr=$(HUB_LISTEN_ADDR) \
	--backend-url=$(HUB_BACKEND_URL) \
	--web-listen-addr=$(HUB_WEB_LISTEN_ADDR) \
	--external-url=$(DEV_URL) \
	--api-url=$(API_URL) \
	--portal-dev-url=$(PORTAL_DEV_URL) \
	--portal-frame-source=$(PORTAL_FRAME_SOURCE) \
	--core-addons=$(CORE_ADDONS)$(EXTRA_CORE_ADDONS:%=,%) \
	--dev-mode -v 2

# kcp publishes its shard's URL in every APIExportEndpointSlice, which is
# where an add-on watches its export from: API_URL, and not the loopback
# address kcp detects, so that an add-on running in the kro kind cluster (an
# Instance of the addon Template) reaches it too; there the API's name
# resolves to the host (dev-kro-up's CoreDNS alias).
KCP_BIND_ADDRESS ?= 127.0.0.1
HUB_FLAGS_KCP_EMBEDDED := --embedded-kcp --kcp-root-dir=$(KCP_DATA_DIR) \
	--kcp-secure-port=$(KCP_SECURE_PORT) \
	--kcp-bind-address=$(KCP_BIND_ADDRESS) \
	--kcp-tls-cert-file=certs/apiserver.crt --kcp-tls-key-file=certs/apiserver.key \
	--kcp-addon-client-cert-file=certs/kcp-addon-client.crt --kcp-addon-client-key-file=certs/kcp-addon-client.key \
	--kcp-addon-ca-file=certs/addon-endpoint-bundle.crt \
	--kcp-shard-external-url=$(KCP_SHARD_URL) --kcp-shard-virtual-workspace-url=$(KCP_SHARD_URL)

# Metering's enforcement webhook and audit sink are kcp startup configuration
# (`make metering-dev-config` writes it): embedded kcp gets it when it is
# there, so a hub started before that target ran enforces no limit.
METERING_SHARD_DIR := $(KCP_DATA_DIR)/metering/shard
ifneq ($(wildcard $(METERING_SHARD_DIR)/admission.yaml),)
HUB_FLAGS_KCP_EMBEDDED += --kcp-admission-config-file=$(METERING_SHARD_DIR)/admission.yaml \
	--kcp-audit-policy-file=$(METERING_SHARD_DIR)/audit-policy.yaml \
	--kcp-audit-webhook-config-file=$(METERING_SHARD_DIR)/audit-webhook.kubeconfig
endif

# kcp forwards an add-on's verbs to its server and says who they are from. It
# sends no credential, so the two know each other by certificate: kcp presents
# certs/kcp-addon-client.crt, an add-on serves certs/addon-serving.crt, and
# certs/addon-ca.crt signed both (`make certs`). ADDON_SERVING is that, as the
# environment of the add-on named by its argument (EDGES, CODE, ...).
ADDON_SERVING = RAILGRID_$(1)_TLS_CERT_FILE=certs/addon-serving.crt RAILGRID_$(1)_TLS_KEY_FILE=certs/addon-serving.key \
	RAILGRID_$(1)_KCP_CLIENT_CA_FILE=certs/addon-ca.crt
HUB_FLAGS_KCP_EXTERNAL := --external-kcp-kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig
# The dev user is a platform manager (/services/management). A static token's
# User is named after a hash of the token (identity.NewStaticToken).
STATIC_AUTH_USER = static-user-$(shell printf 'static-token/%s' '$(STATIC_AUTH_TOKEN)' | openssl dgst -sha256 -r | cut -c1-16)
OIDC_MANAGEMENT_USERS ?= admin@example.com
HUB_FLAGS_STATIC = --static-auth-token=$(STATIC_AUTH_TOKEN) --management-users=$(STATIC_AUTH_USER)
OIDC_ISSUER_URL ?= https://localhost:5554/dex
HUB_FLAGS_OIDC := \
	--management-users=$(OIDC_MANAGEMENT_USERS) \
	--idp-issuer-url=$(OIDC_ISSUER_URL) \
	$(if $(IDP_BROWSER_AUTH_URL),--idp-browser-auth-url=$(IDP_BROWSER_AUTH_URL)) \
	--idp-client-id=railgrid \
	--idp-ca-file=certs/apiserver.crt

DEV_CERT_SANS ?= DNS:localhost,DNS:*.127.0.0.1.sslip.io,DNS:console.dev.kyrosos.com,IP:127.0.0.1

certs: ## Generate the dev certificates: the self-signed serving certificate, and what kcp and the add-ons know each other by
	@mkdir -p certs
	@if ! { [ -s certs/apiserver.crt ] && [ -s certs/apiserver.key ] && \
		openssl x509 -in certs/apiserver.crt -noout -checkend 86400 >/dev/null 2>&1; }; then \
		openssl req -x509 -newkey rsa:2048 -nodes \
			-keyout certs/apiserver.key -out certs/apiserver.crt \
			-days 365 -subj "/CN=localhost" \
			-addext "subjectAltName=$(DEV_CERT_SANS)"; \
	fi
	@if ! { [ -s certs/addon-ca.crt ] && [ -s certs/kcp-addon-client.crt ] && [ -s certs/addon-serving.crt ] && \
		openssl x509 -in certs/addon-serving.crt -noout -checkend 86400 >/dev/null 2>&1; }; then \
		set -e; umask 077; \
		openssl req -x509 -newkey rsa:2048 -nodes -keyout certs/addon-ca.key -out certs/addon-ca.crt \
			-days 365 -subj "/CN=railgrid add-on endpoints" \
			-addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,digitalSignature" 2>/dev/null; \
		openssl req -newkey rsa:2048 -nodes -keyout certs/kcp-addon-client.key -out certs/kcp-addon-client.csr \
			-subj "/CN=kcp-virtual-resources" 2>/dev/null; \
		printf 'extendedKeyUsage=clientAuth\n' > certs/kcp-addon-client.ext; \
		openssl x509 -req -in certs/kcp-addon-client.csr -CA certs/addon-ca.crt -CAkey certs/addon-ca.key -CAcreateserial \
			-days 365 -extfile certs/kcp-addon-client.ext -out certs/kcp-addon-client.crt 2>/dev/null; \
		openssl req -newkey rsa:2048 -nodes -keyout certs/addon-serving.key -out certs/addon-serving.csr \
			-subj "/CN=localhost" 2>/dev/null; \
		printf 'extendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost,IP:127.0.0.1\n' > certs/addon-serving.ext; \
		openssl x509 -req -in certs/addon-serving.csr -CA certs/addon-ca.crt -CAkey certs/addon-ca.key -CAcreateserial \
			-days 365 -extfile certs/addon-serving.ext -out certs/addon-serving.crt 2>/dev/null; \
		rm -f certs/*.csr certs/*.ext; chmod 644 certs/addon-ca.crt certs/kcp-addon-client.crt certs/addon-serving.crt; \
	fi

run-hub: build-hub certs addon-endpoint-certs ## Hub with embedded kcp + static token login (run `make dev-portal` alongside, open $(DEV_URL)/)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EMBEDDED) $(HUB_FLAGS_STATIC)

run-hub-oidc: build-hub certs addon-endpoint-certs ## Hub with embedded kcp + OIDC login via Dex (needs `make run-dex`)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EMBEDDED) $(HUB_FLAGS_OIDC)

run-hub-external: build-hub certs ## Hub against an external kcp + OIDC (needs `make run-kcp` and `make run-dex`)
	$(BINDIR)/railgrid-hub $(HUB_FLAGS_BASE) $(HUB_FLAGS_KCP_EXTERNAL) $(HUB_FLAGS_OIDC)

docker-build-dex: ## Build the Dex image with the Railgrid login pages
	docker build -t $(DEX_IMAGE) hack/dex

DEX_CONFIG ?= $(CURDIR)/hack/dev/dex-config.yaml

run-dex: certs docker-build-dex ## Run the dev Dex OIDC server in Docker (admin@example.com / password); its keys and tokens are kept in $(KCP_DATA_DIR)/dex
	@docker rm -f railgrid-dex >/dev/null 2>&1 || true
	@mkdir -p $(KCP_DATA_DIR)/dex
	docker run --rm --name railgrid-dex -p 5554:5554 -w /work \
		--user $(shell id -u):$(shell id -g) \
		-v $(abspath $(KCP_DATA_DIR))/dex:/work/data \
		-v $(CURDIR)/certs:/work/certs:ro \
		-v $(DEX_CONFIG):/work/dex-config.yaml:ro \
		$(DEX_IMAGE) dex serve /work/dex-config.yaml

# Postgres for the AI add-on's assistant store.
POSTGRES_IMAGE ?= postgres:17
POSTGRES_PORT ?= 15432
POSTGRES_URL ?= postgres://railgrid:railgrid@127.0.0.1:$(POSTGRES_PORT)/railgrid?sslmode=disable

run-postgres: ## Run the dev Postgres in Docker on $(POSTGRES_PORT) ($(POSTGRES_URL)); its data is kept in $(KCP_DATA_DIR)/postgres
	@docker rm -f railgrid-postgres >/dev/null 2>&1 || true
	@mkdir -p $(KCP_DATA_DIR)/postgres
	docker run --rm --name railgrid-postgres -p 127.0.0.1:$(POSTGRES_PORT):5432 \
		--user $(shell id -u):$(shell id -g) \
		-e POSTGRES_USER=railgrid -e POSTGRES_PASSWORD=railgrid -e POSTGRES_DB=railgrid \
		-e PGDATA=/var/lib/postgresql/data/pgdata \
		-v $(abspath $(KCP_DATA_DIR))/postgres:/var/lib/postgresql/data \
		$(POSTGRES_IMAGE)

test-assistant-postgres: ## Run the assistant store conformance suite against the dev Postgres (needs `make run-postgres`)
	RAILGRID_TEST_POSTGRES_URL='$(POSTGRES_URL)' go test $(GOFLAGS) -race -count=1 -timeout 10m ./pkg/addons/ai/assistant/store/postgres/...

test-addon-database: ## Run the add-on SDK's database tests and the quickstart flavours' against the dev Postgres (needs `make run-postgres`)
	RAILGRID_TEST_POSTGRES_URL='$(POSTGRES_URL)' go test $(GOFLAGS) -race -count=1 -timeout 10m ./pkg/addons/sdk/database/... ./pkg/addons/quickstart-database/... ./pkg/addons/quickstart-backend/...

run-kcp: $(KCP) build-hub certs ## Run a standalone kcp that trusts the dev Dex and forwards /services to the hub (for run-hub-external)
	@mkdir -p $(KCP_DATA_DIR)
	$(BINDIR)/railgrid-hub mappings --backend-url=$(HUB_BACKEND_URL) > $(KCP_MAPPINGS)
	$(KCP) start --root-directory=$(KCP_DATA_DIR) \
		--miniproxy-mapping-file=$(KCP_MAPPINGS) \
		--feature-gates=CacheAPIs=true \
		--tls-cert-file=certs/apiserver.crt \
		--tls-private-key-file=certs/apiserver.key \
		--oidc-issuer-url=$(OIDC_ISSUER_URL) \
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
EDGES_URL ?= https://localhost:8088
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

run-edges: build-edges certs ## Run the edges add-on server with the kubeconfig edges-init wrote
	$(call ADDON_SERVING,EDGES) RAILGRID_PROVIDER_KUBECONFIG=$(EDGES_KUBECONFIG) RAILGRID_HUB_EXTERNAL_URL=$(API_URL) RAILGRID_HUB_CA_FILE=$(CURDIR)/certs/apiserver.crt $(BINDIR)/railgrid-edges serve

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
CODE_URL ?= https://localhost:8083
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

run-code: build-code certs ## Run the code add-on server with the kubeconfig code-init wrote
	@set -a; [ -f $(CODE_ENV) ] && . ./$(CODE_ENV); set +a; \
	$(call ADDON_SERVING,CODE) RAILGRID_PROVIDER_KUBECONFIG=$(CODE_KUBECONFIG) RAILGRID_CONSOLE_URL=$(DEV_URL) CODE_COMMIT_BUNDLE_DIR=$(CODE_BUNDLE_DIR) \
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
INFRASTRUCTURE_URL ?= https://localhost:8084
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
# The hub a private app's gate signs a browser in at (RAILGRID_ACCESS_HUB_*):
# its public address, where the browser is sent; the address the gate reaches
# it at from the runtime cluster, when that is another; and whether the gate
# skips verifying its certificate (a self-signed dev hub). Unset, an Instance
# cannot be private.
INFRASTRUCTURE_ACCESS_HUB_PUBLIC_URL ?=
INFRASTRUCTURE_ACCESS_HUB_URL ?=
INFRASTRUCTURE_ACCESS_HUB_INSECURE ?=
# The dev agent image development components run (RAILGRID_DEV_AGENT_IMAGE).
# `local` builds it from this checkout and loads it into the dev runtime
# cluster (dev-agent-kind-load) before the add-on starts, as
# DEV_AGENT_LOCAL_IMAGE; the dev loop sets it. Unset, the add-on's default.
INFRASTRUCTURE_DEV_AGENT_IMAGE ?=
# The access gate's image (RAILGRID_ACCESS_PROXY_IMAGE), the same way: `local`
# builds it from this checkout and loads it (access-proxy-kind-load) as
# ACCESS_PROXY_LOCAL_IMAGE. Only a release build has a default.
INFRASTRUCTURE_ACCESS_PROXY_IMAGE ?=
# The add-on sandbox's image (RAILGRID_DEV_IMAGE_ADDON), the same way: `local`
# builds it from deploy/Dockerfile.addon-dev and loads it into the dev runtime
# cluster (addon-dev-kind-load) as ADDON_DEV_LOCAL_IMAGE.
INFRASTRUCTURE_ADDON_DEV_IMAGE ?=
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

run-infrastructure: build-infrastructure certs addon-endpoint-certs $(if $(filter local,$(INFRASTRUCTURE_DEV_AGENT_IMAGE)),dev-agent-kind-load) $(if $(filter local,$(INFRASTRUCTURE_ADDON_DEV_IMAGE)),addon-dev-kind-load) $(if $(filter local,$(INFRASTRUCTURE_ACCESS_PROXY_IMAGE)),access-proxy-kind-load) ## Run the infrastructure add-on server with the kubeconfig infrastructure-init wrote
	$(call ADDON_SERVING,INFRASTRUCTURE) RAILGRID_PROVIDER_KUBECONFIG=$(INFRASTRUCTURE_KUBECONFIG) $(if $(INFRASTRUCTURE_KRO_KUBECONFIG),KRO_KUBECONFIG=$(INFRASTRUCTURE_KRO_KUBECONFIG)) \
		$(if $(INFRASTRUCTURE_APP_BASE_DOMAIN),RAILGRID_APP_BASE_DOMAIN=$(INFRASTRUCTURE_APP_BASE_DOMAIN)) \
		$(if $(INFRASTRUCTURE_GATEWAY_NAME),RAILGRID_GATEWAY_NAME=$(INFRASTRUCTURE_GATEWAY_NAME)) \
		$(if $(INFRASTRUCTURE_GATEWAY_NAMESPACE),RAILGRID_GATEWAY_NAMESPACE=$(INFRASTRUCTURE_GATEWAY_NAMESPACE)) \
		$(if $(INFRASTRUCTURE_APP_PUBLIC_PORT),RAILGRID_APP_PUBLIC_PORT=$(INFRASTRUCTURE_APP_PUBLIC_PORT)) \
		$(if $(INFRASTRUCTURE_ACCESS_HUB_PUBLIC_URL),RAILGRID_ACCESS_HUB_PUBLIC_URL=$(INFRASTRUCTURE_ACCESS_HUB_PUBLIC_URL)) \
		$(if $(INFRASTRUCTURE_ACCESS_HUB_URL),RAILGRID_ACCESS_HUB_URL=$(INFRASTRUCTURE_ACCESS_HUB_URL)) \
		$(if $(INFRASTRUCTURE_ACCESS_HUB_INSECURE),RAILGRID_ACCESS_HUB_INSECURE=$(INFRASTRUCTURE_ACCESS_HUB_INSECURE)) \
		RAILGRID_CONSOLE_URL=$(DEV_URL) \
		RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE=certs/addon-endpoint-ca.crt RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE=certs/addon-endpoint-ca.key \
		$(if $(INFRASTRUCTURE_DEV_AGENT_IMAGE),RAILGRID_DEV_AGENT_IMAGE=$(if $(filter local,$(INFRASTRUCTURE_DEV_AGENT_IMAGE)),$(DEV_AGENT_LOCAL_IMAGE),$(INFRASTRUCTURE_DEV_AGENT_IMAGE))) \
		$(if $(INFRASTRUCTURE_ADDON_DEV_IMAGE),RAILGRID_DEV_IMAGE_ADDON=$(if $(filter local,$(INFRASTRUCTURE_ADDON_DEV_IMAGE)),$(ADDON_DEV_LOCAL_IMAGE),$(INFRASTRUCTURE_ADDON_DEV_IMAGE))) \
		$(if $(INFRASTRUCTURE_ACCESS_PROXY_IMAGE),RAILGRID_ACCESS_PROXY_IMAGE=$(if $(filter local,$(INFRASTRUCTURE_ACCESS_PROXY_IMAGE)),$(ACCESS_PROXY_LOCAL_IMAGE),$(INFRASTRUCTURE_ACCESS_PROXY_IMAGE))) \
		$(BINDIR)/railgrid-infrastructure serve

# The dev agent built from this checkout, for the dev runtime cluster. Its tag
# is the digest of what the image is built from, so a change is a new tag:
# the overlay pulls the agent IfNotPresent, and a node keeps the first copy of
# a reused tag. The tag is never published, so a node can only have it from
# this load.
DEV_AGENT_LOCAL_SOURCES = $(sort $(filter-out %_test.go,$(wildcard pkg/addons/infrastructure/dev-agent/*.go pkg/addons/infrastructure/dev-agent/*.mjs))) deploy/Dockerfile.dev-agent go.mod go.sum
DEV_AGENT_LOCAL_IMAGE ?= ghcr.io/railgrid/railgrid-dev-agent:dev-$(shell cat $(DEV_AGENT_LOCAL_SOURCES) | { sha256sum 2>/dev/null || shasum -a 256; } | cut -c1-12)

dev-agent-kind-load: ## Dev loop: build the dev agent image from this checkout and load it into the dev runtime cluster as DEV_AGENT_LOCAL_IMAGE
	@image=$(DEV_AGENT_LOCAL_IMAGE); set -e; \
		docker build -q -f deploy/Dockerfile.dev-agent -t $$image . >/dev/null; \
		kind load docker-image $$image --name $(DEV_KRO_KIND_CLUSTER); \
		echo "dev agent: $$image"

# The access gate built from this checkout, tagged like the dev agent: by the
# digest of what it is built from, never published.
ACCESS_PROXY_LOCAL_SOURCES = $(sort $(filter-out %_test.go,$(shell find pkg/addons/infrastructure/access-proxy pkg/addons/infrastructure/utils/huborigin -name '*.go'))) deploy/Dockerfile.access-proxy go.mod go.sum
ACCESS_PROXY_LOCAL_IMAGE ?= ghcr.io/railgrid/railgrid-access-proxy:dev-$(shell cat $(ACCESS_PROXY_LOCAL_SOURCES) | { sha256sum 2>/dev/null || shasum -a 256; } | cut -c1-12)

access-proxy-kind-load: ## Dev loop: build the access gate image from this checkout and load it into the dev runtime cluster as ACCESS_PROXY_LOCAL_IMAGE
	@image=$(ACCESS_PROXY_LOCAL_IMAGE); set -e; \
		docker build -q -f deploy/Dockerfile.access-proxy -t $$image . >/dev/null; \
		kind load docker-image $$image --name $(DEV_KRO_KIND_CLUSTER); \
		echo "access gate: $$image"

# The add-on sandbox's image built from this checkout, tagged by the digest of
# what it is built from, like the dev agent's: its Dockerfile, the Go base
# image, and the lock files of the scaffolds its caches are warmed on
# (hack/addon-dev-scaffold.sh tag). Never published, and a change is a new
# tag the overlay's IfNotPresent pull cannot mistake for the old one. A node
# that has the tag keeps it, so the load is skipped when the kind cluster
# already holds it (the image is about 4GB, most of it the warmed caches).
# Recursive: the digest is taken, and the scaffolds fetched, only where the
# local image is used.
ADDON_DEV_LOCAL_IMAGE ?= ghcr.io/railgrid/railgrid-addon-dev:dev-$(shell hack/addon-dev-scaffold.sh tag $(ADDON_DEV_SCAFFOLD_DIR))

addon-dev-kind-load: ## Dev loop: build the add-on sandbox's image from this checkout and load it into the dev runtime cluster as ADDON_DEV_LOCAL_IMAGE
	@image=$(ADDON_DEV_LOCAL_IMAGE); set -e; \
		if docker exec $(DEV_KRO_KIND_CLUSTER)-control-plane crictl inspecti $$image >/dev/null 2>&1; then \
			echo "add-on dev image: $$image (already loaded)"; exit 0; fi; \
		docker build -q -f deploy/Dockerfile.addon-dev $(ADDON_DEV_SCAFFOLD_CONTEXTS) -t $$image deploy >/dev/null; \
		kind load docker-image $$image --name $(DEV_KRO_KIND_CLUSTER); \
		echo "add-on dev image: $$image"

# An Instance of the infrastructure add-on's addon Template serves an add-on
# to kcp, with a certificate the add-on issues it from a CA of its own:
# certs/addon-endpoint-ca, which `make addon-endpoint-certs` makes. It is not
# the CA that signs kcp's client certificate (its holder could otherwise be
# kcp to every add-on), and it may sign only names under DEV_APPS_DOMAIN.
# kcp trusts it besides certs/addon-ca.crt: the dev hub's --kcp-addon-ca-file
# is certs/addon-endpoint-bundle.crt, the two together.
.PHONY: addon-endpoint-certs
addon-endpoint-certs: certs ## Generate the CA add-on endpoints on the dev runtime cluster are issued from, and the bundle kcp verifies add-on endpoints against
	@if ! { [ -s certs/addon-endpoint-ca.crt ] && openssl x509 -in certs/addon-endpoint-ca.crt -noout -checkend 2592000 >/dev/null 2>&1; }; then \
		set -e; umask 077; \
		openssl req -x509 -newkey rsa:2048 -nodes -keyout certs/addon-endpoint-ca.key -out certs/addon-endpoint-ca.crt \
			-days 365 -subj "/CN=railgrid add-on endpoints on $(DEV_APPS_DOMAIN)" \
			-addext "basicConstraints=critical,CA:TRUE,pathlen:0" -addext "keyUsage=critical,keyCertSign" \
			-addext "nameConstraints=critical,permitted;DNS:.$(DEV_APPS_DOMAIN)" 2>/dev/null; \
		chmod 644 certs/addon-endpoint-ca.crt; \
	fi
	@cat certs/addon-ca.crt certs/addon-endpoint-ca.crt > certs/addon-endpoint-bundle.crt

# --- The ai add-on ---
#
# Same shape as code: a core add-on with one workspace, AI_WORKSPACE.
# `make ai-init ADDON_KUBECONFIG=...` installs it, `make run-ai` runs it; the
# dev loop's `make ai-dev-init` does the first with kcp's admin kubeconfig and
# binds the add-on in the dev user's workspaces.
AI_URL ?= https://localhost:8085
AI_KUBECONFIG ?= $(KCP_DATA_DIR)/ai.kubeconfig
AI_WORKSPACE := root:railgrid:system:addons:ai

ai-init: build-ai ## Install the ai add-on into the add-on workspace of ADDON_KUBECONFIG and write the server's kubeconfig
	@test -n "$(ADDON_KUBECONFIG)" || { echo "set ADDON_KUBECONFIG to your kubeconfig for the add-on workspace"; exit 1; }
	KUBECONFIG=$(ADDON_KUBECONFIG) $(BINDIR)/railgrid-ai init --url=$(AI_URL) --write-kubeconfig=$(AI_KUBECONFIG)

ai-dev-init: build-ai ## Dev loop: install the ai core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/$(AI_WORKSPACE)|' > $(KCP_DATA_DIR)/ai-admin.kubeconfig
	$(MAKE) ai-init ADDON_KUBECONFIG=$(KCP_DATA_DIR)/ai-admin.kubeconfig
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind ai

# AI_ALLOW_PRIVATE_ENDPOINTS lets model providers at loopback and private
# addresses be probed and tested (a model server on this machine); a
# deployment leaves it off.
AI_ALLOW_PRIVATE_ENDPOINTS ?= true
run-ai: build-ai certs ## Run the ai add-on server with the kubeconfig ai-init wrote
	$(call ADDON_SERVING,AI) RAILGRID_PROVIDER_KUBECONFIG=$(AI_KUBECONFIG) RAILGRID_CONSOLE_URL=$(DEV_URL) RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=$(AI_ALLOW_PRIVATE_ENDPOINTS) $(BINDIR)/railgrid-ai serve

# --- Add-ons of another repository ---
#
# An add-on made from the scaffold lives in a repository of its own, under
# addons/<name>/ of a checkout, ADDONS_REPO_DIR (railgrid/providers keeps the
# private ones so). The dev loop runs one as a core add-on, as it runs edges
# and code: the hub keeps a workspace for each name in EXTRA_CORE_ADDONS
# (comma-separated, on top of CORE_ADDONS), `repo-addon-dev-init` installs the
# add-on there as kcp's admin and binds it in the dev user's workspaces, and
# `run-repo-addon` serves it with the kubeconfig the install wrote, so it runs
# as the identity an add-on's server has and not as the admin.
#
#   make run-hub-oidc EXTRA_CORE_ADDONS=planner
#   make repo-addon-dev-init REPO_ADDON=planner
#   make run-repo-addon REPO_ADDON=planner
#
# Each add-on needs a port of its own, REPO_ADDON_PORT; its metrics are on
# 1<port>. Tilt does all of it for every add-on it finds (Tiltfile, "Add-ons
# of another repository").
ADDONS_REPO_DIR ?= ../providers
EXTRA_CORE_ADDONS ?=
REPO_ADDON ?=
REPO_ADDON_PORT ?= 8190
REPO_ADDON_DIR = $(ADDONS_REPO_DIR)/addons/$(REPO_ADDON)
REPO_ADDON_URL = https://localhost:$(REPO_ADDON_PORT)
REPO_ADDON_KUBECONFIG = $(abspath $(KCP_DATA_DIR))/$(REPO_ADDON).kubeconfig
REPO_ADDON_DB = addon_$(subst -,_,$(REPO_ADDON))
REPO_ADDON_DEFAULT_DATABASE_URL = postgres://railgrid:railgrid@127.0.0.1:$(POSTGRES_PORT)/$(REPO_ADDON_DB)?sslmode=disable
REPO_ADDON_DATABASE_URL ?= $(or $(RAILGRID_ADDON_DATABASE_URL),$(REPO_ADDON_DEFAULT_DATABASE_URL))

.PHONY: build-repo-addon repo-addon-dev-init run-repo-addon
# Tilt's `<name>-init` and `<name>` both build the add-on in its directory, and
# may run at once: one build at a time, or one's `npm ci` empties node_modules
# under the other's typecheck (hack/dev/with-lock.sh). The lock is in the
# add-on's bin/, which Tilt does not watch.
build-repo-addon: ## Build the add-on REPO_ADDON of the checkout ADDONS_REPO_DIR, its pages too
	@test -n "$(REPO_ADDON)" || { echo "set REPO_ADDON to the add-on's name"; exit 1; }
	@test -f "$(REPO_ADDON_DIR)/main.go" || { echo "no add-on at $(REPO_ADDON_DIR): set ADDONS_REPO_DIR to a checkout that has addons/$(REPO_ADDON)"; exit 1; }
	hack/dev/with-lock.sh "$(REPO_ADDON_DIR)/bin/.build.lock" $(MAKE) -C "$(REPO_ADDON_DIR)" build

repo-addon-dev-init: build-repo-addon ## Dev loop: install REPO_ADDON as a core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex and the name in EXTRA_CORE_ADDONS)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/root:railgrid:system:addons:$(REPO_ADDON)|' > $(KCP_DATA_DIR)/$(REPO_ADDON)-admin.kubeconfig
	RAILGRID_ADDON_KUBECONFIG=$(abspath $(KCP_DATA_DIR))/$(REPO_ADDON)-admin.kubeconfig \
		"$(REPO_ADDON_DIR)/bin/addon" init --url=$(REPO_ADDON_URL) --write-kubeconfig=$(REPO_ADDON_KUBECONFIG)
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind $(REPO_ADDON)

run-repo-addon: build-repo-addon certs ## Run REPO_ADDON's server with the kubeconfig repo-addon-dev-init wrote, on localhost:REPO_ADDON_PORT
	@if [ "$(REPO_ADDON_DATABASE_URL)" = "$(REPO_ADDON_DEFAULT_DATABASE_URL)" ] && \
		docker ps --format '{{.Names}}' | grep -qx railgrid-postgres; then \
		docker exec railgrid-postgres psql -U railgrid -d postgres -tAc "SELECT 1 FROM pg_database WHERE datname='$(REPO_ADDON_DB)'" | grep -qx 1 || \
		docker exec railgrid-postgres createdb -U railgrid "$(REPO_ADDON_DB)"; \
	fi
	cd "$(REPO_ADDON_DIR)" && RAILGRID_ADDON_KUBECONFIG=$(REPO_ADDON_KUBECONFIG) RAILGRID_ADDON_URL=$(REPO_ADDON_URL) PORT=$(REPO_ADDON_PORT) \
		RAILGRID_METRICS_LISTEN=127.0.0.1:1$(REPO_ADDON_PORT) \
		RAILGRID_ADDON_DATABASE_URL='$(REPO_ADDON_DATABASE_URL)' \
		RAILGRID_ADDON_TLS_CERT_FILE=$(abspath certs/addon-serving.crt) RAILGRID_ADDON_TLS_KEY_FILE=$(abspath certs/addon-serving.key) \
		RAILGRID_ADDON_KCP_CLIENT_CA_FILE=$(abspath certs/addon-ca.crt) \
		bin/addon serve

# --- Switchboard (a platform service) ---
#
# Not an add-on and not in this repository: a model gateway that gives every
# team workspace a free allowance, from a checkout of its own, SWITCHBOARD_DIR.
# It gets a workspace through a SystemWorkspace and reaches team workspaces
# through a WorkspaceSeed (pkg/hub/controllers/management/README.md);
# hack/dev/switchboard.sh does for the dev loop what a platform manager does
# for a cluster. Tilt runs both targets when it finds the checkout (Tiltfile,
# "Platform services").
#
# With SWITCHBOARD_UPSTREAM_KEY in the environment or in .env (gitignored) the
# upstream is OpenRouter (SWITCHBOARD_UPSTREAM_URL, SWITCHBOARD_UPSTREAM_MODEL
# choose another); without it, a stand-in on this machine that answers every
# chat with one line.
SWITCHBOARD_DIR ?= ../switchboard
SWITCHBOARD_BIN := $(abspath $(BINDIR))/switchboard
SWITCHBOARD_ENV = SWITCHBOARD_BIN=$(SWITCHBOARD_BIN) KCP_DATA_DIR=$(KCP_DATA_DIR)

.PHONY: build-switchboard switchboard-dev-init run-switchboard
build-switchboard: ## Build Switchboard from its own checkout (SWITCHBOARD_DIR)
	@test -f "$(SWITCHBOARD_DIR)/cmd/switchboard/main.go" || { echo "no Switchboard checkout at $(SWITCHBOARD_DIR): set SWITCHBOARD_DIR"; exit 1; }
	@mkdir -p $(BINDIR)
	GOWORK=off go -C "$(SWITCHBOARD_DIR)" build -o $(SWITCHBOARD_BIN) ./cmd/switchboard

switchboard-dev-init: build-switchboard ## Dev loop: Switchboard's workspace, its API and configuration, and the seed for every team workspace (needs the hub)
	$(SWITCHBOARD_ENV) hack/dev/switchboard.sh init

run-switchboard: build-switchboard ## Run Switchboard with the kubeconfigs switchboard-dev-init wrote, on localhost:8096
	$(SWITCHBOARD_ENV) hack/dev/switchboard.sh run

# --- Metering (a platform service) ---
#
# Not an add-on and not in this repository: contrib-metering, from a checkout
# of its own, METERING_DIR. It counts what each Organization uses, holds the
# Plans that limit it and denies a write over a limit; with Stripe configured
# it also sells the plans. It gets a workspace through a SystemWorkspace;
# hack/dev/metering.sh does for the dev loop what a platform manager and an
# operator do for a cluster. Tilt runs the targets when it finds the checkout
# (Tiltfile, "Platform services").
#
# metering-dev-config comes first and needs no hub: it writes what embedded
# kcp reads at startup (the global admission webhook, the audit backend).
METERING_DIR ?= ../contrib-metering
METERING_BIN := $(abspath $(BINDIR))/metering
METERING_ENV = METERING_BIN=$(METERING_BIN) KCP_DATA_DIR=$(KCP_DATA_DIR)

.PHONY: build-metering metering-dev-config metering-dev-init run-metering metering-dev-stripe-listen
build-metering: ## Build contrib-metering from its own checkout (METERING_DIR)
	@test -f "$(METERING_DIR)/cmd/metering/main.go" || { echo "no contrib-metering checkout at $(METERING_DIR): set METERING_DIR"; exit 1; }
	@mkdir -p $(BINDIR)
	@# Its operator portal is embedded from portal/dist, which only its own
	@# `make portal` fills. The console has Management, Metering instead, so
	@# an empty one will do.
	@mkdir -p "$(METERING_DIR)/portal/dist" && { ls -A "$(METERING_DIR)/portal/dist" | grep -q . || touch "$(METERING_DIR)/portal/dist/.gitkeep"; }
	GOWORK=off go -C "$(METERING_DIR)" build -o $(METERING_BIN) ./cmd/metering

metering-dev-config: ## Dev loop: the admission and audit configuration embedded kcp starts with (run before the hub)
	KCP_DATA_DIR=$(KCP_DATA_DIR) hack/dev/metering.sh config

metering-dev-init: build-metering ## Dev loop: metering's workspace, its API, the development plans and what is counted (needs the hub)
	$(METERING_ENV) hack/dev/metering.sh init

run-metering: build-metering ## Run metering's controller, webhook and audit sink with the kubeconfig metering-dev-init wrote; its API is on localhost:8104
	$(METERING_ENV) hack/dev/metering.sh run

metering-dev-stripe-listen: ## Dev loop: forward the Stripe sandbox's events to the hub's webhook relay (needs the Stripe CLI and METERING_STRIPE_API_KEY; docs/billing.md)
	KCP_DATA_DIR=$(KCP_DATA_DIR) hack/dev/metering.sh stripe-listen

# --- The agents add-on ---
#
# Same shape as ai, one workspace, AGENTS_WORKSPACE. It requires ai and edges:
# their init runs first, and agents-init binds each of them in its workspace.
# Its turns and records are in the dev Postgres (make run-postgres). Webhooks
# and Channels are posted to AGENTS_PUBLIC_URL, the address of its public
# listener; for a chat service or GitHub to reach it, expose that port (a
# tunnel) and set AGENTS_PUBLIC_URL to the tunnel's address.
AGENTS_URL ?= https://localhost:8089
AGENTS_KUBECONFIG ?= $(KCP_DATA_DIR)/agents.kubeconfig
AGENTS_WORKSPACE := root:railgrid:system:addons:agents
AGENTS_PUBLIC_PORT ?= 8093
AGENTS_PUBLIC_BIND ?= 127.0.0.1
AGENTS_PUBLIC_URL ?= http://localhost:$(AGENTS_PUBLIC_PORT)
AGENTS_WORKSPACE_ROOT ?= $(abspath $(KCP_DATA_DIR))/apps-workspaces
AGENTS_BLOB_DIR ?= $(abspath $(KCP_DATA_DIR))/apps-blobs
AGENTS_PREVIEW_INSECURE ?= true
# The MCP App HTML an operator reviewed, by ToolConnection name and exact
# SHA-256, as JSON ({"reports":["<sha256>"]}); empty shows no app view.
AGENTS_MCP_APP_APPROVED_DIGESTS ?=

agents-init: build-agents ## Install the agents add-on into the add-on workspace of ADDON_KUBECONFIG and write the server's kubeconfig
	@test -n "$(ADDON_KUBECONFIG)" || { echo "set ADDON_KUBECONFIG to your kubeconfig for the add-on workspace"; exit 1; }
	KUBECONFIG=$(ADDON_KUBECONFIG) $(BINDIR)/railgrid-agents init --url=$(AGENTS_URL) --write-kubeconfig=$(AGENTS_KUBECONFIG)

agents-dev-init: build-agents ## Dev loop: install the agents core add-on as kcp's admin and bind it in the dev user's workspaces (needs the hub with Dex, and ai and edges bound)
	@umask 077; kubectl --kubeconfig=$(KCP_DATA_DIR)/admin.kubeconfig config view --minify --flatten --context=root \
		| sed 's|/clusters/root$$|/clusters/$(AGENTS_WORKSPACE)|' > $(KCP_DATA_DIR)/agents-admin.kubeconfig
	$(MAKE) agents-init ADDON_KUBECONFIG=$(KCP_DATA_DIR)/agents-admin.kubeconfig
	DEV_URL=$(DEV_URL) hack/dev/addon.sh bind agents

.PHONY: retire-apps-dev
retire-apps-dev: ## Dev loop: unbind the old standalone apps add-on from the dev user's workspaces that have no Projects (needs the hub with Dex)
	DEV_URL=$(DEV_URL) hack/dev/addon.sh retire-apps

run-agents: build-agents certs ## Run the agents add-on server with the kubeconfig agents-init wrote, on the dev Postgres
	$(call ADDON_SERVING,AGENTS) RAILGRID_PROVIDER_KUBECONFIG=$(AGENTS_KUBECONFIG) AGENTS_DATABASE_URL='$(POSTGRES_URL)' \
		AGENTS_PUBLIC_ADDR=$(AGENTS_PUBLIC_BIND):$(AGENTS_PUBLIC_PORT) AGENTS_PUBLIC_URL=$(AGENTS_PUBLIC_URL) \
		AGENTS_WORKSPACE_ROOT=$(AGENTS_WORKSPACE_ROOT) AGENTS_BLOB_DIR=$(AGENTS_BLOB_DIR) \
		RAILGRID_HUB_EXTERNAL_URL=$(API_URL) RAILGRID_ACTIONS_EXTERNAL_URL=$(API_URL) \
		RAILGRID_AGENTS_PREVIEW_INSECURE_SKIP_TLS_VERIFY=$(AGENTS_PREVIEW_INSECURE) \
		AGENTS_MCP_APP_APPROVED_DIGESTS='$(AGENTS_MCP_APP_APPROVED_DIGESTS)' \
		$(BINDIR)/railgrid-agents serve

# Tilt refuses to run local() under a kubectl context it does not recognize as
# a dev cluster, and the dev loop never uses the developer's own context: every
# command gets an explicit kubeconfig. So the kro kind cluster is created
# before Tilt starts and Tilt runs against it; kind-* contexts are trusted.
# TILT_ARGS passes Tiltfile options (see the Tiltfile header), e.g.
#   make tilt TILT_ARGS="--switchboard=../switchboard --addons=edges,code"
#   make tilt TILT_ARGS="--addons-repo=../providers"
TILT_ARGS ?=
DEV_URLS = DEV_URL=$(DEV_URL) API_URL=$(API_URL) PORTAL_DEV_URL=$(PORTAL_DEV_URL) \
	DEV_APPS_DOMAIN=$(DEV_APPS_DOMAIN) DEV_APPS_PORT=$(DEV_APPS_PORT) \
	KCP_DATA_DIR=$(KCP_DATA_DIR) DEV_KRO_KUBECONFIG=$(DEV_KRO_KUBECONFIG) hack/dev/urls.sh
.PHONY: tilt dev-urls
dev-urls: ## Dev loop: print the dev stack's addresses, sign-in and kubeconfigs
	@$(DEV_URLS)

tilt: ## Dev loop: create the kro kind cluster and start Tilt against it (TILT_ARGS="..." for Tiltfile options)
	hack/dev/kind.sh $(DEV_KRO_KIND_CLUSTER) $(DEV_KRO_KUBECONFIG)
	@$(DEV_URLS)
	KUBECONFIG="$(abspath $(DEV_KRO_KUBECONFIG)):$${KUBECONFIG:-$$HOME/.kube/config}" \
		tilt up --context kind-$(DEV_KRO_KIND_CLUSTER) -- $(TILT_ARGS)

.PHONY: dev-kro-up dev-kro-down dev-kro-apps
dev-kro-up: ## Dev loop: a kind cluster with upstream kro and a Gateway (Envoy) for the infrastructure add-on's Instances (kubeconfig: DEV_KRO_KUBECONFIG)
	hack/dev/kind.sh $(DEV_KRO_KIND_CLUSTER) $(DEV_KRO_KUBECONFIG)
	kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) apply --server-side \
		-f https://github.com/kubernetes-sigs/gateway-api/releases/download/$(GATEWAY_API_VERSION)/standard-install.yaml
	@# helm installs a chart's CRDs only the first time; apply them so a
	@# version bump upgrades them too.
	helm show crds $(KRO_CHART) --version $(KRO_CHART_VERSION) | sed -n '/^---$$/,$$p' | kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) apply --server-side -f -
	helm upgrade --install kro $(KRO_CHART) --version $(KRO_CHART_VERSION) \
		--set config.featureGates.CELOmitFunction=true \
		--kubeconfig=$(DEV_KRO_KUBECONFIG) --namespace $(KRO_NAMESPACE) --create-namespace --wait --timeout 5m
	hack/dev/gateway.sh $(DEV_KRO_KUBECONFIG) $(DEV_APPS_GATEWAY_NAMESPACE) $(DEV_APPS_GATEWAY) \
		$(DEV_APPS_DOMAIN) $(DEV_APPS_PORT) $(KCP_DATA_DIR)/apps-gateway-tls
	@# On Linux Docker Engine, kind nodes do not resolve host.docker.internal
	@# automatically (unlike Docker Desktop). Define it in CoreDNS using the
	@# kind bridge gateway IP when missing so both the console alias and
	@# INFRASTRUCTURE_ACCESS_HUB_URL reach the host.
	hack/dev/coredns.sh $(DEV_KRO_KUBECONFIG) --host-gateway $(DEV_KRO_KIND_CLUSTER)
	@# Public DNS answers the console's name with loopback; inside the
	@# cluster it is the host's, where an app calls its project's actions.
	hack/dev/coredns.sh $(DEV_KRO_KUBECONFIG) --alias $(word 1,$(subst :, ,$(patsubst https://%,%,$(API_URL)))) host.docker.internal

# The Gateway's Service on localhost, for as long as it runs: an app is at
# https://<host>.$(DEV_APPS_DOMAIN):$(DEV_APPS_PORT) (self-signed). The forward
# is restarted when it drops, as it does when the Envoy pod is replaced.
DEV_APPS_BIND_ADDRESS ?= 127.0.0.1
dev-kro-apps: ## Dev loop: forward the kro cluster's Gateway to localhost:DEV_APPS_PORT
	@while true; do \
		svc=$$(kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) -n $(DEV_APPS_GATEWAY_NAMESPACE) get svc \
			-l gateway.envoyproxy.io/owning-gateway-name=$(DEV_APPS_GATEWAY) -o jsonpath='{.items[0].metadata.name}' 2>/dev/null); \
		if [ -n "$$svc" ]; then \
			kubectl --kubeconfig=$(DEV_KRO_KUBECONFIG) -n $(DEV_APPS_GATEWAY_NAMESPACE) \
				port-forward --address $(DEV_APPS_BIND_ADDRESS) svc/$$svc $(DEV_APPS_PORT):$(DEV_APPS_PORT); \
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
	$(BINDIR)/railgrid login --server=$(API_URL) --insecure-skip-tls-verify $(if $(TOKEN),--token=$(TOKEN))

build-agent: ## Build the edge agent (what runs on an edge and dials the edges add-on)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-agent ./pkg/addons/edges/cmd/agent/

build-agent-windows: ## Cross-compile the edge agent for Windows (amd64)
	GOOS=windows GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINDIR)/railgrid-agent-windows-amd64.exe ./pkg/addons/edges/cmd/agent/

# --- Dev edges ---
#
# Edges to try the add-on with, each connected by a real agent running on
# this machine. EDGE picks one:
#
#   kubernetes   a kind cluster (DEV_EDGE_KIND_CLUSTER), served with its admin
#                kubeconfig
#   server       an sshd in a container (DEV_EDGE_SSHD), reached on
#                DEV_EDGE_SSH_PORT as railgrid / password
#   macos        this Mac itself: its coding harnesses, and a shell when its
#                Remote Login is on (the agent runs as you, macOS only)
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
dev-edge-create: ## Dev loop: create the EDGE (kubernetes, server or macos) as the dev user and write what its agent needs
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
else ifeq ($(EDGE),macos)
	@test "$$(uname -s)" = Darwin || { echo "EDGE=macos runs the agent on this machine, which is not a Mac"; exit 1; }
	$(DEV_AGENT)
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
