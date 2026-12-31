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

// Package sandbox provides a high-level "Repo Sandbox" client built purely on
// pkg/addons/sdk/infrastructure, pkg/addons/sdk/code, and pkg/addons/sdk/addon.
// It provisions universal-coding-sandbox instances with tighten-only lifecycle
// bounds, runs unsynced commands with ephemeral stdin, checks out repositories
// and pull requests without leaving credentials on disk or in argv/git config,
// and exports bounded git bundles suitable for code.StageSnapshot.
package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/infrastructure"
)

const (
	// DefaultNamePrefix is used by InstanceName when Options.NamePrefix is empty.
	DefaultNamePrefix = "sbx"

	// DefaultBaseDir is the default isolated parent directory inside a sandbox
	// where repository checkouts are placed.
	DefaultBaseDir = "/tmp/rg-sbx"

	// DefaultIdleTimeout is the default tighten-only idle timeout applied by
	// Ensure when Options.IdleTimeout is zero.
	DefaultIdleTimeout = 30 * time.Minute

	// DefaultMaxBundleBytes bounds the decoded git bundle returned by
	// ExportBundle so its base64 encoding fits within the sandbox exec output
	// cap (256 KiB).
	DefaultMaxBundleBytes = 180 << 10

	maxDNSLabelLen = 63
	hashSuffixLen  = 12
)

// Uses returns the least-privilege addon.Use claims required by this package:
// infrastructure.UseInstancesExec (unsynced exec, no instances/sync needed) and
// code.UseCloneTokens.
func Uses() []addon.Use {
	return []addon.Use{
		infrastructure.UseInstancesExec(),
		code.UseCloneTokens(),
	}
}

// UseFull returns addon.Use claims including full sandbox permissions
// (instances/sync, workspace, log, restart) alongside code.UseCloneTokens and
// repositories/pull-request (required by CheckoutPR).
func UseFull() []addon.Use {
	codeUse := code.UseCloneTokens()
	codeUse.Resources = append(codeUse.Resources, addon.UsedResource{
		Resource: code.Repositories.Resource + "/" + code.VerbPullRequest,
		Verbs:    []string{"create"},
	})
	return []addon.Use{
		infrastructure.UseSandboxInstances(),
		codeUse,
	}
}

// InstanceName returns a deterministic DNS-1123 label derived from prefix and
// key, with a fixed-length lowercase hex SHA-256 suffix.
func InstanceName(prefix, key string) string {
	cleanPrefix := sanitizeDNSLabelPrefix(prefix)
	if cleanPrefix == "" {
		cleanPrefix = DefaultNamePrefix
	}
	maxPrefixLen := maxDNSLabelLen - 1 - hashSuffixLen
	if len(cleanPrefix) > maxPrefixLen {
		cleanPrefix = strings.TrimRight(cleanPrefix[:maxPrefixLen], "-")
	}
	if cleanPrefix == "" {
		cleanPrefix = DefaultNamePrefix
	}
	sum := sha256.Sum256([]byte(key))
	suffix := hex.EncodeToString(sum[:])[:hashSuffixLen]
	return cleanPrefix + "-" + suffix
}

func sanitizeDNSLabelPrefix(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(raw))
	lastDash := true
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteByte(ch)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// Options configures Ensure.
type Options struct {
	// NamePrefix prefixes the deterministic instance name. Defaults to "sbx".
	NamePrefix string
	// Template names the infrastructure Template. Defaults to
	// infrastructure.TemplateUniversalCodingSandbox.
	Template string
	// Component names the component inside the sandbox. Defaults to
	// infrastructure.ComponentWorkspace.
	Component string
	// IdleTimeout sets spec.lifecycle.idleTimeoutSeconds. Defaults to 30m.
	IdleTimeout time.Duration
	// MaxLifetime sets spec.lifecycle.maxLifetimeSeconds when positive.
	MaxLifetime time.Duration
	// Labels are attached to newly created Instance objects.
	Labels map[string]string
	// ReadyPollInterval overrides the polling interval passed to WaitReady.
	ReadyPollInterval time.Duration
}

// Sandbox represents a ready sandbox instance targeted by Exec, CheckoutRef,
// CheckoutPR, CleanupCheckout, and ExportBundle.
type Sandbox struct {
	Name      string
	Template  string
	Component string
	Ready     bool
	Reason    string
}

// ExecOptions configures Exec.
type ExecOptions struct {
	Argv    []string
	WorkDir string
	Timeout time.Duration
	// Stdin carries ephemeral input (bounded to 64 KiB by infrastructure) and
	// is never echoed in results or errors.
	Stdin string
}

// CheckoutOptions configures CheckoutRef and CheckoutPR.
type CheckoutOptions struct {
	// RunID isolates the checkout directory under BaseDir. If empty, a random
	// identifier is generated.
	RunID string
	// BaseDir is the absolute parent directory for checkouts inside the
	// sandbox. Defaults to DefaultBaseDir (/tmp/rg-sbx).
	BaseDir string
	// Depth passes --depth <Depth> to git fetch when positive.
	Depth int
	// Timeout bounds the checkout command execution.
	Timeout time.Duration
}

// Checkout describes an isolated repository checkout inside a Sandbox.
type Checkout struct {
	Dir        string
	Repository string
	BaseSHA    string
	HeadSHA    string
	Ref        string
	baseDir    string
}

// DefaultSnapshotMessage is the canonical snapshot commit subject expected by
// code's GitHub snapshot verifier when ExportBundleOptions.Message is empty.
const DefaultSnapshotMessage = "Implementation snapshot"

// ExportBundleOptions configures ExportBundleWithOptions.
type ExportBundleOptions struct {
	// Message overrides the canonical snapshot commit subject line. Empty
	// defaults to DefaultSnapshotMessage ("Implementation snapshot"). Must be a
	// single printable line (no leading/trailing whitespace or control chars)
	// of at most 200 bytes.
	Message string
}

// BundleExport holds a bounded git bundle and metadata ready for
// code.Client.StageSnapshot.
type BundleExport struct {
	BaseCommit string
	Commit     string
	Tree       string
	Bundle     []byte
}
