# A railgrid add-on. `make help` lists the targets.
#
# Generated from the quickstart add-on of github.com/railgrid/railgrid
# ({{RAILGRID_VERSION}}, commit {{SOURCE_COMMIT}}).

SHELL := /bin/bash
.DEFAULT_GOAL := build

BINARY ?= addon
BINDIR ?= bin
IMAGE ?= ghcr.io/example/addon:dev

# controller-gen writes the deepcopy methods and the CRDs. Pinned, and
# installed into $(BINDIR) on first use: never a global install.
CONTROLLER_GEN_VERSION ?= {{CONTROLLER_GEN_VERSION}}
# := and not ?=: a CONTROLLER_GEN in the environment is some other project's.
CONTROLLER_GEN := $(BINDIR)/controller-gen-$(CONTROLLER_GEN_VERSION)

.PHONY: build portal portal-test generate generated verify-generate test vet image run help

build: portal ## Build the add-on binary into bin/, its pages (portal/dist) embedded
	CGO_ENABLED=0 go build -trimpath -o $(BINDIR)/$(BINARY) .

# The pages: portal/ builds to portal/dist/main.js, which the binary embeds.
# `go build` alone embeds whatever portal/dist holds (only .gitkeep in a fresh
# clone: the add-on then has no pages).
portal/node_modules: portal/package.json portal/package-lock.json
	cd portal && npm ci --no-audit --no-fund
	@touch $@

portal: portal/node_modules ## Typecheck and build the pages into portal/dist/main.js
	cd portal && npm run build

portal-test: portal/node_modules ## Run the pages' unit tests
	cd portal && npm test

generate: $(CONTROLLER_GEN) ## Regenerate apis/*/zz_generated.deepcopy.go and crds/ from the Go types
	$(CONTROLLER_GEN) object paths=./apis/...
	rm -rf crds
	$(CONTROLLER_GEN) crd paths=./apis/... output:crd:artifacts:config=crds

# generated: `make generate` for where the source must not be written (an
# App Studio sandbox). In a file of its own, so a project made from an
# earlier scaffold can take it as it is.
include generated.mk

verify-generate: generate ## Fail if `make generate` changed anything (needs git)
	git diff --exit-code -- apis crds
	@test -z "$$(git status --porcelain -- apis crds)" || { git status --porcelain -- apis crds; exit 1; }

test: portal-test ## Run the unit tests, the pages' too
	go test ./...

vet: ## Run go vet
	go vet ./...

image: ## Build the container image ($(IMAGE))
	docker build -t $(IMAGE) .

run: build ## Install and serve against the add-on workspace in RAILGRID_ADDON_KUBECONFIG, reachable at RAILGRID_ADDON_URL
	$(BINDIR)/$(BINARY) run

$(CONTROLLER_GEN):
	@mkdir -p $(BINDIR)
	GOBIN=$(abspath $(BINDIR)) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
	mv $(BINDIR)/controller-gen $@

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'
