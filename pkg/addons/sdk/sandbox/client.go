/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/infrastructure"
)

const (
	headMarker       = "__RG_HEAD_SHA="
	baseMarker       = "__RG_BASE_SHA="
	baseCommitMarker = "__RG_BASE_COMMIT="
	commitMarker     = "__RG_COMMIT="
	treeMarker       = "__RG_TREE="
	bundleBegin      = "__RG_BUNDLE_BEGIN__"
	bundleEnd        = "__RG_BUNDLE_END__"

	defaultCheckoutTimeout  = 120 * time.Second
	maxSnapshotMessageBytes = 200
)

// Client manages repo sandboxes by coordinating sdk/infrastructure and sdk/code.
type Client struct {
	infra          *infrastructure.Client
	code           *code.Client
	maxBundleBytes int
}

// New builds a Client from a workspace REST config.
func New(config *rest.Config) (*Client, error) {
	if config == nil {
		return nil, errors.New("sandbox: no client config")
	}
	infra, err := infrastructure.New(config)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	codeClient, err := code.New(config)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return NewWithClients(infra, codeClient), nil
}

// NewWithClients builds a Client reusing pre-built infrastructure and code
// SDK clients.
func NewWithClients(infra *infrastructure.Client, codeClient *code.Client) *Client {
	return &Client{
		infra:          infra,
		code:           codeClient,
		maxBundleBytes: DefaultMaxBundleBytes,
	}
}

// Ensure returns a ready Sandbox for key, creating the underlying Instance if
// it does not exist yet. Newly created universal-coding-sandbox instances set
// values.railgridMode="development" and only populate non-zero lifecycle fields.
func (c *Client) Ensure(ctx context.Context, key string, opts Options) (*Sandbox, error) {
	if c == nil || c.infra == nil {
		return nil, errors.New("sandbox: no infrastructure client")
	}
	if _, err := validateLifecycleDuration("IdleTimeout", opts.IdleTimeout); err != nil {
		return nil, err
	}
	idle := opts.IdleTimeout
	if idle == 0 {
		idle = DefaultIdleTimeout
	}
	idleSec, err := validateLifecycleDuration("IdleTimeout", idle)
	if err != nil {
		return nil, err
	}
	maxSec, err := validateLifecycleDuration("MaxLifetime", opts.MaxLifetime)
	if err != nil {
		return nil, err
	}

	name := InstanceName(opts.NamePrefix, key)
	template := strings.TrimSpace(opts.Template)
	if template == "" {
		template = infrastructure.TemplateUniversalCodingSandbox
	}
	component := strings.TrimSpace(opts.Component)
	if component == "" {
		component = infrastructure.ComponentWorkspace
	}

	existing, err := c.infra.GetInstance(ctx, name)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("sandbox: get instance %q: %w", name, err)
		}
		if err := c.validateLifecycleAgainstTemplate(ctx, template, idleSec, maxSec); err != nil {
			return nil, err
		}
		var lifecycle *infrastructure.InstanceLifecycle
		if idleSec > 0 || maxSec > 0 {
			lifecycle = &infrastructure.InstanceLifecycle{
				IdleTimeoutSeconds: idleSec,
				MaxLifetimeSeconds: maxSec,
			}
		}
		input := infrastructure.CreateInstanceInput{
			Name:     name,
			Template: template,
			Values: map[string]any{
				"name":         name,
				"railgridMode": "development",
			},
			Lifecycle: lifecycle,
			Labels:    opts.Labels,
		}
		if _, err := c.infra.CreateInstance(ctx, input); err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("sandbox: create instance %q: %w", name, err)
		}
	} else {
		if existing.Deleting {
			return nil, fmt.Errorf("sandbox: instance %q is deleting", name)
		}
		if existing.Template != "" && existing.Template != template {
			return nil, fmt.Errorf("sandbox: instance %q uses template %q, want %q", name, existing.Template, template)
		}
	}

	info, err := c.infra.WaitReady(ctx, name, opts.ReadyPollInterval)
	if err != nil {
		return nil, fmt.Errorf("sandbox: wait ready %q: %w", name, err)
	}
	if info.Deleting {
		return nil, fmt.Errorf("sandbox: instance %q is deleting", name)
	}
	if info.Template != "" && info.Template != template {
		return nil, fmt.Errorf("sandbox: instance %q uses template %q, want %q", name, info.Template, template)
	}
	resolvedTemplate := info.Template
	if resolvedTemplate == "" {
		resolvedTemplate = template
	}
	return &Sandbox{
		Name:      info.Name,
		Template:  resolvedTemplate,
		Component: component,
		Ready:     info.Ready,
		Reason:    info.Reason,
	}, nil
}

