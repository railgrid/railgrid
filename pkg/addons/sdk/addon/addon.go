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

// Package addon is a whole add-on in one value: its kinds, the verbs it
// serves on them, its backend endpoints, the tools of its MCP endpoint, the
// reconcilers of its objects, what it needs besides kcp (its database) and
// its pages in the console. Main turns an Addon
// into the add-on's binary:
//
//	<name> init --url URL    install the add-on into its workspace
//	<name> serve             run its server and its reconcilers
//	<name> run --url URL     both: install, then serve
//
// An add-on's workspace is one an organization asks the hub for (a Request)
// or one of the platform's own. Everything the binary needs of it is the
// kubeconfig of an identity that holds the authors' role there. `run` is for
// an add-on deployed as one container that holds such a kubeconfig: it
// installs what this build ships every time it starts, so a new image is a
// new version of the API.
//
// What the add-on installs is written out of its CustomResourceDefinitions
// (install.Generate): there are no generated files to keep, and nothing of
// kcp's tooling to run.
//
// The packages this one is made of stay available to an add-on that outgrows
// it: install, virtualworkspace, workspaces, apiexportprovider,
// leaderelection.
package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	corev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
	"github.com/railgrid/railgrid/pkg/version"
)

// The environment an add-on's binary reads.
const (
	// EnvKubeconfig names the kubeconfig of the add-on's identity in its
	// workspace. KUBECONFIG is read when it is unset.
	EnvKubeconfig = "RAILGRID_ADDON_KUBECONFIG"
	// EnvURL is the address kcp reaches the add-on's server at: --url.
	EnvURL = "RAILGRID_ADDON_URL"
	// EnvPort is the port the server listens on; 8080 unset.
	EnvPort = "PORT"
	// EnvTLSCertFile and EnvTLSKeyFile are the server's certificate.
	EnvTLSCertFile = "RAILGRID_ADDON_TLS_CERT_FILE"
	EnvTLSKeyFile  = "RAILGRID_ADDON_TLS_KEY_FILE"
	// EnvKCPClientCAFile is the CA of the client certificate kcp presents
	// when it forwards a request. Without it, and a certificate to serve
	// with, nothing kcp forwards is believed.
	EnvKCPClientCAFile = "RAILGRID_ADDON_KCP_CLIENT_CA_FILE"
)

const (
	// defaultClientQPS and defaultClientBurst raise client-go's 5 QPS / 10
	// burst defaults for per-workspace addon clients while staying bounded
	// against runaway loops or retry storms.
	defaultClientQPS   float32 = 50
	defaultClientBurst int     = 100
)

// Addon is an add-on.
type Addon struct {
	// Name is the add-on's short name, a DNS label: its logs, the identity
	// of its server, the Lease its reconcilers are elected on.
	Name string
	// Group and Version are its API, e.g. "greetings.example.dev", "v1alpha1".
	Group, Version string
	// ExportName is its APIExport's name; unset, Group.
	ExportName string
	// AddToScheme registers the add-on's kinds, for its reconcilers' typed
	// clients: its API package's AddToScheme.
	AddToScheme func(*runtime.Scheme) error
	// CRDs holds the CustomResourceDefinitions of its kinds, one YAML file
	// each, as controller-gen writes them: usually an embed.FS.
	CRDs fs.FS
	// Spec is how a catalog shows the add-on. Its export is written by init;
	// a display name left empty stays the one the add-on was asked for with,
	// and a release left empty is the binary's version (pkg/version.Version,
	// which the add-on's build sets with -ldflags -X).
	Spec extensionsv1alpha1.AddonSpec
	// Claims is what the add-on needs in a workspace that binds it, beyond
	// its own kinds. Binding the add-on accepts them. What it uses of
	// another add-on goes in Uses instead.
	Claims []install.Claim
	// Uses is what the add-on uses of other add-ons: each one is added to
	// spec.requires (optional when Use.Optional is true), and what is used of
	// it is claimed. A workspace binds the add-on only next to required ones,
	// and binding both lets this add-on's server read those kinds and call
	// those verbs in that workspace, as itself.
	Uses []Use
	// Verbs are served on the objects of the add-on's cluster-scoped kinds.
	Verbs []Verb
	// Endpoints are the add-on's backend endpoints in each workspace that
	// binds it: workspace resources of its API, for what belongs to the
	// workspace rather than to one object.
	Endpoints []Endpoint
	// Tools are the add-on's own tools, in its MCP endpoint in each
	// workspace that binds it, which the hub folds into the workspace's own.
	// The endpoint has, besides them, a list_<plural> and a get_<singular>
	// tool for every kind of CRDs (pkg/addons/sdk/readtools): an assistant
	// sees every object of the workspace, with its status, without a tool
	// written for it. A Tool named like one of those takes its place. None,
	// and the add-on still exports the endpoint when Skills or CRDs are set.
	Tools []Tool
	// TurnVerifier optionally overrides the default JWKS-backed turn assertion
	// verifier constructed from the add-on's kcp baseConfig (used in tests).
	TurnVerifier *turnauth.Verifier
	// MCPInstructions is sent as the MCP server's InitializeResult.Instructions
	// when non-empty; unset, Spec.Description is sent instead.
	MCPInstructions string
	// Skills holds bundled skill packages (<pkg>/SKILL.md and optional
	// supporting files such as <pkg>/reference/*.md), served read-only as
	// railgrid+skill:// MCP resources on the add-on's MCP endpoint. A
	// SKILL.md starts with YAML frontmatter: name, description (one line,
	// what an agent decides by) and tags (what the skill is about, such as
	// slides, design, writing). The hub and the agents add-on read the
	// resources into the catalog of every workspace that binds the add-on,
	// where agents find them with skills_search and skills_read; no client
	// is handed the resources themselves. A directory whose name starts
	// with "_" or "." is not a package.
	Skills fs.FS
	// Controllers register the add-on's reconcilers on a manager that
	// engages every workspace that bound it. They run on one replica at a
	// time.
	Controllers []func(mcmanager.Manager) error
	// Dependencies are what the add-on's server needs besides kcp, such as
	// its database: started when it serves, and part of its readiness.
	Dependencies []Dependency
	// UI is the add-on's pages in the console. Nil, it has none and is used
	// through its API alone. Spec.UI is written from it: leave that unset.
	UI *UI
	// MemberAccess narrows what an ordinary member of a workspace may do
	// with the add-on's API. Nil keeps the default: every member holds every
	// verb on every kind, verb and endpoint of the add-on. Not nil, members
	// hold only its Rules (and the add-on's mcp and ui resources), the
	// workspace's admins keep everything, and the add-on grants the rest
	// itself, per object: with ClusterRoles and bindings it writes through
	// its Claims, or with a ClusterRole labelled
	// install.WorkspaceMembersAggregationLabel for what every member gets.
	// A workspace Token holds all a member does. An agent bound to the
	// workspace tools holds the Rules, mcp and ui, but is no member: it gets
	// nothing from a role with that label, and the membership marker
	// (install.WorkspaceMemberMarkerRoleName) says no for it. Grant an agent
	// more per object, like a person.
	MemberAccess *MemberAccess
}

