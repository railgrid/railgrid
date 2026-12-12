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

// Package addonflow is the project assistant's tools for a project that is
// an add-on of the organization: seeing its add-ons (AddonRequests in the
// project's workspace), asking again for its development add-on when
// creating the project could not, and choosing which of its add-ons the
// workspace binds.
//
// Shipping is not here. The production add-on is asked for, and its server
// run on the image the project built for a reviewed commit, by promoting the
// project like any other (virtual-workspaces/apps/release): there is one way
// to production, with its checks, its digest pinning and its status.
//
// They act for the person whose session it is, and as nobody else: every
// request goes to kcp in the project's workspace with the add-on
// impersonating that person (sdk/virtualworkspace.CallerConfig), which the
// hub lets a core add-on do in a workspace that bound it and nowhere else.
// kcp decides as it would for the person: only a workspace admin may create
// an AddonRequest, and its author annotation must be the person, which kcp's
// admission checks. Nothing here goes through the hub's /services: there is
// no bearer of the person's to send there.
//
// Every effect waits for the person (tools.ApprovalAlways), whatever the
// session's approval mode: an add-on's server gets the authors' role in
// the add-on's workspace, and its API is offered to the whole organization.
package addonflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsassistant "github.com/railgrid/railgrid/pkg/addons/apps/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// The tools' names.
const (
	ToolList    = "list_addon_requests"
	ToolRequest = "request_addon"
	ToolBind    = "bind_addon"
)

var addonRequestsGVR = addonrequests.GVR

// Server is the tools.
type Server struct {
	callers addonrequests.Callers
}

// New builds the tools on callers.
func New(callers addonrequests.Callers) *Server {
	return &Server{callers: callers}
}

// AssistantSource is the tools, for one turn of a project
// (appsassistant.Options.Sources).
func (s *Server) AssistantSource() appsassistant.Source {
	return func(_ context.Context, turn appsassistant.Turn) []tools.Source {
		person := strings.TrimSpace(turn.Session.CreatedBy)
		if turn.Project == nil || person == "" {
			return nil
		}
		t := &turnTools{s: s, cluster: turn.Call.Cluster, person: &user.DefaultInfo{Name: person},
			project: turn.Project.Name, projects: turn.Call.Workspace.Client}
		readOnly := turn.Mode.ReadOnly()
		return []tools.Source{tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
			set := tools.Set{Tools: []tools.Tool{t.list()}, Instructions: []string{instructions}}
			if !readOnly {
				set.Tools = append(set.Tools, t.request(), t.bind())
			}
			return set, nil
		})}
	}
}

const instructions = `## Add-ons

A project of an add-on Template ("addon"; "addon-database", with its own PostgreSQL as RAILGRID_ADDON_DATABASE_URL; "addon-backend", the same with backend endpoints and a controller in its scaffold) is an add-on of the organization: native pages, kinds, verbs and MCP tools served by its own server. Follow the build-addon skill.

It has two add-ons. Its DEVELOPMENT add-on ("<project>-dev", shown as "<project> (dev)") is served by the sandbox (` + "`go run . run`" + `, restarted on every change) and bound in this workspace: try every change here. App Studio asks for it when the project is created; when ` +
	ToolList + ` shows a development problem, ask for it again with ` + ToolRequest + `. Its PRODUCTION add-on ("<project>-prod", shown under the project's name) comes with shipping, which is promoting the project like any other, in the project's Release view: a workspace admin promotes a commit whose build succeeded, App Studio asks for the production add-on as them, and runs the build's image, pinned by digest, as the "<project>-prod" Instance with the add-on's kubeconfig (a database flavour's production database is its own, sized at the first promotion). You do not promote and do not run the image yourself: tell the person to promote. Its server publishes the add-on to the organization's workspaces when it starts. Both add-ons serve the same API group, so a workspace binds only one: this one keeps the development add-on, and ` +
	ToolBind + ` switches (it refuses one while the other is bound here; unbind that first). ` + ToolRequest + ` and ` + ToolBind + ` ask the person first, and act as them: only a workspace admin may.`

type turnTools struct {
	s       *Server
	cluster string
	person  user.Info
	// project is the turn's project; projects reads and writes it, as the
	// add-on.
	project  string
	projects client.Client
}

func (t *turnTools) client() (dynamic.Interface, error) {
	return t.s.callers(t.cluster, t.person)
}

// requestView is what the tools show of an AddonRequest.
type requestView struct {
	Name             string `json:"name"`
	DisplayName      string `json:"displayName"`
	Stage            string `json:"stage"`
	Project          string `json:"project,omitempty"`
	Bind             bool   `json:"bind"`
	Phase            string `json:"phase,omitempty"`
	Message          string `json:"message,omitempty"`
	Addon            string `json:"addon,omitempty"`
	ClusterName      string `json:"clusterName,omitempty"`
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
	Binding          string `json:"binding,omitempty"`
}

