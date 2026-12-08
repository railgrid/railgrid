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

# export-addon-scaffold.sh writes the add-on scaffold: a standalone Go project
# a new add-on starts from, made of the quickstart add-on or one of its
# flavours.
#
#   hack/export-addon-scaffold.sh <out-dir> [--flavour <f>] [--version <v>] [--module <path>] [--local <dir>]
#
#   --flavour  which add-on the scaffold is made of. Default: base.
#                base      pkg/addons/quickstart: a kind, a reconciler, a verb,
#                          MCP tools and pages
#                database  pkg/addons/quickstart-database: that, with a
#                          Postgres database (sdk/database)
#                backend   pkg/addons/quickstart-backend: kinds, a reconciler
#                          that works with a database, backend endpoints the
#                          pages call, MCP tools and pages
#   --version  the github.com/railgrid/railgrid version the scaffold requires:
#              a tag (v0.4.0) or a commit. Default: this checkout's HEAD.
#   --module   the scaffold's module path. Default: github.com/railgrid/scaffold-addon.
#   --local    require railgrid from this checkout instead (a replace to <dir>).
#              For verification only (hack/verify-addon-scaffold.sh); an export
#              made with it must never be published.
#
# The source of truth stays in this repository: pkg/addons/quickstart and its
# flavours (built and covered by e2e here) and the templates under
# hack/addon-scaffold/. The
# scaffold repository is this script's output, pushed by
# .github/workflows/publish-addon-scaffold.yaml on a release tag. Nobody edits
# it by hand.
#
# What the export is:
#   - every file of the flavour's add-on as it is when this runs, with its
#     import paths moved onto the scaffold's module. The API group is left as
#     it is: renaming it is the first thing an add-on made from the scaffold
#     does (AGENTS.md says how).
#   - its portal/ (the micro-frontend), as hack/compose-addon-portal.sh
#     writes it: a flavour's pages on the base's frame, with a copy of what
#     they import of the console's own source (@portal/...) at the same paths
#     under portal/src/. A standalone repository has no console to import
#     from; the copy is vendored, and replaced by the next export, never
#     edited. It comes without node_modules and without a build: portal/dist
#     holds only .gitkeep, so `go build` works in a fresh clone and the binary
#     serves no pages until `make portal` builds them.
#   - a go.mod requiring railgrid at --version, carrying every replace
#     directive of this repository's go.mod (the kcp forks): replace
#     directives of a dependency do not apply to the module that requires it.
#   - the templates in hack/addon-scaffold/, with {{PLACEHOLDERS}} filled in
#     from this repository (Go version, controller-gen version, ...). A
#     flavour's templates are layered on the base's: hack/addon-scaffold/
#     flavours/<layer>/ for each layer of the flavour (database: database;
#     backend: database, then backend), where a file replaces the one of the
#     same path and a file <path>.append is appended to it. A line
#     {{PART:<name>}} is replaced by hack/addon-scaffold/parts/<name>.md: the
#     text the flavours' AGENTS.md share.
#
# Needs: go (network access to the module proxy unless everything is in the
# module cache), git, perl. Building the exported portal needs node and npm.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TEMPLATES="${REPO_ROOT}/hack/addon-scaffold"
RAILGRID_MODULE="github.com/railgrid/railgrid"

usage() {
    echo "usage: $0 <out-dir> [--flavour <base|database|backend>] [--version <tag or commit>] [--module <module path>] [--local <railgrid checkout>]" >&2
    exit 2
}

OUT=""
FLAVOUR="base"
VERSION=""
MODULE="github.com/railgrid/scaffold-addon"
LOCAL=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --flavour) FLAVOUR="${2:?--flavour needs a value}"; shift 2 ;;
        --version) VERSION="${2:?--version needs a value}"; shift 2 ;;
        --module) MODULE="${2:?--module needs a value}"; shift 2 ;;
        --local) LOCAL="${2:?--local needs a value}"; shift 2 ;;
        -h|--help) usage ;;
        -*) echo "unknown flag $1" >&2; usage ;;
        *) [[ -z "${OUT}" ]] || usage; OUT="$1"; shift ;;
    esac
done
[[ -n "${OUT}" ]] || usage
# The add-on a flavour is made of, and the template layers on the base's.
case "${FLAVOUR}" in
    base) SOURCE_NAME="quickstart"; LAYERS=() ;;
    database) SOURCE_NAME="quickstart-database"; LAYERS=(database) ;;
    backend) SOURCE_NAME="quickstart-backend"; LAYERS=(database backend) ;;
    *) echo "unknown flavour ${FLAVOUR}: base, database or backend" >&2; usage ;;