// MemberAccess is what an ordinary member of a workspace that binds the
// add-on may do with its API (Addon.MemberAccess).
type MemberAccess struct {
	// Rules are in the add-on's own API group. None gives members the
	// add-on's mcp and ui resources and nothing else.
	Rules []MemberRule
}

// MemberRule is one rule of MemberAccess: Verbs on Resources (a kind's
// plural, "<plural>/<verb>" of one of Verbs, or an endpoint's name),
// optionally only on the objects ResourceNames. With ResourceNames, create is
// for "<plural>/<verb>" alone: creating an object names none to match.
type MemberRule = install.MemberRule

// Verb is one verb of the add-on: POST, or any method, on
// /apis/<group>/<version>/<resource>/<name>/<verb> of a workspace that bound
// it.
type Verb struct {
	// Resource is the plural of the kind the verb is on.
	Resource string
	// Name is the verb.
	Name string
	// ReadOnly marks the verb as safe for workspace-access identities
	// (such as read-only query subresources). Mutating verbs keep this false.
	ReadOnly bool
	// Handle answers one call. kcp has already let the caller use the verb
	// and read the object it is on, and the add-on's server has asked again.
	Handle func(w http.ResponseWriter, r *http.Request, call Call)
}

// TurnContext carries the invoking agent turn's ID and per-addon HMAC token
// passed by the Agents MCP gateway (?turn=<id> and X-Railgrid-Turn-Token header).
type TurnContext struct {
	TurnID    string
	TurnToken string
}

// Call is one call of a verb, an endpoint, or a tool.
type Call struct {
	virtualworkspace.Request
	// Caller is who called, as kcp named them.
	Caller user.Info
	// Workspace is a dynamic client for the caller's workspace authenticated as
	// the add-on's service identity (not Caller): it can reach the add-on's own
	// kinds and every resource claimed via Claims or Uses, regardless of what
	// Caller is permitted to do.
	//
	// WARNING (confused-deputy risk): kcp only authorized Caller to invoke this
	// handler's verb, endpoint, or MCP tool. Before reading, mutating, or
	// otherwise acting on resources through Workspace — especially external
	// add-on GVRs declared in Addon.Uses — handlers MUST verify Caller's
	// permissions first using Call.Allowed, Call.AllowedResource, or
	// Call.RequireAllowed.
	Workspace dynamic.Interface
	// Config is Workspace's REST client configuration: the add-on's export
	// virtual workspace, addressed at the caller's workspace, authenticated as
	// the add-on's service identity (not Caller). Cross-addon verbs are invoked
	// with it (pkg/addons/sdk/verbcall).
	//
	// WARNING (confused-deputy risk): requests made with Config carry the
	// add-on's own service identity and claimed permissions, NOT Caller's. Any
	// endpoint, verb, or tool that reads or invokes external add-ons through
	// Config MUST check Call.Allowed, Call.AllowedResource, or
	// Call.RequireAllowed for those external GVRs (and any target subresource
	// or parent object) before issuing the call.
	Config *rest.Config
	// reviewer asks kcp about the caller (Allowed, AllowedResource, RequireAllowed).
	reviewer *virtualworkspace.Reviewer
	// baseConfig is the add-on's own kcp front-door client configuration, used
	// to reach hub virtual workspaces (such as the workspace directory) on
	// kcp's public/front-proxy address.
	baseConfig *rest.Config
	// directoryCache is the server-scoped cached workspace directory shared
	// across calls so Call.Directory never allocates an HTTP client per call.
	directoryCache *directory.Cache
	// turnID and turnToken are extracted from ?turn=&turnToken= on MCP requests.
	turnID    string
	turnToken string
	// Actor is the verified turn-actor identity from X-Railgrid-Turn-Assertion,
	// or nil when the request carried no turn assertion.
	Actor *turnauth.Actor
}

