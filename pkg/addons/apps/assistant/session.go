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

package assistant

// The Session object: one conversation as the control plane sees it, so
// `kubectl get sessions` tells the truth and kcp has an object to authorize
// the Session verbs on. The create-session verb writes it, owned by its
// Project (deleting the project deletes it) and with its finalizer; the
// Session reconciler (controllers/session) creates the engine's session of
// the same name, mirrors it into status, and purges it when the Session goes.
// Conversations is that reconciler's reach into the store.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	sessioncontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/session"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// Session phases.
const (
	PhaseActive   = sessioncontroller.PhaseActive
	PhaseArchived = sessioncontroller.PhaseArchived
)

// newSessionID is a session's name: an object name and a store id at once.
func newSessionID() string { return "s-" + strings.ToLower(rand.Text()[:20]) }

// validSessionID reports an id a caller may choose: a DNS label, because it
// names the Session object.
func validSessionID(id string) error {
	if errs := validation.IsDNS1123Label(id); len(errs) > 0 {
		return fmt.Errorf("id %q: %s", id, strings.Join(errs, "; "))
	}
	return nil
}

// createSessionObject creates the Session object of a new session of p, for
// actor, as the add-on: the title and settings it starts with, and the Model
// it runs on (none: the Studio's). Its finalizer is there from the start, so
// a deletion that lands before the reconciler first sees it still purges
// what the reconciler creates.
func createSessionObject(ctx context.Context, c client.Client, p *appsv1alpha1.Project, id, actor, title, model string, settings json.RawMessage) error {
	var annotations map[string]string
	if model = strings.TrimSpace(model); model != "" {
		annotations = map[string]string{appsv1alpha1.SessionModelAnnotation: model}
	}
	s := &appsv1alpha1.Session{
		ObjectMeta: metav1.ObjectMeta{
			Name:        id,
			Labels:      map[string]string{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner},
			Annotations: annotations,
			Finalizers:  []string{appsv1alpha1.SessionFinalizer},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project",
				Name: p.Name, UID: p.UID, BlockOwnerDeletion: ptr.To(true),
			}},
		},
		Spec: appsv1alpha1.SessionSpec{ProjectRef: p.Name, ThreadID: id, ActorID: actor, Title: strings.TrimSpace(title)},
	}
	if len(settings) > 0 && string(settings) != "null" {
		s.Spec.Settings = &runtime.RawExtension{Raw: settings}
	}
	return c.Create(ctx, s)
}

// sessionCreateTimeout bounds how long create-session waits for the
// reconciler to create the conversation of the Session it wrote.
const sessionCreateTimeout = 20 * time.Second

// awaitConversation waits, on the Session's events, until the Session
// reconciler reports the conversation of id created (its status has a
// phase).
func awaitConversation(ctx context.Context, ws verbs.Workspace, id string) error {
	ctx, cancel := context.WithTimeout(ctx, sessionCreateTimeout)
	defer cancel()
	s := &appsv1alpha1.Session{ObjectMeta: metav1.ObjectMeta{Name: id}}
	return verbs.Await(ctx, ws, s, func() bool { return s.Status.Phase != "" })
}

