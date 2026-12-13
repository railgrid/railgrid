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

// Package integrations serves a project's integrations with the objects of
// other add-ons (utils/integrations): App Studio's integrations and
// integration-actions verbs, on projects.
//
//	GET    integrations          the integrations, with status; what the project
//	                             could integrate with; the bound add-ons' action
//	                             catalog; how complete that is
//	POST   integrations          attach one, with the actions approved with it
//	PATCH  integrations/<alias>  approve and revoke its actions
//	DELETE integrations/<alias>  detach it
//	POST   integration-actions/<alias>
//	                             call one of its approved actions, as the project
//
// An approval is a person's: it records who approved what contract, and the
// reconciler grants the Project's ServiceAccount exactly that verb on that
// object (controllers/uses.go). It is checked against the catalog and
// against kcp: only a caller kcp lets call the verb on the object
// themselves may approve it, so the project never gets what its people do
// not have. A call of an action goes to kcp with a token of the Project's
// ServiceAccount, so kcp, not this add-on, decides it.
package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// Minter hands out a token of a Project's ServiceAccount
// (workloadidentity.Identities).
type Minter interface {
	Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error)
}

// Reviewer asks kcp whether a caller may do something
// (virtualworkspace.Reviewer).
type Reviewer interface {
	Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error)
}

// Options configures the verbs. Unset Identities, KCP or Reviewer answer
// what needs them 503.
type Options struct {
	// Identities mints the Project's tokens.
	Identities Minter
	// KCP reaches kcp's front door with them.
	KCP *integrations.KCP
	// Reviewer checks what a caller may do.
	Reviewer Reviewer
	// IdentityPrefix starts every Project's ServiceAccount name
	// (controllers.ProjectIdentityPrefix): a call from the Project's own
	// identity is told apart by it.
	IdentityPrefix string
	// ExternalURL is where the generated application reaches kcp
	// (RAILGRID_ACTIONS_EXTERNAL_URL); empty, the application is told no
	// address to call its actions at.
	ExternalURL string
	// SkipGroup is the API group omitted from the workspace integration
	// catalog (defaults to apps.ai.railgrid.ai so a Project does not
	// integrate with Projects while still exposing agents.ai.railgrid.ai
	// from the same export).
	SkipGroup string
	// CatalogTTL is how long a workspace's catalog is reused; zero is
	// DefaultCatalogTTL.
	CatalogTTL time.Duration
	// Now is the clock approvals are recorded by; nil is time.Now.
	Now func() time.Time
}

// DefaultCatalogTTL is how long a workspace's catalog is reused: long
// enough that a page and its refresh read it once, short enough that a
// newly bound add-on shows within a minute.
const DefaultCatalogTTL = 30 * time.Second

// Server answers the verbs.
type Server struct {
	opts Options

	mu       sync.Mutex
	catalogs map[string]cachedCatalog
}

type cachedCatalog struct {
	catalog Catalog
	at      time.Time
}

// Catalog is a workspace's action catalog and what discovery could not
// read of it.
type Catalog struct {
	Entries []integrations.Entry
	Issues  []integrations.DiscoveryIssue
}

// New builds the server.
func New(opts Options) *Server {
	if opts.CatalogTTL <= 0 {
		opts.CatalogTTL = DefaultCatalogTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if strings.TrimSpace(opts.SkipGroup) == "" {
		opts.SkipGroup = appsv1alpha1.GroupName
	}
	return &Server{opts: opts, catalogs: map[string]cachedCatalog{}}
}

// Table is the integration verbs on projects.
func (s *Server) Table() verbs.Table {
	return verbs.Table{verbs.ProjectsResource: {
		integrations.Verb: verbs.Route{
			http.MethodGet:    s.list,
			http.MethodPost:   s.add,
			http.MethodPatch:  s.patch,
			http.MethodDelete: s.remove,
		},
		integrations.ActionsVerb: verbs.Post(s.invoke),
	}}
}

func unavailable(what string) error {
	return verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "%s is not configured on this add-on", what)
}

