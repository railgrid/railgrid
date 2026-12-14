#!/usr/bin/env bash
# Replays the `portal` stage of every add-on image's Dockerfile outside Docker:
# the files it COPYs, into the layout it COPYs them to, and the RUN steps it
# runs there (npm ci, npm run build). An image's micro-frontend is built from
# what the Dockerfile copies, not from the repository, so a type check in the
# repository passes where the image fails when the Dockerfile copies too
# little. This makes that failure a PR's (hack/ci/prow/job.sh portal), not a
# release's: v0.4.0-rc.1 and rc.3 each lost images to a file the Dockerfile
# did not copy.
#
#   hack/verify-image-portals.sh [Dockerfile...]    default: deploy/Dockerfile.*
#
# What is replayed is read from the Dockerfile itself: each stage from
# `FROM ... AS portal` or `FROM ... AS portal-<name>` to the next FROM, its WORKDIR, its COPY lines (sources
# relative to the repository, destinations absolute or relative to WORKDIR)
# and its RUN lines with the --mount flags dropped. Nothing else of a
# Dockerfile is understood, on purpose: the stage is kept simple enough to
# replay. A Dockerfile without a portal stage is skipped.
set -o errexit
set -o nounset
set -o pipefail

cd "$(git rev-parse --show-toplevel)"

files=("$@")
[[ ${#files[@]} -gt 0 ]] || files=(deploy/Dockerfile.*)

root=$(mktemp -d "${TMPDIR:-/tmp}/image-portals.XXXXXX")
trap 'rm -rf "${root}"' EXIT

failed=0
for dockerfile in "${files[@]}"; do
  # Every portal stage: `portal`, and `portal-<name>` where an image builds
  # more than one micro-frontend (the hub carries the add-ons' too).
  for stage_name in $(sed -nE 's/^FROM .* AS (portal(-[a-z0-9-]+)?)$/\1/p' "${dockerfile}"); do
    # The stage's lines, FROM excluded, up to the next FROM.
    stage=$(awk -v want="${stage_name}" '$1 == "FROM" && $NF == want && $(NF-1) == "AS" { in_stage = 1; next } /^FROM / { in_stage = 0 } in_stage' "${dockerfile}")
    [[ -n "${stage}" ]] || continue

    name=${dockerfile##*/Dockerfile.}
    [[ "${stage_name}" == portal ]] || name="${name}-${stage_name#portal-}"
    work="${root}/${name}"
    mkdir -p "${work}"
    workdir=/
    echo "== ${dockerfile}: replaying the portal stage in ${work}"
    while IFS= read -r line; do
        case "${line}" in
            WORKDIR\ *)
                workdir=${line#WORKDIR }
                mkdir -p "${work}${workdir}"
                ;;
            COPY\ *)
                # COPY [--flags] src... dst
                read -r -a words <<<"${line#COPY }"
                srcs=()
                for w in "${words[@]}"; do [[ "${w}" == --* ]] || srcs+=("${w}"); done
                dst=${srcs[-1]}
                unset 'srcs[-1]'
                [[ "${dst}" == /* ]] || dst="${workdir%/}/${dst}"
                target="${work}${dst}"
                if [[ "${dst}" == */ ]]; then
                    mkdir -p "${target}"
                    for src in "${srcs[@]}"; do cp -R "${src%/}/." "${target}/" 2>/dev/null || cp -R "${src}" "${target}/"; done
                else
                    mkdir -p "$(dirname "${target}")"
                    cp -R "${srcs[@]}" "${target}"
                fi
                ;;
            RUN\ *)
                cmd=${line#RUN }
                # --mount=type=cache,... has no meaning outside BuildKit.
                cmd=$(sed -E 's/--mount=[^ ]+ //g' <<<"${cmd}")
                echo "-- ${name}: ${cmd}"
                if ! (cd "${work}${workdir}" && bash -o errexit -o pipefail -c "${cmd}"); then
                    echo "FAIL ${dockerfile}: ${cmd}" >&2
                    failed=1
                    break
                fi
                ;;
        esac
    done <<<"${stage}"
  done
done

if [[ ${failed} -ne 0 ]]; then
    echo "an image's portal stage does not build from what its Dockerfile copies" >&2
    exit 1
fi
echo "every image's portal stage builds from what its Dockerfile copies"
