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
// after they changed a working copy, and whether the preview serves a
// revision of it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	// targetLookupTimeout bounds reading the Template a sync after a change
	// goes to.
	targetLookupTimeout = 30 * time.Second
	// syncReadyTimeout is how long a sync after a change waits for the
	// sandbox to be provisioned: the change that selected a Template lands
	// before the reconciler has created the Instance, and its pod needs time
	// to accept traffic.
	syncReadyTimeout        = 5 * time.Minute
	syncReadyInitialBackoff = time.Second
	syncReadyMaxBackoff     = 15 * time.Second
	// syncWaitTimeout bounds how long a preview check waits for the syncs
	// changes scheduled: one component sync's bound.
	syncWaitTimeout = componentSyncTimeout
)

// Server is the development verbs, and what the other parts of the add-on
// ask of the sandbox.
type Server struct{ s *server }

// New builds the development part.
func New(opts Options) *Server {
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	return &Server{s: &server{
		opts:          opts,
		edge:          newEdgeProbe(opts.PreviewProbe, opts.PreviewInsecureSkipTLSVerify),
		syncBinary:    newSyncBinaryCache(),
		binaryNotices: map[string]bool{},
		background: background{
			tails:        map[string]chan struct{}{},
			failed:       map[string]error{},
			syncWait:     syncWaitTimeout,
			readyTimeout: syncReadyTimeout,
			readyBackoff: syncReadyInitialBackoff,
			readyMax:     syncReadyMaxBackoff,
		},
	}}
}

// Table is the development verbs on projects.
func (d *Server) Table() verbs.Table { return d.s.table() }

// ScheduleSync syncs p's working copy into its sandbox after a change to it,
// in the background: the change is answered without waiting for the
// sandbox. Syncs of one project run one after the other, in the order they
// were asked for. A sandbox still being provisioned is waited for; any other
// failure is logged, and the next change or sync-development retries it.
func (d *Server) ScheduleSync(_ context.Context, call verbs.Call, p *appsv1alpha1.Project) {
	d.s.scheduleSync(call, p)
}

// ErrPreviewBehind is what PreviewServes wraps when a component serves
// another revision than the one asked about; its other errors are a status
// that could not be read.
var ErrPreviewBehind = errors.New("the development preview is behind the working copy")

// PreviewServes reports whether every development component of p serves the
// working copy at revision: nil when it does, an error saying which one does
// not. A screenshot of the preview is only of revision when it does.
//
// A sync a change scheduled is waited for first (at most syncWaitTimeout):
// a check made right after a write is about the sync that write started,
// not the moment before it lands. When the preview is behind and that sync
// failed, the error says how it failed.
func (d *Server) PreviewServes(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, revision uint64) error {
	syncErr := d.s.waitForSyncs(ctx, call.Cluster, p)
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return err
	}
	behind := func(format string, args ...any) error {
		err := fmt.Errorf(format, args...)
		if syncErr != nil {
			return fmt.Errorf("%w: %w; the development sync after the last change failed: %w", ErrPreviewBehind, err, syncErr)
		}
		return fmt.Errorf("%w: %w", ErrPreviewBehind, err)
	}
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
		if want := d.s.revisions.mapped(call.Cluster, at, revision); process.SourceRevision != want {
			return behind("component %s is serving workspace revision %d, want %d", component, process.SourceRevision, want)
		}
	}
	return nil
}

// syncKey is one project incarnation's queue of syncs.
func syncKey(cluster string, p *appsv1alpha1.Project) string {
	return strings.Join([]string{cluster, p.Name, string(p.UID)}, "/")
}

func (s *server) scheduleSync(call verbs.Call, p *appsv1alpha1.Project) {
	if p == nil || p.DeletionTimestamp != nil || s.opts.SourceTree == nil {
		return
	}
	project := p.DeepCopy()
	key := syncKey(call.Cluster, project)
	s.mu.Lock()
	if s.opts.Context.Err() != nil {
		s.mu.Unlock()
		return
	}
	previous := s.tails[key]
	done := make(chan struct{})
	s.tails[key] = done
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		defer func() {
			close(done)
			s.mu.Lock()
			if s.tails[key] == done {
				delete(s.tails, key)
			}
			s.mu.Unlock()
		}()
		ctx := s.opts.Context
		if previous != nil {
			select {
			case <-previous:
			case <-ctx.Done():
				return
			}
		}
		err := s.syncAfterChange(ctx, call, project)
		if err != nil && ctx.Err() == nil {
			klog.FromContext(ctx).Info("Development sync after a change failed", "cluster", call.Cluster, "project", project.Name, "err", err.Error())
		}
		s.mu.Lock()
		if err != nil {
			s.failed[key] = err
		} else {
			delete(s.failed, key)
		}
		s.mu.Unlock()
	}()
}

// waitForSyncs waits for the syncs scheduled for p so far, at most
// syncWaitTimeout, and answers how the last one that ended failed (nil when
// it succeeded or none ran).
func (s *server) waitForSyncs(ctx context.Context, cluster string, p *appsv1alpha1.Project) error {
	key := syncKey(cluster, p)
	s.mu.Lock()
	tail := s.tails[key]
	s.mu.Unlock()
	if tail != nil {
		timer := time.NewTimer(s.syncWait)
		select {
		case <-tail:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[key]
}

// syncAfterChange syncs the working copy, retrying while the sandbox is
// being provisioned.
func (s *server) syncAfterChange(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) error {
	// The request that scheduled this is over: the ledger is carried again.
	ctx = workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(call.Workspace.Client))
	c := call.Workspace.Client
	rt := sandbox{config: call.Workspace.Config}
	deadline := time.Now().Add(s.readyTimeout)
	backoff := s.readyBackoff
	for {
		lookup, cancel := context.WithTimeout(ctx, targetLookupTimeout)
		target, err := resolveTarget(lookup, c, p)
		cancel()
		if err == nil {
			_, err = s.sync(ctx, c, rt, scopeOf(call.Cluster, p), p, target)
		}
		if err == nil || !provisioning(err) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("the development environment was not ready within %s: %w", s.readyTimeout, err)
		}
		timer := time.NewTimer(min(backoff, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, s.readyMax)
	}
}

// provisioning reports a sync that failed only because the sandbox is not up
// yet: its Instance is not there or is being replaced, or a component does
// not accept traffic yet. A sync that already reached a component, and every
// refusal of what was sent, is not retried.
func provisioning(err error) bool {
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

// background is the state of the syncs a change schedules.
type background struct {
	tails map[string]chan struct{}
	// failed is how the last sync of a project that ended failed; a sync
	// that succeeds clears it.
	failed  map[string]error
	workers sync.WaitGroup
	// syncWait bounds how long a preview check waits for scheduled syncs.
	syncWait time.Duration
	// The provisioning wait, replaced in tests.
	readyTimeout, readyBackoff, readyMax time.Duration
}
