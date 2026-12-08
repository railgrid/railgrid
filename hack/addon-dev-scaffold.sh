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
#   hack/addon-dev-scaffold.sh pins
#       Prints, per flavour, the repository and ref its Template pins.
#   hack/addon-dev-scaffold.sh fetch <dir>
#       Writes each pinned scaffold to <dir>/<flavour>, without .git. Does
#       nothing for a flavour whose directory already holds its pin: a pinned
#       ref is a published tag, which the scaffold repository never moves.
#   hack/addon-dev-scaffold.sh tag <dir>
#       Prints a digest of what the image is built from: its Dockerfile, the
#       Go base image it resolves to locally, and every flavour's lock files.
#       The dev loop's image tag; a change to any of them is a new tag.
#   hack/addon-dev-scaffold.sh verify <dir> [<release tag>]
#       Fails when a flavour's scaffold in <dir> (what the image is to be
#       warmed on, such as a release's own exports) and the scaffold its
#       Template pins disagree in their lock files: the image would then warm
#       caches no new project of that Template uses. A Template that pins the
#       release's own tag for its flavour (<tag> for base, <flavour>-<tag> for
#       the others) agrees by construction, the pinned scaffold being
#       published from that same export, so for it nothing is fetched.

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
# repository: and ref: after its scaffold: key.
pin() {
    awk '
        /^[[:space:]]*scaffold:[[:space:]]*$/ { in_scaffold = 1; next }
        in_scaffold && /^[[:space:]]*repository:/ { sub(/^[[:space:]]*repository:[[:space:]]*/, ""); repository = $0 }
        in_scaffold && /^[[:space:]]*ref:/ { sub(/^[[:space:]]*ref:[[:space:]]*/, ""); ref = $0 }
        repository != "" && ref != "" { print repository, ref; exit }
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

# fetch_one writes a flavour's pinned scaffold to <dir>. What <dir> holds is
# recorded beside it, so that <dir> is the scaffold and nothing else.
fetch_one() {
    local flavour="$1" dir="${2%/}"
    read_pin "${flavour}"
    if [[ -f "${dir}.pin" ]] && [[ "$(cat "${dir}.pin")" == "${REPOSITORY} ${REF}" ]]; then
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
    echo "${REPOSITORY} ${REF}" >"${dir}.pin"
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

verify() {
    local dir="${1%/}" release_tag="${2:-}" pinned flavour file release_ref failed=0 differs
    pinned=$(mktemp -d "${TMPDIR:-/tmp}/addon-dev-scaffold.XXXXXX")
    # shellcheck disable=SC2064
    trap "rm -rf '${pinned}'" EXIT
    for flavour in "${FLAVOURS[@]}"; do
        read_pin "${flavour}"
        if [[ ! -d "${dir}/${flavour}" ]]; then
            echo "no ${flavour} scaffold in ${dir}" >&2
            exit 1
        fi
        release_ref="${release_tag}"
        [[ "${flavour}" == base ]] || release_ref="${flavour}-${release_tag}"
        if [[ -n "${release_tag}" && "${release_ref}" == "${REF}" ]]; then
            echo "${flavour}: its Template pins ${REF}, published from this release's own export."
            continue
        fi
        fetch_one "${flavour}" "${pinned}/${flavour}"
        differs=0
        for file in "${LOCK_FILES[@]}"; do
            if ! diff -u "${pinned}/${flavour}/${file}" "${dir}/${flavour}/${file}"; then
                echo "${flavour}: ${dir}/${flavour}/${file} (+) is not the ${file} of ${REPOSITORY} at ${REF} (-), which $(template_of "${flavour}" | sed "s|^${REPO_ROOT}/||") pins" >&2
                differs=1 failed=1
            fi
        done
        [[ "${differs}" == 1 ]] || echo "${flavour}: the same lock files as ${REPOSITORY} at ${REF}."
    done
    if [[ "${failed}" == 1 ]]; then
        echo "The add-on sandbox's image would warm its caches on lock files no new project has, so new projects would build without them. Pin the scaffolds the image is built with in the Templates, or build the image from the pinned ones." >&2
        exit 1
    fi
}

[[ $# -ge 1 ]] || usage
command="$1"
shift
case "${command}" in
    pins) [[ $# -eq 0 ]] || usage; pins ;;
    fetch) [[ $# -eq 1 ]] || usage; fetch "$1" ;;
    tag) [[ $# -eq 1 ]] || usage; tag "$1" ;;
    verify) [[ $# -ge 1 && $# -le 2 ]] || usage; verify "$@" ;;
    *) usage ;;
esac
