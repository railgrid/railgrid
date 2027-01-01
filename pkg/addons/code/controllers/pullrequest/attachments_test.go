// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package pullrequest

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/snapshotstore"
)

type imageForge struct {
	fakeForge
	calls     []string
	fail      string
	uploadErr error
}

func (f *imageForge) UploadAttachment(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, a backend.Attachment) (string, error) {
	f.calls = append(f.calls, a.Path)
	if f.uploadErr != nil {
		return "", f.uploadErr
	}
	if a.Path == f.fail {
		return "", errors.New("upload failed")
	}
	return "https://github.com/user-attachments/assets/" + a.Digest(), nil
}
func TestAttachmentRetryPersistsUploadsAndRewrites(t *testing.T) {
	store, err := snapshotstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	images := []backend.Attachment{{Path: "artifacts/screenshots/a.png", MediaType: "image/png", Data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)}, {Path: "artifacts/screenshots/b.png", MediaType: "image/png", Data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 33)...)}}
	ref := stage(t, store, "tenant", backend.Snapshot{Attachments: images})
	pr := &api.PullRequest{ObjectMeta: metav1.ObjectMeta{Name: "pr"}, Spec: api.PullRequestSpec{Body: "before\n![A](artifacts/screenshots/a.png)\n![B](artifacts/screenshots/b.png)\nafter", AttachmentRef: ref}}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	conflicts := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(pr).WithObjects(pr).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if conflicts == 0 {
				conflicts++
				current := &api.PullRequest{}
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), current); err != nil {
					return err
				}
				current.Status.Merger = "concurrent-writer"
				if err := c.Status().Update(ctx, current); err != nil {
					return err
				}
				return apierrors.NewConflict(schema.GroupResource{Resource: "pullrequests"}, obj.GetName(), errors.New("concurrent update"))
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		}}).Build()
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(pr), pr); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Snapshots: store}
	host := &imageForge{fail: images[1].Path}
	repo := &api.Repository{ObjectMeta: metav1.ObjectMeta{UID: "repo-1"}}
	if _, err := r.attachmentBody(t.Context(), c, host, nil, backend.Credential{}, repo, "tenant", pr); err == nil {
		t.Fatal("missing upload failure")
	}
	// Reload as a fresh reconcile would, proving the receipt is durable.
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(pr), pr); err != nil {
		t.Fatal(err)
	}
	if pr.Status.Merger != "concurrent-writer" {
		t.Fatal("receipt patch lost unrelated status")
	}
	if len(pr.Status.UploadedAttachments) != 1 {
		t.Fatal("successful upload not persisted")
	}
	host.fail = ""
	body, err := r.attachmentBody(t.Context(), c, host, nil, backend.Credential{}, repo, "tenant", pr)
	if err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 3 || host.calls[2] != images[1].Path {
		t.Fatalf("retry re-uploaded completed image: %v", host.calls)
	}
	if strings.Contains(body, "artifacts/screenshots/") || !strings.HasPrefix(body, "before\n![A](https://github.com/") || !strings.HasSuffix(body, "after") {
		t.Fatalf("bad body: %s", body)
	}
	pr.Spec.Body = "![Missing](artifacts/screenshots/missing.png)"
	if _, err := r.attachmentBody(t.Context(), c, host, nil, backend.Credential{}, repo, "tenant", pr); err == nil {
		t.Fatal("missing screenshot accepted")
	}
	old := textDigest(pr)
	pr.Spec.Body = "changed report"
	if textDigest(pr) == old {
		t.Fatal("report-only update did not change digest")
	}
}

