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

package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
)

const testCluster = "ws1"

type workspace struct{ client client.Client }

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{client: w.client}, nil
}

type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client { return e.client }

// store is the assistant store, as far as the reconciler sees it.
type store struct {
	conversations map[string]Conversation
	created       []string
	purged        []string
	purgeErr      error
}

func (s *store) Ensure(_ context.Context, cluster, projectUID string, se *appsv1alpha1.Session, _ int64) (Conversation, error) {
	key := cluster + "/" + projectUID + "/" + se.Name
	c, ok := s.conversations[key]
	if !ok {
		c = Conversation{Title: se.Spec.Title}
		s.conversations[key] = c
		s.created = append(s.created, key)
	}
	return c, nil
}

func (s *store) Purge(_ context.Context, cluster, projectUID string, se *appsv1alpha1.Session) error {
	if s.purgeErr != nil {
		return s.purgeErr
	}
	key := cluster + "/" + projectUID + "/" + se.Name
	delete(s.conversations, key)
	s.purged = append(s.purged, key)
	return nil
}

func (s *store) Changes(context.Context) (<-chan Change, func(), error) {
	return make(chan Change), func() {}, nil
}

func newSession(name string) *appsv1alpha1.Session {
	return &appsv1alpha1.Session{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project", Name: "shop", UID: "uid-1",
			}},
		},
		Spec: appsv1alpha1.SessionSpec{ProjectRef: "shop", ThreadID: name, ActorID: "alice", Title: "Hello"},
	}
}

func setup(t *testing.T, objects ...client.Object) (*workspace, *store, *Reconciler) {
	t.Helper()
	objects = append(objects, &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"}})
	w := &workspace{client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Session{}).Build()}
	st := &store{conversations: map[string]Conversation{}}
	return w, st, &Reconciler{Conversations: st, Clusters: w}
}

func (w *workspace) reconcile(t *testing.T, r *Reconciler, name string) (reconcile.Result, error) {
	t.Helper()
	return r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}})
}

func (w *workspace) session(t *testing.T, name string) *appsv1alpha1.Session {
	t.Helper()
	s := &appsv1alpha1.Session{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: name}, s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A Session gets its finalizer first, then its conversation, once, and a
// status that mirrors it.
func TestReconcileCreatesTheConversation(t *testing.T) {
	w, st, r := setup(t, newSession("s-1"))
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if len(st.created) != 0 {
		t.Fatal("a conversation before the finalizer")
	}
	if s := w.session(t, "s-1"); !slices.Contains(s.Finalizers, appsv1alpha1.SessionFinalizer) {
		t.Fatalf("finalizers %v", s.Finalizers)
	}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.created, []string{"ws1/uid-1/s-1"}) {
		t.Errorf("created %v", st.created)
	}
	if s := w.session(t, "s-1"); s.Status.Phase != PhaseActive || s.Status.Title != "Hello" {
		t.Errorf("status %+v", s.Status)
	}
}