// Delete removes the sandbox instance idempotently.
func (c *Client) Delete(ctx context.Context, name string) error {
	if c == nil || c.infra == nil {
		return errors.New("sandbox: no infrastructure client")
	}
	if err := c.infra.DeleteInstance(ctx, name); err != nil {
		return fmt.Errorf("sandbox: delete %q: %w", name, err)
	}
	return nil
}

// Exec runs an unsynced command inside sbx, passing opts.Stdin ephemerally.
func (c *Client) Exec(ctx context.Context, sbx *Sandbox, opts ExecOptions) (*infrastructure.ExecResult, error) {
	if c == nil || c.infra == nil {
		return nil, errors.New("sandbox: no infrastructure client")
	}
	if sbx == nil || strings.TrimSpace(sbx.Name) == "" {
		return nil, errors.New("sandbox: sandbox is required")
	}
	if len(opts.Argv) == 0 {
		return nil, errors.New("sandbox: argv is required")
	}
	component := sbx.Component
	if component == "" {
		component = infrastructure.ComponentWorkspace
	}
	req := infrastructure.ExecRequest{
		Argv:    opts.Argv,
		Workdir: opts.WorkDir,
		Stdin:   opts.Stdin,
	}
	if opts.Timeout > 0 {
		req.TimeoutSeconds = int32(opts.Timeout.Round(time.Second) / time.Second)
		if req.TimeoutSeconds <= 0 {
			req.TimeoutSeconds = 1
		}
	}
	res, err := c.infra.ExecRun(ctx, sbx.Name, component, req)
	if err != nil {
		return nil, fmt.Errorf("sandbox: exec: %w", err)
	}
	return &res, nil
}

// CheckoutRef clones ref from repoName into an isolated directory under
// opts.BaseDir. Clone credentials are passed exclusively via ExecOptions.Stdin
// and never appear in argv, git config, git's process environment, or files on
// disk.
func (c *Client) CheckoutRef(ctx context.Context, sbx *Sandbox, repoName, ref string, opts CheckoutOptions) (*Checkout, error) {
	if c == nil || c.infra == nil || c.code == nil {
		return nil, errors.New("sandbox: infrastructure and code clients are required")
	}
	cleanRef, err := validateGitRef(ref)
	if err != nil {
		return nil, err
	}
	baseDir, checkoutDir, err := resolveCheckoutDir(opts)
	if err != nil {
		return nil, err
	}
	target, err := c.code.ResolveTarget(ctx, repoName)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve target %q: %w", repoName, err)
	}
	tok, err := c.code.MintCloneToken(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("sandbox: mint clone token %q: %w", repoName, err)
	}
	remoteURL, err := sanitizeRemoteURL(tok.RemoteURL, tok.Token != "")
	if err != nil {
		return nil, err
	}
	headSHA, baseSHA, err := c.runCheckout(ctx, sbx, baseDir, checkoutDir, remoteURL, cleanRef, "", opts.Depth, opts.Timeout, tok.Username, tok.Token)
	if err != nil {
		return nil, err
	}
	return &Checkout{
		Dir:        checkoutDir,
		Repository: target.Name,
		BaseSHA:    baseSHA,
		HeadSHA:    headSHA,
		Ref:        cleanRef,
		baseDir:    baseDir,
	}, nil
}