// asError is an integrations error as the verbs answer it.
func asError(err error) error {
	switch {
	case integrations.IsValidation(err):
		return verbs.BadRequest("%s", err.Error())
	case errors.Is(err, integrations.ErrNotFound):
		return verbs.Errorf(http.StatusNotFound, "NotFound", "%s", err.Error())
	case errors.Is(err, workloadidentity.ErrNotReady):
		return verbs.Errorf(http.StatusConflict, "ProjectIdentityNotReady", "the project's ServiceAccount is not created yet; try again in a moment")
	}
	return err
}

// Catalog is the action catalog of the workspace of p, read as p's
// ServiceAccount and reused for CatalogTTL.
func (s *Server) Catalog(ctx context.Context, cluster string, p *appsv1alpha1.Project) (Catalog, error) {
	if s.opts.Identities == nil || s.opts.KCP == nil {
		return Catalog{}, unavailable("reaching kcp as the project")
	}
	now := s.opts.Now()
	s.mu.Lock()
	cached, ok := s.catalogs[cluster]
	s.mu.Unlock()
	if ok && now.Sub(cached.at) < s.opts.CatalogTTL {
		return cached.catalog, nil
	}
	token, _, err := s.opts.Identities.Mint(ctx, cluster, p)
	if err != nil {
		return Catalog{}, fmt.Errorf("a token of the project's ServiceAccount: %w", err)
	}
	bound, verbRules, issues, err := s.opts.KCP.Discover(ctx, cluster, token)
	if err != nil {
		return Catalog{}, err
	}
	catalog := Catalog{Entries: integrations.Build(bound, verbRules, s.opts.SkipGroup), Issues: issues}
	s.mu.Lock()
	s.catalogs[cluster] = cachedCatalog{catalog: catalog, at: now}
	s.mu.Unlock()
	return catalog, nil
}

// ownIdentity is the user kcp authenticates p's ServiceAccount as.
func (s *Server) ownIdentity(p *appsv1alpha1.Project) string {
	return "system:serviceaccount:" + workloadidentity.Namespace + ":" + workloadidentity.Name(s.opts.IdentityPrefix, p.Name, p.UID)
}

// isProjectIdentity reports whether who is a Project's ServiceAccount of
// this add-on, any project's: one is told apart by its name.
func (s *Server) isProjectIdentity(who user.Info) bool {
	return who != nil && s.opts.IdentityPrefix != "" &&
		strings.HasPrefix(who.GetName(), "system:serviceaccount:"+workloadidentity.Namespace+":"+s.opts.IdentityPrefix+"-")
}

// allowed asks kcp whether who may verb on the object ref addresses, or on
// its subresource.
func (s *Server) allowed(ctx context.Context, cluster string, who user.Info, ref *appsv1alpha1.ProjectProviderResourceReference, verb, subresource string) (bool, error) {
	if s.opts.Reviewer == nil {
		return false, unavailable("checking a caller's access")
	}
	gvr, err := integrations.GVR(ref)
	if err != nil {
		return false, err
	}
	return s.opts.Reviewer.Allowed(ctx, cluster, who, authorizationv1.ResourceAttributes{
		Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Subresource: subresource,
		Name: strings.TrimSpace(ref.Name), Verb: verb,
	})
}

// phase is an integration's state: an object the project owns as its
// reconciler observed it, one it references as it is now, read as the
// add-on where its export reaches the kind.
func (s *Server) phase(ctx context.Context, c client.Client, p *appsv1alpha1.Project, l integrations.Located) string {
	if l.Binding.Kind == appsv1alpha1.ProjectBindingKindProviderResource {
		for _, env := range p.Status.Environments {
			if env.Name != l.Environment {
				continue
			}
			for _, b := range env.Bindings {
				if b.Name == l.Binding.Name && b.Phase != "" {
					return b.Phase
				}
			}
		}
		return "Pending"
	}
	gvr, err := integrations.GVR(l.Binding.ResourceRef)
	if err != nil || c == nil {
		return "Invalid"
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvr.GroupVersion().WithKind(l.Binding.ResourceRef.Kind))
	err = c.Get(ctx, client.ObjectKey{Name: strings.TrimSpace(l.Binding.ResourceRef.Name)}, obj)
	switch {
	case err == nil:
		if phase := bindings.Phase(obj); phase != "" {
			return phase
		}
		return "Connected"
	case apierrors.IsNotFound(err) && !meta.IsNoMatchError(err):
		return "Missing"
	}
	// A kind the add-on's export does not reach: its state is the serving
	// add-on's to show.
	return "Connected"
}