// ErrForbidden is wrapped by errors returned from Call.RequireAllowed when kcp
// denies the caller the requested action in the call's workspace.
var ErrForbidden = errors.New("forbidden")

// AllowedResource asks kcp whether the caller may perform verb on gvr (and
// optional object name and subresource) in the call's workspace.
//
// It is a caller-scoped convenience wrapper around Call.Allowed for handlers
// checking access before reading, mutating, or invoking verbs through
// Call.Workspace or Call.Config — especially on external add-on GVRs declared
// in Addon.Uses, where Call.Workspace and Call.Config authenticate as the
// add-on's service identity rather than Caller. When invoking an external
// add-on's verb subresource, also check "get" on the parent object if the
// serving add-on gates on reading it.
func (c Call) AllowedResource(ctx context.Context, gvr schema.GroupVersionResource, name, subresource, verb string) (bool, error) {
	if gvr.Resource == "" || verb == "" {
		return false, fmt.Errorf("access review requires non-empty resource and verb (got resource %q, verb %q)", gvr.Resource, verb)
	}
	return c.Allowed(ctx, authorizationv1.ResourceAttributes{
		Group:       gvr.Group,
		Version:     gvr.Version,
		Resource:    gvr.Resource,
		Subresource: subresource,
		Name:        name,
		Verb:        verb,
	})
}

// RequireAllowed checks AllowedResource for Caller and returns nil only when
// kcp explicitly allows the action in the call's workspace.
//
// When kcp denies Caller, the returned error wraps ErrForbidden so HTTP
// handlers can return 403 Forbidden while distinguishing access-review
// failures (such as ErrNoReviewer or transient kcp errors).
func (c Call) RequireAllowed(ctx context.Context, gvr schema.GroupVersionResource, name, subresource, verb string) error {
	allowed, err := c.AllowedResource(ctx, gvr, name, subresource, verb)
	if err != nil {
		return err
	}
	if !allowed {
		what := gvr.Resource
		if subresource != "" {
			what += "/" + subresource
		}
		if gvr.Group != "" {
			what += " of " + gvr.Group
		}
		if name != "" {
			return fmt.Errorf("%w: you may not %s %s %q in this workspace", ErrForbidden, verb, what, name)
		}
		return fmt.Errorf("%w: you may not %s %s in this workspace", ErrForbidden, verb, what)
	}
	return nil
}

// TurnContext returns the turn context attached to an MCP tool call, if any.
func (c Call) TurnContext() (TurnContext, bool) {
	if c.turnID == "" || c.turnToken == "" {
		return TurnContext{}, false
	}
	return TurnContext{TurnID: c.turnID, TurnToken: c.turnToken}, true
}

// extractTurnContext extracts turnID and turnToken from the request, preferring
// the X-Railgrid-Turn-Token header over the legacy query parameter.
func extractTurnContext(r *http.Request) (turnID, turnToken string) {
	q := r.URL.Query()
	turnToken = strings.TrimSpace(r.Header.Get("X-Railgrid-Turn-Token"))
	if turnToken == "" {
		turnToken = strings.TrimSpace(q.Get("turnToken"))
	}
	return strings.TrimSpace(q.Get("turn")), turnToken
}

// release is the Addon's spec.release: the one Spec names, or else the
// binary's version, whatever the build stamped, as the hub's /config.json
// does. Only a build that stamped none ("dev") reports none.
func (a Addon) release() string {
	if a.Spec.Release != "" {
		return a.Spec.Release
	}
	if v := strings.TrimSpace(version.Version); v != "dev" {
		return v
	}
	return ""
}

func (a Addon) exportName() string {
	if a.ExportName != "" {
		return a.ExportName
	}
	return a.Group
}

// forwarded reports whether kcp forwards anything to the add-on's server: a
// verb, a backend endpoint, the MCP endpoint or the micro-frontend.
func (a Addon) forwarded() bool {
	if len(a.Verbs) > 0 || len(a.Endpoints) > 0 || a.UI != nil {
		return true
	}
	mcp, _ := a.servesMCP()
	return mcp
}

