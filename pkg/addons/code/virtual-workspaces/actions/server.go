// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

// Package actions serves the code add-on's verbs: caller-authorized actions
// bound to a Repository, a Connection or a PullRequest.
//
// Every verb is a kcp custom subresource on the add-on's APIExport, reached as
//
//	/clusters/{id}/apis/code.railgrid.ai/v1alpha1/{repositories|connections|pullrequests}/{name}/{verb}
//
// kcp authenticates the caller, authorizes the verb with ordinary RBAC and
// forwards the request to the add-on's server, which asks kcp again, in the
// workspace: who the caller is, whether they may use the verb, and whether
// they may get the object (sdk/virtualworkspace). By the time a verb reaches
// this package the request and the caller are in its context, and there is no
// bearer on it.
//
// What is left here is what only this add-on knows: reading the bound object
// as the add-on, through its export's virtual workspace; pinning the caller's
// input against that read; resolving the Connection's credential; and
// dispatching to a git backend, inside the bounds of the verb's wire contract
// (wire.go).
package actions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitbundle"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/snapshotstore"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// StageSnapshot uploads a git bundle: its body carries a base64 bundle far
// past the 1 MiB every other verb takes inline.
const StageSnapshot = "stage-snapshot"

// MaxInputBytes bounds the stage-snapshot body: a 25 MiB decoded bundle plus
// its base64 expansion and the surrounding JSON.
const MaxInputBytes = 36 << 20

// MaxCatalogInputBytes is the largest input a verb takes inline (1 MiB);
// anything larger is staged first and named by reference.
const MaxCatalogInputBytes = 1 << 20

// MaxOutputBytes is the output bound shared by every verb.
const MaxOutputBytes = 512 << 10

// actionTimeout bounds one verb: the upload, the backend call and the encode
// together.
const actionTimeout = 180 * time.Second

// ContractVersion is the version of the verbs' wire contract, which every
// envelope carries as actionVersion. The path does not carry it.
const ContractVersion = "v1"

// served maps each verb on a Repository to its limits. A verb missing from
// this map is not served; each one is also a "repositories/<verb>" entry of
// the APIExport (assets/kcp/apiexport.yaml), which a test keeps in step.
var served = map[string]Limits{
	"branch-list":         jsonAction(50),
	"branch-head":         jsonAction(50),
	"find-pull-request":   jsonAction(50),
	"pull-request":        jsonAction(50),
	"pull-request-list":   jsonAction(50),
	"create-pull-request": jsonAction(50),
	"feedback":            jsonAction(2000),
	"comment-list":        jsonAction(50),
	"prepare-snapshot":    jsonAction(50),
	"publish-snapshot":    jsonAction(50),
	// commit takes the whole 1 MiB a verb takes inline: a small
	// generated app fits inline, and anything larger arrives as a bundleRef
	// staged through StageCommitBundle.
	Commit: {
		Timeout:        actionTimeout,
		MaxInputBytes:  MaxCatalogInputBytes,
		MaxOutputBytes: MaxOutputBytes,
		MaxResultItems: 50,
	},
	StageCommitBundle: {
		Timeout:        actionTimeout,
		MaxInputBytes:  MaxCommitBundleInputBytes,
		MaxOutputBytes: MaxOutputBytes,
	},
	StageSnapshot: {
		Timeout:        actionTimeout,
		MaxInputBytes:  MaxInputBytes,
		MaxOutputBytes: MaxOutputBytes,
	},
	// checkout is the large-transfer verb in the other direction: a small
	// input, and up to a whole source tree back (checkout.go).
	Checkout: {
		Timeout:        actionTimeout,
		MaxInputBytes:  64 << 10,
		MaxOutputBytes: MaxCheckoutOutputBytes,
	},
	// mint-clone-token is bound to a Repository, so it is served here rather
	// than in connectionActions: the grant to clone one repository must not
	// follow from a grant on the Connection every repository shares.
	MintCloneToken: {
		Timeout:        actionTimeout,
		MaxInputBytes:  64 << 10,
		MaxOutputBytes: MaxOutputBytes,
	},
}

