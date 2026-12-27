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

// Package client reaches one railgrid runner through the harness verb of the
// server edge it runs on, a LinuxServer or a MacOSServer, speaking the typed runner/v1 protocol in
// package runner.
//
// It exists once, next to the protocol types, because every add-on that
// dispatches to a runner needs the same three things and must not get any of
// them subtly different: a transport that cannot be downgraded, a coordinate
// that is rendered in one place, and an identity check that refuses a runner
// which is not the runner the caller was enrolled with.
//
// It owns no scheduler, mints no credentials, and holds no execution identity:
// the *rest.Config handed to New is the caller's own workspace identity, and
// every request this package makes is evaluated against it.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// Response bounds. A runner is a machine someone else administers, so every
// read from it is bounded: a caller that runs out of memory because a runner
// answered with a terabyte has lost the argument before it starts.
const (
	// jsonLimit bounds a protocol JSON document (a Receipt, Capabilities, or
	// an error body), in both directions.
	jsonLimit = 2 << 20
	// artifactLimit bounds one artifact download.
	artifactLimit = 32 << 20
	// eventStreamLimit bounds one event stream, across all of its events.
	eventStreamLimit = 64 << 20
)

// requestTimeout bounds one request end to end, including the body. The event
// stream fits inside it because the runner ends a stream itself after 30s of
// silence (server/http.go serveEvents), so a caller resumes from its last
// cursor rather than holding a connection open forever.
const requestTimeout = 5 * time.Minute

// discoveryTTL is how long a validated harness coordinate is reused.
//
// The alternative — re-reading the edge and re-checking the runner identity
// before every operation — costs two round trips per dispatch, which a busy
// coordinator pays on every Start. The window is short, and it is not the only
// protection: the coordinate is invalidated the moment an operation is answered
// with 401/403/404, which is exactly what an edge that was deleted or
// un-granted produces. See Invalidate.
const discoveryTTL = 30 * time.Second

// identifier is the shape of every protocol identity that reaches a URL path or
// a request body. It is deliberately narrower than a kube name: no dot
// segments, no separators, nothing that can be percent-decoded into either.
var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// EdgeRef addresses one enrolled runner.
//
// The coordinates are operator-owned enrollment, never task input: the tenant
// cluster, the server edge the runner runs on, the harness it serves, and the
// runner identity that must answer at the far end. All are checked before any
// operation is sent.
type EdgeRef struct {
	// Cluster is the tenant logical cluster the edge lives in.
	Cluster string
	// Kind is the edge's kind: KindLinuxServer, which an empty Kind means,
	// or KindMacOSServer, or KindWindowsServer.
	Kind string
	// Edge is the name of the server.
	Edge string
	// Harness is the harness whose runner is reached: "claude" or "codex".
	Harness string
	// RunnerID is the identity the runner must report for itself. Empty means
	// the caller pins the runner by the edge and harness alone and accepts
	// whichever runner the edge's agent serves there. The protocol version is
	// checked either way.
	RunnerID string
}

// Client invokes one enrolled runner. It is safe for concurrent use.
type Client struct {
	ref    EdgeRef
	http   *http.Client
	origin string

	// mu guards the cached coordinate only; requests are made outside it.
	mu      sync.Mutex
	base    string
	basedAt time.Time
	ttl     time.Duration
	nowFn   func() time.Time
}

// InputUpload is one in-memory file in an input-files-v1 staging batch. The
// caller owns the bytes; the client streams them directly to the runner.
type InputUpload struct {
	File runner.InputFile
	Data []byte
}

// InputStager is a capability check scoped to one dispatch. PrepareInputStager
// verifies the runner once; StageInputs can then upload the whole attempt
// manifest without repeating readiness calls for every file.
type InputStager struct {
	client *Client
	base   string
}

// Option adjusts how New validates the transport. There is deliberately no
// option that relaxes the credential, the proxy, the impersonation or the
// certificate rules: those are about WHO the call is made as, and a caller that
// wants them relaxed wants a different call.
type Option func(*options)

type options struct{ allowInsecureTLS bool }

// AllowInsecureTLS accepts a config with TLS verification disabled.
//
// It exists because refusing it here can be inconsistent rather than safer. An
// add-on is normally configured with the hub's CA, and then this never
// applies. But an operator who has deliberately pointed an add-on at a hub with
// verification off — a development stack with a self-signed certificate, which
// is what RAILGRID_HUB_INSECURE means — has already made that choice for every
// other call that add-on makes to the same hub, including the ones that carry
// its own identity. Refusing only the runner hop would not protect the harness
// credential; it would just make the feature unusable on that stack while the
// same channel carried everything else.
//
// It must be passed EXPLICITLY, by a caller that knows its own config is
// insecure. Nothing here infers it.
func AllowInsecureTLS() Option {
	return func(o *options) { o.allowInsecureTLS = true }
}

