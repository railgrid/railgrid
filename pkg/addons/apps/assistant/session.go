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
// the Session verbs on. It is created with the engine's session, under the
// same name, owned by its Project (deleting the project deletes it), and
// deleted with it. Its status follows the turns: the engine tells
// OnTurnStatus when one starts, resumes or parks and OnTurnEnd when it ends.

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Session phases.
const (
	PhaseActive   = "active"
	PhaseArchived = "archived"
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
// actor, as the add-on, naming the Model it runs on (none: the Studio's).
func createSessionObject(ctx context.Context, c client.Client, p *appsv1alpha1.Project, id, actor, title, model string) error {
	now := metav1.Now()
	var annotations map[string]string
	if model = strings.TrimSpace(model); model != "" {
		annotations = map[string]string{appsv1alpha1.SessionModelAnnotation: model}
	}
	s := &appsv1alpha1.Session{
		ObjectMeta: metav1.ObjectMeta{
			Name:        id,
			Labels:      map[string]string{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner},
			Annotations: annotations,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project",
				Name: p.Name, UID: p.UID, BlockOwnerDeletion: ptr.To(true),
			}},
		},
		Spec: appsv1alpha1.SessionSpec{ProjectRef: p.Name, ThreadID: id, ActorID: actor},
	}
	if err := c.Create(ctx, s); err != nil {
		return err
	}
	s.Status = appsv1alpha1.SessionStatus{Title: title, Phase: PhaseActive, UpdatedAt: &now, LastActivityAt: &now}
	return c.Status().Update(ctx, s)
}

// deleteSessionObject deletes a session's object; one already gone is fine.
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

// statusUpdate is a change to a Session's status.
type statusUpdate func(*appsv1alpha1.SessionStatus)

// projectStatus writes a change to the status of the Session object of session,
// as the add-on. A session without one (its object deleted under it) is
// left alone.
func (a *Assistant) projectStatus(ctx context.Context, session assistant.Session, update statusUpdate) error {
	ws, err := a.opts.Workspaces.For(ctx, session.Scope.Cluster)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		s := &appsv1alpha1.Session{}
		if err := ws.Client.Get(ctx, client.ObjectKey{Name: session.ID}, s); err != nil {
			return client.IgnoreNotFound(err)
		}
		before := s.DeepCopy()
		update(&s.Status)
		now := metav1.Now()
		s.Status.UpdatedAt = &now
		err := ws.Client.Status().Patch(ctx, s, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		if !apierrors.IsConflict(err) || attempt >= 4 {
			return client.IgnoreNotFound(err)
		}
	}
}

// onTurnStatus is told when a turn starts, resumes or parks: the Session
// says which turn is in flight and where it is, and counts it once.
func (a *Assistant) onTurnStatus(ctx context.Context, session assistant.Session, turn assistant.Turn, waitingOn *assistant.Request) {
	status := string(turn.Status)
	if waitingOn != nil {
		status = string(assistant.TurnWaiting)
	}
	err := a.projectStatus(ctx, session, func(s *appsv1alpha1.SessionStatus) {
		if s.ActiveTurnID != turn.ID {
			s.TurnCount++
		}
		s.ActiveTurnID, s.ActiveTurnStatus = turn.ID, status
		s.Title, s.Phase = session.Title, phaseOf(session)
		now := metav1.Now()
		s.LastActivityAt = &now
	})
	if err != nil {
		klog.FromContext(ctx).Error(err, "projecting a turn onto its Session", "cluster", turn.Cluster, "session", session.ID, "turn", turn.ID)
	}
}

// onTurnEnd is told about a turn that ended: the Session is idle again and
// titled if it has no title (title.go), and a turn that
// changed the working copy has its last change synced into the development
// sandbox, as v1 did after a mutating turn.
func (a *Assistant) onTurnEnd(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	logger := klog.FromContext(ctx).WithValues("cluster", turn.Cluster, "session", session.ID, "turn", turn.ID)
	if strings.TrimSpace(session.Title) == "" {
		session = a.titleSession(ctx, session)
	}
	err := a.projectStatus(ctx, session, func(s *appsv1alpha1.SessionStatus) {
		if s.ActiveTurnID == turn.ID || s.ActiveTurnID == "" {
			if s.ActiveTurnID == "" {
				s.TurnCount++
			}
			s.ActiveTurnID, s.ActiveTurnStatus = "", ""
		}
		s.Title, s.Phase = session.Title, phaseOf(session)
		now := metav1.Now()
		s.LastActivityAt = &now
	})
	if err != nil {
		logger.Error(err, "projecting a finished turn onto its Session")
	}
	if a.opts.Files == nil {
		return
	}
	ws, p, err := a.project(ctx, session.Scope)
	if err != nil {
		return
	}
	ledgerCtx := workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(ws.Client))
	change, err := a.opts.Files.LastSourceChange(ledgerCtx, workspace.Scope{Cluster: session.Scope.Cluster, ProjectName: p.Name, ProjectUID: string(p.UID)})
	if err != nil || change == nil || change.RunID != turn.ID {
		return
	}
	a.sourceChanged(ctx, verbs.Call{Request: virtualworkspace.Request{Cluster: session.Scope.Cluster, Resource: verbs.ProjectsResource, Name: p.Name}, Workspace: ws}, p)
}

func phaseOf(s assistant.Session) string {
	if s.Archived {
		return PhaseArchived
	}
	return PhaseActive
}

// sessionEdited projects an edit of the engine's session, made outside a
// turn, onto its Session: its title and phase, and the Model it runs on.
func (a *Assistant) sessionEdited(ctx context.Context, session assistant.Session) {
	err := a.projectStatus(ctx, session, func(s *appsv1alpha1.SessionStatus) {
		s.Title, s.Phase = session.Title, phaseOf(session)
	})
	if err == nil {
		err = a.projectModel(ctx, session)
	}
	if err != nil {
		klog.FromContext(ctx).Error(err, "projecting an edit onto its Session", "cluster", session.Scope.Cluster, "session", session.ID)
	}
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