// CheckoutPR resolves prNumber via code.GetRemotePullRequest, mints a clone
// token, and checks out the PR head (also recording BaseSHA) into an isolated
// directory under opts.BaseDir. Credentials travel exclusively via stdin.
// Callers must claim create on repositories/pull-request (included in UseFull,
// omitted from least-privilege Uses).
func (c *Client) CheckoutPR(ctx context.Context, sbx *Sandbox, repoName string, prNumber int, opts CheckoutOptions) (*Checkout, error) {
	if c == nil || c.infra == nil || c.code == nil {
		return nil, errors.New("sandbox: infrastructure and code clients are required")
	}
	if prNumber <= 0 {
		return nil, fmt.Errorf("sandbox: invalid pull request number %d", prNumber)
	}
	baseDir, checkoutDir, err := resolveCheckoutDir(opts)
	if err != nil {
		return nil, err
	}
	target, err := c.code.ResolveTarget(ctx, repoName)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve target %q: %w", repoName, err)
	}
	pr, err := c.code.GetRemotePullRequest(ctx, target, prNumber)
	if err != nil {
		return nil, fmt.Errorf("sandbox: get pull request %s#%d: %w", repoName, prNumber, err)
	}
	ref := pr.Commit
	if ref == "" {
		ref = fmt.Sprintf("refs/pull/%d/head", prNumber)
	}
	cleanRef, err := validateGitRef(ref)
	if err != nil {
		return nil, err
	}
	baseRef := ""
	if pr.Base != "" {
		baseRef, err = validateGitRef(pr.Base)
		if err != nil {
			return nil, err
		}
	}
	tok, err := c.code.MintCloneToken(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("sandbox: mint clone token %q: %w", repoName, err)
	}
	remoteURL, err := sanitizeRemoteURL(tok.RemoteURL, tok.Token != "")
	if err != nil {
		return nil, err
	}
	headSHA, baseSHA, err := c.runCheckout(ctx, sbx, baseDir, checkoutDir, remoteURL, cleanRef, baseRef, opts.Depth, opts.Timeout, tok.Username, tok.Token)
	if err != nil {
		return nil, err
	}
	if baseSHA == "" && pr.BaseHead != "" {
		baseSHA = pr.BaseHead
	}
	return &Checkout{
		Dir:        checkoutDir,
		Repository: target.Name,
		BaseSHA:    baseSHA,
		HeadSHA:    headSHA,
		Ref:        cleanRef,
		baseDir:    baseDir,
	}, nil
}

// shellPathSafety defines POSIX sh helpers ensuring baseDir and every existing
// component from baseDir down to dir are not symlinks and resolve outside "/"
// and "/workspace".
const shellPathSafety = `check_not_unsafe_path() {
  case "$1" in
    "" | / | /workspace | /workspace/*)
      echo "sandbox: refusing unsafe path" >&2
      exit 2
      ;;
  esac
}
check_no_symlink_chain() {
  base="$1"
  target="$2"
  check_not_unsafe_path "$base"
  check_not_unsafe_path "$target"
  case "$target" in
    "$base"/*) ;;
    *)
      echo "sandbox: dir outside baseDir" >&2
      exit 2
      ;;
  esac
  if [ -L "$base" ]; then
    echo "sandbox: baseDir must not be a symlink" >&2
    exit 2
  fi
  rel="${target#"$base"/}"
  cur="$base"
  old_ifs="$IFS"
  IFS='/'
  for seg in $rel; do
    [ -z "$seg" ] && continue
    if [ "$seg" = "." ] || [ "$seg" = ".." ]; then
      IFS="$old_ifs"
      echo "sandbox: invalid path segment" >&2
      exit 2
    fi
    cur="${cur}/${seg}"
    if [ -L "$cur" ]; then
      IFS="$old_ifs"
      echo "sandbox: refusing symlink component" >&2
      exit 2
    fi
  done
  IFS="$old_ifs"
}
check_resolved_inside_base() {
  base="$1"
  target="$2"
  resolved_base="$(CDPATH= cd -- "$base" && pwd -P)"
  check_not_unsafe_path "$resolved_base"
  if [ -e "$target" ]; then
    resolved_target="$(CDPATH= cd -- "$target" && pwd -P)"
    check_not_unsafe_path "$resolved_target"
    case "$resolved_target" in
      "$resolved_base"/*) ;;
      *)
        echo "sandbox: resolved dir outside baseDir" >&2
        exit 2
        ;;
    esac
  fi
}
`

const shellGitIsolation = `export GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL=/dev/null
export GIT_TEMPLATE_DIR=
unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_SSH GIT_SSH_COMMAND GIT_ASKPASS SSH_ASKPASS
`