// Exercise the reconciler, not just its Markdown helper: create, retry,
// unchanged observation and a new report against the same commit.
func TestReconcilePublishesReportChangesWithoutMovingHead(t *testing.T) {
	store, err := snapshotstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	image := backend.Attachment{Path: "artifacts/screenshots/a.png", MediaType: "image/png", Data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)}
	ref := stage(t, store, "tenant", backend.Snapshot{Attachments: []backend.Attachment{image}})
	pr := resource(&api.PullRequestHead{Commit: headA, BaseCommit: headB, Tree: tree, BundleRef: ref})
	pr.Name = "pr"
	pr.Generation = 1
	pr.Status.Head = headA
	pr.Spec.Body = "![A](artifacts/screenshots/a.png)"
	pr.Spec.AttachmentRef = ref
	repo := &api.Repository{ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo"}, Spec: api.RepositorySpec{ConnectionRef: "conn"}}
	conn := &api.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: api.ConnectionSpec{Type: api.CredentialTypePAT, Provider: api.ProviderGitHub, SecretRef: api.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(pr).WithObjects(pr, repo, conn, secret).Build()
	host := &reconcileImageForge{}
	registry := backend.NewRegistry()
	if err := registry.Register(host); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Manager: imageManager{c: c}, Backends: registry, Snapshots: store}
	req := mcreconcile.Request{ClusterName: "tenant", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "pr"}}}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if host.created != 1 || len(host.calls) != 1 || !strings.Contains(host.body, "https://github.com/user-attachments/") {
		t.Fatalf("not published: %+v", host)
	}
	updates := host.updates
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if host.updates != updates || len(host.calls) != 1 {
		t.Fatal("unchanged reconcile republished")
	}
	if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
		t.Fatal(err)
	}
	pr.Spec.Body = "Verified again.\n![A](artifacts/screenshots/a.png)"
	pr.Generation++
	if err := c.Update(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if host.updates != updates+1 || len(host.calls) != 1 || !strings.HasPrefix(host.body, "Verified again.") {
		t.Fatal("same-head report was not applied with cached image")
	}
	if len(host.published) != 0 {
		t.Fatal("report update moved branch")
	}
	// Simulate the first text change on a resource from before this feature.
	if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
		t.Fatal(err)
	}
	pr.Spec.Body = "Updated without screenshots."
	pr.Spec.AttachmentRef = ""
	pr.Generation++
	if err := c.Update(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	pr.Status.PublishedTextDigest = ""
	if err := c.Status().Update(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	host.failUpdate = true
	if _, err := r.Reconcile(t.Context(), req); err == nil {
		t.Fatal("missing update failure")
	}
	host.failUpdate = false
	before := host.updates
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if host.updates != before+1 || host.body != "Updated without screenshots." {
		t.Fatal("upgrade baseline swallowed failed update")
	}

}

type reconcileImageForge struct {
	imageForge
	backend.GitBackend
	updates    int
	reads      int
	failUpdate bool
	body       string
}

func (f *reconcileImageForge) Name() string { return "github" }
func (f *reconcileImageForge) ReadPullRequest(context.Context, *api.Connection, backend.Credential, *api.Repository, int) (*backend.PullRequest, error) {
	f.reads++
	return f.pr, nil
}
func (f *reconcileImageForge) UpdatePullRequest(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, _ int, in backend.PullRequestInput) (*backend.PullRequest, error) {
	f.updates++
	if f.failUpdate {
		return nil, errors.New("GitHub unavailable")
	}
	f.body = in.Body
	return f.pr, nil
}

type imageManager struct {
	mcmanager.Manager
	c client.Client
}

func (m imageManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return imageCluster{c: m.c}, nil
}

type imageCluster struct {
	cluster.Cluster
	c client.Client
}

func (c imageCluster) GetClient() client.Client { return c.c }

func publicationFixture(t *testing.T) (*Reconciler, client.Client, *reconcileImageForge, mcreconcile.Request, *api.PullRequest) {
	t.Helper()
	store, err := snapshotstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	image := backend.Attachment{Path: "artifacts/screenshots/a.png", MediaType: "image/png", Data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)}
	ref := stage(t, store, "tenant", backend.Snapshot{Attachments: []backend.Attachment{image}})
	pr := resource(&api.PullRequestHead{Commit: headA, BaseCommit: headB, Tree: tree, BundleRef: ref})
	pr.Name = "pr"
	pr.Generation = 1
	pr.Status.Head = headA
	pr.Spec.Body = "![A](artifacts/screenshots/a.png)"
	pr.Spec.AttachmentRef = ref
	repo := &api.Repository{ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo"}, Spec: api.RepositorySpec{ConnectionRef: "conn"}}
	conn := &api.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: api.ConnectionSpec{Type: api.CredentialTypePAT, Provider: api.ProviderGitHub, SecretRef: api.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(pr).WithObjects(pr, repo, conn, secret).Build()
	host := &reconcileImageForge{}
	registry := backend.NewRegistry()
	if err := registry.Register(host); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Manager: imageManager{c: c}, Backends: registry, Snapshots: store}
	req := mcreconcile.Request{ClusterName: "tenant", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "pr"}}}
	return r, c, host, req, pr
}