// The turn in flight is mirrored and counted once (by the journal's events),
// and the Session is read
// again while it is in flight; an archived conversation is archived.
func TestReconcileMirrorsTheTurns(t *testing.T) {
	s := newSession("s-1")
	s.Finalizers = []string{appsv1alpha1.SessionFinalizer}
	w, st, r := setup(t, s)
	st.conversations["ws1/uid-1/s-1"] = Conversation{Title: "Socks", ActiveTurnID: "t-1", ActiveTurnStatus: "running", NewTurns: 1, EventSeq: 4}
	for range 2 {
		result, err := w.reconcile(t, r, "s-1")
		if err != nil {
			t.Fatal(err)
		}
		if result.RequeueAfter != activeTurnPoll {
			t.Errorf("requeue %v while a turn is in flight", result.RequeueAfter)
		}
	}
	got := w.session(t, "s-1").Status
	if got.ActiveTurnID != "t-1" || got.ActiveTurnStatus != "running" || got.TurnCount != 1 || got.Title != "Socks" || got.LastActivityAt == nil {
		t.Errorf("status %+v", got)
	}
	st.conversations["ws1/uid-1/s-1"] = Conversation{Title: "Socks", Archived: true}
	result, err := w.reconcile(t, r, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	got = w.session(t, "s-1").Status
	if got.ActiveTurnID != "" || got.TurnCount != 1 || got.Phase != PhaseArchived || result.RequeueAfter != 0 {
		t.Errorf("status %+v, requeue %v", got, result.RequeueAfter)
	}
}

// A deleted Session's conversation is purged before its finalizer goes; a
// purge that fails keeps it.
func TestReconcilePurgesADeletedSession(t *testing.T) {
	s := newSession("s-1")
	s.Finalizers = []string{appsv1alpha1.SessionFinalizer}
	w, st, r := setup(t, s)
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	st.purgeErr = errors.New("postgres is down")
	if err := w.client.Delete(t.Context(), w.session(t, "s-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r, "s-1"); err == nil {
		t.Fatal("a failed purge released the finalizer")
	}
	if s := w.session(t, "s-1"); !slices.Contains(s.Finalizers, appsv1alpha1.SessionFinalizer) {
		t.Fatal("the finalizer went with a failed purge")
	}
	st.purgeErr = nil
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.purged, []string{"ws1/uid-1/s-1"}) || len(st.conversations) != 0 {
		t.Errorf("purged %v, left %v", st.purged, st.conversations)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "s-1"}, &appsv1alpha1.Session{}); !apierrors.IsNotFound(err) {
		t.Errorf("the Session after its purge: %v", err)
	}
}

// A Session that names no Project incarnation is not one this add-on keeps:
// no conversation is created, and its deletion is not held up.
func TestReconcileLeavesASessionWithoutAProject(t *testing.T) {
	s := newSession("s-1")
	s.OwnerReferences = nil
	s.Finalizers = []string{appsv1alpha1.SessionFinalizer}
	w, st, r := setup(t, s)
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if len(st.created) != 0 {
		t.Errorf("created %v", st.created)
	}
	if err := w.client.Delete(t.Context(), w.session(t, "s-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "s-1"}, &appsv1alpha1.Session{}); !apierrors.IsNotFound(err) {
		t.Errorf("the Session: %v", err)
	}
}

// A Project on its way out gets no conversation created again: its teardown
// purges them all.
func TestReconcileCreatesNothingForADeletingProject(t *testing.T) {
	s := newSession("s-1")
	s.Finalizers = []string{appsv1alpha1.SessionFinalizer}
	w, st, r := setup(t, s)
	p := &appsv1alpha1.Project{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "shop"}, p); err != nil {
		t.Fatal(err)
	}
	p.Finalizers = []string{"x"}
	if err := w.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Delete(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if len(st.created) != 0 {
		t.Errorf("created %v for a deleting Project", st.created)
	}
}

// A Session that carries a turn count from before the journal was counted
// has it replaced on the first count, not doubled.
func TestReconcileRecountsAnOldTurnCount(t *testing.T) {
	s := newSession("s-1")
	s.Finalizers = []string{appsv1alpha1.SessionFinalizer}
	s.Status = appsv1alpha1.SessionStatus{Phase: PhaseActive, TurnCount: 2}
	w, st, r := setup(t, s)
	st.conversations["ws1/uid-1/s-1"] = Conversation{NewTurns: 2, EventSeq: 9}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if got := w.session(t, "s-1").Status; got.TurnCount != 2 || got.ObservedEventSeq != 9 {
		t.Errorf("status %+v, want the journal's two turns", got)
	}
	st.conversations["ws1/uid-1/s-1"] = Conversation{NewTurns: 1, EventSeq: 12}
	if _, err := w.reconcile(t, r, "s-1"); err != nil {
		t.Fatal(err)
	}
	if got := w.session(t, "s-1").Status; got.TurnCount != 3 {
		t.Errorf("status %+v, want one more", got)
	}
}