func (a Addon) validate() error {
	if problems := validation.IsDNS1123Label(a.Name); len(problems) > 0 {
		return fmt.Errorf("add-on name %q: %s", a.Name, strings.Join(problems, "; "))
	}
	if a.Group == "" || a.Version == "" {
		return fmt.Errorf("add-on %s: Group and Version are required", a.Name)
	}
	if a.CRDs == nil {
		return fmt.Errorf("add-on %s: CRDs is required: an add-on exports at least one kind", a.Name)
	}
	if len(a.Controllers) > 0 && a.AddToScheme == nil {
		return fmt.Errorf("add-on %s: AddToScheme is required with Controllers", a.Name)
	}
	for _, verb := range a.Verbs {
		if verb.Handle == nil {
			return fmt.Errorf("add-on %s: verb %s/%s has no handler", a.Name, verb.Resource, verb.Name)
		}
	}
	if a.Spec.UI != nil {
		return fmt.Errorf("add-on %s: set UI, not Spec.UI: init writes spec.ui from UI", a.Name)
	}
	if err := validateLogo(a.Spec.Logo); err != nil {
		return fmt.Errorf("add-on %s: %w", a.Name, err)
	}
	if err := a.validateUses(); err != nil {
		return fmt.Errorf("add-on %s: %w", a.Name, err)
	}
	if a.UI != nil {
		if err := a.UI.validate(); err != nil {
			return fmt.Errorf("add-on %s: %w", a.Name, err)
		}
	}
	endpoints := map[string]bool{}
	for _, endpoint := range a.Endpoints {
		if err := endpoint.validate(); err != nil {
			return fmt.Errorf("add-on %s: %w", a.Name, err)
		}
		if endpoints[endpoint.Name] {
			return fmt.Errorf("add-on %s: two endpoints are named %s", a.Name, endpoint.Name)
		}
		endpoints[endpoint.Name] = true
	}
	dependencies := map[string]bool{}
	for _, dependency := range a.Dependencies {
		if dependency == nil || dependency.Name() == "" || dependencies[dependency.Name()] {
			return fmt.Errorf("add-on %s: every dependency needs a name of its own", a.Name)
		}
		dependencies[dependency.Name()] = true
	}
	tools := map[string]bool{}
	for _, tool := range a.Tools {
		if err := tool.validate(); err != nil {
			return fmt.Errorf("add-on %s: %w", a.Name, err)
		}
		if tools[tool.Name] {
			return fmt.Errorf("add-on %s: two tools are named %s", a.Name, tool.Name)
		}
		tools[tool.Name] = true
	}
	if a.Skills != nil {
		if _, err := collectSkillResources(a.Name, a.Skills); err != nil {
			return fmt.Errorf("add-on %s: %w", a.Name, err)
		}
	}
	if _, err := a.kinds(); err != nil {
		return fmt.Errorf("add-on %s: %w", a.Name, err)
	}
	if a.MemberAccess != nil {
		// Whether each resource is one the add-on exports is Generate's to
		// say, which knows them all.
		for _, rule := range a.MemberAccess.Rules {
			if err := install.ValidateMemberRule(rule); err != nil {
				return fmt.Errorf("add-on %s: MemberAccess: %w", a.Name, err)
			}
		}
	}
	return nil
}

// memberRules is what Generate is given of MemberAccess: nil when the add-on
// does not narrow what members get, a list (empty for none) when it does.
func (a Addon) memberRules() *[]install.MemberRule {
	if a.MemberAccess == nil {
		return nil
	}
	rules := slices.Clone(a.MemberAccess.Rules)
	if rules == nil {
		rules = []install.MemberRule{}
	}
	return &rules
}

// scheme is the kinds the add-on's clients know: Kubernetes' own, kcp's
// (the export's endpoint slice is how the bound workspaces are found) and
// the add-on's.
func (a Addon) scheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clientgoscheme.AddToScheme, corev1alpha1.AddToScheme, apisv1alpha1.AddToScheme, apisv1alpha2.AddToScheme, a.AddToScheme,
	} {
		if add == nil {
			continue
		}
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	return scheme, nil
}

// Main runs the add-on's binary and exits.
func Main(a Addon) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	command, args := "serve", []string(nil)
	if len(os.Args) > 1 {
		command, args = os.Args[1], os.Args[2:]
	}
	err := a.Run(ctx, command, args)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		os.Exit(1)
	}
}