// checkoutScript isolates git from /tmp/.gitconfig, system config, and
// templates, reads credentials exclusively from stdin into unexported shell
// variables fed to git's inline credential helper over pipe fd 3 (never in
// git's argv, config, files, or /proc/<pid>/environ), validates symlink-free
// paths under baseDir, fetches ref (and optional base_ref), checks out
// FETCH_HEAD, and prints __RG_HEAD_SHA / __RG_BASE_SHA markers.
const checkoutScript = `set -eu
base="$1"
dir="$2"
remote_url="$3"
ref="$4"
depth="$5"
base_ref="$6"
has_creds="$7"
` + shellPathSafety + shellGitIsolation + `rg_user=""
rg_token=""
if [ "$has_creds" = "1" ]; then
  IFS= read -r rg_user
  IFS= read -r rg_token
  if [ -z "$rg_user" ] || [ -z "$rg_token" ]; then
    echo "sandbox: missing git credentials on stdin" >&2
    exit 2
  fi
fi
check_no_symlink_chain "$base" "$dir"
if [ -d "$base" ]; then
  check_resolved_inside_base "$base" "$dir"
fi
rm -rf -- "$dir"
mkdir -p -- "$dir"
check_no_symlink_chain "$base" "$dir"
check_resolved_inside_base "$base" "$dir"
git_safe() {
  git -C "$dir" \
    -c safe.directory="$dir" \
    -c core.hooksPath=/dev/null \
    -c protocol.ext.allow=never \
    -c protocol.file.allow=never \
    -c http.followRedirects=false \
    "$@"
}
git_safe init -q --template=
git_safe remote add -- origin "$remote_url"
run_git_fetch() {
  if [ "$has_creds" = "1" ]; then
    ( printf 'username=%s\npassword=%s\n' "$rg_user" "$rg_token" ) | {
      exec 3<&0 </dev/null
      git -C "$dir" \
        -c safe.directory="$dir" \
        -c core.hooksPath=/dev/null \
        -c protocol.ext.allow=never \
        -c protocol.file.allow=never \
        -c http.followRedirects=false \
        -c credential.helper= \
        -c 'credential.helper=!f() { if [ "$1" = get ]; then cat <&3; fi; }; f' \
        "$@"
    }
  else
    git_safe -c credential.helper= "$@"
  fi
}
base_sha=""
if [ -n "$base_ref" ]; then
  if [ "$depth" -gt 0 ]; then
    run_git_fetch fetch -q --no-tags --depth "$depth" -- origin "$base_ref"
  else
    run_git_fetch fetch -q --no-tags -- origin "$base_ref"
  fi
  base_sha="$(git_safe rev-parse --verify FETCH_HEAD)"
fi
if [ "$depth" -gt 0 ]; then
  run_git_fetch fetch -q --no-tags --depth "$depth" -- origin "$ref"
else
  run_git_fetch fetch -q --no-tags -- origin "$ref"
fi
git_safe checkout -q --detach FETCH_HEAD --
head_sha="$(git_safe rev-parse --verify HEAD)"
printf '` + headMarker + `%s\n' "$head_sha"
if [ -n "$base_sha" ]; then
  printf '` + baseMarker + `%s\n' "$base_sha"
fi`

func redactSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
	}
	return s
}

func tokenRedactionForms(token string) []string {
	if token == "" {
		return nil
	}
	return []string{token, url.QueryEscape(token), url.PathEscape(token)}
}

func redactTokenError(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	orig := err.Error()
	redacted := redactSecrets(orig, tokenRedactionForms(token)...)
	if redacted == orig {
		return err
	}
	return errors.New(redacted)
}