func viewOf(obj *unstructured.Unstructured) (requestView, error) {
	var ar extensionsv1alpha1.AddonRequest
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ar); err != nil {
		return requestView{}, err
	}
	return requestView{
		Name: ar.Name, DisplayName: ar.Spec.DisplayName, Bind: ar.Spec.Bind,
		Stage: addonrequests.Stage(&ar), Project: ar.Labels[bindings.ProjectLabel],
		Phase: ar.Status.Phase, Message: ar.Status.Message, Addon: ar.Status.Addon, ClusterName: ar.Status.ClusterName,
		KubeconfigSecret: ar.Status.KubeconfigSecret, Binding: ar.Status.Binding,
	}, nil
}

func answer(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}

// refused says what kcp refused, for the model to tell the person.
func refused(what string, err error) error {
	if apierrors.IsForbidden(err) {
		return fmt.Errorf("%s: kcp refused it for you (%v); only an admin of this workspace may", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (t *turnTools) list() tools.Tool {
	return tools.Tool{
		Name:        ToolList,
		Description: "List the add-ons asked for from this workspace (AddonRequests): phase, the add-on's name, the Secret with its server's kubeconfig, and whether it is bound here.",
		Effect:      assistant.ToolRead,
		Approval:    tools.ApprovalNever,
		Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
			c, err := t.client()
			if err != nil {
				return "", err
			}
			list, err := c.Resource(addonRequestsGVR).List(ctx, metav1.ListOptions{})
			if err != nil {
				return "", refused("listing the AddonRequests", err)
			}
			out := []requestView{}
			for i := range list.Items {
				v, err := viewOf(&list.Items[i])
				if err != nil {
					return "", err
				}
				out = append(out, v)
			}
			result := map[string]any{"addonRequests": out}
			if development := t.development(ctx); development != nil {
				result["development"] = development
			}
			return answer(result)
		},
	}
}

// developmentView is how far the project's development add-on got, as the
// project records it.
type developmentView struct {
	Request          string `json:"request"`
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
	Problem          string `json:"problem,omitempty"`
}

// readProject is the turn's project; nil when it cannot be read.
func (t *turnTools) readProject(ctx context.Context) *appsv1alpha1.Project {
	var p appsv1alpha1.Project
	if t.projects == nil || t.projects.Get(ctx, client.ObjectKey{Name: t.project}, &p) != nil {
		return nil
	}
	return &p
}

// addonTemplate is the add-on Template p runs, read from the workspace's
// catalog; false when p runs none, or the Template cannot be read.
func (t *turnTools) addonTemplate(ctx context.Context, p *appsv1alpha1.Project) (templateinfo.Info, bool) {
	if p == nil || p.Spec.Template == nil || t.projects == nil {
		return templateinfo.Info{}, false
	}
	info, err := templateinfo.Read(ctx, t.projects, p.Spec.Template.Name)
	if err != nil || !info.Addon {
		return templateinfo.Info{}, false
	}
	return info, true
}

// development is the project's development add-on; nil for a project of
// another Template.
func (t *turnTools) development(ctx context.Context) *developmentView {
	p := t.readProject(ctx)
	if _, ok := t.addonTemplate(ctx, p); !ok {
		return nil
	}
	return viewOfDevelopment(p)
}

func viewOfDevelopment(p *appsv1alpha1.Project) *developmentView {
	return &developmentView{
		Request:          addonrequests.DevelopmentName(p.Name),
		KubeconfigSecret: bindings.DevelopmentSecretFile(p, addonrequests.KubeconfigSlot),
		Problem:          p.GetAnnotations()[addonrequests.DevelopmentAnnotation],
	}
}

// requestDevelopment asks, as the person, for the project's development
// add-on, or finds the request made before, and records it on the project:
// its kubeconfig in the sandbox's secret files, or why there is none.
func (t *turnTools) requestDevelopment(ctx context.Context, c dynamic.Interface) (string, error) {
	p := t.readProject(ctx)
	if p == nil {
		return "", fmt.Errorf("the project %s cannot be read", t.project)
	}
	if p.DeletionTimestamp != nil {
		return "", fmt.Errorf("the project %s is being deleted", p.Name)
	}
	if _, ok := t.addonTemplate(ctx, p); !ok {
		return "", fmt.Errorf("the project's sandbox does not run an add-on Template (addon, addon-database, addon-backend): it serves no add-on")
	}
	ar, failed := addonrequests.RetryDevelopment(ctx, c, t.person.GetName(), p, developmentWait)
	if failed != nil && errors.Is(failed, addonrequests.ErrRefused) {
		return "", failed
	}
	origUID := p.UID
	origTemplate := p.Spec.Template.DeepCopy()
	for attempt := 0; ; attempt++ {
		candidate := p.DeepCopy()
		changed, err := addonrequests.Record(candidate, ar, failed)
		if err != nil {
			return "", err
		}
		if !changed {
			break
		}
		if err = t.projects.Update(ctx, candidate); err == nil {
			p = candidate
			break
		}
		if !apierrors.IsConflict(err) || attempt >= 3 {
			return "", fmt.Errorf("recording the development add-on on the project: %w", err)
		}
		var latest appsv1alpha1.Project
		if err := t.projects.Get(ctx, client.ObjectKey{Name: t.project}, &latest); err != nil {
			return "", err
		}
		if latest.DeletionTimestamp != nil || latest.UID != origUID || !apiequality.Semantic.DeepEqual(latest.Spec.Template, origTemplate) {
			return "", fmt.Errorf("project %s changed while recording development add-on", t.project)
		}
		p = &latest
	}
	if failed != nil {
		return "", failed
	}
	return answer(map[string]any{
		"request":     ar.Name,
		"phase":       ar.Status.Phase,
		"development": viewOfDevelopment(p),
		"next": "Once the hub has written the kubeconfig the sandbox starts the add-on, which installs itself, and the hub binds it here; " +
			ToolList + " shows the binding.",
	})
}

// developmentWait bounds how long a request waits for the hub to name the
// development add-on; it does so on its first pass.
const developmentWait = 20 * time.Second

// refuseBindBeside refuses binding a request of stage here while the
// project's request of the other stage is bound here: both serve the
// project's API group, and a workspace binds one export of a group.
func (t *turnTools) refuseBindBeside(ctx context.Context, c dynamic.Interface, stage, name string) error {
	conflict, err := addonrequests.BindConflict(ctx, c, t.project, stage, name)
	if err != nil {
		return refused("reading the project's add-on requests", err)
	}
	if conflict == nil {
		return nil
	}
	return fmt.Errorf("the %s add-on %s is bound in this workspace and serves the same API group; a workspace binds only one of them. "+
		"Unbind it first (%s with request %s and bind false), then bind this one", addonrequests.Stage(conflict), conflict.Name, ToolBind, conflict.Name)
}

func (t *turnTools) request() tools.Tool {
	return tools.Tool{
		Name: ToolRequest,
		Description: "Ask the hub again for the project's development add-on, which the sandbox serves and this workspace binds (creates the AddonRequest \"<project>-dev\", as the person), " +
			"or find the one asked for before and hand its kubeconfig to the sandbox. App Studio asks for it when the project is created; use this when " + ToolList + " shows a development problem. " +
			"The production add-on is not asked for here: promoting the project asks for it. The person approves this first.",
		Schema:   json.RawMessage(`{"type":"object","properties":{}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalAlways,
		Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
			c, err := t.client()
			if err != nil {
				return "", err
			}
			return t.requestDevelopment(ctx, c)
		},
	}
}

func (t *turnTools) get(ctx context.Context, c dynamic.Interface, name string) (requestView, error) {
	obj, err := c.Resource(addonRequestsGVR).Get(ctx, strings.TrimSpace(name), metav1.GetOptions{})
	if err != nil {
		return requestView{}, refused("reading the AddonRequest "+name, err)
	}
	return viewOf(obj)
}

func (t *turnTools) bind() tools.Tool {
	return tools.Tool{
		Name: ToolBind,
		Description: "Bind the add-on of an AddonRequest in this workspace (or unbind it with bind=false). The hub binds it once its server has published it; " +
			ToolList + " shows the binding. The person approves this first.",
		Schema: json.RawMessage(`{"type":"object","required":["request"],"properties":{` +
			`"request":{"type":"string","description":"The AddonRequest's name."},` +
			`"bind":{"type":"boolean","description":"false unbinds it; true when absent."}}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalAlways,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			args := struct {
				Request string `json:"request"`
				Bind    *bool  `json:"bind"`
			}{}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			bind := args.Bind == nil || *args.Bind
			c, err := t.client()
			if err != nil {
				return "", err
			}
			if bind {
				current, err := t.get(ctx, c, args.Request)
				if err != nil {
					return "", err
				}
				if err := t.refuseBindBeside(ctx, c, current.Stage, current.Name); err != nil {
					return "", err
				}
			}
			patch, err := json.Marshal(map[string]any{"spec": map[string]any{"bind": bind}})
			if err != nil {
				return "", err
			}
			obj, err := c.Resource(addonRequestsGVR).Patch(ctx, strings.TrimSpace(args.Request), types.MergePatchType, patch, metav1.PatchOptions{})
			if err != nil {
				return "", refused("binding the add-on", err)
			}
			v, err := viewOf(obj)
			if err != nil {
				return "", err
			}
			return answer(v)
		},
	}
}

// DevelopmentAddon asks, as caller, for the development add-on of p, a
// project just created from an add-on Template, and answers the request once
// the hub has named the add-on (projects.Options.DevelopmentAddon).
func (s *Server) DevelopmentAddon(ctx context.Context, cluster string, caller user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
	c, err := s.callers(cluster, caller)
	if err != nil {
		return nil, err
	}
	return addonrequests.RetryDevelopment(ctx, c, caller.GetName(), p, developmentWait)
}