// deleteSessionObject deletes a session's object; one already gone is fine.
// Its finalizer purges the conversation.
func deleteSessionObject(ctx context.Context, c client.Client, id string) error {
	err := c.Delete(ctx, &appsv1alpha1.Session{ObjectMeta: metav1.ObjectMeta{Name: id}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// sessionObject reads the Session object a sessions verb is on, and the
// scope of its Project. A Session whose Project is not the one it was made
// for is not there.
func (a *Assistant) sessionObject(ctx context.Context, call verbs.Call) (*appsv1alpha1.Session, assistant.Scope, error) {
	s := &appsv1alpha1.Session{}
	if err := call.Workspace.Client.Get(ctx, client.ObjectKey{Name: call.Name}, s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, assistant.Scope{}, fmt.Errorf("session %q: %w", call.Name, assistantstore.ErrNotFound)
		}
		return nil, assistant.Scope{}, err
	}
	if s.DeletionTimestamp != nil || s.Spec.ThreadID != s.Name {
		return nil, assistant.Scope{}, fmt.Errorf("session %q: %w", call.Name, assistantstore.ErrNotFound)
	}
	_, p, err := a.project(ctx, assistant.Scope{Cluster: call.Cluster, OwnerKind: OwnerKind, Owner: s.Spec.ProjectRef})
	if err != nil {
		return nil, assistant.Scope{}, err
	}
	for _, ref := range s.OwnerReferences {
		if ref.Kind == "Project" && ref.UID != p.UID {
			return nil, assistant.Scope{}, fmt.Errorf("session %q: %w", call.Name, assistantstore.ErrNotFound)
		}
	}
	return s, scopeOf(call.Cluster, p), nil
}

// wakeAttempts bounds how often a wake of a Session is tried.
const wakeAttempts = 4

// wake tells the Session reconciler that the conversation of session changed
// outside a turn (its title, or an edit), by stamping the Session's
// metadata: the reconciler, the only writer of its status, reads the store
// again. A failure is retried with backoff; one that still fails is logged,
// and the next turn of the session wakes it.
func (a *Assistant) wake(ctx context.Context, session assistant.Session) {
	ws, err := a.opts.Workspaces.For(ctx, session.Scope.Cluster)
	if err == nil {
		patch := client.RawPatch(types.MergePatchType, []byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, sessionChangedAnnotation, time.Now().UTC().Format(time.RFC3339Nano))))
		backoff := wait.Backoff{Steps: wakeAttempts, Duration: 100 * time.Millisecond, Factor: 3}
		err = wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
			err := ws.Client.Patch(ctx, &appsv1alpha1.Session{ObjectMeta: metav1.ObjectMeta{Name: session.ID}}, patch)
			if err == nil || apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, nil
		})
	}
	if err != nil {
		klog.FromContext(ctx).Error(err, "waking a Session's reconciler", "cluster", session.Scope.Cluster, "session", session.ID)
	}
}

// sessionChangedAnnotation, on a Session, is when its conversation last
// changed outside a turn (wake).
const sessionChangedAnnotation = "apps.ai.railgrid.ai/conversation-changed-at"

// onTurnEnd is told about a turn that ended: a session with no title is
// titled (title.go), and the Session's reconciler is woken to mirror it.
// The turn's own change of status wakes it through the store; the title
// lands after.
func (a *Assistant) onTurnEnd(ctx context.Context, session assistant.Session, _ assistant.Turn) {
	if strings.TrimSpace(session.Title) == "" {
		session = a.titleSession(ctx, session)
		a.wake(ctx, session)
	}
}

// sessionEdited is told about an edit of the engine's session, made outside
// a turn: the Model it runs on is written onto its Session
// (SessionModelAnnotation), and its reconciler woken to mirror its title and
// phase.
func (a *Assistant) sessionEdited(ctx context.Context, session assistant.Session) {
	if err := a.projectModel(ctx, session); err != nil {
		klog.FromContext(ctx).Error(err, "projecting an edit's Model onto its Session", "cluster", session.Scope.Cluster, "session", session.ID)
	}
	a.wake(ctx, session)
}

// projectModel writes the Model the engine's session names onto its Session
// object (SessionModelAnnotation), where the workload identity reconciler
// reads what to grant the Project's ServiceAccount. Unchanged, it writes
// nothing; a session without an object is left alone.
func (a *Assistant) projectModel(ctx context.Context, session assistant.Session) error {
	ws, err := a.opts.Workspaces.For(ctx, session.Scope.Cluster)
	if err != nil {
		return err
	}
	s := &appsv1alpha1.Session{}
	if err := ws.Client.Get(ctx, client.ObjectKey{Name: session.ID}, s); err != nil {
		return client.IgnoreNotFound(err)
	}
	model := strings.TrimSpace(session.Model)
	if s.Annotations[appsv1alpha1.SessionModelAnnotation] == model {
		return nil
	}
	before := s.DeepCopy()
	if model == "" {
		delete(s.Annotations, appsv1alpha1.SessionModelAnnotation)
	} else {
		if s.Annotations == nil {
			s.Annotations = map[string]string{}
		}
		s.Annotations[appsv1alpha1.SessionModelAnnotation] = model
	}
	return client.IgnoreNotFound(ws.Client.Patch(ctx, s, client.MergeFrom(before)))
}

// Conversations is the Session reconciler's reach into the assistant store
// (controllers/session.Conversations).
func (a *Assistant) Conversations() *Conversations { return &Conversations{a: a} }

// Conversations implements controllers/session.Conversations.
type Conversations struct{ a *Assistant }

