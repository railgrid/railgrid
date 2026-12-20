#!/bin/sh
# railgrid installer: the CLI (railgrid) and the edge agent (railgrid-agent).
#
# Usage:
#   curl -fsSL https://downloads.railgrid.ai/install.sh | sh
#
# Environment variables:
#   RAILGRID_VERSION    Install a specific version (default: latest GitHub release).
#   INSTALL_DIR      Target directory (default: $HOME/.local/bin — no sudo
#                    required; with HOME unset it must be given explicitly).
#                    To install system-wide instead:
#                      curl -fsSL https://downloads.railgrid.ai/install.sh \
#                        | INSTALL_DIR=/usr/local/bin sudo -E sh
#   RAILGRID_BASE_URL   Override the binary download base (default:
#                    https://downloads.railgrid.ai/cli/railgrid).

set -eu

REPO="railgrid/railgrid"
VERSION="${RAILGRID_VERSION:-}"
BASE_URL="${RAILGRID_BASE_URL:-https://downloads.railgrid.ai/cli/railgrid}"

err() { printf 'error: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || err "missing required tool: $1"; }

# `command -v` reports the PATH spelling, which can name the same file as
# ${target} while differing textually -- a trailing slash in INSTALL_DIR, or a
# symlinked bin directory. Compare identity so a clean install is never
# reported as shadowed. -ef is outside POSIX but implemented by dash, bash, ash
# and zsh; where it is missing the textual compare is the best available.
same_file() {
    [ "$1" = "$2" ] && return 0
    [ -e "$1" ] && [ -e "$2" ] && [ "$1" -ef "$2" ] 2>/dev/null
}

# $HOME is not always set. `sudo sh`, `docker exec`, systemd units, cron and ssh
# sessions without a login shell can all run without it, and under `set -u`
# dereferencing it aborted this script with "HOME: parameter not set" -- which
# names no fix and happens before anything is downloaded, so the install looks
# like a no-op. Resolve the default only when it can be resolved.
if [ -z "${INSTALL_DIR:-}" ]; then
    [ -n "${HOME:-}" ] || err 'HOME is not set, so the default install directory ($HOME/.local/bin) cannot be resolved -- pass one explicitly, e.g. INSTALL_DIR=/usr/local/bin'
    INSTALL_DIR="${HOME}/.local/bin"
fi
# Trailing slashes only make the printed paths ugly ("/usr/local/bin//railgrid").
while [ "$INSTALL_DIR" != "/" ] && [ "${INSTALL_DIR%/}" != "$INSTALL_DIR" ]; do
    INSTALL_DIR="${INSTALL_DIR%/}"
done

need curl
need tar
need uname

# Release archives are named after `uname` (see .goreleaser.yml): title-case
# OS and the machine name as uname reports it — kubectl-railgrid_Linux_x86_64,
# kubectl-railgrid_Linux_aarch64, kubectl-railgrid_Darwin_arm64, ….
os="$(uname -s)"
case "$os" in
    Linux)  os=Linux ;;
    Darwin) os=Darwin ;;
    *)      err "unsupported OS: $os (Linux, Darwin only)" ;;
esac

arch="$(uname -m)"
case "$arch" in
    x86_64|amd64)  arch=x86_64 ;;
    aarch64|arm64)
        if [ "$os" = "Linux" ]; then arch=aarch64; else arch=arm64; fi ;;
    ppc64le)       arch=ppc64le ;;
    *)             err "unsupported architecture: $arch" ;;
esac

if [ -z "$VERSION" ]; then
    VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
        | sed -n 's/^[[:space:]]*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' \
        | head -n1)"
    [ -n "$VERSION" ] || err "could not resolve latest release tag from GitHub"
fi

tmp="$(mktemp -d 2>/dev/null || mktemp -d -t railgrid-install)"
trap 'rm -rf "$tmp"' EXIT INT TERM

# fetch <binary>: download and unpack <binary>_<OS>_<arch>.tar.gz of VERSION
# into $tmp, from BASE_URL or else the GitHub release.
fetch() {
    archive="${1}_${os}_${arch}.tar.gz"
    curl -fsSL -o "${tmp}/${archive}" "${BASE_URL}/${VERSION}/${archive}" \
        || curl -fsSL -o "${tmp}/${archive}" "https://github.com/${REPO}/releases/download/${VERSION}/${archive}" \
        || return 1
    tar -xz -C "$tmp" -f "${tmp}/${archive}" "$1"
}

if ! mkdir -p "$INSTALL_DIR" 2>/dev/null; then
    err "cannot create ${INSTALL_DIR} — pick a writable INSTALL_DIR or rerun with sudo"
fi
if [ ! -w "$INSTALL_DIR" ]; then
    err "${INSTALL_DIR} is not writable — pick a writable INSTALL_DIR (e.g. \$HOME/.local/bin) or rerun with sudo"
fi

printf 'Downloading railgrid %s for %s/%s...\n' "$VERSION" "$os" "$arch"
fetch kubectl-railgrid || err "failed to download the railgrid CLI (${VERSION})"
target="${INSTALL_DIR}/railgrid"
mv "${tmp}/kubectl-railgrid" "$target"
chmod +x "$target"

# The edge agent a Linux server or a Mac runs to connect as an edge. Releases
# before v0.4 have none.
agent="${INSTALL_DIR}/railgrid-agent"
if fetch railgrid-agent 2>/dev/null; then
    mv "${tmp}/railgrid-agent" "$agent"
    chmod +x "$agent"
else
    agent=""
fi

cat <<EOF

Installed railgrid ${VERSION} → ${target}
EOF
[ -z "$agent" ] || printf 'Installed railgrid-agent %s → %s\n' "$VERSION" "$agent"
echo

# A railgrid earlier on PATH shadows the one just installed, so `railgrid
# version` keeps reporting the old build and the install looks ineffective. The
# default INSTALL_DIR is $HOME/.local/bin, which is often not on PATH at all
# while an older binary sits in /usr/local/bin.
shadow="$(command -v railgrid 2>/dev/null || true)"
if [ -n "$shadow" ] && ! same_file "$shadow" "$target"; then
    cat <<EOF
Note: another railgrid comes earlier on your \$PATH and will shadow this
      install -- \`railgrid\` still runs that one:

          ${shadow}

      To upgrade that copy instead:

    curl -fsSL https://downloads.railgrid.ai/install.sh \\
      | INSTALL_DIR="${shadow%/*}" sh

EOF
fi

case ":${PATH}:" in
    *":${INSTALL_DIR}:"*)
        ;;
    *)
        cat <<EOF
Note: ${INSTALL_DIR} is not on your \$PATH. Add it with:

    echo 'export PATH="${INSTALL_DIR}:\$PATH"' >> ~/.profile
    export PATH="${INSTALL_DIR}:\$PATH"

EOF
        ;;
esac

cat <<EOF
Next:
    railgrid login --server https://<your-railgrid>   # sign in (browser, or --token <token>)
    railgrid use                                      # your workspaces; railgrid use <workspace> switches
    kubectl get ...                                   # the workspace, as you
    railgrid --help                                   # everything else

To connect this machine as an edge, add a Linux server or Mac edge in the
console and run the command its page shows:

    railgrid-agent --credential <the edge's agent credential>

EOF
