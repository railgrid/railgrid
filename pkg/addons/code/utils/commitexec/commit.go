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

// Package commitexec is the one executor behind every way of asking this
// provider to commit files: the repositories/commit/v1 action
// (actions/commit.go) and the commit_files MCP tool
// (mcpserver/tools_write.go), which is a projection of it.
//
// A RepositoryCommit is a POINTER at a source bundle held in this provider's
// own store (commitbundle): the CR carries a name and a digest, never file
// contents, so a generated app does not land in etcd. Writing the bundle and
// creating the CR that names it therefore have to happen together, in the
// provider, and that pairing is what lives here. Callers differ only in how
// they were authorized (an action's kcp grant and gate, or the MCP bearer) and in what
// they do afterwards (the action returns the commit's coordinates; the tool
// waits for a terminal phase).
package commitexec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitbundle"
)

// The cluster-scoped kinds this package addresses.
var (
	RepositoriesGVR      = codev1alpha1.SchemeGroupVersion.WithResource("repositories")
	RepositoryCommitsGVR = codev1alpha1.SchemeGroupVersion.WithResource("repositorycommits")
)

// MaxCommitMessageLength mirrors RepositoryCommit spec.message MaxLength, so
// an over-long message fails before a bundle is written rather than at
// admission after it.
const MaxCommitMessageLength = 512

// Request is one commit to ask for. Exactly one source is given: Files
// (contents that still have to be stored) or Bundle (a bundle a large-upload
// verb already stored under the same scope).
type Request struct {
	// RequestID enables replay-safe creation for an immutable staged bundle.
	RequestID string
	// RepositoryUID pins keyed requests to one Repository incarnation.
	RepositoryUID string
	// RepositoryRef names the managed Repository to commit into.
	RepositoryRef string
	// Message is the commit message; empty lets the backend choose one.
	Message string
	// Branch overrides the Repository's default branch.
	Branch string
	// Files are the writes and deletions of this commit.
	Files []commitbundle.File
	// Bundle names an already-stored bundle instead of Files. Its digest is
	// verified on read, so a staged handle cannot be pointed at other bytes.
	Bundle *commitbundle.BundleRef
}

// Result is the created RepositoryCommit and the bundle it points at.
type Result struct {
	Name   string
	UID    string
	Bundle commitbundle.BundleRef
}

// Validate checks everything that can be checked without touching kcp or the
// bundle store. It is exported so a caller can refuse a malformed request
// with its own error shape (an MCP error, an action's invalid_action_input)
// before any work starts.
func (req *Request) Validate() error {
	if req.RequestID != "" {
		if !validCommitRequestID(req.RequestID) || strings.TrimSpace(req.RepositoryUID) == "" ||
			req.Bundle == nil || strings.TrimSpace(req.Bundle.Digest) == "" {
			return fmt.Errorf("requestID requires a repository UID and an immutable staged bundle with a digest")
		}
	}
	req.RepositoryRef = strings.TrimSpace(req.RepositoryRef)
	if req.RepositoryRef == "" {
		return fmt.Errorf("repositoryRef is required")
	}
	req.Message = strings.TrimSpace(req.Message)
	if n := utf8.RuneCountInString(req.Message); n > MaxCommitMessageLength {
		return fmt.Errorf("commit message is %d characters; the limit is %d — shorten the body", n, MaxCommitMessageLength)
	}
	if req.Bundle != nil {
		if len(req.Files) > 0 {
			return fmt.Errorf("a commit names either files or a bundleRef, not both")
		}
		if strings.TrimSpace(req.Bundle.Name) == "" {
			return fmt.Errorf("bundleRef.name is required")
		}
		return nil
	}
	if len(req.Files) == 0 {
		return fmt.Errorf("at least one file or delete path is required")
	}
	// Reject an unknown encoding before any lookup; the bundle store then
	// strictly decodes base64 and enforces the size limits on decoded bytes.
	for _, f := range req.Files {
		if _, err := commitbundle.NormalizeEncoding(f.Encoding); err != nil {
			return fmt.Errorf("file %q: %w", f.Path, err)
		}
	}
	return nil
}

// Create stores the bundle and creates the RepositoryCommit that names it.
//
// dyn is whatever client the caller was authorized to act with: the caller's
// own for the MCP tool, the provider's export client for an action whose two
// gates have already passed. tenantScope is the workspace's logical-cluster
// ID, the scope the bundle is staged under and the RepositoryCommit
// controller reads it from.
//
// There is one path: stage the bundle, then create the RepositoryCommit under
// a name derived from the request ID, which the API server arbitrates. A
// request without an ID gets a fresh one, so it cannot be replayed, but it is
// created the same way. A staged bundle is never deleted on a Create error:
// the create may have been accepted with its response lost. A bundle no
// commit names is reclaimed by the store's sweeper; one a commit names is
// deleted by the RepositoryCommit controller, under the commit's finalizer.
func Create(ctx context.Context, dyn dynamic.Interface, bundles commitbundle.Store, tenantScope string, req Request) (Result, error) {
	if bundles == nil {
		return Result{}, fmt.Errorf("commit bundle store is unavailable")
	}
	if dyn == nil {
		return Result{}, fmt.Errorf("no workspace client to create the RepositoryCommit with")
	}
	tenantScope = strings.TrimSpace(tenantScope)
	if tenantScope == "" {
		return Result{}, fmt.Errorf("tenant identity is required")
	}
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if req.RequestID == "" {
		repo, err := getRepository(ctx, dyn, req.RepositoryRef)
		if err != nil {
			return Result{}, err
		}
		if req.RepositoryUID != "" && req.RepositoryUID != string(repo.UID) {
			return Result{}, fmt.Errorf("repository UID no longer matches the commit request")
		}
		req.RepositoryUID = string(repo.UID)
		req.RequestID = newRequestID()
		if req.Bundle == nil {
			staged, err := bundles.PutIsolated(ctx, tenantScope, req.Files)
			if err != nil {
				return Result{}, err
			}
			req.Bundle = &commitbundle.BundleRef{Name: staged.Name, Digest: staged.Digest}
			req.Files = nil
			created, err := createKeyedCommit(ctx, dyn, bundles, tenantScope, req)
			if err != nil {
				return Result{}, err
			}
			created.Bundle = staged
			return created, nil
		} else if req.Bundle.Digest == "" {
			stored, err := bundles.Get(ctx, tenantScope, req.Bundle.Name, "")
			if err != nil {
				return Result{}, fmt.Errorf("read staged bundle %q: %w", req.Bundle.Name, err)
			}
			req.Bundle.Digest = stored.Digest
		}
	}
	return createKeyedCommit(ctx, dyn, bundles, tenantScope, req)
}