// list answers GET integrations.
func (s *Server) list(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	if call.Tail != "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusMethodNotAllowed, "MethodNotAllowed", "GET lists the project's integrations; it takes no alias"))
		return
	}
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	items := []integrations.View{}
	for _, l := range integrations.All(p) {
		items = append(items, integrations.ViewOf(l, s.phase(ctx, call.Workspace.Client, p, l)))
	}
	integrations.SortViews(items)
	response := integrations.ListResponse{
		Items: items, Available: []integrations.Candidate{}, Providers: []integrations.Entry{}, Listed: []string{},
		Discovery: integrations.DiscoveryStatus{State: integrations.DiscoveryAvailable, Issues: []integrations.DiscoveryIssue{}},
		Runtime:   s.runtime(ctx, call, p),
	}
	catalog, err := s.Catalog(ctx, call.Cluster, p)
	if err != nil {
		response.Discovery = integrations.DiscoveryStatus{State: integrations.DiscoveryUnavailable, Issues: []integrations.DiscoveryIssue{{
			Code: "catalog_unavailable", Message: "The action catalog could not be read: " + asError(err).Error(),
		}}}
		verbs.WriteResult(w, r, call, response)
		return
	}
	response.Providers = catalog.Entries
	available, listed, issues := s.candidates(ctx, call, p, catalog.Entries)
	response.Available, response.Listed = available, listed
	issues = append(append([]integrations.DiscoveryIssue{}, catalog.Issues...), issues...)
	if len(issues) > 0 {
		response.Discovery = integrations.DiscoveryStatus{State: integrations.DiscoveryPartial, Issues: issues}
	}
	verbs.WriteResult(w, r, call, response)
}

// runtime is what the application has to call its actions with: the
// address, and the token handed to the project's development sandbox, as
// its Instances record it (controllers/project/actionstoken.go).
func (s *Server) runtime(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) integrations.Runtime {
	rt := integrations.Runtime{BaseURL: integrations.BaseURL(s.opts.ExternalURL, call.Cluster, p)}
	if !integrations.HasActiveAction(p) {
		rt.Message = "No action is approved: the project's ServiceAccount may call none."
		return rt
	}
	instances := &unstructured.UnstructuredList{}
	instances.SetGroupVersionKind(schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "InstanceList"})
	if err := call.Workspace.Client.List(ctx, instances, client.MatchingLabels{bindings.ProjectLabel: p.Name}); err == nil {
		var latest time.Time
		for i := range instances.Items {
			if until, ok := integrations.DeliveredUntil(&instances.Items[i]); ok && until.After(latest) {
				latest = until
			}
		}
		if !latest.IsZero() {
			rt.TokenExpiresAt = latest.UTC().Format(time.RFC3339)
			rt.Delivered = latest.After(s.opts.Now())
		}
	}
	switch {
	case rt.BaseURL == "":
		rt.Message = "RAILGRID_ACTIONS_EXTERNAL_URL is not set, so the application is told no address to call its actions at."
	case !rt.Delivered:
		rt.Message = "The project's token has not reached the development sandbox yet; the add-on hands it over once the sandbox runs."
	default:
		rt.Message = "The development sandbox reads the project's token at RAILGRID_ACTIONS_TOKEN_FILE; the add-on hands it a new one before it expires."
	}
	return rt
}