func TestAttachmentFailuresDoNotWithholdPR(t *testing.T) {
	for _, mode := range []string{"missing", "unsupported", "transient", "closed", "merged"} {
		t.Run(mode, func(t *testing.T) {
			r, c, host, req, pr := publicationFixture(t)
			switch mode {
			case "missing":
				pr.Spec.AttachmentRef = ""
			case "unsupported":
				host.uploadErr = backend.ErrAttachmentsUnsupported
			case "transient":
				host.uploadErr = errors.New("temporary upload outage")
			case "closed", "merged":
				pr.Status.Number = 17
				host.pr = &backend.PullRequest{Number: 17, Repository: "acme/product", HeadRepository: "acme/product", Head: pr.Spec.Branch, Base: pr.Spec.Base, Commit: headA, State: "closed", Merged: mode == "merged"}
				pr.Spec.AttachmentRef = strings.Repeat("f", 64) // absent staged artifact must not matter
			}
			if err := c.Update(t.Context(), pr); err != nil {
				t.Fatal(err)
			}
			if mode == "closed" || mode == "merged" {
				pr.Status.Number = 17
				pr.Status.Head = headA
				if err := c.Status().Update(t.Context(), pr); err != nil {
					t.Fatal(err)
				}
			}
			result, err := r.Reconcile(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Get(t.Context(), client.ObjectKeyFromObject(pr), pr); err != nil {
				t.Fatal(err)
			}
			if !apimeta.IsStatusConditionTrue(pr.Status.Conditions, api.ConditionReady) {
				t.Fatalf("evidence withheld valid PR: %+v", pr.Status.Conditions)
			}
			if mode == "closed" || mode == "merged" {
				if len(host.calls) != 0 || host.updates != 0 || result.RequeueAfter != 0 || pr.Status.PublishedTextDigest != textDigest(pr) {
					t.Fatal("terminal PR attempted attachment work")
				}
				return
			}
			if host.created != 1 || strings.Contains(host.body, "artifacts/screenshots/") || !strings.Contains(host.body, "Screenshots are unavailable") {
				t.Fatalf("PR fallback missing: %s", host.body)
			}
			if !apimeta.IsStatusConditionFalse(pr.Status.Conditions, "AttachmentsPublished") {
				t.Fatal("missing attachment condition")
			}
			if mode == "transient" {
				if pr.Status.PublishedTextDigest == textDigest(pr) || result.RequeueAfter == 0 {
					t.Fatal("transient failure will not retry")
				}
				host.uploadErr = nil
				if _, err = r.Reconcile(t.Context(), req); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(host.body, "https://github.com/user-attachments/") {
					t.Fatal("retry did not publish evidence")
				}
			} else if pr.Status.PublishedTextDigest != textDigest(pr) {
				t.Fatal("terminal failure retries unchanged spec")
			}
		})
	}
}

// Adopting someone else's pull request takes its title and description as
// they stand on the forge. Code writes the text only when the spec's text
// later changes, so a coordinator that adopts a human PR to review it never
// overwrites what its author wrote.
func TestAdoptionKeepsTheForgeTitleAndDescription(t *testing.T) {
	pr := resource(nil)
	pr.Name = "pr"
	pr.Generation = 1
	pr.Spec.Number = 42
	pr.Spec.Branch = "alice/feature"
	pr.Spec.Title = "Review alice/feature"
	repo := &api.Repository{ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo"}, Spec: api.RepositorySpec{ConnectionRef: "conn", Owner: "acme", Name: "product"}}
	conn := &api.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: api.ConnectionSpec{Type: api.CredentialTypePAT, Provider: api.ProviderGitHub, SecretRef: api.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(pr).WithObjects(pr, repo, conn, secret).Build()
	host := &reconcileImageForge{}
	host.pr = &backend.PullRequest{Number: 42, URL: "https://example.invalid/pull/42", Repository: "acme/product", HeadRepository: "acme/product", Head: "alice/feature", Base: "main", Commit: headA, State: "open"}
	registry := backend.NewRegistry()
	if err := registry.Register(host); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Manager: imageManager{c: c}, Backends: registry}
	req := mcreconcile.Request{ClusterName: "tenant", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "pr"}}}
	for range 3 {
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
		t.Fatal(err)
	}
	if pr.Status.Number != 42 || pr.Status.Head != headA || host.updates != 0 || host.created != 0 {
		t.Fatalf("adoption: number=%d head=%s updates=%d created=%d", pr.Status.Number, pr.Status.Head, host.updates, host.created)
	}
}

