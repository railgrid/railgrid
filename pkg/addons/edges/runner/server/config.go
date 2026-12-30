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

// Package server is the runner: a durable, authenticated local execution
// service that runs one coding harness's attempts on the machine it is on and
// serves runner/v1 (package runner) on loopback. The edge agent supervises one
// per harness the machine offers; consumers reach it through the edge's
// harness verb, never directly.
package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

const (
	defaultMaxEvents        = 256
	defaultMaxEventBytes    = 64 << 10
	defaultMaxBodyBytes     = 2 << 20
	defaultMaxArtifactSize  = 32 << 20
	gitResultCapability     = "git-result-v1"
	gitFetchCapability      = "git-fetch-v1"
	clarificationCapability = "clarification-v1"
	// permissionPromptCapability advertises that this runner can park an
	// attempt on a harness PERMISSION prompt and resume it with a verdict. A
	// coordinator that does not know the capability sends no permission fields
	// and is unaffected, which is why this is additive within runner/v1.
	permissionPromptCapability = "permission-prompt-v1"
	// RemoteMCPCapability advertises that this runner accepts
	// HarnessCredential.MCPServers and attaches them to the harness. A
	// coordinator must see it before sending the field: decoding refuses
	// unknown fields, so an older runner rejects the request outright.
	RemoteMCPCapability = "remote-mcp-v1"
	// RemoteMCPToolsCapability advertises that this runner accepts
	// MCPServer.AllowedTools and pre-approves only those tools of the server.
	// A coordinator must see it before sending the field, for the same
	// reason as RemoteMCPCapability.
	RemoteMCPToolsCapability = "remote-mcp-tools-v1"
	// CompletionArtifactsCapability advertises fixed-path artifact collection.
	// Callers must observe it before sending ArtifactSpec.CollectOnCompletion,
	// which older strict runner/v1 decoders do not recognize.
	CompletionArtifactsCapability = "completion-artifacts-v1"
)

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// RepositoryConfig pins what the runner may do with one repository. Every
// field is optional, and the whole map usually is: a runner clones what the
// coordinator names with an attempt into a copy it owns, so nothing has to be
// staged on the host. An enrollment is for the two cases where the host has
// something to say — Source names an existing checkout to work from instead,
// FetchRemoteURL a remote to use when no attempt supplies one, and BaseCommit
// pins the single commit this runner will accept.
type RepositoryConfig struct {
	Source         string `json:"source"`
	BaseCommit     string `json:"baseCommit,omitempty"`
	FetchRemoteURL string `json:"fetchRemoteURL,omitempty"`
}