func (c *Client) runCheckout(ctx context.Context, sbx *Sandbox, baseDir, dir, remoteURL, ref, baseRef string, depth int, timeout time.Duration, username, token string) (headSHA, baseSHA string, err error) {
	if strings.ContainsAny(username, "\r\n") || strings.ContainsAny(token, "\r\n") {
		return "", "", errors.New("sandbox: git credential contains invalid newline")
	}
	hasCreds := "0"
	stdin := ""
	if token != "" {
		if username == "" {
			return "", "", errors.New("sandbox: clone token response missing username")
		}
		hasCreds = "1"
		stdin = username + "\n" + token + "\n"
	}
	if timeout <= 0 {
		timeout = defaultCheckoutTimeout
	}
	if depth < 0 {
		depth = 0
	}
	res, err := c.Exec(ctx, sbx, ExecOptions{
		Argv:    []string{"sh", "-c", checkoutScript, "_", baseDir, dir, remoteURL, ref, strconv.Itoa(depth), baseRef, hasCreds},
		Timeout: timeout,
		Stdin:   stdin,
	})
	if err != nil {
		return "", "", redactTokenError(err, token)
	}
	if err := checkExecSuccess("checkout", res, tokenRedactionForms(token)...); err != nil {
		return "", "", redactTokenError(err, token)
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, headMarker):
			headSHA = strings.TrimPrefix(line, headMarker)
		case strings.HasPrefix(line, baseMarker):
			baseSHA = strings.TrimPrefix(line, baseMarker)
		}
	}
	if headSHA == "" {
		return "", "", errors.New("sandbox: checkout did not report HEAD SHA")
	}
	return headSHA, baseSHA, nil
}

const cleanupScript = `set -eu
base="$1"
dir="$2"
` + shellPathSafety + `check_no_symlink_chain "$base" "$dir"
if [ -e "$dir" ]; then
  check_resolved_inside_base "$base" "$dir"
  rm -rf -- "$dir"
fi`

// CleanupCheckout safely validates checkout.Dir is strictly inside its baseDir
// (never "/", "/workspace", or a symlink chain) and removes it from sbx.
func (c *Client) CleanupCheckout(ctx context.Context, sbx *Sandbox, checkout *Checkout) error {
	if checkout == nil {
		return nil
	}
	baseDir := checkout.baseDir
	if baseDir == "" {
		baseDir = DefaultBaseDir
	}
	cleanBase, cleanDir, err := validateDirInsideBase(baseDir, checkout.Dir)
	if err != nil {
		return err
	}
	res, err := c.Exec(ctx, sbx, ExecOptions{
		Argv: []string{"sh", "-c", cleanupScript, "_", cleanBase, cleanDir},
	})
	if err != nil {
		return err
	}
	return checkExecSuccess("cleanup checkout", res)
}

const exportBundleScript = `set -eu
base="$1"
dir="$2"
base_ref="$3"
max_bytes="$4"
message="$5"
` + shellPathSafety + shellGitIsolation + `check_no_symlink_chain "$base" "$dir"
if [ ! -d "$dir" ]; then
  echo "sandbox: checkout dir does not exist" >&2
  exit 2
fi
check_resolved_inside_base "$base" "$dir"
run_git() {
  git -C "$dir" \
    -c safe.directory="$dir" \
    -c core.hooksPath=/dev/null \
    -c protocol.ext.allow=never \
    -c protocol.file.allow=never \
    -c http.followRedirects=false \
    -c commit.gpgsign=false \
    -c i18n.commitEncoding=UTF-8 \
    "$@"
}
base_commit="$(run_git rev-parse --verify --end-of-options "${base_ref}^{commit}")"
tree="$(run_git rev-parse --verify --end-of-options 'HEAD^{tree}')"
now_ts="$(date -u +%s)"
commit="$(printf '%s\n' "$message" | env \
  GIT_AUTHOR_NAME="Railgrid Runner" \
  GIT_AUTHOR_EMAIL="runner@localhost" \
  GIT_AUTHOR_DATE="${now_ts} +0000" \
  GIT_COMMITTER_NAME="Railgrid Runner" \
  GIT_COMMITTER_EMAIL="runner@localhost" \
  GIT_COMMITTER_DATE="${now_ts} +0000" \
  git -C "$dir" \
    -c safe.directory="$dir" \
    -c core.hooksPath=/dev/null \
    -c protocol.ext.allow=never \
    -c protocol.file.allow=never \
    -c http.followRedirects=false \
    -c commit.gpgsign=false \
    -c i18n.commitEncoding=UTF-8 \
    commit-tree "$tree" -p "$base_commit")"
ref_name="refs/heads/runner-result"
had_ref=0
prev_ref=""
if prev_ref="$(run_git rev-parse --verify --quiet "$ref_name" 2>/dev/null)"; then
  had_ref=1
fi
tmp="$(mktemp)"
cleanup() {
  rm -f "$tmp"
  if [ "$had_ref" = "1" ]; then
    run_git update-ref -- "$ref_name" "$prev_ref" >/dev/null 2>&1 || true
  else
    run_git update-ref -d -- "$ref_name" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT
run_git update-ref -- "$ref_name" "$commit"
run_git bundle create --version=2 -q "$tmp" "$ref_name" "^${base_commit}"
size="$(wc -c < "$tmp" | tr -d '[:space:]')"
if [ "$size" -gt "$max_bytes" ]; then
  echo "sandbox: bundle size ${size} exceeds limit ${max_bytes}" >&2
  exit 3
fi
printf '` + baseCommitMarker + `%s\n' "$base_commit"
printf '` + commitMarker + `%s\n' "$commit"
printf '` + treeMarker + `%s\n' "$tree"
echo '` + bundleBegin + `'
base64 < "$tmp" | tr -d '\n'
printf '\n'
echo '` + bundleEnd + `'`

