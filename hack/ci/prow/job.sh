#!/usr/bin/env bash
# Body of every Prow job in .prow.yaml: `hack/ci/prow/job.sh <job>`.
#
# Each case is Makefile targets and nothing else, so a red job is reproduced
# locally by running the same targets. Runs as the unprivileged `ci` user from
# the repository root (the CI image's runner.sh).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

job="${1:?usage: job.sh <job>}"
export ARTIFACTS="${ARTIFACTS:-/tmp/artifacts}"
mkdir -p "${ARTIFACTS}"
echo "== job=${job}"

case "${job}" in
  build)
    make build
    make verify-boilerplate
    make verify-codegen
    make verify-addon-scaffold
    make vet
    ;;

  lint)
    make lint
    ;;

  # Same packages as `make test`, under the race detector.
  test)
    make test GOFLAGS=-race
    ;;

  # The add-on images' micro-frontends are built from what their Dockerfiles
  # copy, replayed without Docker (no job is privileged).
  portal)
    make build-hub-portal
    make test-portal
    make verify-image-portals
    ;;

  # The suite writes the hub's log to ${ARTIFACTS}/hub.log.
  e2e)
    make e2e E2E_FLAGS=-v
    ;;

  # The add-ons' tests with the hub hosting them in-process (placement Hub).
  e2e-hosted)
    make e2e-hosted E2E_FLAGS=-v
    ;;

  *)
    echo "unknown job: ${job}" >&2
    exit 2
    ;;
esac