// New validates the transport and the enrollment and returns a client. It
// performs no I/O: discovery happens on the first operation, so constructing a
// client for a runner that is asleep is not itself an error.
//
// The config must be the caller's own workspace identity addressing the
// enrolled cluster's front door exactly, and nothing about it may weaken the
// connection: no plaintext or unverified TLS, no proxy, no exec or auth
// provider, no basic auth, no impersonation, no client certificate, and no
// redirects. A config carrying no credential at all is refused too — a bearer,
// a bearer file, or a WrapTransport that attaches a hub-minted, TTL'd token per
// request are the three shapes accepted.
//
// Each of those is refused with its own message. They are unrelated faults with
// unrelated fixes, and one sentence covering all of them tells a reader that
// something is wrong with their config without saying what.
func New(cfg *rest.Config, ref EdgeRef, opts ...Option) (*Client, error) {
	var options options
	for _, apply := range opts {
		apply(&options)
	}
	if cfg == nil {
		return nil, errors.New("runner client: a tenant rest.Config is required")
	}
	for _, value := range []string{ref.Cluster, ref.Edge, ref.Harness} {
		if !identifier.MatchString(value) {
			return nil, errors.New("runner client: enrollment requires valid cluster, edge, and harness identities")
		}
	}
	if _, ok := resourceOf(ref.Kind); !ok {
		return nil, fmt.Errorf("runner client: an edge of kind %q runs no harness; want %s, %s, or %s", ref.Kind, KindLinuxServer, KindMacOSServer, KindWindowsServer)
	}
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Path != "/clusters/"+ref.Cluster {
		return nil, errors.New("runner client: the tenant kubeconfig must address the enrolled HTTPS cluster exactly (https://host/clusters/" + ref.Cluster + ")")
	}
	if cfg.Insecure && !options.allowInsecureTLS {
		return nil, errors.New("runner client: this connection carries a harness credential, so unverified TLS is refused; supply the hub's CA, or pass AllowInsecureTLS if the caller already reaches this hub that way")
	}
	if cfg.Proxy != nil {
		return nil, errors.New("runner client: a proxy is refused; a runner call must go to the hub the enrollment names and nowhere else")
	}
	if cfg.ExecProvider != nil || cfg.AuthProvider != nil {
		return nil, errors.New("runner client: an exec or auth provider is refused; the credential must be one this process already holds, not one a helper mints on demand")
	}
	if cfg.Username != "" || cfg.Password != "" {
		return nil, errors.New("runner client: basic auth is refused; a runner call is made as a workspace identity, not as a user with a password")
	}
	if cfg.Impersonate.UserName != "" || len(cfg.Impersonate.Groups) != 0 || len(cfg.Impersonate.Extra) != 0 {
		return nil, errors.New("runner client: impersonation is refused; the call must be attributable to the identity making it")
	}
	if cfg.CertFile != "" || len(cfg.CertData) != 0 || cfg.KeyFile != "" || len(cfg.KeyData) != 0 {
		return nil, errors.New("runner client: a client certificate is refused; the credential must be a bearer so it can be TTL'd and revoked")
	}
	if cfg.BearerToken == "" && cfg.BearerTokenFile == "" && cfg.WrapTransport == nil {
		return nil, errors.New("runner client: the config carries no credential; supply a bearer token, a bearer token file, or a WrapTransport that attaches one per request")
	}
	safe := rest.CopyConfig(cfg)
	safe.Timeout = requestTimeout
	httpClient, err := rest.HTTPClientFor(safe)
	if err != nil {
		return nil, err
	}
	// A redirect would re-send the tenant bearer to a host nobody validated,
	// including on the requests that merely read the edge.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("runner transport redirects are forbidden")
	}
	return &Client{
		ref:    ref,
		http:   httpClient,
		origin: u.Scheme + "://" + u.Host,
		ttl:    discoveryTTL,
		nowFn:  time.Now,
	}, nil
}

// Invalidate drops the cached harness coordinate so the next operation
// re-discovers and re-checks it. It is called automatically when an operation is
// answered with 401, 403, or 404 — the statuses a deleted or un-granted edge
// produces — and is exported so a caller that learns of a
// change some other way can force the same re-check.
//
// Nothing is retried on invalidation: a mutation that failed has an unknown
// outcome, and re-sending it is the coordinator's decision to make with Inspect,
// not this package's.
func (c *Client) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base = ""
	c.basedAt = time.Time{}
}

func (c *Client) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *Client) cachedBase() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.base == "" || c.now().Sub(c.basedAt) >= c.ttl {
		return ""
	}
	return c.base
}