// update reads the project, applies mutate and writes it, again on a
// conflict.
func update(ctx context.Context, c client.Client, name string, mutate func(*appsv1alpha1.Project) error) (*appsv1alpha1.Project, error) {
	var out *appsv1alpha1.Project
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p := &appsv1alpha1.Project{}
		if err := c.Get(ctx, client.ObjectKey{Name: name}, p); err != nil {
			return err
		}
		if !p.DeletionTimestamp.IsZero() {
			return verbs.Errorf(http.StatusConflict, "Conflict", "the project is being deleted")
		}
		if err := mutate(p); err != nil {
			return err
		}
		if err := c.Update(ctx, p); err != nil {
			return err
		}
		out = p
		return nil
	})
	return out, err
}

// approver checks approvals of actions on the object ref addresses, of the
// add-on provider, by call's caller: consent given, the action in the
// catalog with the digest the person reviewed, and kcp letting the caller
// call it on the object themselves.
func (s *Server) approver(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, provider string, ref *appsv1alpha1.ProjectProviderResourceReference, consent bool) integrations.Approve {
	var catalog *Catalog
	return func(action appsv1alpha1.ProjectProviderActionSpec) error {
		if !consent {
			return verbs.BadRequest("approving %s/%s needs consentAccepted: review the action and accept it", action.Name, action.Version)
		}
		if catalog == nil {
			c, err := s.Catalog(ctx, call.Cluster, p)
			if err != nil {
				return verbs.Errorf(http.StatusServiceUnavailable, "CatalogUnavailable", "the action catalog could not be read to approve %s/%s: %v", action.Name, action.Version, asError(err))
			}
			catalog = &c
		}
		gvr, err := integrations.GVR(ref)
		if err != nil {
			return err
		}
		listed, ok := integrations.Lookup(catalog.Entries, provider, gvr.GroupVersion().String(), gvr.Resource, action.Name, action.Version)
		if !ok {
			return verbs.BadRequest("the %s add-on serves no action %s/%s on %s", provider, action.Name, action.Version, gvr.Resource)
		}
		if listed.SchemaDigest != action.SchemaDigest {
			return verbs.Errorf(http.StatusConflict, "Conflict", "the contract of %s/%s changed since it was reviewed: review it again", action.Name, action.Version)
		}
		ok, err = s.allowed(ctx, call.Cluster, call.Caller, ref, "create", action.Name)
		if err != nil {
			return verbs.Errorf(http.StatusServiceUnavailable, "AuthorizationUnavailable", "checking your access to %s/%s: %v", action.Name, action.Version, err)
		}
		if !ok {
			return verbs.Errorf(http.StatusForbidden, "Forbidden", "you may not call %s on %s %q yourself, so you cannot approve it for the project", action.Name, ref.Kind, ref.Name)
		}
		return nil
	}
}

// add answers POST integrations: attach an integration.
func (s *Server) add(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	if call.Tail != "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusMethodNotAllowed, "MethodNotAllowed", "POST attaches an integration; it takes no alias"))
		return
	}
	var req integrations.AddRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	view, err := s.Attach(r.Context(), call, req)
	if err != nil {
		verbs.WriteError(w, r, call, asError(err))
		return
	}
	verbs.WriteResultStatus(w, r, call, http.StatusCreated, view)
}