// A fork's pull request is adopted when the spec names the fork, observed
// like any other, and never written: not its branch, and not its text when
// the spec's text changes later. Without the fork named it is refused.
func TestAdoptedForkPullRequestIsObservedAndNeverWritten(t *testing.T) {
	for _, named := range []bool{true, false} {
		pr := resource(nil)
		pr.Name = "pr"
		pr.Generation = 1
		pr.Spec.Number = 42
		pr.Spec.Branch = "fix"
		pr.Spec.Title = "Pull request #42"
		if named {
			pr.Spec.HeadRepository = "alice/product"
		}
		repo := &api.Repository{ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo"}, Spec: api.RepositorySpec{ConnectionRef: "conn", Owner: "acme", Name: "product"}}
		conn := &api.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: api.ConnectionSpec{Type: api.CredentialTypePAT, Provider: api.ProviderGitHub, SecretRef: api.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}}
		c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(pr).WithObjects(pr, repo, conn, secret).Build()
		host := &reconcileImageForge{}
		host.pr = &backend.PullRequest{Number: 42, URL: "https://example.invalid/pull/42", Repository: "acme/product", HeadRepository: "alice/product", Head: "fix", Base: "main", Commit: headA, State: "open"}
		registry := backend.NewRegistry()
		if err := registry.Register(host); err != nil {
			t.Fatal(err)
		}
		r := &Reconciler{Manager: imageManager{c: c}, Backends: registry}
		req := mcreconcile.Request{ClusterName: "tenant", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "pr"}}}
		for range 3 {
			if _, err := r.Reconcile(t.Context(), req); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
			t.Fatal(err)
		}
		if !named {
			if pr.Status.Phase != api.PullRequestPhaseFailed || pr.Status.Number != 0 {
				t.Fatalf("a fork was adopted without being named: phase=%s number=%d", pr.Status.Phase, pr.Status.Number)
			}
			continue
		}
		if pr.Status.Phase != api.PullRequestPhaseOpen || pr.Status.Number != 42 || pr.Status.Head != headA {
			t.Fatalf("fork adoption: phase=%s number=%d head=%s conditions=%+v", pr.Status.Phase, pr.Status.Number, pr.Status.Head, pr.Status.Conditions)
		}
		// The spec's text changes: the author's text on the forge stays.
		pr.Spec.Title = "Another title"
		pr.Spec.Body = "Another body"
		if err := c.Update(t.Context(), pr); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := r.Reconcile(t.Context(), req); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
			t.Fatal(err)
		}
		if host.updates != 0 || host.created != 0 || len(host.published) != 0 || pr.Status.Phase != api.PullRequestPhaseOpen {
			t.Fatalf("a fork's pull request was written: updates=%d created=%d published=%d phase=%s", host.updates, host.created, len(host.published), pr.Status.Phase)
		}
		// The head branch moves to another repository under the same name:
		// it is no longer the pull request this resource describes.
		host.pr.HeadRepository = "mallory/product"
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), client.ObjectKey{Name: "pr"}, pr); err != nil {
			t.Fatal(err)
		}
		if pr.Status.Phase != api.PullRequestPhaseFailed {
			t.Fatalf("another head repository was accepted: phase=%s", pr.Status.Phase)
		}
	}
}