var pullRequestActions = map[string]Limits{
	"submit-review":  jsonAction(50),
	"upsert-comment": jsonAction(50),
	"ready":          jsonAction(50),
}

func jsonAction(items int64) Limits {
	return Limits{
		Timeout:        actionTimeout,
		MaxInputBytes:  64 << 10,
		MaxOutputBytes: MaxOutputBytes,
		MaxResultItems: items,
	}
}

// MintRegistryToken is bound to a Connection rather than a Repository: it
// hands a consumer a pull credential for that Connection's
// container registry, so the credential itself never leaves this provider.
// See tenant/registry_token.go for why it exists.
const MintRegistryToken = "mint-registry-token"

// RepositoryList lists what a Connection's credential reaches on its git host,
// so a repository to import is picked rather than typed. It is bound to the
// Connection: what it names is not in the workspace yet.
const RepositoryList = "repository-list"

// connectionActions are the actions bound to connections/{name} instead of
// repositories/{name}. kcp therefore authorizes connections/{action}, and a
// grant on a repository action never reaches one of these.
var connectionActions = map[string]Limits{
	RepositoryList: jsonAction(100),
	MintRegistryToken: {
		Timeout:        actionTimeout,
		MaxInputBytes:  64 << 10,
		MaxOutputBytes: MaxOutputBytes,
	},
}

// snapshotActions share one memory admission slot: decoding, staging and
// loading a bundle all hold it, including any git subprocess using it.
var snapshotActions = map[string]bool{
	StageSnapshot:      true,
	StageCommitBundle:  true,
	"prepare-snapshot": true,
	"publish-snapshot": true,
}

// statusFor maps a typed action failure to its HTTP status. Every code here
// is one this package produces; anything else is treated as a backend outcome
// that did not settle.
var errorStatusFor = map[string]int{
	"invalid_action_input":         http.StatusBadRequest,
	"review_operation_conflict":    http.StatusConflict,
	"operation_history_full":       http.StatusConflict,
	"action_forbidden":             http.StatusForbidden,
	"action_not_found":             http.StatusNotFound,
	"identity_conflict":            http.StatusConflict,
	"unsupported_provider":         http.StatusUnprocessableEntity,
	"unsupported_action":           http.StatusUnprocessableEntity,
	"invalid_snapshot":             http.StatusUnprocessableEntity,
	"snapshot_unavailable":         http.StatusUnprocessableEntity,
	"bundle_unavailable":           http.StatusUnprocessableEntity,
	"bundle_quota_exceeded":        http.StatusTooManyRequests,
	"clone_token_unavailable":      http.StatusBadGateway,
	"commit_request_conflict":      http.StatusConflict,
	"commit_not_created":           http.StatusBadGateway,
	"checkout_not_created":         http.StatusBadGateway,
	"checkout_not_completed":       http.StatusGatewayTimeout,
	"checkout_failed":              http.StatusBadGateway,
	"push_forbidden":               http.StatusForbidden,
	"push_rejected":                http.StatusUnprocessableEntity,
	"upstream_outcome_unconfirmed": http.StatusBadGateway,
}

// Server serves the repository- and connection-bound action routes.
type Server struct {
	// Workspaces builds the client every verb runs through: one acting as the
	// add-on in the addressed workspace, through its export's virtual
	// workspace. There is no caller credential on a verb.
	Workspaces Workspaces
	Backends   *backend.Registry
	// Bundles is this provider's own source-bundle store, which the commit
	// verbs write into. A RepositoryCommit is only a pointer at it.
	Bundles     commitbundle.Store
	Credentials tenant.CredentialResolver
	Snapshots   snapshotstore.Store
	// OperationWait bounds how long submit-review and upsert-comment wait for
	// the PullRequest controller to settle their write; zero is the default.
	OperationWait time.Duration
	slots         chan struct{}
	snapshotSlots chan struct{}
}

// Workspaces hands out clients acting as the add-on in one workspace
// (sdk/workspaces.Dynamic).
type Workspaces interface {
	For(ctx context.Context, cluster string) (dynamic.Interface, error)
}