// Run runs one subcommand of the add-on's binary until it is done or ctx
// ends.
func (a Addon) Run(ctx context.Context, command string, args []string) error {
	if err := a.validate(); err != nil {
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	url := strings.TrimSpace(os.Getenv(EnvURL))
	const urlUsage = "address kcp reaches this add-on's server at, e.g. https://greetings.example.dev (env " + EnvURL + ")"
	var kubeconfig install.KubeconfigTargets
	switch command {
	case "init":
		flags.StringVar(&url, "url", url, urlUsage)
		kubeconfig.AddFlags(flags)
	case "run":
		flags.StringVar(&url, "url", url, urlUsage)
	case "serve":
	default:
		return fmt.Errorf("unknown subcommand\nusage: %[1]s init --url URL [--write-kubeconfig FILE] | %[1]s serve | %[1]s run --url URL", a.Name)
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := kubeconfig.Validate(); err != nil {
		return err
	}
	config, err := loadConfig()
	if err != nil {
		return err
	}
	if command != "serve" {
		if err := a.Init(ctx, config, url); err != nil {
			return err
		}
		if kubeconfig.Requested() {
			server, err := install.ServerKubeconfig(ctx, config, a.Name)
			if err != nil {
				return fmt.Errorf("server identity: %w", err)
			}
			if err := kubeconfig.Write(ctx, server); err != nil {
				return fmt.Errorf("server kubeconfig: %w", err)
			}
		}
	}
	if command == "init" {
		return nil
	}
	return a.Serve(ctx, config)
}

// Init installs the add-on into the workspace config addresses, and
// publishes it: the schemas of its kinds and its APIExport, the address kcp
// forwards its verbs to, and the workspace's Addon naming the export, which
// is what offers it. Idempotent; config is of an identity holding the
// authors' role there.
func (a Addon) Init(ctx context.Context, config *rest.Config, url string) error {
	if err := a.validate(); err != nil {
		return err
	}
	log := klog.Background().WithName(a.Name + "-init")
	opts := install.Options{Config: config, ExportName: a.exportName(), Requires: a.requires()}
	if a.forwarded() {
		if url == "" {
			return fmt.Errorf("--url is required: kcp forwards the verbs, endpoints, tools and pages of this add-on there")
		}
		opts.PrivateCRDs = []*unstructured.Unstructured{install.EndpointSliceCRD(a.Group, a.Version)}
		opts.BeforeExport = func(ctx context.Context, client dynamic.Interface) error {
			return install.PublishEndpoint(ctx, client, a.Group, a.Version, a.Name, url)
		}
	}
	ui, err := a.uiSpec()
	if err != nil {
		return err
	}
	if a.UI != nil && ui == nil {
		log.Info("The micro-frontend has no " + UIScript + " (the binary was built before its portal): the add-on is offered without pages")
	}
	files, err := a.Generate()
	if err != nil {
		return err
	}
	opts.Files = files
	if err := install.Bootstrap(ctx, opts); err != nil {
		return fmt.Errorf("add-on workspace bootstrap: %w", err)
	}
	log.Info("API published", "export", a.exportName(), "url", url)

	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return err
	}
	spec := a.Spec
	spec.Requires = a.requires()
	spec.Release = a.release()
	spec.Export = &extensionsv1alpha1.AddonExport{Name: a.exportName()}
	spec.UI = ui
	if err := install.PublishAddon(ctx, client, spec); err != nil {
		return fmt.Errorf("publishing the Addon: %w", err)
	}
	log.Info("Addon points at the export; workspaces can bind it")
	return nil
}

// Generate is what Init installs of the add-on's API: the APIResourceSchemas
// of its kinds, of its verbs, of its backend endpoints, of its MCP endpoint
// and of its micro-frontend,
// and the APIExport naming them (install.Generate). A test that calls it
// fails where the running add-on would.
func (a Addon) Generate() (fs.FS, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	var verbs []install.Verb
	for _, verb := range a.Verbs {
		verbs = append(verbs, install.Verb{Resource: verb.Resource, Name: verb.Name, ReadOnly: verb.ReadOnly})
	}
	var endpoints []string
	for _, endpoint := range a.Endpoints {
		endpoints = append(endpoints, endpoint.Name)
	}
	mcp, err := a.servesMCP()
	if err != nil {
		return nil, fmt.Errorf("add-on %s: %w", a.Name, err)
	}
	files, err := install.Generate(install.GenerateOptions{
		ExportName: a.exportName(), Group: a.Group, Version: a.Version,
		CRDs: a.CRDs, Verbs: verbs, MCP: mcp, UI: a.UI != nil, Endpoints: endpoints,
		Endpoint: a.Name, Claims: a.claims(), MemberRules: a.memberRules(),
	})
	if err != nil || a.UI == nil || len(a.UI.ResourceRoutes) == 0 {
		return files, err
	}
	// A resource route is the page of one object of the export: a citation of
	// anything else would link nowhere.
	export, err := install.LoadAPIExport(files)
	if err != nil {
		return nil, err
	}
	entries, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	exported := map[schema.GroupResource]bool{}
	for _, raw := range entries {
		if entry, ok := raw.(map[string]any); ok {
			group, _ := entry["group"].(string)
			name, _ := entry["name"].(string)
			if name != "" {
				exported[schema.GroupResource{Group: group, Resource: name}] = true
			}
		}
	}
	for _, route := range a.UI.ResourceRoutes {
		group := route.Group
		if group == "" {
			group = a.Group
		}
		if !exported[schema.GroupResource{Group: group, Resource: route.Resource}] || route.Resource == install.MCPResource || route.Resource == install.UIResource || (group == a.Group && slices.Contains(endpoints, route.Resource)) {
			return nil, fmt.Errorf("add-on %s: UI resource route %s: %s exports no kind of that plural", a.Name, route.Resource, group)
		}
	}
	return files, nil
}

// Serve runs the add-on until ctx ends: the verbs, endpoints, tools and
// pages kcp forwards, the reconcilers, and what they depend on.
func (a Addon) Serve(ctx context.Context, config *rest.Config) error {
	if err := a.validate(); err != nil {
		return err
	}
	log := klog.Background().WithName(a.Name)
	scheme, err := a.scheme()
	if err != nil {
		return err
	}

	go metrics.Serve(ctx, metrics.ListenFromEnv())
	// What the add-on depends on starts with it, kcp or not, and holds its
	// readiness until it is ready.
	ready := &vwhealth.Readiness{}
	for _, dependency := range a.Dependencies {
		ready.Attach(dependency.Name(), dependency)
		dependency.Start(ctx)
	}
	if err := waitForKCP(ctx, config); err != nil {
		return err
	}

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verbs act through it, and kcp is asked about
	// callers through it.
	shardsCA, err := endpointCA()
	if err != nil {
		return fmt.Errorf("reading kcp's shards' certificate authority: %w", err)
	}
	clusters, err := workspaces.StartWith(ctx, config, a.exportName(), apiexportprovider.Options{Scheme: scheme, EndpointCAData: shardsCA})
	if err != nil {
		return err
	}
	ready.Attach("workspaces", clusters)
	if len(a.Controllers) > 0 {
		a.startControllers(ctx, config, shardsCA, scheme, ready)
	}

	certFile, keyFile, clientCA := os.Getenv(EnvTLSCertFile), os.Getenv(EnvTLSKeyFile), os.Getenv(EnvKCPClientCAFile)
	if a.forwarded() && (certFile == "" || keyFile == "" || clientCA == "") {
		log.Info("kcp cannot be told from anyone else: nothing it forwards will be served. Set " +
			EnvTLSCertFile + ", " + EnvTLSKeyFile + " and " + EnvKCPClientCAFile)
	}
	port := os.Getenv(EnvPort)
	if port == "" {
		port = "8080"
	}
	if dir := strings.TrimSpace(os.Getenv(EnvUIDir)); dir != "" && a.UI != nil {
		log.Info("Serving the micro-frontend from disk, read again on every request", "dir", dir)
	}
	var ownCluster string
	if a.UI != nil && len(a.UI.Handlers) > 0 {
		var err error
		ownCluster, err = virtualworkspace.OwnCluster(ctx, config)
		if err != nil {
			return err
		}
	}
	reviewer := virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters))
	clients := workspaces.NewDynamic(clusters)
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: a.Name,
		Addr: ":" + port,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces(a.Name, a.handlerWithBase(clients, reviewer, config), a.workspacesOptions(clients, reviewer, ready.Check, ownCluster)),
		},
		CertFile:     certFile,
		KeyFile:      keyFile,
		ClientCAFile: clientCA,
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// workspacesOptions is what the add-on's virtual workspace serves besides
// its verbs: the backend endpoints, the MCP endpoint and the
// micro-frontend.
func (a Addon) workspacesOptions(clients *workspaces.Dynamic, reviewer *virtualworkspace.Reviewer, ready func() error, ownCluster string) virtualworkspace.WorkspacesOptions {
	var resources []string
	if mcp, err := a.servesMCP(); err == nil && mcp {
		resources = []string{install.MCPResource}
	}
	var endpoints []string
	for _, endpoint := range a.Endpoints {
		endpoints = append(endpoints, endpoint.Name)
	}
	return virtualworkspace.WorkspacesOptions{
		Group:      a.Group,
		Resources:  resources,
		Endpoints:  endpoints,
		UI:         a.uiFiles(),
		UIHandlers: a.uiHandlers(clients, ownCluster),
		Reviewer:   reviewer,
		Ready:      ready,
	}
}