// sessionScope is the scope of s's conversation.
func sessionScope(cluster, projectUID string, s *appsv1alpha1.Session) assistant.Scope {
	return assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: s.Spec.ProjectRef, OwnerUID: projectUID}
}

// Ensure creates the conversation of s, for its actor, when the store has
// none, and returns what the store says of it: the turns started in its
// journal after afterSeq are counted.
func (c *Conversations) Ensure(ctx context.Context, cluster, projectUID string, s *appsv1alpha1.Session, afterSeq int64) (sessioncontroller.Conversation, error) {
	scope := sessionScope(cluster, projectUID, s)
	system := assistant.Viewer{System: true}
	got, err := c.a.opts.Store.GetSession(ctx, scope, system, s.Name)
	if errors.Is(err, assistantstore.ErrNotFound) {
		spec := assistantengine.SessionSpec{
			ID: s.Name, Title: s.Spec.Title, CreatedBy: s.Spec.ActorID,
			Model: strings.TrimSpace(s.Annotations[appsv1alpha1.SessionModelAnnotation]),
		}
		if s.Spec.Settings != nil {
			spec.Settings = json.RawMessage(s.Spec.Settings.Raw)
		}
		got, err = c.a.engine.CreateSession(ctx, scope, system, spec)
		if errors.Is(err, assistantstore.ErrExists) {
			got, err = c.a.opts.Store.GetSession(ctx, scope, system, s.Name)
		}
	}
	if err != nil {
		return sessioncontroller.Conversation{}, err
	}
	out := sessioncontroller.Conversation{Title: got.Title, Archived: got.Archived}
	turn, err := c.a.opts.Store.ActiveTurn(ctx, cluster, s.Name)
	switch {
	case err == nil:
		out.ActiveTurnID, out.ActiveTurnStatus = turn.ID, string(turn.Status)
	case !errors.Is(err, assistantstore.ErrNotFound):
		return sessioncontroller.Conversation{}, err
	}
	// Every turn the engine starts is one turn.started (or, after an
	// interruption, turn.continued) event in the journal.
	out.EventSeq = afterSeq
	for {
		events, err := c.a.opts.Store.ListEvents(ctx, cluster, s.Name, out.EventSeq, assistantstore.MaxLimit)
		if err != nil {
			return sessioncontroller.Conversation{}, err
		}
		for _, e := range events {
			if e.Type == assistant.EventTurnStarted || e.Type == assistant.EventTurnContinued {
				out.NewTurns++
			}
			out.EventSeq = max(out.EventSeq, e.Seq)
		}
		if len(events) < assistantstore.MaxLimit {
			return out, nil
		}
	}
}

// Purge deletes the conversation of s with its turns, transcript, journal
// and requests (stopping a turn in flight first), then collects the
// attachments that lost their session with it. Each step is idempotent.
func (c *Conversations) Purge(ctx context.Context, cluster, projectUID string, s *appsv1alpha1.Session) error {
	// The engine interrupts a turn in flight first; one another replica
	// runs is asked to stop, and the purge is retried
	// (assistantengine.ErrTurnStopping).
	if err := c.a.engine.PurgeSession(ctx, sessionScope(cluster, projectUID, s), s.Name); err != nil {
		return fmt.Errorf("purging session %s: %w", s.Name, err)
	}
	if c.a.opts.Attachments != nil {
		if _, err := c.a.opts.Attachments.SweepOnce(ctx); err != nil {
			return fmt.Errorf("collecting the session's attachments: %w", err)
		}
	}
	return nil
}

// Changes delivers the turns that change, by any replica sharing the
// store, by their Session.
func (c *Conversations) Changes(ctx context.Context) (<-chan sessioncontroller.Change, func(), error) {
	turns, cancel, err := c.a.opts.Store.WatchTurns(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make(chan sessioncontroller.Change)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case change, ok := <-turns:
				if !ok {
					return
				}
				if change.Resync {
					// What was missed is read again by the Sessions whose
					// turn is in flight (they are polled) and by the next
					// change of the others.
					klog.FromContext(ctx).V(1).Info("Assistant turn notifications were missed; sessions in flight catch up on their own")
					continue
				}
				select {
				case out <- sessioncontroller.Change{Cluster: change.Cluster, SessionID: change.SessionID}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, cancel, nil
}
