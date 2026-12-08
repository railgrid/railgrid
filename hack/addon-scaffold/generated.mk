# The `generated` target of a railgrid add-on (see AGENTS.md, "Generate").
# Included by the Makefile; it uses its CONTROLLER_GEN, BINDIR and generate.
# The same file is the build-addon skill's resource generated.mk, for a
# project whose Makefile does not include it yet: save it beside the Makefile
# and add the line `include generated.mk`.

.PHONY: generated

# generated writes nothing here: it generates into a copy of the project and
# prints every generated file that differs, each after a line
# "=== FILE <path>", and "=== DELETE <path>" for a generated file the types no
# longer make. It is `make generate` for where a command must not write the
# source (an App Studio sandbox, whose files are the project's working copy):
# write each printed file as it is, delete each deleted one.
generated: $(CONTROLLER_GEN) ## Print what `make generate` would change, writing nothing
	@set -e; tmp="$$(mktemp -d)"; trap 'rm -r -f -- "$$tmp"' EXIT; \
	tar --exclude=./$(BINDIR) --exclude=./.git --exclude=./portal/node_modules --exclude=./portal/dist -cf - . | tar -C "$$tmp" -xf -; \
	$(MAKE) -s -C "$$tmp" generate CONTROLLER_GEN="$(abspath $(CONTROLLER_GEN))" >/dev/null; \
	for f in $$(cd "$$tmp" && find apis crds -type f \( -name 'zz_generated*.go' -o -name '*.yaml' \) | sort); do \
		cmp -s "$$tmp/$$f" "$$f" || { echo "=== FILE $$f"; cat "$$tmp/$$f"; }; \
	done; \
	for f in $$(find apis crds -type f \( -name 'zz_generated*.go' -o -name '*.yaml' \) 2>/dev/null | sort); do \
		[ -e "$$tmp/$$f" ] || echo "=== DELETE $$f"; \
	done; \
	echo "=== END"