// discover returns the validated harness coordinate, reading it from the cache
// when it is still fresh.
//
// A cold discovery is two checks, in this order, because the first makes the
// second meaningful: the edge object says it offers the harness; then the
// runner behind the harness verb says it is the enrolled runner and speaks this
// protocol. Only then may an operation be sent.
func (c *Client) discover(ctx context.Context) (string, error) {
	if base := c.cachedBase(); base != "" {
		return base, nil
	}
	resp, err := c.do(ctx, http.MethodGet, objectPath(c.ref), nil)
	if err != nil {
		return "", err
	}
	var edge unstructured.Unstructured
	if err := readJSON(resp, &edge.Object); err != nil {
		return "", err
	}
	base, err := offeredHarness(c.ref, &edge)
	if err != nil {
		return "", err
	}
	if _, err := c.capabilities(ctx, base); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.base, c.basedAt = base, c.now()
	c.mu.Unlock()
	return base, nil
}

// capabilities reads the runner's capabilities through base and verifies that
// the runner which answered is the enrolled one.
func (c *Client) capabilities(ctx context.Context, base string) (runner.Capabilities, error) {
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/capabilities", nil)
	if err != nil {
		return runner.Capabilities{}, err
	}
	var caps runner.Capabilities
	if err := readJSON(resp, &caps); err != nil {
		return runner.Capabilities{}, err
	}
	if caps.ProtocolVersion != runner.ProtocolVersion || (c.ref.RunnerID != "" && caps.RunnerID != c.ref.RunnerID) {
		return runner.Capabilities{}, &IdentityError{Reported: caps.RunnerID, Enrolled: c.ref.RunnerID, Protocol: caps.ProtocolVersion}
	}
	return caps, nil
}

// Capabilities reports what the enrolled runner can do right now. The
// coordinate may be cached but the capabilities never are: readiness and
// capacity are what a caller asks this question to learn.
func (c *Client) Capabilities(ctx context.Context) (runner.Capabilities, error) {
	base, err := c.discover(ctx)
	if err != nil {
		return runner.Capabilities{}, err
	}
	return c.capabilities(ctx, base)
}

// Start dispatches an approved attempt. A failure is never retried here: the
// outcome of a failed mutation is unknown, and Inspect is the authority.
func (c *Client) Start(ctx context.Context, req runner.StartRequest) (runner.Receipt, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.Receipt{}, err
	}
	if err := validateMutation(req.RequestID, req.TaskID, req.AttemptID, req.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	if err := runner.ValidateInputFiles(req.InputFiles); err != nil {
		return runner.Receipt{}, err
	}
	if len(req.InputFiles) > 0 {
		if err := c.requireInputFiles(ctx); err != nil {
			return runner.Receipt{}, &PreDispatchError{Cause: err}
		}
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.Receipt{}, &PreDispatchError{Cause: err}
	}
	receipt, err := c.post(ctx, base+"/runner/v1/attempts", req)
	if err != nil {
		return runner.Receipt{}, err
	}
	if receipt.ProtocolVersion != req.ProtocolVersion || receipt.TaskID != req.TaskID ||
		receipt.AttemptID != req.AttemptID || receipt.AttemptEpoch != req.AttemptEpoch || receipt.Phase == "" {
		return runner.Receipt{}, fmt.Errorf("%w: start response has incomplete or mismatched attempt identity", ErrMutationReceiptUnavailable)
	}
	return receipt, nil
}

// StageInput streams one attempt file to the runner before Start. The file
// metadata is carried in a bounded header, while the bytes stay out of JSON
// bodies and durable runner state. Repeating the same upload is safe; changing
// the bytes or metadata under the same attempt/file identity is refused.
func (c *Client) StageInput(ctx context.Context, attemptID string, file runner.InputFile, body io.Reader) error {
	if !identifier.MatchString(attemptID) {
		return errors.New("runner client: a valid attempt ID is required")
	}
	if err := runner.ValidateInputFile(file); err != nil {
		return err
	}
	if body == nil {
		return errors.New("runner client: an input reader is required")
	}
	stager, err := c.PrepareInputStager(ctx)
	if err != nil {
		return err
	}
	return c.stageInputAt(ctx, stager.base, attemptID, file, body)
}