func (a Addon) uiHandlers(clients *workspaces.Dynamic, ownCluster string) map[string]http.Handler {
	if a.UI == nil || len(a.UI.Handlers) == 0 {
		return nil
	}
	workspaceFor := func(ctx context.Context, cluster string) (dynamic.Interface, error) {
		if clients == nil {
			return nil, fmt.Errorf("add-on %s: workspace client is not configured", a.Name)
		}
		return clients.For(ctx, cluster)
	}
	out := make(map[string]http.Handler, len(a.UI.Handlers))
	for name, fn := range a.UI.Handlers {
		handler := fn
		out[name] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, ok := virtualworkspace.RequestFrom(r.Context())
			if !ok || ownCluster == "" || req.Cluster != ownCluster {
				http.NotFound(w, r)
				return
			}
			handler(w, r, PublicCall{WorkspaceFor: workspaceFor})
		})
	}
	return out
}

// handler hands a call to its verb, its endpoint, or to the MCP endpoint.
// One the add-on does not serve is a 404, whoever asks.
func (a Addon) handler(clients *workspaces.Dynamic, reviewer *virtualworkspace.Reviewer) http.Handler {
	return a.handlerWithBase(clients, reviewer, nil)
}

func (a Addon) handlerWithBase(clients *workspaces.Dynamic, reviewer *virtualworkspace.Reviewer, baseConfig *rest.Config) http.Handler {
	verbs := map[string]Verb{}
	for _, verb := range a.Verbs {
		verbs[verb.Resource+"/"+verb.Name] = verb
	}
	endpoints := map[string]Endpoint{}
	for _, endpoint := range a.Endpoints {
		endpoints[endpoint.Name] = endpoint
	}
	var dirCache *directory.Cache
	if baseConfig != nil {
		cache, err := directory.NewCache(baseConfig)
		if err != nil {
			klog.Background().WithName(a.Name).Error(err, "Disabling shared workspace directory cache")
		} else {
			dirCache = cache
		}
	}
	turnVerifier := a.TurnVerifier
	if turnVerifier == nil && baseConfig != nil {
		v, err := turnauth.NewVerifier(baseConfig)
		if err != nil {
			klog.Background().WithName(a.Name).Error(err, "Disabling turn assertion verifier")
		} else {
			turnVerifier = v
		}
	}
	var tools http.Handler
	// The kinds are read once: the handler serves many requests, and they
	// are the binary's. validate has read them already, so an error here
	// is one it reported.
	if kinds, err := a.kinds(); err == nil && (len(a.Tools) > 0 || a.Skills != nil || len(kinds) > 0) {
		tools = a.mcpHandler(kinds)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := virtualworkspace.RequestFrom(r.Context())
		if !ok || req.Version != a.Version {
			http.NotFound(w, r)
			return
		}
		var serve func(Call)
		switch {
		case req.IsResource() && req.Resource == install.MCPResource && tools != nil:
			serve = func(call Call) { tools.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callKey{}, call))) }
		case req.Verb == "" && endpoints[req.Resource].Handle != nil:
			endpoint := endpoints[req.Resource]
			serve = func(call Call) { endpoint.Handle(w, r, call) }
		case req.Verb != "":
			verb, ok := verbs[req.Resource+"/"+req.Verb]
			if !ok {
				http.NotFound(w, r)
				return
			}
			serve = func(call Call) { verb.Handle(w, r, call) }
		default:
			http.NotFound(w, r)
			return
		}
		caller, ok := virtualworkspace.CallerFrom(r.Context())
		if !ok {
			Fail(w, http.StatusUnauthorized, "Unauthorized", "the call names no caller")
			return
		}
		var actor *turnauth.Actor
		turnHeaders := r.Header.Values(turnauth.HeaderTurnAssertion)
		switch {
		case len(turnHeaders) > 1:
			Fail(w, http.StatusForbidden, "Forbidden", "multiple turn assertion headers are not allowed")
			return
		case len(turnHeaders) == 1:
			assertion := turnHeaders[0]
			if strings.TrimSpace(assertion) == "" {
				Fail(w, http.StatusForbidden, "Forbidden", "empty turn assertion header")
				return
			}
			if turnVerifier == nil {
				Fail(w, http.StatusForbidden, "Forbidden", "turn assertion verifier is not configured")
				return
			}
			verified, verifyErr := turnVerifier.Verify(r.Context(), assertion, a.Group, req.Cluster, caller.GetName())
			if verifyErr != nil {
				klog.FromContext(r.Context()).V(2).Info("Rejected turn assertion", "addon", a.Name, "cluster", req.Cluster, "caller", caller.GetName(), "err", verifyErr)
				if errors.Is(verifyErr, turnauth.ErrKeysUnavailable) {
					w.Header().Set("Retry-After", "5")
					Fail(w, http.StatusServiceUnavailable, "ServiceUnavailable", "turn assertion verification keys are temporarily unavailable")
					return
				}
				Fail(w, http.StatusForbidden, "Forbidden", "invalid turn assertion")
				return
			}
			actor = verified
		case req.IsResource() && req.Resource == install.MCPResource && turnVerifier != nil && turnauth.IsAgentServiceAccount(caller.GetName()):
			Fail(w, http.StatusForbidden, "Forbidden", "turn assertion required for agent service account")
			return
		}
		if actor != nil && actor.User != nil && reviewer != nil {
			if status, code, msg := authorizeTurnActor(r, reviewer, req, actor.User); status != 0 {
				Fail(w, status, code, msg)
				return
			}
		}
		client, config, err := clients.ForConfig(r.Context(), req.Cluster)
		if err != nil {
			// Not bound, or bound a moment ago and not engaged yet.
			w.Header().Set("Retry-After", "2")
			Fail(w, http.StatusServiceUnavailable, "WorkspaceNotReady", "the add-on is not serving this workspace yet")
			return
		}
		turnID, turnToken := extractTurnContext(r)
		serve(Call{
			Request:        req,
			Caller:         caller,
			Workspace:      client,
			Config:         config,
			reviewer:       reviewer,
			baseConfig:     baseConfig,
			directoryCache: dirCache,
			turnID:         turnID,
			turnToken:      turnToken,
			Actor:          actor,
		})
	})
}