// newRequestID is a request ID for a caller that named none.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// bundleStorageScope is the logical cluster the created RepositoryCommit
// lives in, which is the scope its controller reads the bundle under.
func bundleStorageScope(created metav1.Object) string {
	if created == nil {
		return ""
	}
	return strings.TrimSpace(created.GetAnnotations()["kcp.io/cluster"])
}

// commitObject builds the RepositoryCommit that points at bundle.
func commitObject(repo *codev1alpha1.Repository, bundle commitbundle.BundleRef, req Request) *unstructured.Unstructured {
	labels := map[string]any{}
	for k, v := range repo.Labels {
		labels[k] = v
	}
	labels[codev1alpha1.LabelRepository] = req.RepositoryRef
	metadata := map[string]any{
		"name":   ObjectName(req.RepositoryRef, bundle.Digest, time.Now()),
		"labels": labels,
	}
	if refs := OwnerReferences(repo); len(refs) > 0 {
		metadata["ownerReferences"] = refs
	}
	// The controller deletes the source bundle and then this finalizer, so a
	// commit deleted before it finished does not leave its bundle behind.
	metadata["finalizers"] = []any{codev1alpha1.FinalizerRepositoryCommit}
	spec := map[string]any{
		"repositoryRef": req.RepositoryRef,
		"source": map[string]any{
			"bundleRef": map[string]any{
				"name":   bundle.Name,
				"digest": bundle.Digest,
			},
		},
	}
	putIf(spec, "message", req.Message)
	putIf(spec, "branch", req.Branch)
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": codev1alpha1.SchemeGroupVersion.String(),
		"kind":       "RepositoryCommit",
		"metadata":   metadata,
		"spec":       spec,
	}}
}

// OwnerReferences is the reference a request against repo (a commit, a
// checkout, a build-status read) carries to it, as unstructured metadata: the
// request goes with the Repository. It is not a controller reference.
func OwnerReferences(repo *codev1alpha1.Repository) []any {
	if repo == nil || repo.UID == "" {
		return nil
	}
	// []any, not []map[string]any: an unstructured object has to be
	// deep-copyable JSON, and a typed slice is not.
	return []any{map[string]any{
		"apiVersion":         codev1alpha1.SchemeGroupVersion.String(),
		"kind":               "Repository",
		"name":               repo.Name,
		"uid":                string(repo.UID),
		"controller":         false,
		"blockOwnerDeletion": false,
	}}
}

// ObjectName mints the RepositoryCommit's name from the repository it targets
// and the bundle it carries, so two concurrent commits of the same content
// never collide and the name still reads as what it is.
func ObjectName(repositoryRef, digest string, now time.Time) string {
	base := strings.Trim(repositoryRef, "-")
	if base == "" {
		base = "repository"
	}
	sum := strings.TrimPrefix(digest, "sha256:")
	if len(sum) > 12 {
		sum = sum[:12]
	}
	if sum == "" {
		sum = "bundle"
	}
	suffix := fmt.Sprintf("%s-%x", sum, now.UnixNano())
	maxBase := 253 - len("-commit-") - len(suffix)
	if maxBase < 1 {
		maxBase = 1
	}
	if len(base) > maxBase {
		base = strings.Trim(base[:maxBase], "-")
	}
	if base == "" {
		base = "repository"
	}
	return base + "-commit-" + suffix
}

// GetRepository reads one managed Repository through dyn.
func GetRepository(ctx context.Context, dyn dynamic.Interface, name string) (*codev1alpha1.Repository, error) {
	return getRepository(ctx, dyn, name)
}

func getRepository(ctx context.Context, dyn dynamic.Interface, name string) (*codev1alpha1.Repository, error) {
	u, err := dyn.Resource(RepositoriesGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("repository %q not found", name)
		}
		return nil, fmt.Errorf("get repository %q: %w", name, err)
	}
	var repo codev1alpha1.Repository
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &repo); err != nil {
		return nil, fmt.Errorf("decode repository %q: %w", name, err)
	}
	return &repo, nil
}

// BundleFilePaths lists every path a bundle carries.
func BundleFilePaths(files []commitbundle.FileMeta) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths
}

// BundleDeletedPaths lists the paths a bundle removes.
func BundleDeletedPaths(files []commitbundle.FileMeta) []string {
	paths := make([]string, 0)
	for _, f := range files {
		if f.Delete {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

func putIf(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}