// StageInputs validates the complete manifest and its bytes before the first
// upload, then stages the files through a dispatch-scoped capability check.
func (s *InputStager) StageInputs(ctx context.Context, attemptID string, uploads []InputUpload) error {
	if s == nil || s.client == nil || s.base == "" {
		return errors.New("runner client: an input stager is required")
	}
	if len(uploads) == 0 {
		return nil
	}
	if !identifier.MatchString(attemptID) {
		return errors.New("runner client: a valid attempt ID is required")
	}
	files := make([]runner.InputFile, len(uploads))
	for i, upload := range uploads {
		files[i] = upload.File
	}
	if err := runner.ValidateInputFiles(files); err != nil {
		return err
	}
	for _, upload := range uploads {
		if int64(len(upload.Data)) != upload.File.Size {
			return fmt.Errorf("runner client: input %q does not match its declared size", upload.File.ID)
		}
		digest := sha256.Sum256(upload.Data)
		if upload.File.Digest != "sha256:"+hex.EncodeToString(digest[:]) {
			return fmt.Errorf("runner client: input %q does not match its declared digest", upload.File.ID)
		}
	}
	for _, upload := range uploads {
		if err := s.client.stageInputAt(ctx, s.base, attemptID, upload.File, bytes.NewReader(upload.Data)); err != nil {
			return err
		}
	}
	return nil
}

// StageInputs stages a complete batch using one readiness and capability
// check. Callers that need to validate capability before creating durable run
// state should retain the returned InputStager for that dispatch instead.
func (c *Client) StageInputs(ctx context.Context, attemptID string, uploads []InputUpload) error {
	if len(uploads) == 0 {
		return nil
	}
	stager, err := c.PrepareInputStager(ctx)
	if err != nil {
		return err
	}
	return stager.StageInputs(ctx, attemptID, uploads)
}

// PrepareInputStager verifies readiness and input-files-v1 once and returns a
// short-lived uploader for one dispatch. It deliberately does not cache the
// capability on Client, whose Capabilities method reports current runner state.
func (c *Client) PrepareInputStager(ctx context.Context) (*InputStager, error) {
	base, err := c.discover(ctx)
	if err != nil {
		return nil, err
	}
	caps, err := c.capabilities(ctx, base)
	if err != nil {
		return nil, err
	}
	if !caps.Ready {
		message := "runner is not ready to stage input files"
		if len(caps.Reasons) > 0 {
			message += ": " + strings.Join(caps.Reasons, "; ")
		}
		return nil, &runner.Error{Code: runner.ErrorUnavailable, Retryable: true, Message: message}
	}
	for _, capability := range caps.Verification {
		if capability == runner.InputFilesCapability {
			return &InputStager{client: c, base: base}, nil
		}
	}
	return nil, &runner.Error{Code: runner.ErrorUnsupportedCapability, Message: "runner does not support " + runner.InputFilesCapability}
}

func (c *Client) stageInputAt(ctx context.Context, base, attemptID string, file runner.InputFile, body io.Reader) error {
	metadata, err := json.Marshal(file)
	if err != nil {
		return err
	}
	if len(metadata) > 4096 {
		return errors.New("runner client: input metadata exceeds the 4KiB limit")
	}
	path := base + "/runner/v1/attempts/" + attemptID + "/inputs/" + file.ID
	headers := make(http.Header)
	headers.Set("Content-Type", "application/octet-stream")
	headers.Set("X-Railgrid-Input-Metadata", base64.RawURLEncoding.EncodeToString(metadata))
	resp, err := c.doReader(ctx, http.MethodPut, path, body, file.Size, headers)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *Client) requireInputFiles(ctx context.Context) error {
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return err
	}
	for _, capability := range caps.Verification {
		if capability == runner.InputFilesCapability {
			return nil
		}
	}
	return &runner.Error{Code: runner.ErrorUnsupportedCapability, Message: "runner does not support " + runner.InputFilesCapability}
}

// Inspect reads the durable receipt of one attempt. It is the reconciliation
// path: whenever a mutation or a stream fails with an unknown outcome, the
// receipt is what says what actually happened.
func (c *Client) Inspect(ctx context.Context, attemptID string) (runner.Receipt, error) {
	base, err := c.attemptBase(ctx, attemptID)
	if err != nil {
		return runner.Receipt{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, base, nil)
	if err != nil {
		return runner.Receipt{}, err
	}
	var receipt runner.Receipt
	if err := readJSON(resp, &receipt); err != nil {
		return runner.Receipt{}, err
	}
	return receipt, nil
}

// Cancel asks the runner to stop an attempt.
func (c *Client) Cancel(ctx context.Context, req runner.CancelRequest) (runner.Receipt, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.Receipt{}, err
	}
	if err := validateMutation(req.RequestID, req.TaskID, req.AttemptID, req.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	base, err := c.attemptBase(ctx, req.AttemptID)
	if err != nil {
		return runner.Receipt{}, err
	}
	return c.post(ctx, base+"/cancel", req)
}

// Resume continues an attempt that is waiting for input.
func (c *Client) Resume(ctx context.Context, req runner.ResumeRequest) (runner.Receipt, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.Receipt{}, err
	}
	if err := validateMutation(req.RequestID, req.TaskID, req.AttemptID, req.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	base, err := c.attemptBase(ctx, req.AttemptID)
	if err != nil {
		return runner.Receipt{}, err
	}
	return c.post(ctx, base+"/resume", req)
}

// Steer delivers a mid-turn user steering message to an active attempt.
func (c *Client) Steer(ctx context.Context, req runner.SteerRequest) (runner.Receipt, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.Receipt{}, err
	}
	if err := validateMutation(req.RequestID, req.TaskID, req.AttemptID, req.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	base, err := c.attemptBase(ctx, req.AttemptID)
	if err != nil {
		return runner.Receipt{}, err
	}
	return c.post(ctx, base+"/steer", req)
}

// RefreshMCPTokens updates the in-memory upstream bearer tokens used by a live
// attempt's local MCP auth proxy on the runner.
func (c *Client) RefreshMCPTokens(ctx context.Context, req runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.Receipt{}, err
	}
	if err := validateMutation(req.RequestID, req.TaskID, req.AttemptID, req.AttemptEpoch); err != nil {
		return runner.Receipt{}, err
	}
	base, err := c.attemptBase(ctx, req.AttemptID)
	if err != nil {
		return runner.Receipt{}, err
	}
	return c.post(ctx, base+"/mcp-tokens", req)
}