// startControllers runs the reconcilers under leader election until ctx
// ends. The manager is rebuilt for each term: a stopped controller-runtime
// manager cannot be started again.
func (a Addon) startControllers(ctx context.Context, config *rest.Config, shardsCA []byte, scheme *runtime.Scheme, ready *vwhealth.Readiness) {
	ctrl.SetLogger(klog.NewKlogr())
	log := klog.Background().WithName(a.Name + "-controllers")
	term := func(ctx context.Context) error {
		provider, err := apiexportprovider.New(config, a.exportName(), apiexportprovider.Options{Scheme: scheme, EndpointCAData: shardsCA})
		if err != nil {
			return fmt.Errorf("creating the APIExport provider: %w", err)
		}
		defer ready.Attach("controllers", provider)()
		skipNameValidation := true
		mgr, err := mcmanager.New(config, provider, manager.Options{
			Scheme:  scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
			// Controller names register process-wide; the manager of a later
			// term must skip that check.
			Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
		})
		if err != nil {
			return fmt.Errorf("creating the controller manager: %w", err)
		}
		for _, setup := range a.Controllers {
			if err := setup(mgr); err != nil {
				return err
			}
		}
		return mgr.Start(ctx)
	}
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      a.Name + "-controllers",
		}, func(ctx context.Context) {
			if err := term(ctx); err != nil {
				log.Error(err, "the controller manager exited")
			}
		})
		if err != nil {
			log.Error(err, "leader election failed; the reconcilers are not running")
		}
	}()
}

