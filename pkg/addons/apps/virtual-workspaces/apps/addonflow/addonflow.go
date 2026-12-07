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

// Package addonflow is the project assistant's tools for turning a project
// into an add-on of the organization: asking the hub for the add-on
// (an AddonRequest in the project's workspace), running the image the
// project built as an Instance of infrastructure's add-on Template, and
// binding the add-on into the workspace.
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
	"fmt"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsassistant "github.com/railgrid/railgrid/pkg/addons/apps/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The tools' names.
const (
	ToolList    = "list_addon_requests"
	ToolRequest = "request_addon"
	ToolDeploy  = "deploy_addon"
	ToolBind    = "bind_addon"
)

var (
	addonRequestsGVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonrequests")
	instancesGVR     = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}
)

// Callers hands out clients acting as caller in the workspace of logical
// cluster cluster.
type Callers func(cluster string, caller user.Info) (dynamic.Interface, error)

// CallersFor impersonates callers from the add-on's own configuration: its
// kubeconfig says where kcp is and how to trust it.
func CallersFor(base *rest.Config) Callers {
	return func(cluster string, caller user.Info) (dynamic.Interface, error) {
		config, err := virtualworkspace.CallerConfig(base, cluster, caller)
		if err != nil {
			return nil, err
		}
		return dynamic.NewForConfig(config)
	}
}

// Server is the tools.
type Server struct {
	callers Callers
}

// New builds the tools on callers.
func New(callers Callers) *Server {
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
				set.Tools = append(set.Tools, t.request(), t.deploy(), t.bind())
			}
			return set, nil
		})}
	}
}

const instructions = `## Add-ons

A project built from the add-on scaffold (the "addon" Template) is an add-on of the organization: kinds, verbs and MCP tools served by its own server. Follow the build-addon skill.

It has two add-ons. Its DEVELOPMENT add-on ("<project>-dev", shown as "<project> (dev)") is served by the sandbox (` + "`go run . run`" + `, restarted on every change) and bound in this workspace: try every change here. App Studio asks for it when the project is created; when ` +
	ToolList + ` shows a development problem, ask for it with ` + ToolRequest + ` and development: true. Its PRODUCTION add-on is asked for when the add-on ships: ` +
	ToolRequest + ` without development, then ` + ToolDeploy + ` runs the built image with its kubeconfig, and the organization's workspaces bind it. Both serve the same API group, so a workspace binds only one: ` +
	ToolBind + ` refuses one while the other is bound here (unbind that first). Each of those tools asks the person first, and acts as them: only a workspace admin may.`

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

var namePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// slug is a name made of a display name.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 50 {
		out = strings.Trim(out[:50], "-")
	}
	return out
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

