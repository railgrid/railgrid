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

package development

// What the other parts of the add-on ask of the development sandbox: a sync
// of the working copy, which the development reconciler runs on every change
// of the Project's ledger revision and of its sandbox
// (controllers/development), and whether the preview serves a revision of
// it. Nothing here runs in the background or remembers anything: what a sync
// left behind (the revision synced, the agents' revision offsets, the last
// failure) is the Project's status.development.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

const (
	// syncWaitTimeout bounds how long a preview check waits for the
	// development reconciler to sync the revision asked about: one component
	// sync's bound.
	syncWaitTimeout = componentSyncTimeout
)

// Server is the development verbs, and what the other parts of the add-on
// ask of the sandbox.
type Server struct{ s *server }

// New builds the development part.
func New(opts Options) *Server {
	return &Server{s: newServer(opts)}
}

func newServer(opts Options) *server {
	return &server{
		opts:          opts,
		operations:    processOperations,
		edge:          newEdgeProbe(opts.PreviewProbe, opts.PreviewInsecureSkipTLSVerify),
		syncBinary:    newSyncBinaryCache(),
		binaryNotices: map[string]bool{},
		syncWait:      syncWaitTimeout,
	}
}

// Table is the development verbs on projects.
func (d *Server) Table() verbs.Table { return d.s.table() }

// ErrPreviewBehind is what PreviewServes wraps when a component serves
// another revision than the one asked about; its other errors are a status
// that could not be read.
var ErrPreviewBehind = errors.New("the development preview is behind the working copy")

// PreviewServes reports whether every development component of p serves the
// working copy at revision: nil when it does, an error saying which one does
// not. A screenshot of the preview is only of revision when it does.
//
// The development reconciler's sync of revision is waited for first (at most
// syncWaitTimeout), on the Project's status.development: a check made right
// after a write is about the sync that write wakes, not the moment before it
// lands. When the preview is behind and that sync failed, the error says how
// it failed.
func (d *Server) PreviewServes(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, revision uint64) error {
	p = d.s.waitForSync(ctx, call.Workspace, p, revision)
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return err
	}
	behind := func(format string, args ...any) error {
		err := fmt.Errorf(format, args...)
		if dev := p.Status.Development; dev != nil && dev.LastSyncError != "" {
			return fmt.Errorf("%w: %w; the development sync after the last change failed: %s", ErrPreviewBehind, err, dev.LastSyncError)
		}
		return fmt.Errorf("%w: %w", ErrPreviewBehind, err)
	}
	offsets := offsetsOf(p)
	rt := sandbox{config: call.Workspace.Config}
	for _, component := range target.sortedComponents() {
		at := ref{Name: target.ResourceName, Component: component}
		body, status, err := rt.get(ctx, at, verbProcess, 16<<10)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("component %s process status returned %d", component, status)
		}
		var process struct {
			SourceRevision uint64 `json:"sourceRevision"`
		}
		if err := json.Unmarshal(body, &process); err != nil {
			return fmt.Errorf("decode component %s process status: %w", component, err)
		}
		if want := offsets.mapped(component, revision); process.SourceRevision != want {
			return behind("component %s is serving workspace revision %d, want %d", component, process.SourceRevision, want)
		}
	}
	return nil
}

// waitForSync waits, at most syncWait and on the Project's events, until
// its status says revision was synced or its sync failed, and returns the
// Project as it then is.
func (s *server) waitForSync(ctx context.Context, ws verbs.Workspace, p *appsv1alpha1.Project, revision uint64) *appsv1alpha1.Project {
	settled := func(current *appsv1alpha1.Project) bool {
		dev := current.Status.Development
		return dev != nil && (uint64(dev.SyncedRevision) >= revision || dev.LastSyncError != "")
	}
	if settled(p) || s.syncWait <= 0 {
		return p
	}
	waitCtx, cancel := context.WithTimeout(ctx, s.syncWait)
	defer cancel()
	current := p.DeepCopy()
	if err := verbs.Await(waitCtx, ws, current, func() bool { return settled(current) }); err != nil && current.UID != p.UID {
		return p
	}
	return current
}

// Syncer syncs a project's working copy into its development sandbox, for
// the development reconciler.
type Syncer struct{ s *server }