// ErrInputTooLarge is returned by Input (wrapping *http.MaxBytesError) when a
// request body exceeds maxInputBytes.
var ErrInputTooLarge = errors.New("request body exceeds maximum input size")

const maxInputBytes = 1 << 20

// Input decodes the input of a call into in: the "input" member of the
// request's body, the wire every add-on's verbs speak. An empty body, {},
// or {"input": null} is no input; any other JSON body must be an object
// containing only the "input" envelope key. Bodies larger than maxInputBytes
// return an error matching both ErrInputTooLarge and *http.MaxBytesError.
func Input(r *http.Request, in any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxInputBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxInputBytes {
		return fmt.Errorf("%w: %w", ErrInputTooLarge, &http.MaxBytesError{Limit: maxInputBytes})
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("the body must be a JSON object {\"input\": ...}: %w", err)
	}
	if envelope == nil {
		return fmt.Errorf("the body must be a JSON object {\"input\": ...}, not null")
	}
	if len(envelope) == 0 {
		return nil
	}
	raw, hasInput := envelope["input"]
	var extra []string
	for k := range envelope {
		if k != "input" {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	if !hasInput {
		return fmt.Errorf("the body must wrap arguments in {\"input\": ...}; unexpected key(s): %s", strings.Join(extra, ", "))
	}
	if len(extra) > 0 {
		return fmt.Errorf("the body must contain only the {\"input\": ...} envelope; unexpected sibling key(s): %s", strings.Join(extra, ", "))
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	return json.Unmarshal(raw, in)
}

// Result answers a call with result.
func Result(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

// Fail answers a call with an error: an HTTP status, a code a program can
// switch on and a message a person can read.
func Fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message}})
}

// waitForKCP returns once the add-on's workspace answers, however long that
// takes. Only ctx ending stops it.
func waitForKCP(ctx context.Context, config *rest.Config) error {
	client, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return err
	}
	log := klog.FromContext(ctx)
	waited := false
	return wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(context.Context) (bool, error) {
		if _, err := client.ServerVersion(); err != nil {
			if !waited {
				log.Info("Waiting for kcp to answer", "address", config.Host, "err", err.Error())
				waited = true
			}
			return false, nil
		}
		return true, nil
	})
}

// loadConfig is the add-on's own kcp credential, for its workspace.
func loadConfig() (*rest.Config, error) {
	name, path := kubeconfigPath()
	if path == "" {
		return nil, fmt.Errorf("no kubeconfig: set %s to the kubeconfig of the add-on's identity in its workspace", EnvKubeconfig)
	}
	config, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("%s=%s: %w", name, path, err)
	}
	// client-go defaults to 5 QPS / 10 burst when unset. Give each scoped
	// workspace client headroom and clear RateLimiter so copied configs build
	// independent per-workspace limiters.
	config.QPS = defaultClientQPS
	config.Burst = defaultClientBurst
	config.RateLimiter = nil
	return config, nil
}

// kubeconfigPath is the add-on's kubeconfig file and the variable naming it:
// EnvKubeconfig, else KUBECONFIG. Empty when neither is set.
func kubeconfigPath() (name, path string) {
	for _, name := range []string{EnvKubeconfig, "KUBECONFIG"} {
		if path := os.Getenv(name); path != "" {
			return name, path
		}
	}
	return "", ""
}

// endpointCA is the certificate authority of kcp's shards, from the
// cluster extensionsv1alpha1.ServerKubeconfigShardsCluster of the add-on's
// kubeconfig: what the hub writes for an add-on server. The add-on watches
// its export at each shard's own address, which the endpoint slice names;
// its current context may reach kcp at a public address verified otherwise.
// nil when the kubeconfig has no such cluster.
func endpointCA() ([]byte, error) {
	name, path := kubeconfigPath()
	if path == "" {
		return nil, nil
	}
	raw, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s=%s: %w", name, path, err)
	}
	if err := clientcmd.ResolveLocalPaths(raw); err != nil {
		return nil, fmt.Errorf("%s=%s: %w", name, path, err)
	}
	shards := raw.Clusters[extensionsv1alpha1.ServerKubeconfigShardsCluster]
	switch {
	case shards == nil:
		return nil, nil
	case len(shards.CertificateAuthorityData) > 0:
		return shards.CertificateAuthorityData, nil
	case shards.CertificateAuthority != "":
		return os.ReadFile(shards.CertificateAuthority)
	}
	return nil, nil
}