// development is the project's development add-on; nil for a project of
// another Template.
func (t *turnTools) development(ctx context.Context) *developmentView {
	p := t.readProject(ctx)
	if p == nil || p.Spec.Template == nil || p.Spec.Template.Name != AddonTemplate {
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
	if p.Spec.Template == nil || p.Spec.Template.Name != AddonTemplate {
		return "", fmt.Errorf("the project's sandbox is not of the %q Template: it serves no add-on", AddonTemplate)
	}
	ar, failed := addonrequests.EnsureDevelopment(ctx, c, t.person.GetName(), p, developmentWait)
	for attempt := 0; ; attempt++ {
		changed, err := addonrequests.Record(p, ar, failed)
		if err != nil {
			return "", err
		}
		if !changed {
			break
		}
		if err = t.projects.Update(ctx, p); err == nil {
			break
		}
		if !apierrors.IsConflict(err) || attempt >= 3 {
			return "", fmt.Errorf("recording the development add-on on the project: %w", err)
		}
		if err := t.projects.Get(ctx, client.ObjectKey{Name: t.project}, p); err != nil {
			return "", err
		}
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
		Description: "Ask the hub for an add-on of the organization whose server runs in this workspace (creates an AddonRequest, as the person). " +
			"development: true asks for (or repairs) the project's development add-on, which the sandbox serves and this workspace binds; the other arguments are then ignored. " +
			"Without it, it asks for the production add-on, which the built image serves (" + ToolDeploy + "). " +
			"The hub makes the add-on's workspace and writes its server's kubeconfig into this workspace as a Secret; " + ToolList + " shows when it is Ready. " +
			"The add-on's API becomes available to every workspace of the organization once its server runs. The person approves this first.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"development":{"type":"boolean","description":"Ask for the project's development add-on."},` +
			`"displayName":{"type":"string","description":"The production add-on's name in the organization's catalog; required without development."},` +
			`"name":{"type":"string","description":"The AddonRequest's name: lowercase letters, digits and -. Made from displayName when empty."},` +
			`"bind":{"type":"boolean","description":"Bind the production add-on in this workspace once its server has published it; refused while the development add-on is bound here."}}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalAlways,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Development bool   `json:"development"`
				DisplayName string `json:"displayName"`
				Name        string `json:"name"`
				Bind        bool   `json:"bind"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			c, err := t.client()
			if err != nil {
				return "", err
			}
			if args.Development {
				return t.requestDevelopment(ctx, c)
			}
			args.DisplayName = strings.TrimSpace(args.DisplayName)
			if args.DisplayName == "" {
				return "", fmt.Errorf("displayName is required")
			}
			name := strings.TrimSpace(args.Name)
			if name == "" {
				name = slug(args.DisplayName)
			}
			if !namePattern.MatchString(name) || len(name) > 63 {
				return "", fmt.Errorf("name %q: use lowercase letters, digits and -", name)
			}
			if args.Bind {
				if err := t.refuseBindBeside(ctx, c, addonrequests.StageProduction, name); err != nil {
					return "", err
				}
			}
			// kcp's admission refuses an author annotation that is not the
			// person's own username.
			obj, err := addonrequests.New(name, args.DisplayName, t.person.GetName(), addonrequests.StageProduction, args.Bind, t.readProject(ctx))
			if err != nil {
				return "", err
			}
			created, err := c.Resource(addonRequestsGVR).Create(ctx, obj, metav1.CreateOptions{})
			if err != nil {
				return "", refused("asking for the add-on", err)
			}
			v, err := viewOf(created)
			if err != nil {
				return "", err
			}
			return answer(v)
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

func (t *turnTools) deploy() tools.Tool {
	return tools.Tool{
		Name: ToolDeploy,
		Description: "Run the add-on's built image in this workspace as an Instance of the infrastructure \"" + AddonTemplate + "\" Template, " +
			"wired to the server kubeconfig the hub wrote for the AddonRequest. Run again with a new image to roll it. " +
			"The AddonRequest must be Ready. The person approves this first.",
		Schema: json.RawMessage(`{"type":"object","required":["request","image"],"properties":{` +
			`"request":{"type":"string","description":"The AddonRequest's name."},` +
			`"image":{"type":"string","description":"The add-on's image, as the project's build workflow published it (pin a sha- tag)."},` +
			`"instance":{"type":"string","description":"The Instance's name; the AddonRequest's when empty."}}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalAlways,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Request  string `json:"request"`
				Image    string `json:"image"`
				Instance string `json:"instance"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			args.Image = strings.TrimSpace(args.Image)
			if args.Image == "" {
				return "", fmt.Errorf("image is required")
			}
			c, err := t.client()
			if err != nil {
				return "", err
			}
			v, err := t.get(ctx, c, args.Request)
			if err != nil {
				return "", err
			}
			if v.Phase != extensionsv1alpha1.AddonRequestPhaseReady || v.KubeconfigSecret == "" {
				return "", fmt.Errorf("the AddonRequest %s is not Ready yet (phase %q: %s); look again with %s", v.Name, v.Phase, v.Message, ToolList)
			}
			name := strings.TrimSpace(args.Instance)
			if name == "" {
				name = v.Name
			}
			if !namePattern.MatchString(name) {
				return "", fmt.Errorf("instance %q: use lowercase letters, digits and -", name)
			}
			instances := c.Resource(instancesGVR)
			existing, err := instances.Get(ctx, name, metav1.GetOptions{})
			switch {
			case apierrors.IsNotFound(err):
				obj := AddonInstance(name, args.Image, v.KubeconfigSecret)
				if _, err := instances.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
					return "", refused("creating the Instance "+name, err)
				}
			case err != nil:
				return "", refused("reading the Instance "+name, err)
			default:
				if template, _, _ := unstructured.NestedString(existing.Object, "spec", "template"); template != AddonTemplate {
					return "", fmt.Errorf("the Instance %s is of the Template %q, not %q; name another instance", name, template, AddonTemplate)
				}
				patch, err := json.Marshal(map[string]any{"spec": map[string]any{"values": AddonValues(name, args.Image, v.KubeconfigSecret)}})
				if err != nil {
					return "", err
				}
				if _, err := instances.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
					return "", refused("updating the Instance "+name, err)
				}
			}
			return answer(map[string]any{
				"instance": name, "template": AddonTemplate, "image": args.Image, "kubeconfigSecret": v.KubeconfigSecret,
				"next": "The server publishes the add-on when it first runs; " + ToolBind + " binds it here, and the infrastructure tools show the Instance's state.",
			})
		},
	}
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
// project just created from the add-on Template, and answers the request once
// the hub has named the add-on (projects.Options.DevelopmentAddon).
func (s *Server) DevelopmentAddon(ctx context.Context, cluster string, caller user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
	c, err := s.callers(cluster, caller)
	if err != nil {
		return nil, err
	}
	return addonrequests.EnsureDevelopment(ctx, c, caller.GetName(), p, developmentWait)
}
