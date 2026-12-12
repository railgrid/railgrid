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

# addon-dev-scaffold.sh handles the scaffolds the add-on sandbox's image
# (deploy/Dockerfile.addon-dev) warms its Go and npm caches on. The caches
# are hit only by a project whose go.mod, go.sum and portal/package-lock.json
# are the ones the image was warmed with, and a new add-on project is the
# scaffold its Template pins (spec.development.scaffold). One image serves
# the three add-on Templates, so it is warmed on the three scaffolds they
# pin, one directory per flavour under <dir>:
#
#   base      Template addon
#   database  Template addon-database
#   backend   Template addon-backend
#
# A Template's spec.development.scaffold.ref is the token
# ${railgrid.scaffold.<flavour>} (pkg/addons/infrastructure/utils/catalog/
# scaffold.go): a release resolves it to the flavour's tag of its own
# version and warms its image on its own exports (release.yaml); every other
# build, this dev loop included, resolves it to the flavour's branch of the
# scaffold repository, the newest release's export, which is what this script
# fetches.
#
#   hack/addon-dev-scaffold.sh pins
#       Prints, per flavour, the repository and ref its Template pins, the
#       token resolved as a build that is not a release resolves it.
#   hack/addon-dev-scaffold.sh fetch <dir>
#       Writes each pinned scaffold to <dir>/<flavour>, without .git. Does
#       nothing for a flavour whose directory already holds the commit its
#       ref is at.
#   hack/addon-dev-scaffold.sh tag <dir>
#       Prints a digest of what the image is built from: its Dockerfile, the
#       Go base image it resolves to locally, and every flavour's lock files.
#       The dev loop's image tag; a change to any of them is a new tag.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TEMPLATES="${REPO_ROOT}/pkg/addons/infrastructure/assets/templates"
DOCKERFILE="${REPO_ROOT}/deploy/Dockerfile.addon-dev"
FLAVOURS=(base database backend)
# What decides whether a project's build hits the warmed caches, besides the
# toolchain: the module graph and the pages' dependencies.
LOCK_FILES=(go.mod go.sum portal/package-lock.json)

usage() {
    sed -n 's/^#   //p' "${BASH_SOURCE[0]}" >&2
    exit 2
}

template_of() {
    case "$1" in
        base) echo "${TEMPLATES}/addon.yaml" ;;
        *) echo "${TEMPLATES}/addon-$1.yaml" ;;
    esac
}

# pin reads spec.development.scaffold of a flavour's Template: the first
# repository: and ref: after its scaffold: key, a ${railgrid.scaffold.<flavour>}
# token resolved to the flavour's branch (main for base).
pin() {
    awk '
        /^[[:space:]]*scaffold:[[:space:]]*$/ { in_scaffold = 1; next }
        in_scaffold && /^[[:space:]]*repository:/ { sub(/^[[:space:]]*repository:[[:space:]]*/, ""); repository = $0 }
        in_scaffold && /^[[:space:]]*ref:/ { sub(/^[[:space:]]*ref:[[:space:]]*/, ""); ref = $0 }
        repository != "" && ref != "" {
            if (match(ref, /^\$\{railgrid\.scaffold\.[^}]+\}$/)) {
                ref = substr(ref, 21, length(ref) - 21)
                if (ref == "base") ref = "main"
            }
            print repository, ref; exit
        }
    ' "$(template_of "$1")"
}

read_pin() {
    read -r REPOSITORY REF < <(pin "$1")
    if [[ -z "${REPOSITORY:-}" || -z "${REF:-}" ]]; then
        echo "no spec.development.scaffold repository and ref in $(template_of "$1")" >&2
        exit 1
    fi
}

pins() {
    local flavour
    for flavour in "${FLAVOURS[@]}"; do
        read_pin "${flavour}"
        echo "${flavour} ${REPOSITORY} ${REF}"
    done
}

# fetch_one writes a flavour's pinned scaffold to <dir>. What <dir> holds,
# the ref and the commit it was at, is recorded beside it, so that <dir> is
# the scaffold and nothing else; a branch that has moved on is fetched again.
fetch_one() {
    local flavour="$1" dir="${2%/}" commit pin
    read_pin "${flavour}"
    commit=$(git ls-remote "${REPOSITORY}" "refs/heads/${REF}" "refs/tags/${REF}^{}" "refs/tags/${REF}" | head -n1 | cut -f1)
    if [[ -z "${commit}" ]]; then
        echo "${REPOSITORY} has no branch or tag ${REF}, which $(template_of "${flavour}" | sed "s|^${REPO_ROOT}/||") pins" >&2
        exit 1
    fi
    pin="${REPOSITORY} ${REF} ${commit}"
    if [[ -f "${dir}.pin" ]] && [[ "$(cat "${dir}.pin")" == "${pin}" ]]; then
        return
    fi
    if [[ -e "${dir}" ]]; then
        if [[ ! -f "${dir}.pin" ]]; then
            echo "${dir} holds something other than ${REPOSITORY} at ${REF}; remove it first" >&2
            exit 1
        fi
        # An earlier pin's scaffold, fetched here: replaced by the current one.
        rm -rf "${dir:?}" "${dir}.pin"
    fi
    mkdir -p "${dir}"
    git clone --quiet --depth 1 --branch "${REF}" -c advice.detachedHead=false "${REPOSITORY}" "${dir}"
    rm -rf "${dir:?}/.git"
    echo "${pin}" >"${dir}.pin"
}

fetch() {
    local dir="${1%/}" flavour
    for flavour in "${FLAVOURS[@]}"; do
        fetch_one "${flavour}" "${dir}/${flavour}"
    done
}

tag() {
    local dir="${1%/}" go_image go_image_id flavour file
    fetch "${dir}"
    go_image=$(sed -n 's/^ARG GO_IMAGE=//p' "${DOCKERFILE}")
    if ! go_image_id=$(docker image inspect --format '{{.Id}}' "${go_image}" 2>/dev/null); then
        docker pull --quiet "${go_image}" >/dev/null
        go_image_id=$(docker image inspect --format '{{.Id}}' "${go_image}")
    fi
    {
        cat "${DOCKERFILE}"
        echo "${go_image_id}"
        for flavour in "${FLAVOURS[@]}"; do
            for file in "${LOCK_FILES[@]}"; do cat "${dir}/${flavour}/${file}"; done
        done
    } | { sha256sum 2>/dev/null || shasum -a 256; } | cut -c1-12
}

[[ $# -ge 1 ]] || usage
command="$1"
shift
case "${command}" in
    pins) [[ $# -eq 0 ]] || usage; pins ;;
    fetch) [[ $# -eq 1 ]] || usage; fetch "$1" ;;
    tag) [[ $# -eq 1 ]] || usage; tag "$1" ;;
    *) usage ;;
esac
