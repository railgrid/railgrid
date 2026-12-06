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

// The tools of the assistant's other parts, wired to the turn's Project:
// the workflow reads (workflow), the preview and its browser (preview),
// web search and placing binary files (webtools), and the runtime tools
// (runtime.go). What they read they read as the add-on, in the turn's
// workspace, the way the verbs do.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/preview"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/webtools"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/workflow"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/projects"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// turnParts is what the parts' sources are built from.
type turnParts struct {
	call    verbs.Call
	sandbox Sandbox
	files   *workspace.FileStore
	scope   workspace.Scope
	project func(ctx context.Context) (*appsv1alpha1.Project, error)
	// uploads keeps the turn's screenshots; nil keeps none.
	uploads *turnAttachments
	// ledger attaches the Project's working-copy ledger to a context: the
	// working copy's revision is on the Project, and the store reads it only
	// through the ledger a call carries.
	ledger func(ctx context.Context) context.Context
}

// withLedger is ctx carrying the turn's ledger.
func (t turnParts) withLedger(ctx context.Context) context.Context {
	if t.ledger == nil {
		return ctx
	}
	return t.ledger(ctx)
}

// workflowSource is the workflow reads.
func (t turnParts) workflowSource() tools.Source {
	opts := workflow.Options{
		Project: t.project,
		Repository: func(ctx context.Context) (*workflow.Repository, error) {
			p, err := t.project(ctx)
			if err != nil {
				return nil, err
			}
			ref, name, status, ok := projects.RepositoryStatus(ctx, t.call.Workspace.Client, p)
			if !ok {
				return nil, nil
			}
			return &workflow.Repository{Ref: ref, Name: name, Status: strings.ToLower(status)}, nil
		},
		Templates: func(ctx context.Context) ([]unstructured.Unstructured, error) {
			return projects.Templates(ctx, t.call.Workspace.Client)
		},
		AuthSupport: projects.AuthSupport,
	}
	if t.files != nil {
		opts.Files = func(ctx context.Context, limit int) ([]string, bool, error) {
			list, err := t.files.ListFiles(ctx, t.scope, workspace.ListOptions{Limit: limit})
			if err != nil {
				return nil, false, err
			}
			paths := make([]string, 0, len(list.Files))
			for _, f := range list.Files {
				paths = append(paths, f.Path)
			}
			return paths, list.Truncated, nil
		}
	}
	if t.sandbox != nil {
		opts.Preview = func(ctx context.Context) (workflow.Preview, bool, error) {
			p, err := t.project(ctx)
			if err != nil {
				return workflow.Preview{}, false, err
			}
			got, bound, err := t.sandbox.PreviewOf(ctx, t.call, p)
			return workflow.Preview{Ready: got.Ready, PreviewURL: got.PreviewURL, Message: got.Message, Reason: got.Reason, ObservedAccess: got.ObservedAccess}, bound, err
		}
	}
	return workflow.New(opts)
}

// previewTarget is the project's preview as the preview tools need it.
func previewTarget(ctx context.Context, sandbox Sandbox, call verbs.Call, p *appsv1alpha1.Project) (preview.Target, error) {
	got, bound, err := sandbox.PreviewOf(ctx, call, p)
	if err != nil {
		return preview.Target{}, err
	}
	if !bound {
		return preview.Target{Message: "The project has no development preview yet: it has no development template."}, nil
	}
	return preview.Target{Ready: got.Ready, PreviewURL: got.PreviewURL, Message: got.Message,
		Private: got.DesiredAccess == bindings.AccessPrivate || got.ObservedAccess == bindings.AccessPrivate}, nil
}