// Artifact copies one artifact's bytes into w and returns its metadata as the
// runner served it.
//
// The digest is recomputed while copying and a mismatch is an error: an artifact
// is immutable by contract, and a body that does not hash to the digest the
// runner announced is not that artifact. Only ID, Digest, Length, and MediaType
// are carried on the wire; Name and CreatedAt live on the receipt, so they are
// left zero here rather than invented.
func (c *Client) Artifact(ctx context.Context, attemptID, artifactID string, w io.Writer) (runner.Artifact, error) {
	if w == nil {
		return runner.Artifact{}, errors.New("runner client: an artifact writer is required")
	}
	if !identifier.MatchString(artifactID) {
		return runner.Artifact{}, errors.New("runner client: a valid artifact ID is required")
	}
	base, err := c.attemptBase(ctx, attemptID)
	if err != nil {
		return runner.Artifact{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/artifacts/"+artifactID, nil)
	if err != nil {
		return runner.Artifact{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(w, digest), io.LimitReader(resp.Body, artifactLimit+1))
	if err != nil {
		return runner.Artifact{}, err
	}
	if written > artifactLimit {
		return runner.Artifact{}, errors.New("runner client: artifact exceeds the 32MiB limit; reconcile with Inspect")
	}
	got := "sha256:" + hex.EncodeToString(digest.Sum(nil))
	if announced := resp.Header.Get("Digest"); announced != "" && announced != got {
		return runner.Artifact{}, fmt.Errorf("runner client: artifact %q hashes to %s but the runner announced %s", artifactID, got, announced)
	}
	return runner.Artifact{
		ID:        artifactID,
		Digest:    got,
		Length:    written,
		MediaType: resp.Header.Get("Content-Type"),
	}, nil
}

// Events streams an attempt's events from after (exclusive). A caller resumes
// with the last cursor it saw; passing 0 replays from the beginning of what the
// runner still holds.
//
// The caller must Close the returned stream.
func (c *Client) Events(ctx context.Context, attemptID string, after uint64) (*EventStream, error) {
	base, err := c.attemptBase(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/events?after="+strconv.FormatUint(after, 10), nil)
	if err != nil {
		return nil, err
	}
	return newEventStream(resp.Body, after), nil
}

// attemptBase discovers the coordinate and appends one attempt's path.
func (c *Client) attemptBase(ctx context.Context, attemptID string) (string, error) {
	if !identifier.MatchString(attemptID) {
		return "", errors.New("runner client: a valid attempt ID is required")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return "", err
	}
	return base + "/runner/v1/attempts/" + attemptID, nil
}

func (c *Client) post(ctx context.Context, path string, body any) (runner.Receipt, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return runner.Receipt{}, err
	}
	if len(encoded) > jsonLimit {
		return runner.Receipt{}, errors.New("runner client: the request exceeds the 2MiB protocol limit")
	}
	resp, err := c.do(ctx, http.MethodPost, path, encoded)
	if err != nil {
		return runner.Receipt{}, err
	}
	var receipt runner.Receipt
	if err := readJSON(resp, &receipt); err != nil {
		return runner.Receipt{}, fmt.Errorf("%w: %w", ErrMutationReceiptUnavailable, err)
	}
	return receipt, nil
}

// do performs one request and returns a response only for a 2xx. The body of a
// failed response is read, bounded, and turned into the most specific error
// available; the caller therefore never has to close a body it did not get.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	headers := make(http.Header)
	if body != nil {
		headers.Set("Content-Type", "application/json")
	}
	length := int64(-1)
	if body != nil {
		length = int64(len(body))
	}
	return c.doReader(ctx, method, path, reader, length, headers)
}

func (c *Client) doReader(ctx context.Context, method, path string, body io.Reader, contentLength int64, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil && contentLength >= 0 {
		req.ContentLength = contentLength
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("runner transport failed; Inspect before retrying a mutation: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		failure, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			// The cached coordinate may be the reason: an edge that was
			// deleted or un-granted answers exactly like this. Drop it so
			// the next operation re-discovers and re-checks.
			c.Invalidate()
		}
		return nil, responseError(resp.StatusCode, failure)
	}
	return resp, nil
}

// readJSON decodes a bounded protocol document and closes the body.
func readJSON(resp *http.Response, target any) error {
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, jsonLimit+1))
	if err != nil {
		return err
	}
	if len(body) > jsonLimit {
		return errors.New("runner client: the response exceeds the 2MiB protocol limit")
	}
	return json.Unmarshal(body, target)
}