// Attach attaches an integration to the project call is on, as call's
// caller: a providerReference binding to the object, with the actions they
// approve with it (none is an integration to approve actions on later).
func (s *Server) Attach(ctx context.Context, call verbs.Call, req integrations.AddRequest) (integrations.View, error) {
	environment := strings.TrimSpace(req.Environment)
	if environment == "" {
		environment = integrations.DefaultEnvironment
	}
	alias := strings.TrimSpace(req.Alias)
	if err := integrations.ValidateAlias(alias); err != nil {
		return integrations.View{}, err
	}
	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		return integrations.View{}, verbs.BadRequest("provider is required")
	}
	if req.Kind != "" && req.Kind != appsv1alpha1.ProjectBindingKindProviderReference {
		return integrations.View{}, verbs.BadRequest("an integration is attached as kind providerReference")
	}
	ref := integrations.NormalizeRef(req.ResourceRef)
	if err := integrations.ValidateRef(ref); err != nil {
		return integrations.View{}, err
	}
	actions, err := integrations.NormalizeActions(append(req.AllowedActions, req.Actions...))
	if err != nil {
		return integrations.View{}, err
	}
	for _, a := range actions {
		if a.Revoked {
			return integrations.View{}, verbs.BadRequest("a new integration has no action to revoke")
		}
	}
	// Whoever attaches an object may read it: the project is not a way to
	// reach objects its people cannot.
	if ok, err := s.allowed(ctx, call.Cluster, call.Caller, ref, "get", ""); err != nil {
		return integrations.View{}, err
	} else if !ok {
		return integrations.View{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "you may not read %s %q", ref.Kind, ref.Name)
	}
	var created integrations.Located
	p, err := update(ctx, call.Workspace.Client, call.Name, func(p *appsv1alpha1.Project) error {
		if integrations.AliasTaken(p, alias) {
			return verbs.Errorf(http.StatusConflict, "Conflict", "the project already has a binding named %q", alias)
		}
		for _, l := range integrations.All(p) {
			if strings.EqualFold(l.Environment, environment) && integrations.SameObject(l.Binding.ResourceRef, ref) {
				return verbs.Errorf(http.StatusConflict, "Conflict", "%s %q is already integrated as %q", ref.Kind, ref.Name, l.Binding.Name)
			}
		}
		approved, err := integrations.Merge(nil, actions, call.Caller.GetName(), s.opts.Now(), s.approver(ctx, call, p, provider, ref, req.ConsentAccepted))
		if err != nil {
			return err
		}
		env := integrations.Environment(p, environment)
		env.Bindings = append(env.Bindings, appsv1alpha1.ProjectProviderBindingSpec{
			Name: alias, Provider: provider, Kind: appsv1alpha1.ProjectBindingKindProviderReference,
			ResourceRef: ref, AllowedActions: approved,
		})
		return nil
	})
	if err != nil {
		return integrations.View{}, err
	}
	created, err = integrations.Find(p, alias)
	if err != nil {
		return integrations.View{}, err
	}
	return integrations.ViewOf(created, s.phase(ctx, call.Workspace.Client, p, created)), nil
}

// patch answers PATCH integrations/<alias>: the integration's actions
// declared anew.
func (s *Server) patch(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	alias := strings.TrimSpace(call.Tail)
	if alias == "" || strings.Contains(alias, "/") {
		verbs.WriteError(w, r, call, verbs.BadRequest("PATCH integrations/<alias> names the integration"))
		return
	}
	var req integrations.PatchRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	view, err := s.Declare(r.Context(), call, alias, append(req.AllowedActions, req.Actions...), req.ConsentAccepted)
	if err != nil {
		verbs.WriteError(w, r, call, asError(err))
		return
	}
	verbs.WriteResult(w, r, call, view)
}

// Declare brings the actions of the integration alias to the declaration
// actions, as call's caller (integrations.Merge).
func (s *Server) Declare(ctx context.Context, call verbs.Call, alias string, requested []appsv1alpha1.ProjectProviderActionSpec, consent bool) (integrations.View, error) {
	actions, err := integrations.NormalizeActions(requested)
	if err != nil {
		return integrations.View{}, err
	}
	p, err := update(ctx, call.Workspace.Client, call.Name, func(p *appsv1alpha1.Project) error {
		l, err := integrations.Find(p, alias)
		if err != nil {
			return err
		}
		if l.Binding.ResourceRef == nil {
			return verbs.BadRequest("integration %q names no object", alias)
		}
		merged, err := integrations.Merge(l.Binding.AllowedActions, actions, call.Caller.GetName(), s.opts.Now(),
			s.approver(ctx, call, p, l.Binding.Provider, l.Binding.ResourceRef, consent))
		if err != nil {
			return err
		}
		p.Spec.Environments[l.EnvIndex].Bindings[l.BindingIndex].AllowedActions = merged
		return nil
	})
	if err != nil {
		return integrations.View{}, err
	}
	l, err := integrations.Find(p, alias)
	if err != nil {
		return integrations.View{}, err
	}
	return integrations.ViewOf(l, s.phase(ctx, call.Workspace.Client, p, l)), nil
}