// NewSyncer builds a Syncer reading the working copies tree holds.
func NewSyncer(tree SourceTree) *Syncer {
	return &Syncer{s: newServer(Options{SourceTree: tree})}
}

// Synced is what one sync did.
type Synced struct {
	// Revision is the working copy's source revision every component now
	// runs.
	Revision uint64
	// Instance is the development Instance synced, and its incarnation.
	Instance    string
	InstanceUID string
	// Offsets are the components' revision offsets after the sync.
	Offsets map[string]uint64
}

// TargetError is a project that can have no sandbox as it is (no Template,
// one not in the catalog or with no development components): only a change
// to it helps.
type TargetError struct{ Err error }

func (e *TargetError) Error() string { return e.Err.Error() }
func (e *TargetError) Unwrap() error { return e.Err }

// Sandbox is the development Instance of p, by name and incarnation, and
// whether it is there. A read that failed is an error; a project that can
// have no sandbox is a TargetError.
func Sandbox(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (name, uid string, found bool, err error) {
	if p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != "" {
		// The Template is read first, so a read that failed is told from
		// one that is not there.
		if _, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name); err != nil && !apierrors.IsNotFound(err) {
			return "", "", false, err
		}
	}
	target, err := resolveTarget(ctx, reader, p)
	if err != nil {
		return "", "", false, &TargetError{Err: err}
	}
	inst, err := readInstance(ctx, reader, target)
	if apierrors.IsNotFound(err) {
		return target.ResourceName, "", false, nil
	}
	if err != nil {
		return target.ResourceName, "", false, err
	}
	return target.ResourceName, string(inst.GetUID()), true, nil
}

// Sync syncs p's working copy into its development sandbox, as the add-on,
// in the workspace c and config address. ctx carries the working copy's
// ledger. Offsets start from p's status.development.
func (y *Syncer) Sync(ctx context.Context, cluster string, c client.Client, config *rest.Config, p *appsv1alpha1.Project) (Synced, error) {
	target, err := resolveTarget(ctx, c, p)
	if err != nil {
		return Synced{}, err
	}
	inst, err := readInstance(ctx, c, target)
	if err != nil {
		return Synced{}, err
	}
	offsets := offsetsOf(p)
	_, revision, err := y.s.sync(ctx, c, sandbox{config: config}, scopeOf(cluster, p), p, target, offsets)
	out := Synced{Revision: revision, Instance: target.ResourceName, InstanceUID: string(inst.GetUID()), Offsets: map[string]uint64(offsets)}
	return out, err
}

// Provisioning reports a sync that failed only because the sandbox is not up
// yet: its Instance is not there or is being replaced, or a component does
// not accept traffic yet. A sync that already reached a component, and every
// refusal of what was sent, is not.
func Provisioning(err error) bool {
	var partial *partialError
	if errors.As(err, &partial) {
		return false
	}
	if apierrors.IsNotFound(err) || errors.Is(err, errInstanceReplacing) {
		return true
	}
	var status *syncHTTPError
	if !errors.As(err, &status) {
		return false
	}
	switch status.status {
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return true
	case http.StatusConflict:
		// A 409 is provisioning only when the agent says its routing is not
		// ready; a revision or content conflict is not.
		detail := strings.ToLower(status.detail)
		return strings.Contains(detail, "not ready") || strings.Contains(detail, "runtime namespace") ||
			strings.Contains(detail, "controlserviceref") || strings.Contains(detail, "control service")
	}
	return false
}

// Permanent reports a sync refused for what was sent or how the project is
// laid out: only a change to the working copy or the Template helps, and the
// next one wakes the reconciler.
func Permanent(err error) bool {
	return errors.Is(err, ErrRefused)
}

// ErrRefused is a sync refused for what was sent (Permanent).
var ErrRefused = errors.New("the development sandbox refused the sync")

// offsetsOf is p's components' revision offsets, from its status.
func offsetsOf(p *appsv1alpha1.Project) revisions {
	out := revisions{}
	if p != nil && p.Status.Development != nil {
		for _, c := range p.Status.Development.Components {
			if c.RevisionOffset > 0 {
				out[c.Name] = uint64(c.RevisionOffset)
			}
		}
	}
	return out
}