// stampProtocol fills in the protocol version this package implements and
// refuses any other. A caller cannot usefully choose it — the types it just
// populated ARE runner/v1 — and the runner rejects a request that omits it, so
// stamping it is the difference between a typed client and a footgun.
func stampProtocol(version *string) error {
	if *version == "" {
		*version = runner.ProtocolVersion
		return nil
	}
	if *version != runner.ProtocolVersion {
		return fmt.Errorf("runner client: this client speaks %s, not %q", runner.ProtocolVersion, *version)
	}
	return nil
}

// validateMutation refuses a mutation that is missing the identity the runner
// uses to make it idempotent. Without all four, a retry after a transport
// failure cannot be recognised as the same request, which is how one approved
// attempt becomes two executions.
func validateMutation(requestID, taskID, attemptID string, epoch uint64) error {
	if !identifier.MatchString(requestID) || !identifier.MatchString(taskID) || !identifier.MatchString(attemptID) || epoch == 0 {
		return errors.New("runner client: a mutation requires a full request/task/attempt identity and a nonzero attempt epoch")
	}
	return nil
}

// FolderGitStatus reads the bounded git status of one folder in a session workspace.
func (c *Client) FolderGitStatus(ctx context.Context, workspaceKey, folderID, mode string) (runner.WorkspaceGitStatus, error) {
	if !identifier.MatchString(workspaceKey) || !identifier.MatchString(folderID) {
		return runner.WorkspaceGitStatus{}, errors.New("runner client: workspaceKey and folderID must be valid identifiers")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.WorkspaceGitStatus{}, err
	}
	q := url.Values{"folderId": {folderID}}
	if mode != "" {
		q.Set("mode", mode)
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folder-workspaces/"+workspaceKey+"/git/status?"+q.Encode(), nil)
	if err != nil {
		return runner.WorkspaceGitStatus{}, err
	}
	var out runner.WorkspaceGitStatus
	if err := readJSON(resp, &out); err != nil {
		return runner.WorkspaceGitStatus{}, err
	}
	return out, nil
}

// FolderGitDiff reads a bounded unified diff for one folder (or file) in a session workspace.
func (c *Client) FolderGitDiff(ctx context.Context, workspaceKey, folderID, mode, relPath, scope string) (runner.WorkspaceGitDiff, error) {
	if !identifier.MatchString(workspaceKey) || !identifier.MatchString(folderID) {
		return runner.WorkspaceGitDiff{}, errors.New("runner client: workspaceKey and folderID must be valid identifiers")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	q := url.Values{"folderId": {folderID}}
	if mode != "" {
		q.Set("mode", mode)
	}
	if relPath != "" {
		q.Set("path", relPath)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folder-workspaces/"+workspaceKey+"/git/diff?"+q.Encode(), nil)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	var out runner.WorkspaceGitDiff
	if err := readJSON(resp, &out); err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	return out, nil
}

// FolderFilesList reads a bounded single-directory listing inside one folder of a session workspace.
func (c *Client) FolderFilesList(ctx context.Context, workspaceKey, folderID, mode, relPath string) (runner.WorkspaceFileList, error) {
	if !identifier.MatchString(workspaceKey) || !identifier.MatchString(folderID) {
		return runner.WorkspaceFileList{}, errors.New("runner client: workspaceKey and folderID must be valid identifiers")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.WorkspaceFileList{}, err
	}
	q := url.Values{"folderId": {folderID}}
	if mode != "" {
		q.Set("mode", mode)
	}
	if relPath != "" {
		q.Set("path", relPath)
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folder-workspaces/"+workspaceKey+"/files/list?"+q.Encode(), nil)
	if err != nil {
		return runner.WorkspaceFileList{}, err
	}
	var out runner.WorkspaceFileList
	if err := readJSON(resp, &out); err != nil {
		return runner.WorkspaceFileList{}, err
	}
	return out, nil
}

// FolderFileRead reads a bounded preview of one file inside a folder of a session workspace.
func (c *Client) FolderFileRead(ctx context.Context, workspaceKey, folderID, mode, relPath string) (runner.WorkspaceFileContent, error) {
	if !identifier.MatchString(workspaceKey) || !identifier.MatchString(folderID) {
		return runner.WorkspaceFileContent{}, errors.New("runner client: workspaceKey and folderID must be valid identifiers")
	}
	if strings.TrimSpace(relPath) == "" {
		return runner.WorkspaceFileContent{}, errors.New("runner client: relPath is required")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	q := url.Values{"folderId": {folderID}, "path": {relPath}}
	if mode != "" {
		q.Set("mode", mode)
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folder-workspaces/"+workspaceKey+"/files/read?"+q.Encode(), nil)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	var out runner.WorkspaceFileContent
	if err := readJSON(resp, &out); err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	return out, nil
}

// FolderFilesResolve asks the runner which candidate paths resolve to existing regular files
// inside one folder of a session workspace.
func (c *Client) FolderFilesResolve(ctx context.Context, workspaceKey, folderID, mode string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
	if !identifier.MatchString(workspaceKey) || !identifier.MatchString(folderID) {
		return runner.WorkspaceFileResolveResponse{}, errors.New("runner client: workspaceKey and folderID must be valid identifiers")
	}
	if len(paths) == 0 {
		return runner.WorkspaceFileResolveResponse{Matches: []runner.WorkspaceFileResolveMatch{}}, nil
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.WorkspaceFileResolveResponse{}, err
	}
	q := url.Values{"folderId": {folderID}}
	if mode != "" {
		q.Set("mode", mode)
	}
	body, err := json.Marshal(runner.WorkspaceFileResolveRequest{Paths: paths})
	if err != nil {
		return runner.WorkspaceFileResolveResponse{}, err
	}
	resp, err := c.do(ctx, http.MethodPost, base+"/runner/v1/folder-workspaces/"+workspaceKey+"/files/resolve?"+q.Encode(), body)
	if err != nil {
		return runner.WorkspaceFileResolveResponse{}, err
	}
	var out runner.WorkspaceFileResolveResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.WorkspaceFileResolveResponse{}, err
	}
	if out.Matches == nil {
		out.Matches = []runner.WorkspaceFileResolveMatch{}
	}
	return out, nil
}

// DeleteFolderWorkspace removes managed git worktree(s) for workspaceKey on the runner.
func (c *Client) DeleteFolderWorkspace(ctx context.Context, workspaceKey string) error {
	if !identifier.MatchString(workspaceKey) {
		return errors.New("runner client: workspaceKey must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodDelete, base+"/runner/v1/folder-workspaces/"+workspaceKey, nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// BrowseFolders lists subdirectories on the edge host (defaulting to $HOME).
func (c *Client) BrowseFolders(ctx context.Context, dirPath string) (runner.FolderBrowseResponse, error) {
	base, err := c.discover(ctx)
	if err != nil {
		return runner.FolderBrowseResponse{}, err
	}
	u := base + "/runner/v1/folders/browse"
	if strings.TrimSpace(dirPath) != "" {
		u += "?" + url.Values{"path": {strings.TrimSpace(dirPath)}}.Encode()
	}
	resp, err := c.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return runner.FolderBrowseResponse{}, err
	}
	var out runner.FolderBrowseResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.FolderBrowseResponse{}, err
	}
	return out, nil
}

// ListFolderBranches lists local and remote git branches for an enrolled folder.
func (c *Client) ListFolderBranches(ctx context.Context, folderID string) (runner.FolderBranchesResponse, error) {
	if !identifier.MatchString(folderID) {
		return runner.FolderBranchesResponse{}, errors.New("runner client: folderID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.FolderBranchesResponse{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folders/"+url.PathEscape(folderID)+"/branches", nil)
	if err != nil {
		return runner.FolderBranchesResponse{}, err
	}
	var out runner.FolderBranchesResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.FolderBranchesResponse{}, err
	}
	return out, nil
}

// SessionMeta queries pre-turn ACP configOptions and availableCommands for an
// enrolled folderID (or empty string for global harness defaults).
func (c *Client) SessionMeta(ctx context.Context, folderID string) (runner.SessionMetaResponse, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID != "" && !identifier.MatchString(folderID) {
		return runner.SessionMetaResponse{}, errors.New("runner client: folderID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.SessionMetaResponse{}, err
	}
	u := base + "/runner/v1/session-meta"
	if folderID != "" {
		u += "?" + url.Values{"folderId": {folderID}}.Encode()
	}
	resp, err := c.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return runner.SessionMetaResponse{}, err
	}
	var out runner.SessionMetaResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.SessionMetaResponse{}, err
	}
	return out, nil
}

// ListFolderWorkspaces lists managed and external git worktrees eligible for reuse.
func (c *Client) ListFolderWorkspaces(ctx context.Context, primaryFolderID string, additionalFolderIDs []string) (runner.FolderWorktreesResponse, error) {
	if !identifier.MatchString(primaryFolderID) {
		return runner.FolderWorktreesResponse{}, errors.New("runner client: primaryFolderID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.FolderWorktreesResponse{}, err
	}
	q := url.Values{"primaryFolderId": {primaryFolderID}}
	if len(additionalFolderIDs) > 0 {
		q.Set("additionalFolderIds", strings.Join(additionalFolderIDs, ","))
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/folder-workspaces?"+q.Encode(), nil)
	if err != nil {
		return runner.FolderWorktreesResponse{}, err
	}
	var out runner.FolderWorktreesResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.FolderWorktreesResponse{}, err
	}
	return out, nil
}

// OpenSession opens or attaches a first-class logical ACP session on the runner
// without executing a prompt turn.
func (c *Client) OpenSession(ctx context.Context, req runner.OpenSessionRequest) (runner.SessionInfo, error) {
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return runner.SessionInfo{}, err
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	if len(body) > jsonLimit {
		return runner.SessionInfo{}, fmt.Errorf("runner client: open session request exceeds %d bytes", jsonLimit)
	}
	resp, err := c.do(ctx, http.MethodPost, base+"/runner/v1/sessions", body)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	var out runner.SessionInfo
	if err := readJSON(resp, &out); err != nil {
		return runner.SessionInfo{}, err
	}
	return out, nil
}

// GetSession returns the logical state of sessionID without waking a hibernated
// ACP process.
func (c *Client) GetSession(ctx context.Context, sessionID string) (runner.SessionInfo, error) {
	if !identifier.MatchString(sessionID) {
		return runner.SessionInfo{}, errors.New("runner client: sessionID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, base+"/runner/v1/sessions/"+url.PathEscape(sessionID), nil)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	var out runner.SessionInfo
	if err := readJSON(resp, &out); err != nil {
		return runner.SessionInfo{}, err
	}
	return out, nil
}

// RefreshSessionMCPTokens rotates upstream MCP bearer tokens on a logical
// session's single loopback MCP proxy.
func (c *Client) RefreshSessionMCPTokens(ctx context.Context, sessionID string, req runner.RefreshSessionMCPTokensRequest) error {
	if !identifier.MatchString(sessionID) {
		return errors.New("runner client: sessionID must be a valid identifier")
	}
	if err := stampProtocol(&req.ProtocolVersion); err != nil {
		return err
	}
	base, err := c.discover(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(body) > jsonLimit {
		return fmt.Errorf("runner client: refresh session mcp tokens request exceeds %d bytes", jsonLimit)
	}
	resp, err := c.do(ctx, http.MethodPost, base+"/runner/v1/sessions/"+url.PathEscape(sessionID)+"/mcp-tokens", body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, jsonLimit))
	_ = resp.Body.Close()
	return nil
}

// SetSessionConfig updates a live configuration option on a logical ACP session.
func (c *Client) SetSessionConfig(ctx context.Context, sessionID string, req runner.SessionConfigRequest) (runner.SessionConfigResponse, error) {
	if !identifier.MatchString(sessionID) {
		return runner.SessionConfigResponse{}, errors.New("runner client: sessionID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return runner.SessionConfigResponse{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return runner.SessionConfigResponse{}, err
	}
	if len(body) > jsonLimit {
		return runner.SessionConfigResponse{}, fmt.Errorf("runner client: set session config request exceeds %d bytes", jsonLimit)
	}
	resp, err := c.do(ctx, http.MethodPost, base+"/runner/v1/sessions/"+url.PathEscape(sessionID)+"/config", body)
	if err != nil {
		return runner.SessionConfigResponse{}, err
	}
	var out runner.SessionConfigResponse
	if err := readJSON(resp, &out); err != nil {
		return runner.SessionConfigResponse{}, err
	}
	return out, nil
}

// CloseSession stops and evicts a pooled ACP session on the runner.
func (c *Client) CloseSession(ctx context.Context, sessionID string) error {
	if !identifier.MatchString(sessionID) {
		return errors.New("runner client: sessionID must be a valid identifier")
	}
	base, err := c.discover(ctx)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodDelete, base+"/runner/v1/sessions/"+url.PathEscape(sessionID), nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}