esac
SOURCE="${REPO_ROOT}/pkg/addons/${SOURCE_NAME}"
SOURCE_IMPORT="github.com/railgrid/railgrid/pkg/addons/${SOURCE_NAME}"
if [[ -n "${LOCAL}" ]]; then
    LOCAL=$(cd "${LOCAL}" && pwd)
elif [[ -z "${VERSION}" ]]; then
    VERSION=$(git -C "${REPO_ROOT}" rev-parse HEAD)
fi

if [[ -e "${OUT}" ]] && [[ -n "$(ls -A "${OUT}")" ]]; then
    echo "${OUT} is not empty; the export writes a whole project and replaces nothing" >&2
    exit 1
fi
mkdir -p "${OUT}"
OUT=$(cd "${OUT}" && pwd)

# What the templates are filled in with, read from this repository so that
# nothing is copied by hand.
GO_VERSION=$(go mod edit -json "${REPO_ROOT}/go.mod" | sed -n 's/^[[:space:]]*"Go": "\(.*\)",*$/\1/p')
GO_IMAGE_VERSION=$(echo "${GO_VERSION}" | cut -d. -f1,2)
CONTROLLER_GEN_VERSION=$(sed -n 's/^CONTROLLER_GEN_VER[[:space:]]*:=[[:space:]]*\(.*\)$/\1/p' "${REPO_ROOT}/Makefile")
SOURCE_COMMIT=$(git -C "${REPO_ROOT}" rev-parse HEAD)
[[ -n "${GO_VERSION}" ]] || { echo "no go version in ${REPO_ROOT}/go.mod" >&2; exit 1; }
[[ -n "${CONTROLLER_GEN_VERSION}" ]] || { echo "no CONTROLLER_GEN_VER in ${REPO_ROOT}/Makefile" >&2; exit 1; }
RAILGRID_VERSION_TEXT="${VERSION:-local checkout}"

# 1. The add-on: whatever its directory holds now, but its pages, which are
#    composed below. Build output and a portal's dependencies are not source.
tar -C "${SOURCE}" \
    --exclude='./node_modules' --exclude='*/node_modules' --exclude='./bin' \
    --exclude='./portal' \
    -cf - . | tar -C "${OUT}" -xf -
"${REPO_ROOT}/hack/compose-addon-portal.sh" "${FLAVOUR}" "${OUT}/portal"

# Its imports of itself move onto the scaffold's module; its imports of the
# SDK and of railgrid's APIs stay, served by the required railgrid module.
while IFS= read -r -d '' file; do
    SOURCE_IMPORT="${SOURCE_IMPORT}" MODULE="${MODULE}" \
        perl -pi -e 's{\Q$ENV{SOURCE_IMPORT}\E(?=["/])}{$ENV{MODULE}}g' "${file}"
done < <(find "${OUT}" -type f -name '*.go' -print0)
if grep -rn --include='*.go' "${SOURCE_IMPORT}" "${OUT}" >/dev/null; then
    echo "import paths of ${SOURCE_IMPORT} are left after the rewrite:" >&2
    grep -rn --include='*.go' "${SOURCE_IMPORT}" "${OUT}" >&2
    exit 1
fi

# 2. The project's files, from the templates: the base's, then each layer of
#    the flavour on top. Dotfiles are kept without their dot in
#    hack/addon-scaffold/ (gitignore, dockerignore, github/) so that they do
#    not act on this repository.
STAGE=$(mktemp -d "${TMPDIR:-/tmp}/addon-templates.XXXXXX")
trap 'rm -rf "${STAGE:?}"' EXIT
tar -C "${TEMPLATES}" --exclude='./flavours' --exclude='./parts' -cf - . | tar -C "${STAGE}" -xf -
for layer in ${LAYERS[@]+"${LAYERS[@]}"}; do
    [[ -d "${TEMPLATES}/flavours/${layer}" ]] || { echo "no templates for the layer ${layer}" >&2; exit 1; }
    while IFS= read -r -d '' template; do
        rel="${template#"${TEMPLATES}/flavours/${layer}"/}"
        mkdir -p "$(dirname "${STAGE}/${rel}")"
        case "${rel}" in
            *.append) cat "${template}" >>"${STAGE}/${rel%.append}" ;;
            *) cp "${template}" "${STAGE}/${rel}" ;;
        esac
    done < <(find "${TEMPLATES}/flavours/${layer}" -type f -print0)