func New(workspaces Workspaces, backends *backend.Registry) *Server {
	return &Server{Workspaces: workspaces, Backends: backends, slots: make(chan struct{}, 8), snapshotSlots: make(chan struct{}, 1)}
}

type Input struct {
	Repository     string               `json:"repository"`
	RepositoryUID  string               `json:"repositoryUID"`
	ConnectionUID  string               `json:"connectionUID"`
	Branch         string               `json:"branch,omitempty"`
	ExpectedHead   string               `json:"expectedHead,omitempty"`
	Number         int                  `json:"number,omitempty"`
	IdempotencyKey string               `json:"idempotencyKey,omitempty"`
	CommentKey     string               `json:"commentKey,omitempty"`
	Comments       []backend.ReviewNote `json:"comments,omitempty"`
	Page           int                  `json:"page,omitempty"`
	Continue       string               `json:"continue,omitempty"`
	backend.PullRequestInput
	Snapshot  *backend.Snapshot `json:"snapshot,omitempty"`
	BundleRef string            `json:"bundleRef,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	logger := klog.FromContext(r.Context()).WithName("code-actions")
	// The add-on's server parsed the route and decided about the caller. A
	// request that did not come through it addresses nothing.
	req, ok := virtualworkspace.RequestFrom(r.Context())
	caller, signedIn := virtualworkspace.CallerFrom(r.Context())
	if !ok || !signedIn || req.IsResource() {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	// Which resource a verb is bound to decides which object it reads, so it
	// is resolved from the route before anything else happens.
	gvr, kind := repositories, "Repository"
	limits, isServed := served[req.Verb]
	switch req.Resource {
	case connections.Resource:
		gvr, kind = connections, "Connection"
		limits, isServed = connectionActions[req.Verb]
	case pullRequests.Resource:
		gvr, kind = pullRequests, "PullRequest"
		limits, isServed = pullRequestActions[req.Verb]
	}
	if req.Group != gvr.Group || req.Version != gvr.Version ||
		(req.Resource != repositories.Resource && req.Resource != connections.Resource && req.Resource != pullRequests.Resource) ||
		r.URL.Query().Has("component") || req.Tail != "" || !isServed {
		http.NotFound(w, r)
		return
	}
	envelope := newEnvelope(r, "code", req.Verb, ResourceRef{APIVersion: gvr.GroupVersion().String(), Kind: kind, Resource: gvr.Resource, Name: req.Name})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", envelope.RequestID)
	fail := func(status int, code string) {
		envelope.failure(w, status, code, strings.ReplaceAll(code, "_", " "), false)
	}

	// Admission before anything else: a saturated process refuses work
	// without reading a body or touching kcp.
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		fail(http.StatusServiceUnavailable, "action_capacity_unavailable")
		return
	}

	// The object the verb is on, read as the add-on: what every verb from
	// here on acts on, and acts through.
	visible, provider, err := s.read(r.Context(), gvr, req)
	if err != nil {
		// The detail stays add-on-side; the caller learns only the status.
		logger.V(3).Info("action refused", "action", req.Verb, "resource", gvr.Resource, "name", req.Name, "err", err)
		status := statusFor(err)
		fail(status, gateFailureCode(status))
		return
	}

	if snapshotActions[req.Verb] {
		select {
		case s.snapshotSlots <- struct{}{}:
			defer func() { <-s.snapshotSlots }()
		default:
			fail(http.StatusServiceUnavailable, "action_capacity_unavailable")
			return
		}
	}

	serveVerb(w, r, envelope, limits, func(ctx context.Context, raw json.RawMessage) (any, *Error) {
		if req.Resource == connections.Resource {
			return s.runConnection(ctx, provider, req, visible, raw)
		}
		if req.Resource == pullRequests.Resource {
			return s.runPullRequest(ctx, provider, req, visible, raw)
		}
		return s.run(ctx, provider, caller, req, visible, raw)
	}, func(e *Error) int {
		if status, ok := errorStatusFor[e.Code]; ok {
			return status
		}
		return http.StatusBadGateway
	})
}

// errNotThere is an object the verb cannot be served on: not there, or on
// its way out. It is answered as not found.
var errNotThere = errors.New("not found")

// read is the object a verb is on, read as the add-on in the request's
// workspace, and the client that read it. One that is not there, or is being
// deleted, is errNotThere: a verb must not run against something already on
// its way out.
func (s *Server) read(ctx context.Context, gvr schema.GroupVersionResource, req virtualworkspace.Request) (*unstructured.Unstructured, dynamic.Interface, error) {
	provider, err := s.Workspaces.For(ctx, req.Cluster)
	if err != nil {
		return nil, nil, err
	}
	object, err := provider.Resource(gvr).Get(ctx, req.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil, fmt.Errorf("%w: %s/%s", errNotThere, gvr.Resource, req.Name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s/%s: %w", gvr.Resource, req.Name, err)
	}
	if object.GetDeletionTimestamp() != nil {
		return nil, nil, fmt.Errorf("%w: %s/%s is being deleted", errNotThere, gvr.Resource, req.Name)
	}
	return object, provider, nil
}

// statusFor is the status of a failed read: 404 for an object that is not
// there, 503 for a workspace the add-on cannot reach.
func statusFor(err error) int {
	if errors.Is(err, errNotThere) {
		return http.StatusNotFound
	}
	return http.StatusServiceUnavailable
}

// gateFailureCode names a gate failure by the status it maps to, so the
// envelope says as little as the body does.
func gateFailureCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "action_unauthenticated"
	case http.StatusBadRequest:
		return "invalid_action_route"
	case http.StatusForbidden:
		return "action_forbidden"
	case http.StatusNotFound:
		// The contract's non-disclosing answer: the object is not there, or
		// the caller cannot see it, and the two are indistinguishable.
		return "action_not_found"
	default:
		return "action_unavailable"
	}
}

func wireError(code string) *Error {
	return wireErrorRetryable(code, false)
}

func wireErrorRetryable(code string, retryable bool) *Error {
	return &Error{Code: code, Message: strings.ReplaceAll(code, "_", " "), Retryable: retryable}
}

// run is the executor serveVerb calls once the object has been read and the
// body has been decoded to its "input" member. provider acts as this
// provider in the request's cluster; visible is the provider's read of the
// Repository.
func (s *Server) run(ctx context.Context, provider dynamic.Interface, identity user.Info, req virtualworkspace.Request, visible *unstructured.Unstructured, raw json.RawMessage) (any, *Error) {
	// The commit and checkout verbs take their own input and never reach a
	// git host themselves: they write this provider's bundle store and a
	// RepositoryCommit or RepositoryCheckout, which the matching controller
	// applies. They therefore skip resolve() — there is no credential to load
	// — and pin the Repository themselves (commit.go, checkout.go).
	switch req.Verb {
	case Commit:
		return s.commit(ctx, provider, req, visible, raw)
	case StageCommitBundle:
		return s.stageCommitBundle(ctx, req, visible, raw)
	case Checkout:
		return s.checkout(ctx, provider, req, visible, raw)
	case MintCloneToken:
		// A clone credential is minted from the Connection's own credential
		// material, not fetched from a git host, so this verb takes its own
		// input and never reaches the backend registry either.
		return s.mintCloneToken(ctx, provider, visible, raw)
	}
	in, err := decodeInput(raw)
	if err != nil {
		return nil, wireError("invalid_action_input")
	}
	conn, repo, credential, err := s.resolve(ctx, provider, visible, in)
	if err != nil {
		return nil, wireError("action_forbidden")
	}
	implementation, ok := s.Backends.Get(string(conn.Spec.Provider))
	if !ok {
		return nil, wireError("unsupported_provider")
	}
	collaboration, ok := implementation.(backend.Collaboration)
	if !ok {
		return nil, wireError("unsupported_action")
	}
	var output any
	switch req.Verb {
	case StageSnapshot:
		output, err = s.stage(ctx, identity, req.Cluster, in)
	case "branch-list":
		lister, ok := implementation.(backend.BranchLister)
		if !ok {
			return nil, wireError("unsupported_action")
		}
		output, err = lister.ListBranches(ctx, conn, credential, repo, in.Page)
	case "branch-head":
		var head string
		head, err = collaboration.BranchHead(ctx, conn, credential, repo, in.Branch)
		output = map[string]any{"head": head}
	case "find-pull-request":
		output, err = collaboration.FindPullRequest(ctx, conn, credential, repo, in.PullRequestInput)
	case "pull-request":
		output, err = collaboration.ReadPullRequest(ctx, conn, credential, repo, in.Number)
	case "pull-request-list":
		lister, ok := implementation.(backend.PullRequestLister)
		if !ok {
			return nil, wireError("unsupported_action")
		}
		// Only base and continue are read: the rest of a pull request
		// binding means nothing to a listing.
		output, err = lister.ListPullRequests(ctx, conn, credential, repo, backend.PullRequestListInput{Base: in.Base, Continue: in.Continue})
	case "create-pull-request":
		output, err = collaboration.CreatePullRequest(ctx, conn, credential, repo, in.PullRequestInput)
	case "feedback":
		output, err = collaboration.PullRequestFeedback(ctx, conn, credential, repo, in.Number, in.Commit)
	case "comment-list":
		output, err = collaboration.ListComments(ctx, conn, credential, repo, in.Number, in.Page)
	case "prepare-snapshot", "publish-snapshot":
		publisher, ok := implementation.(backend.SnapshotPublisher)
		if !ok || in.Snapshot != nil || in.BundleRef == "" {
			return nil, wireError("invalid_snapshot")
		}
		snapshot, loadErr := s.loadSnapshot(ctx, identity, req.Cluster, in)
		if loadErr != nil {
			return nil, wireError("snapshot_unavailable")
		}
		if req.Verb == "prepare-snapshot" {
			err = publisher.VerifySnapshot(ctx, conn, credential, repo, snapshot)
		} else {
			err = publisher.PublishSnapshot(ctx, conn, credential, repo, snapshot, in.Branch, in.ExpectedHead)
			// Do not eagerly delete content-addressed staged snapshots on publish:
			// concurrent replicas sharing identical content and retries after a
			// dropped response depend on the TTL/sweeper lifecycle instead.
		}
		output = map[string]any{"commit": snapshot.Commit, "tree": snapshot.Tree}
	}
	if err != nil {
		safeErr := redactErrorForLog(err, credential.Token)
		if errors.Is(err, backend.ErrRepositoryIdentityConflict) {
			return nil, wireError("identity_conflict")
		}
		if errors.Is(err, backend.ErrPushForbidden) {
			klog.FromContext(ctx).Error(safeErr, "code action push forbidden", "verb", req.Verb, "repository", in.Repository, "branch", in.Branch)
			return nil, &Error{Code: "push_forbidden", Message: err.Error(), Retryable: false}
		}
		if errors.Is(err, backend.ErrPushRejected) {
			klog.FromContext(ctx).Error(safeErr, "code action push rejected", "verb", req.Verb, "repository", in.Repository, "branch", in.Branch)
			return nil, &Error{Code: "push_rejected", Message: err.Error(), Retryable: false}
		}
		klog.FromContext(ctx).Error(safeErr, "code action failed", "verb", req.Verb, "repository", in.Repository)
		return nil, wireError("upstream_outcome_unconfirmed")
	}
	return output, nil
}

func redactErrorForLog(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, token, "[REDACTED]")
	if escaped := url.QueryEscape(token); escaped != "" {
		msg = strings.ReplaceAll(msg, escaped, "[REDACTED]")
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	msg = strings.ReplaceAll(msg, basic, "[REDACTED]")
	return errors.New(msg)
}

// decodeInput reads the action's own input strictly: an unknown member is a
// caller bug and is refused rather than ignored, the same way the envelope
// around it is.
func decodeInput(raw json.RawMessage) (Input, error) {
	var in Input
	if len(raw) == 0 || string(raw) == "null" {
		return in, nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return Input{}, err
	}
	if err := decoder.Decode(new(any)); err == nil {
		return Input{}, errors.New("unexpected trailing action input")
	}
	return in, nil
}

// resolve pins the caller's input against the provider's read of the
// Repository and its Connection, then loads the Connection credential as the
// provider. The caller never reads a Secret; a replaced object or a
// mismatched identity fails closed.
func (s *Server) resolve(ctx context.Context, provider dynamic.Interface, visible *unstructured.Unstructured, input Input) (*api.Connection, *api.Repository, backend.Credential, error) {
	// Every action taking this input names the repository it means as
	// owner/name; an input that omits it is refused here rather than reaching
	// the binding with nothing to check.
	if input.Repository == "" {
		return nil, nil, backend.Credential{}, errors.New("repository action denied")
	}
	binding, err := s.pinRepositoryBinding(ctx, provider, visible, input.RepositoryUID, input.ConnectionUID, input.Repository)
	if err != nil {
		return nil, nil, backend.Credential{}, err
	}
	credential, err := s.Credentials.Resolve(ctx, binding.conn, binding.data)
	if err != nil {
		return nil, nil, backend.Credential{}, errors.New("repository action denied")
	}
	return binding.conn, binding.repo, credential, nil
}

// repositoryBinding is one pinned Repository, its Connection and the credential
// Secret's contents — everything an action needs to act on that repository as
// the tenant, and nothing about where the Secret lives.
type repositoryBinding struct {
	conn *api.Connection
	repo *api.Repository
	data map[string][]byte
}

// pinRepositoryBinding is resolve() stopping one step short of a resolved
// credential: it proves the binding and opens the Secret, leaving what to mint
// from it to the caller. An action that issues its own narrowed token
// (mint-clone-token) must reach the GitHub App key itself, and must not mint
// the Connection's full credential on the way past.
//
// visible is the Repository as the gate read it — as the provider, through its
// export virtual workspace, so it is already the authoritative view. What the
// input pins is the CALLER's view: the UIDs say which Repository and which
// Connection the caller believes it is asking about, so an object deleted and
// recreated under the same name since the caller looked fails rather than
// being served. repository, when non-empty, is the owner/name the caller
// claims; it is checked before the Secret is ever read, so a caller that names
// the wrong repository never reaches a credential lookup.
func (s *Server) pinRepositoryBinding(ctx context.Context, provider dynamic.Interface, visible *unstructured.Unstructured, repositoryUID, connectionUID, repository string) (repositoryBinding, error) {
	fail := func() (repositoryBinding, error) {
		return repositoryBinding{}, errors.New("repository action denied")
	}
	if provider == nil || visible == nil || repositoryUID == "" || connectionUID == "" || string(visible.GetUID()) != repositoryUID || visible.GetDeletionTimestamp() != nil {
		return fail()
	}
	var repo api.Repository
	if runtime.DefaultUnstructuredConverter.FromUnstructured(visible.Object, &repo) != nil || repo.Status.RepoID == "" {
		return fail()
	}
	connection, err := provider.Resource(connections).Get(ctx, repo.Spec.ConnectionRef, metav1.GetOptions{})
	if err != nil || string(connection.GetUID()) != connectionUID || connection.GetDeletionTimestamp() != nil {
		return fail()
	}
	var conn api.Connection
	if runtime.DefaultUnstructuredConverter.FromUnstructured(connection.Object, &conn) != nil {
		return fail()
	}
	owner := repo.Spec.Owner
	if owner == "" {
		owner = conn.Spec.Owner
	}
	if repository != "" && !strings.EqualFold(repository, owner+"/"+repo.Spec.Name) {
		return fail()
	}
	ns := conn.Spec.SecretRef.Namespace
	if ns == "" {
		ns = tenant.DefaultCredentialsNamespace()
	}
	data, err := tenant.LoadSecretData(ctx, provider, ns, conn.Spec.SecretRef.Name)
	if err != nil {
		return fail()
	}
	return repositoryBinding{conn: &conn, repo: &repo, data: data}, nil
}