// remove answers DELETE integrations/<alias>: detach a providerReference.
// An object the project owns is not detached here: it is part of an
// environment.
func (s *Server) remove(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	alias := strings.TrimSpace(call.Tail)
	if alias == "" || strings.Contains(alias, "/") {
		verbs.WriteError(w, r, call, verbs.BadRequest("DELETE integrations/<alias> names the integration"))
		return
	}
	if err := s.Detach(r.Context(), call, alias); err != nil {
		verbs.WriteError(w, r, call, asError(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// Detach removes the integration alias from the project call is on.
func (s *Server) Detach(ctx context.Context, call verbs.Call, alias string) error {
	_, err := update(ctx, call.Workspace.Client, call.Name, func(p *appsv1alpha1.Project) error {
		l, err := integrations.Find(p, alias)
		if err != nil {
			return err
		}
		if l.Binding.Kind != appsv1alpha1.ProjectBindingKindProviderReference {
			return verbs.Errorf(http.StatusConflict, "Conflict", "%q is an object the project owns: revoke its actions instead", alias)
		}
		env := &p.Spec.Environments[l.EnvIndex]
		env.Bindings = append(env.Bindings[:l.BindingIndex:l.BindingIndex], env.Bindings[l.BindingIndex+1:]...)
		return nil
	})
	return err
}

// invoke answers POST integration-actions/<alias>.
func (s *Server) invoke(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	alias := strings.TrimSpace(call.Tail)
	if alias == "" || strings.Contains(alias, "/") {
		verbs.WriteError(w, r, call, verbs.BadRequest("POST integration-actions/<alias> names the integration"))
		return
	}
	var req integrations.InvokeRequest
	if err := verbs.DecodeInput(w, r, integrations.MaxResultBytes, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	answer, err := s.Invoke(r.Context(), call, alias, req)
	if err != nil {
		verbs.WriteError(w, r, call, asError(err))
		return
	}
	if answer.Error != nil {
		verbs.WriteError(w, r, call, &verbs.Error{
			Status: answer.Status, Code: answer.Error.Code, Message: answer.Error.Message, Retryable: answer.Error.Retryable,
		})
		return
	}
	status := answer.Status
	if status == http.StatusNoContent || status < http.StatusOK || status >= http.StatusMultipleChoices {
		// The envelope always has a body.
		status = http.StatusOK
	}
	verbs.WriteResultStatus(w, r, call, status, answer.Result)
}

// Invoke calls the action req names of the integration alias, as the
// project. It is refused before anything is called when the action is not
// approved, is revoked or changed since it was reviewed, and, for a caller
// other than the project itself, when kcp would not let the caller call it
// on the object themselves.
func (s *Server) Invoke(ctx context.Context, call verbs.Call, alias string, req integrations.InvokeRequest) (integrations.Answer, error) {
	if s.opts.Identities == nil || s.opts.KCP == nil {
		return integrations.Answer{}, unavailable("reaching kcp as the project")
	}
	version := strings.TrimSpace(req.ActionVersion)
	if version == "" {
		version = strings.TrimSpace(req.Version)
	} else if v := strings.TrimSpace(req.Version); v != "" && !strings.EqualFold(v, version) {
		return integrations.Answer{}, verbs.BadRequest("actionVersion and version do not match")
	}
	name, version, err := integrations.ParseAction(req.Action, version)
	if err != nil {
		return integrations.Answer{}, err
	}
	body, err := callBody(req)
	if err != nil {
		return integrations.Answer{}, err
	}
	p, err := call.Project(ctx)
	if err != nil {
		return integrations.Answer{}, err
	}
	// A Project's ServiceAccount calls only through its own project, and
	// only the incarnation it was made for.
	if s.isProjectIdentity(call.Caller) && call.Caller.GetName() != s.ownIdentity(p) {
		return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "a project's identity calls only its own project's actions")
	}
	l, err := integrations.Find(p, alias)
	if err != nil {
		return integrations.Answer{}, err
	}
	var granted *appsv1alpha1.ProjectProviderActionSpec
	for i := range l.Binding.AllowedActions {
		a := &l.Binding.AllowedActions[i]
		if integrations.ActionKey(a.Name, a.Version) == integrations.ActionKey(name, version) {
			granted = a
		}
	}
	switch {
	case granted == nil:
		return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "integration %q does not allow action %s/%s", alias, name, version)
	case granted.Revoked:
		return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "integration %q action %s/%s has been revoked", alias, name, version)
	case !integrations.Active(*granted):
		return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "integration %q action %s/%s has an incomplete approval", alias, name, version)
	}
	ref := l.Binding.ResourceRef
	gvr, err := integrations.GVR(ref)
	if err != nil {
		return integrations.Answer{}, err
	}
	if !strings.EqualFold(version, gvr.Version) {
		return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "action %s/%s is not of the version %s the integration's object is addressed at", name, version, gvr.Version)
	}
	catalog, err := s.Catalog(ctx, call.Cluster, p)
	if err != nil {
		return integrations.Answer{}, verbs.Errorf(http.StatusServiceUnavailable, "CatalogUnavailable", "the action catalog could not be read: %v", asError(err))
	}
	listed, ok := integrations.Lookup(catalog.Entries, l.Binding.Provider, gvr.GroupVersion().String(), gvr.Resource, name, version)
	if !ok || listed.SchemaDigest != granted.SchemaDigest {
		return integrations.Answer{}, verbs.Errorf(http.StatusConflict, "Conflict", "the contract of %s/%s changed since it was approved: review it again", name, version)
	}
	if call.Caller.GetName() != s.ownIdentity(p) {
		ok, err := s.allowed(ctx, call.Cluster, call.Caller, ref, "create", granted.Name)
		if err != nil {
			return integrations.Answer{}, verbs.Errorf(http.StatusServiceUnavailable, "AuthorizationUnavailable", "checking your access: %v", err)
		}
		if !ok {
			return integrations.Answer{}, verbs.Errorf(http.StatusForbidden, "Forbidden", "you may not call %s on %s %q yourself", granted.Name, ref.Kind, ref.Name)
		}
	}
	return s.Call(ctx, call.Cluster, p, gvr, strings.TrimSpace(ref.Name), strings.TrimSpace(granted.Name), body)
}