done
fill() {
    PARTS="${TEMPLATES}/parts" perl -pe '
        if (/^\{\{PART:([a-z0-9-]+)\}\}$/) {
            my $part = "$ENV{PARTS}/$1.md";
            open(my $fh, "<", $part) or die "export: no part $1 ($part)\n";
            local $/;
            $_ = <$fh>;
            close($fh);
        }
    ' "$1" | sed -e "s|{{MODULE}}|${MODULE}|g" \
        -e "s|{{GO_VERSION}}|${GO_VERSION}|g" \
        -e "s|{{GO_IMAGE_VERSION}}|${GO_IMAGE_VERSION}|g" \
        -e "s|{{CONTROLLER_GEN_VERSION}}|${CONTROLLER_GEN_VERSION}|g" \
        -e "s|{{RAILGRID_VERSION}}|${RAILGRID_VERSION_TEXT}|g" \
        -e "s|{{SOURCE_COMMIT}}|${SOURCE_COMMIT}|g" \
        -e "s|{{FLAVOUR}}|${FLAVOUR}|g" \
        >"$2"
}
while IFS= read -r -d '' template; do
    rel="${template#"${STAGE}"/}"
    case "${rel}" in
        gitignore) dest=".gitignore" ;;
        dockerignore) dest=".dockerignore" ;;
        github/*) dest=".${rel}" ;;
        *) dest="${rel}" ;;
    esac
    mkdir -p "$(dirname "${OUT}/${dest}")"
    fill "${template}" "${OUT}/${dest}"
done < <(find "${STAGE}" -type f -print0)
if grep -rnE '\{\{([A-Z_]*|PART:[^}]*)\}\}' "${OUT}" --exclude='*.go' >/dev/null; then
    echo "unfilled placeholders in the export:" >&2
    grep -rnE '\{\{([A-Z_]*|PART:[^}]*)\}\}' "${OUT}" --exclude='*.go' >&2
    exit 1
fi
cp "${REPO_ROOT}/LICENSE" "${OUT}/LICENSE"

# 3. go.mod: the module, railgrid, and the replace directives of this
#    repository's go.mod, taken from it as they are. A replace to a local
#    path cannot be carried into another repository, so it stops the export.
(
    cd "${OUT}"
    export GOWORK=off GOFLAGS=-mod=mod

    replaces=$(awk '
        /^replace[[:space:]]*\($/ { block = 1; next }
        block && /^\)/ { block = 0; next }
        block { sub(/\/\/.*/, ""); if ($0 ~ /=>/) print; next }
        /^replace[[:space:]]/ { sub(/^replace[[:space:]]+/, ""); sub(/\/\/.*/, ""); print }
    ' "${REPO_ROOT}/go.mod")
    {
        echo "module ${MODULE}"
        echo
        echo "go ${GO_VERSION}"
        echo
        echo "// The replace directives of github.com/railgrid/railgrid's go.mod, copied"
        echo "// by hack/export-addon-scaffold.sh: railgrid builds on forks of kcp and"
        echo "// Kubernetes, and a dependency's replaces do not apply here."
        echo "replace ("
        while read -r line; do
            [[ -n "${line}" ]] || continue
            read -r new_path _ <<<"${line#*=>}"
            case "${new_path}" in
                .*|/*)
                    echo "${REPO_ROOT}/go.mod replaces with the local path ${new_path}: a scaffold cannot carry that" >&2
                    exit 1
                    ;;
            esac
            echo "	$(echo "${line}" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
        done <<<"${replaces}"
        echo ")"
    } >go.mod
    go mod edit -fmt

    if [[ -n "${LOCAL}" ]]; then
        go mod edit -require="${RAILGRID_MODULE}@v0.0.0-00010101000000-000000000000" \
            -replace="${RAILGRID_MODULE}=${LOCAL}"
    else
        go get "${RAILGRID_MODULE}@${VERSION}"
    fi
    go mod tidy
    gofmt -w .
)

echo "Exported the add-on scaffold, flavour ${FLAVOUR} (${MODULE}, railgrid ${RAILGRID_VERSION_TEXT}) to ${OUT}"