// previewSource is the preview tools, on the Studio's browser, which a
// private preview signs in through a one-use handoff (previewHandoff). A
// screenshot is kept as an attachment of the turn, which the action row's
// capture names; without attachment storage a result says
// artifact_unavailable.
func (t turnParts) previewSource() tools.Source {
	var save func(ctx context.Context, mediaType string, data []byte) (string, error)
	if t.uploads != nil {
		save = t.uploads.saveScreenshot
	}
	return preview.New(preview.Options{
		SaveScreenshot: save,
		Config:         func(context.Context) (*rest.Config, error) { return t.call.Workspace.Config, nil },
		Preview: func(ctx context.Context) (preview.Target, error) {
			p, err := t.project(ctx)
			if err != nil {
				return preview.Target{}, err
			}
			return previewTarget(ctx, t.sandbox, t.call, p)
		},
		Handoff: func(ctx context.Context, _ string) (string, error) {
			p, err := t.project(ctx)
			if err != nil {
				return "", err
			}
			return previewHandoff(ctx, t.sandbox, t.call, p)
		},
		Current: func(ctx context.Context) error {
			p, err := t.project(ctx)
			if err != nil {
				return err
			}
			revision, err := t.files.SourceRevision(t.withLedger(ctx), t.scope)
			if err != nil {
				return fmt.Errorf("read the working copy's revision: %w", err)
			}
			err = t.sandbox.PreviewServes(ctx, t.call, p, revision)
			if errors.Is(err, development.ErrPreviewBehind) {
				// Only a preview behind the working copy is not current; a
				// check that could not be made is the tool's failure.
				return fmt.Errorf("%w: %w", preview.ErrNotCurrent, err)
			}
			if err != nil {
				return fmt.Errorf("check which revision the development preview serves: %w", err)
			}
			return nil
		},
		Native: true,
	})
}

// ThumbnailPreview is the preview a project card's thumbnail is taken of
// (preview.ThumbnailOptions.Preview), resolved by the sandbox UseSandbox
// set.
func (a *Assistant) ThumbnailPreview(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (preview.Target, error) {
	sandbox := a.devSandbox()
	if sandbox == nil {
		return preview.Target{}, errors.New("the development sandbox is not configured")
	}
	return previewTarget(ctx, sandbox, call, p)
}

// searchSource is web_search on the Studio's search Instance.
func (t turnParts) searchSource() tools.Source {
	return webtools.Search(func(context.Context) (*rest.Config, error) { return t.call.Workspace.Config, nil })
}

// binarySource is import_attachment and download_file: writes of the
// working copy, recorded and synced like the file tools'. import_attachment
// is offered only with attachment storage, and reads the turn's actor's
// uploads to the project.
func binarySource(ft *fileTools, rb *readBeforeWrite, uploads *turnAttachments) tools.Source {
	var attachment func(ctx context.Context, id string) (assistant.Attachment, []byte, error)
	if uploads != nil {
		attachment = uploads.open
	}
	return webtools.Binary(webtools.BinaryOptions{
		Attachment: attachment,
		Put: func(ctx context.Context, opts workspace.PutOptions) (workspace.MutationResult, error) {
			ctx = ft.ctx(ctx)
			result, err := ft.files.PutFile(ctx, ft.scope, opts)
			if err != nil || !result.Changed {
				return result, err
			}
			if _, err := ft.files.AddUncommittedPaths(ctx, ft.scope, changedPaths(result)); err != nil {
				return result, fmt.Errorf("%s was written, but recording it for the next commit failed: %w", result.Path, err)
			}
			ft.changed(ctx)
			return result, nil
		},
		ConfirmRead: func(ctx context.Context, path, expectedVersion string) (string, error) {
			raw, _ := json.Marshal(map[string]string{"path": path})
			version, found, err := rb.authorize(ctx, "the overwrite", gate{pathArg: "path", requireRead: true, allowBinary: true}, raw)
			if err != nil {
				return "", err
			}
			if !found {
				return expectedVersion, nil
			}
			return version, nil
		},
	})
}

// readOnly is src without its tools that have an effect: a Plan or Review
// turn's.
func readOnly(src tools.Source) tools.Source {
	return tools.SourceFunc(func(ctx context.Context, turn tools.TurnInfo) (tools.Set, error) {
		set, err := src.Open(ctx, turn)
		if err != nil {
			return set, err
		}
		kept := set.Tools[:0]
		for _, tool := range set.Tools {
			if tool.Effect == assistant.ToolRead {
				kept = append(kept, tool)
			}
		}
		set.Tools = kept
		return set, nil
	})
}