// Call calls verb on the object name of gvr as the project: with a token of
// its ServiceAccount, so kcp decides on what its role grants.
func (s *Server) Call(ctx context.Context, cluster string, p *appsv1alpha1.Project, gvr schema.GroupVersionResource, name, verb string, body json.RawMessage) (integrations.Answer, error) {
	token, _, err := s.opts.Identities.Mint(ctx, cluster, p)
	if err != nil {
		return integrations.Answer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, integrations.CallTimeout)
	defer cancel()
	answer, err := s.opts.KCP.Call(ctx, cluster, token, gvr.Group, gvr.Version, gvr.Resource, name, verb, body)
	if err != nil {
		return integrations.Answer{}, verbs.Errorf(http.StatusBadGateway, "UpstreamUnavailable", "calling %s: %v", verb, err)
	}
	return answer, nil
}

// callBody is what a call sends: {"input": input}, the envelope of most
// add-ons' verbs, or body as it is for the add-ons whose verbs take their
// request whole. Either is checked for keys that name a target, a route or
// a credential.
func callBody(req integrations.InvokeRequest) (json.RawMessage, error) {
	if len(req.Body) > 0 && string(req.Body) != "null" {
		if len(req.Input) > 0 && string(req.Input) != "null" {
			return nil, verbs.BadRequest("input and body are exclusive")
		}
		return integrations.NormalizeInput(req.Body)
	}
	input, err := integrations.NormalizeInput(req.Input)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"input": input})
}