// ExportBundle synthesizes a canonical single-parent snapshot commit from
// HEAD^{tree} over baseRef (matching code's GitHub snapshot verifier with the
// default subject "Implementation snapshot"), bundles it at
// refs/heads/runner-result with prerequisite baseCommit, and returns the
// metadata and bundle bytes ready for code.Client.StageSnapshot.
func (c *Client) ExportBundle(ctx context.Context, sbx *Sandbox, checkout *Checkout, baseRef string) (*BundleExport, error) {
	return c.ExportBundleWithOptions(ctx, sbx, checkout, baseRef, ExportBundleOptions{})
}

// ExportBundleWithOptions behaves like ExportBundle and lets the caller specify
// a custom snapshot commit subject via opts.Message.
func (c *Client) ExportBundleWithOptions(ctx context.Context, sbx *Sandbox, checkout *Checkout, baseRef string, opts ExportBundleOptions) (*BundleExport, error) {
	if checkout == nil {
		return nil, errors.New("sandbox: checkout is required")
	}
	baseDir := checkout.baseDir
	if baseDir == "" {
		baseDir = DefaultBaseDir
	}
	cleanBase, cleanDir, err := validateDirInsideBase(baseDir, checkout.Dir)
	if err != nil {
		return nil, err
	}
	if baseRef == "" {
		baseRef = checkout.BaseSHA
	}
	cleanBaseRef, err := validateGitRef(baseRef)
	if err != nil {
		return nil, err
	}
	message, err := validateSnapshotMessage(opts.Message)
	if err != nil {
		return nil, err
	}
	maxBytes := c.maxBundleBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBundleBytes
	}
	res, err := c.Exec(ctx, sbx, ExecOptions{
		Argv: []string{"sh", "-c", exportBundleScript, "_", cleanBase, cleanDir, cleanBaseRef, strconv.Itoa(maxBytes), message},
	})
	if err != nil {
		return nil, err
	}
	if err := checkExecSuccess("export bundle", res); err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("sandbox: export bundle output truncated (exceeds limit %d bytes)", maxBytes)
	}
	var baseCommit, commit, tree string
	var b64 strings.Builder
	inBundle := false
	sawEnd := false
	for _, line := range strings.Split(res.Stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == bundleBegin:
			inBundle = true
		case trimmed == bundleEnd:
			inBundle = false
			sawEnd = true
		case inBundle:
			b64.WriteString(trimmed)
		case strings.HasPrefix(trimmed, baseCommitMarker):
			baseCommit = strings.TrimPrefix(trimmed, baseCommitMarker)
		case strings.HasPrefix(trimmed, commitMarker):
			commit = strings.TrimPrefix(trimmed, commitMarker)
		case strings.HasPrefix(trimmed, treeMarker):
			tree = strings.TrimPrefix(trimmed, treeMarker)
		}
	}
	if !sawEnd || baseCommit == "" || commit == "" || tree == "" {
		return nil, errors.New("sandbox: export bundle returned incomplete output")
	}
	decoded, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		return nil, fmt.Errorf("sandbox: decode bundle: %w", err)
	}
	if len(decoded) > maxBytes {
		return nil, fmt.Errorf("sandbox: bundle size %d exceeds limit %d", len(decoded), maxBytes)
	}
	return &BundleExport{
		BaseCommit: baseCommit,
		Commit:     commit,
		Tree:       tree,
		Bundle:     decoded,
	}, nil
}

