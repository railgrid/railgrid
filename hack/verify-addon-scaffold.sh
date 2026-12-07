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
# the scaffold against this checkout (railgrid replaced by a local path, so the
# SDK under test is the one in this tree) and checks, inside the export, that
#
#   go build ./... and go vet ./... pass,
#   make test passes,
#   make generate (controller-gen, installed by the scaffold's own Makefile)
#   changes nothing: the generated code shipped is what the types generate.
#
# KEEP=1 leaves the export in place and prints where it is.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
export GOWORK=off

WORK=$(mktemp -d "${TMPDIR:-/tmp}/addon-scaffold.XXXXXX")
cleanup() {
    if [[ "${KEEP:-}" == "1" ]]; then
        echo "The export is kept in ${WORK}/scaffold"
    else
        rm -rf "${WORK}"
    fi
}
trap cleanup EXIT

SCAFFOLD="${WORK}/scaffold"
"${REPO_ROOT}/hack/export-addon-scaffold.sh" "${SCAFFOLD}" --local "${REPO_ROOT}"

cd "${SCAFFOLD}"
echo "== go build ./..."
go build ./...
echo "== go vet ./..."
go vet ./...
echo "== make test"
make test

echo "== make generate (no diff)"
cp -R "${SCAFFOLD}" "${WORK}/before"
make generate
# bin/ holds the tools and binaries the Makefile installs and builds.
if ! diff -r -x bin "${WORK}/before" "${SCAFFOLD}"; then
    echo "make generate in the exported scaffold changed the files above: regenerate pkg/addons/quickstart (make codegen) or fix the scaffold's Makefile" >&2
    exit 1
fi
echo "The add-on scaffold builds, vets, tests and regenerates without a diff."
