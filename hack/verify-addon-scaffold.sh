#!/usr/bin/env bash

# Copyright 2026 The Railgrid Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# verify-addon-scaffold.sh keeps the add-on scaffold from rotting: it exports
# every flavour of the scaffold (base, database, backend) against this
# checkout (railgrid replaced by a local path, so the SDK under test is the one
# in this tree) and checks, inside each export, that
#
#   go build ./... and go vet ./... pass in the fresh export, before its
#   pages are built (portal/dist holds only .gitkeep, as in a fresh clone),
#   make test passes: the pages' unit tests (npm ci, vitest) and go test,
#   make build passes: the pages' typecheck and build, then the binary, which
#   embeds portal/dist/main.js,
#   make generate (controller-gen, installed by the scaffold's own Makefile)
#   changes nothing: the generated code shipped is what the types generate,
#   AGENTS.md fits the 32 KiB a project assistant reads of it.
#
# A flavour with a database runs its database tests when
# RAILGRID_TEST_POSTGRES_URL names a Postgres (`make run-postgres`); without
# one they are skipped, and this says so.
#
# Needs node and npm besides go.
#
# FLAVOURS="base database" verifies only those. KEEP=1 leaves the exports in
# place and prints where they are.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
export GOWORK=off
# Railgrid loads at most this much of a project's AGENTS.md.
AGENTS_MAX_BYTES=32768

WORK=$(mktemp -d "${TMPDIR:-/tmp}/addon-scaffold.XXXXXX")
cleanup() {
    if [[ "${KEEP:-}" == "1" ]]; then
        echo "The exports are kept in ${WORK}"
    else
        rm -rf "${WORK}"
    fi
}
trap cleanup EXIT

verify() {
    local flavour="$1"
    local scaffold="${WORK}/${flavour}"
    echo "=== flavour ${flavour}"
    "${REPO_ROOT}/hack/export-addon-scaffold.sh" "${scaffold}" --flavour "${flavour}" --local "${REPO_ROOT}"
    cd "${scaffold}"
    if [[ "$(ls -A portal/dist)" != ".gitkeep" ]]; then
        echo "the export's portal/dist holds more than .gitkeep: $(ls -A portal/dist)" >&2
        exit 1
    fi
    perl -MJSON::PP=decode_json -e '
        use strict;
        use warnings;
        my ($flavour) = @ARGV;
        sub read_json {
            open(my $fh, "<", $_[0]) or die "$_[0]: $!\n";
            local $/;
            my $data = decode_json(<$fh>);
            close($fh);
            return $data;
        }
        my $pkg = read_json("portal/package.json");
        my $lock = read_json("portal/package-lock.json");
        my $want = $pkg->{name} // "";
        die "portal/package.json has empty name\n" if $want eq "";
        die "portal/package-lock.json name (" . ($lock->{name} // "") . ") != portal/package.json name ($want)\n"
            if ($lock->{name} // "") ne $want;
        if (ref $lock->{packages} eq "HASH" && ref $lock->{packages}{""} eq "HASH" && exists $lock->{packages}{""}{name}) {
            die "portal/package-lock.json packages[\"\"].name (" . ($lock->{packages}{""}{name} // "") . ") != portal/package.json name ($want)\n"
                if ($lock->{packages}{""}{name} // "") ne $want;
        }
        if ($flavour ne "base" && $want eq "railgrid-addon-quickstart-portal") {
            die "$flavour flavour portal retained railgrid-addon-quickstart-portal\n";
        }
    ' "${flavour}"
    local agents
    agents=$(wc -c <AGENTS.md)
    if (( agents > AGENTS_MAX_BYTES )); then
        echo "${flavour}: AGENTS.md is ${agents} bytes; an assistant reads ${AGENTS_MAX_BYTES} of it" >&2
        exit 1
    fi
    echo "== go build ./... (pages not built yet)"
    go build ./...
    echo "== go vet ./..."
    go vet ./...
    if [[ -d migrations && -z "${RAILGRID_TEST_POSTGRES_URL:-}" ]]; then
        echo "== RAILGRID_TEST_POSTGRES_URL is not set: the ${flavour} flavour's database tests are skipped"
    fi
    echo "== make test"
    make test
    echo "== make build"
    make build
    if [[ ! -s portal/dist/main.js ]] || ! grep -q "railgrid-addon-" bin/addon; then
        echo "make build did not embed the pages (portal/dist/main.js) into bin/addon" >&2
        exit 1
    fi

    echo "== make generate (no diff)"
    # bin/ holds the tools and binaries the Makefile installs and builds;
    # portal/node_modules and portal/dist are the pages' dependencies and build.
    mkdir -p "${WORK}/${flavour}-before"
    tar -C "${scaffold}" --exclude=./bin --exclude=./portal/node_modules --exclude=./portal/dist -cf - . | tar -C "${WORK}/${flavour}-before" -xf -
    make generate
    if ! diff -r -x bin -x node_modules -x dist "${WORK}/${flavour}-before" "${scaffold}"; then
        echo "make generate in the exported ${flavour} scaffold changed the files above: regenerate its add-on (make codegen) or fix the scaffold's Makefile" >&2
        exit 1
    fi
    # The pages' dependencies and the binary are large; the next flavour
    # installs its own.
    rm -rf "${scaffold:?}/portal/node_modules" "${scaffold:?}/bin"
    echo "The ${flavour} scaffold builds, vets, tests (its pages too), builds its pages and regenerates without a diff."
}

for flavour in ${FLAVOURS:-base database backend}; do
    (verify "${flavour}")
done
echo "Every flavour of the add-on scaffold verified: ${FLAVOURS:-base database backend}."