func validateSnapshotMessage(message string) (string, error) {
	if message == "" {
		return DefaultSnapshotMessage, nil
	}
	if len(message) > maxSnapshotMessageBytes || strings.TrimSpace(message) != message {
		return "", fmt.Errorf("sandbox: invalid snapshot message %q", message)
	}
	for _, r := range message {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("sandbox: snapshot message contains control characters")
		}
	}
	return message, nil
}

func resolveCheckoutDir(opts CheckoutOptions) (baseDir, checkoutDir string, err error) {
	rawBase := strings.TrimSpace(opts.BaseDir)
	if rawBase == "" {
		rawBase = DefaultBaseDir
	}
	baseDir, err = validateBaseDir(rawBase)
	if err != nil {
		return "", "", err
	}

	runID := opts.RunID
	if strings.TrimSpace(runID) == "" {
		runID, err = randomRunID()
		if err != nil {
			return "", "", err
		}
	}
	sanitized, err := sanitizeRunID(runID)
	if err != nil {
		return "", "", err
	}
	candidate := path.Join(baseDir, sanitized)
	baseDir, checkoutDir, err = validateDirInsideBase(baseDir, candidate)
	if err != nil {
		return "", "", err
	}
	return baseDir, checkoutDir, nil
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func validateBaseDir(baseDir string) (string, error) {
	if strings.ContainsAny(baseDir, "\r\n\x00") {
		return "", fmt.Errorf("sandbox: baseDir %q contains invalid control characters", baseDir)
	}
	if !path.IsAbs(baseDir) {
		return "", fmt.Errorf("sandbox: baseDir %q must be absolute", baseDir)
	}
	if hasDotDotSegment(baseDir) {
		return "", fmt.Errorf("sandbox: baseDir %q must not contain '..'", baseDir)
	}
	clean := path.Clean(baseDir)
	if clean == "/" || clean == "/workspace" || strings.HasPrefix(clean, "/workspace/") {
		return "", fmt.Errorf("sandbox: baseDir %q is not allowed", baseDir)
	}
	return clean, nil
}

func validateDirInsideBase(baseDir, dir string) (cleanBase, cleanDir string, err error) {
	cleanBase, err = validateBaseDir(baseDir)
	if err != nil {
		return "", "", err
	}
	if strings.ContainsAny(dir, "\r\n\x00") {
		return "", "", fmt.Errorf("sandbox: checkout dir %q contains invalid control characters", dir)
	}
	if !path.IsAbs(dir) {
		return "", "", fmt.Errorf("sandbox: checkout dir %q must be absolute", dir)
	}
	if hasDotDotSegment(dir) {
		return "", "", fmt.Errorf("sandbox: checkout dir %q must not contain '..'", dir)
	}
	cleanDir = path.Clean(dir)
	if cleanDir == "/" || cleanDir == "/workspace" || strings.HasPrefix(cleanDir, "/workspace/") {
		return "", "", fmt.Errorf("sandbox: refusing unsafe checkout dir %q", dir)
	}
	if cleanDir == cleanBase || !strings.HasPrefix(cleanDir, cleanBase+"/") {
		return "", "", fmt.Errorf("sandbox: checkout dir %q is outside baseDir %q", dir, baseDir)
	}
	return cleanBase, cleanDir, nil
}

func sanitizeRunID(raw string) (string, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || raw == "." || raw == ".." || strings.ContainsAny(raw, "/\\") {
		return "", fmt.Errorf("sandbox: invalid runID %q", raw)
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" || strings.Contains(out, "..") {
		return "", fmt.Errorf("sandbox: invalid runID %q", raw)
	}
	return out, nil
}

func validateGitRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("sandbox: git ref is required")
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "+") || strings.HasPrefix(ref, "/") {
		return "", fmt.Errorf("sandbox: invalid git ref %q", ref)
	}
	if strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock") {
		return "", fmt.Errorf("sandbox: invalid git ref %q", ref)
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", fmt.Errorf("sandbox: git ref %q contains invalid whitespace or control characters", ref)
		}
	}
	for _, bad := range []string{":", "..", "@{", "^", "~", "*", "?", "[", `\`, "//"} {
		if strings.Contains(ref, bad) {
			return "", fmt.Errorf("sandbox: git ref %q contains forbidden sequence %q", ref, bad)
		}
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return "", fmt.Errorf("sandbox: invalid git ref segment in %q", ref)
		}
	}
	return ref, nil
}

func sanitizeRemoteURL(raw string, hasCreds bool) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("sandbox: invalid remoteURL")
	}
	if hasCreds && parsed.Scheme != "https" {
		return "", fmt.Errorf("sandbox: refusing to send git credentials over %q remoteURL", parsed.Scheme)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", fmt.Errorf("sandbox: unsupported remoteURL scheme %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return "", errors.New("sandbox: remoteURL missing host")
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

func checkExecSuccess(op string, res *infrastructure.ExecResult, secrets ...string) error {
	if res == nil {
		return fmt.Errorf("sandbox: %s: empty exec result", op)
	}
	failed := (res.State != infrastructure.ExecStateSucceeded && res.State != infrastructure.ExecStateCompleted) ||
		(res.ExitCode != nil && *res.ExitCode != 0)
	if !failed {
		return nil
	}
	codeStr := ""
	if res.ExitCode != nil {
		codeStr = fmt.Sprintf(" exit=%d", *res.ExitCode)
	}
	detail := redactSecrets(strings.TrimSpace(res.Stderr), secrets...)
	if detail == "" {
		detail = redactSecrets(res.RejectionCode, secrets...)
	}
	if detail != "" {
		if len(detail) > 256 {
			detail = detail[:256] + "..."
		}
		return fmt.Errorf("sandbox: %s failed (state=%s%s): %s", op, res.State, codeStr, detail)
	}
	return fmt.Errorf("sandbox: %s failed (state=%s%s)", op, res.State, codeStr)
}

func validateLifecycleDuration(field string, d time.Duration) (int64, error) {
	if d == 0 {
		return 0, nil
	}
	if d < 0 {
		return 0, fmt.Errorf("sandbox: %s must not be negative (%s)", field, d)
	}
	sec := int64(d / time.Second)
	if sec < infrastructure.MinLifecycleSeconds || sec > infrastructure.MaxLifecycleSeconds {
		return 0, fmt.Errorf("sandbox: %s must be between %ds and %ds (%s)", field, infrastructure.MinLifecycleSeconds, infrastructure.MaxLifecycleSeconds, d)
	}
	return sec, nil
}

func (c *Client) validateLifecycleAgainstTemplate(ctx context.Context, template string, idleSec, maxSec int64) error {
	if template == infrastructure.TemplateUniversalCodingSandbox {
		if idleSec > infrastructure.UniversalSandboxMaxLifecycleSeconds {
			return fmt.Errorf("sandbox: IdleTimeout (%ds) exceeds %s limit (%ds)", idleSec, template, infrastructure.UniversalSandboxMaxLifecycleSeconds)
		}
		if maxSec > infrastructure.UniversalSandboxMaxLifecycleSeconds {
			return fmt.Errorf("sandbox: MaxLifetime (%ds) exceeds %s limit (%ds)", maxSec, template, infrastructure.UniversalSandboxMaxLifecycleSeconds)
		}
	}
	tmpl, err := c.infra.GetTemplate(ctx, template)
	if err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			return nil
		}
		return fmt.Errorf("sandbox: get template %q: %w", template, err)
	}
	if tmpl.IdleTimeoutSeconds > 0 && idleSec > tmpl.IdleTimeoutSeconds {
		return fmt.Errorf("sandbox: IdleTimeout (%ds) exceeds template %s limit (%ds)", idleSec, template, tmpl.IdleTimeoutSeconds)
	}
	if tmpl.MaxLifetimeSeconds > 0 && maxSec > tmpl.MaxLifetimeSeconds {
		return fmt.Errorf("sandbox: MaxLifetime (%ds) exceeds template %s limit (%ds)", maxSec, template, tmpl.MaxLifetimeSeconds)
	}
	return nil
}

func randomRunID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("sandbox: generate runID: %w", err)
	}
	return "run-" + hex.EncodeToString(raw[:]), nil
}