// ResourceConfig names a preconfigured shared resource. Capacity is a count
// of simultaneous reservations; it does not cause the runner to provision the
// resource.
type ResourceConfig struct {
	Kind     string            `json:"kind,omitempty"`
	Capacity int               `json:"capacity,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// Config contains local runner identity, enrollment, persistence, and
// capability settings. It is intentionally independent of the Codex adapter.
type Config struct {
	ProtocolVersion string   `json:"protocolVersion,omitempty"`
	RunnerID        string   `json:"runnerID"`
	Version         string   `json:"version,omitempty"`
	Listen          string   `json:"listen,omitempty"`
	StateDir        string   `json:"stateDir"`
	TokenFile       string   `json:"tokenFile"`
	Token           string   `json:"-"`
	Toolchains      []string `json:"toolchains,omitempty"`
	Environment     []string `json:"environment,omitempty"`
	Verification    []string `json:"verificationCapabilities,omitempty"`
	// MaximumCapacity caps concurrent executions on this runner.
	// Zero (default) means unlimited concurrent executions; a positive value
	// enforces an explicit limit.
	MaximumCapacity int   `json:"maximumCapacity,omitempty"`
	MaxEvents       int   `json:"maxEvents,omitempty"`
	MaxEventBytes   int   `json:"maxEventBytes,omitempty"`
	MaxBodyBytes    int   `json:"maxBodyBytes,omitempty"`
	MaxArtifactSize int64 `json:"maxArtifactSize,omitempty"`
	// AttemptRetentionHours is how long a finished attempt (completed, failed
	// or cancelled) stays in durable state after its last update; default 7
	// days. ParkedAttemptRetentionHours is the same for an attempt parked on a
	// question or a restart (needs_input), which a caller may still resume;
	// default 30 days. MaxRetainedAttempts caps the finished-or-parked
	// attempts kept at once, oldest dropped first; default 200. See
	// retention.go.
	AttemptRetentionHours       int `json:"attemptRetentionHours,omitempty"`
	ParkedAttemptRetentionHours int `json:"parkedAttemptRetentionHours,omitempty"`
	MaxRetainedAttempts         int `json:"maxRetainedAttempts,omitempty"`
	// EnrolledFolders lists local host folders or git repositories validated
	// by the edge agent. Only folders listed here may be opened via
	// StartRequest.FolderWorkspace.
	EnrolledFolders []EnrolledFolder            `json:"enrolledFolders,omitempty"`
	Repositories    map[string]RepositoryConfig `json:"repositories,omitempty"`
	Resources       map[string]ResourceConfig   `json:"resources,omitempty"`
	// ElicitationParkTimeoutSeconds bounds how long an interactive ACP elicitation
	// stays parked in-band before cancelling the live RPC and falling back to
	// durable needs_input parking (default 30m).
	ElicitationParkTimeoutSeconds int `json:"elicitationParkTimeoutSeconds,omitempty"`
	// MCPProxy is the single runner-owned loopback MCP reverse proxy shared
	// with the harness adapter. When nil, server.New creates and owns one.
	MCPProxy *mcpproxy.Proxy `json:"-"`
	// ConfigPath, when set by the CLI, points to runner.json on disk so the
	// runner can atomically hot-reload enrolledFolders without restarting.
	ConfigPath string `json:"-"`
}

// EnrolledFolder is one host-validated local directory or git repository
// admitted by the edge agent for ACP harness sessions.
type EnrolledFolder struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	AllowDirect bool   `json:"allowDirect,omitempty"`
	DefaultMode string `json:"defaultMode,omitempty"`
	IsGitRepo   bool   `json:"isGitRepo,omitempty"`
}

// LoadConfig reads a JSON runner configuration. A missing path is equivalent
// to an empty configuration and is useful for callers that supply Config
// directly; the CLI requires a path when --config is set.
func LoadConfig(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read runner config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode runner config: %w", err)
	}
	return cfg, nil
}

func (c *Config) applyDefaults() error {
	if c.ProtocolVersion == "" {
		c.ProtocolVersion = runner.ProtocolVersion
	}
	if c.ProtocolVersion != runner.ProtocolVersion {
		return fmt.Errorf("unsupported runner protocol version %q", c.ProtocolVersion)
	}
	if c.RunnerID == "" {
		c.RunnerID = "railgrid-runner-" + runtime.GOOS + "-" + runtime.GOARCH
	}
	if c.Version == "" {
		c.Version = "dev"
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8787"
	}
	if c.StateDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("resolve default runner state directory: %w", err)
		}
		c.StateDir = filepath.Join(base, "railgrid-runner")
	}
	abs, err := filepath.Abs(c.StateDir)
	if err != nil {
		return fmt.Errorf("resolve runner state directory: %w", err)
	}
	c.StateDir = abs
	if c.MaximumCapacity < 0 {
		return errors.New("runner maximumCapacity cannot be negative")
	}
	if c.MaxEvents <= 0 {
		c.MaxEvents = defaultMaxEvents
	}
	if c.MaxEventBytes <= 0 {
		c.MaxEventBytes = defaultMaxEventBytes
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = defaultMaxBodyBytes
	}
	if c.MaxArtifactSize <= 0 {
		c.MaxArtifactSize = defaultMaxArtifactSize
	}
	if c.AttemptRetentionHours <= 0 {
		c.AttemptRetentionHours = defaultAttemptRetentionHours
	}
	if c.ParkedAttemptRetentionHours <= 0 {
		c.ParkedAttemptRetentionHours = defaultParkedAttemptRetentionHours
	}
	if c.ElicitationParkTimeoutSeconds < 0 {
		return errors.New("runner elicitationParkTimeoutSeconds cannot be negative")
	}
	if c.MaxRetainedAttempts <= 0 {
		c.MaxRetainedAttempts = defaultMaxRetainedAttempts
	}
	if c.TokenFile != "" {
		b, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return fmt.Errorf("read runner token file: %w", err)
		}
		c.Token = strings.TrimSpace(string(b))
	}
	if c.Token == "" {
		return errors.New("runner bearer token is empty")
	}
	if len(c.Token) > 4096 || strings.ContainsAny(c.Token, "\r\n \t") {
		return errors.New("runner bearer token contains invalid whitespace or is too long")
	}
	if !identifierPattern.MatchString(c.RunnerID) {
		return fmt.Errorf("runner ID %q is invalid", c.RunnerID)
	}
	if !isLoopbackListenAddress(c.Listen) {
		return fmt.Errorf("runner listen address %q is not loopback-only", c.Listen)
	}
	for id, repo := range c.Repositories {
		if !identifierPattern.MatchString(id) {
			return fmt.Errorf("repository ID %q is invalid", id)
		}
		if strings.TrimSpace(repo.Source) != "" {
			abs, err := filepath.Abs(repo.Source)
			if err != nil {
				return fmt.Errorf("resolve repository %q source: %w", id, err)
			}
			repo.Source = abs
		}
		if strings.TrimSpace(repo.FetchRemoteURL) != "" {
			remote, err := validateFetchRemoteURL(repo.FetchRemoteURL)
			if err != nil {
				return fmt.Errorf("repository %q fetch remote URL: %w", id, err)
			}
			repo.FetchRemoteURL = remote
		}
		c.Repositories[id] = repo
	}
	for name, resource := range c.Resources {
		if !identifierPattern.MatchString(name) {
			return fmt.Errorf("resource name %q is invalid", name)
		}
		if resource.Capacity < 0 {
			return fmt.Errorf("resource %q has negative capacity", name)
		}
		if resource.Capacity == 0 {
			resource.Capacity = 1
			c.Resources[name] = resource
		}
	}
	normalizedFolders, err := validateEnrolledFolders(c.EnrolledFolders)
	if err != nil {
		return err
	}
	c.EnrolledFolders = normalizedFolders
	return nil
}

func validateEnrolledFolders(folders []EnrolledFolder) ([]EnrolledFolder, error) {
	if len(folders) == 0 {
		return nil, nil
	}
	normalized := make([]EnrolledFolder, len(folders))
	seenFolders := map[string]struct{}{}
	for i, folder := range folders {
		if !identifierPattern.MatchString(folder.ID) {
			return nil, fmt.Errorf("enrolled folder ID %q is invalid", folder.ID)
		}
		if _, dup := seenFolders[folder.ID]; dup {
			return nil, fmt.Errorf("duplicate enrolled folder ID %q", folder.ID)
		}
		seenFolders[folder.ID] = struct{}{}
		if strings.TrimSpace(folder.Path) == "" || !filepath.IsAbs(folder.Path) || strings.ContainsRune(folder.Path, 0) {
			return nil, fmt.Errorf("enrolled folder %q path must be an absolute path", folder.ID)
		}
		folder.Path = filepath.Clean(folder.Path)
		if IsBlockedHostPath(folder.Path) {
			return nil, fmt.Errorf("enrolled folder %q path %q is a blocked system or sensitive directory", folder.ID, folder.Path)
		}
		if resolved, err := filepath.EvalSymlinks(folder.Path); err == nil && IsBlockedHostPath(resolved) {
			return nil, fmt.Errorf("enrolled folder %q path %q resolves to a blocked system or sensitive directory", folder.ID, resolved)
		}
		switch folder.DefaultMode {
		case "":
			folder.DefaultMode = "worktree"
		case "worktree", "direct":
		default:
			return nil, fmt.Errorf("enrolled folder %q defaultMode %q is invalid", folder.ID, folder.DefaultMode)
		}
		normalized[i] = folder
	}
	return normalized, nil
}

func isLoopbackListenAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func tokenEqual(expected, presented string) bool {
	if len(expected) != len(presented) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(presented)) == 1
}
