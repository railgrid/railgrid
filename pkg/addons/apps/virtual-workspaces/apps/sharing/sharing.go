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

// Package sharing is who may open a project's apps, and Railgrid Auth, its
// apps' own sign-in of their users: the verbs `publishing`,
// `publishing-grants`, `preview-grants`, `authentication` and
// `authentication-grants` on projects.
//
// Who may open an app is kcp RBAC and nothing else. The access gate in front
// of an Instance lets a person in when kcp says they may get its `access`
// subresource (pkg/virtual-workspaces/authentication). The workspace's
// members may, through the role the hub keeps for the add-ons a workspace
// bound. Sharing an app with someone else is a grant: a ClusterRole that
// allows get on instances/access of that one Instance (and access on "/",
// kcp's entry gate of a workspace for someone not its member), and a
// ClusterRoleBinding of it to the person, both written by a member, in the
// console, with their own credentials, so kcp's escalation check applies.
// The add-on never writes them: the grant verbs list the ones there are and,
// on a POST, answer the exact objects to write (Grant), which the console
// writes as the person asking. A grant goes with its Instance (an owner
// reference), and is removed by deleting its binding.
//
// The grants carry the add-on's owner label, which is what lets the add-on
// read them through its export's claim on clusterrolebindings; that claim
// lets it write them too, which it does not.
//
// The policies are the Project's (spec.sharing, spec.authentication): the
// Project reconciler lays them onto the Instances' inputs, as it does for
// the preview.
package sharing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

const (
	// AccessLabel names the Instance a grant is for (AccessLabelValue).
	AccessLabel = "apps.ai.railgrid.ai/app-access"
	// AccessUserAnnotation is the person a grant is for, as kcp names them.
	AccessUserAnnotation = "apps.ai.railgrid.ai/app-access-user"
	// ownerLabel is the add-on's, which its claim on clusterrolebindings
	// selects.
	ownerLabel = "railgrid.ai/owner"

	instanceGroup = "infrastructure.railgrid.ai"
	// accessSubresource is what a grant allows on the Instance.
	accessSubresource = "access"
	// grantPrefix starts the names of the grants' objects.
	grantPrefix = "apps-access-"
	// accountPrefix is how kcp names a person who signs in with an email:
	// the platform's OIDC username prefix.
	accountPrefix = "railgrid:"

	// conditionAccessReady is infrastructure's: whether the gate can serve
	// the access asked for.
	conditionAccessReady = "AccessReady"
)

// Options configures the sharing verbs.
type Options struct {
	// Owner is the railgrid.ai/owner label value used when reading and
	// creating grant ClusterRoles and ClusterRoleBindings. Empty defaults to
	// appsv1alpha1.Owner.
	Owner string
}

func resolveOwner(owner string) string {
	if trimmed := strings.TrimSpace(owner); trimmed != "" {
		return trimmed
	}
	return appsv1alpha1.Owner
}

// Table is the sharing verbs.
func Table(opts Options) verbs.Table {
	owner := resolveOwner(opts.Owner)
	return verbs.Table{verbs.ProjectsResource: {
		"publishing": {
			http.MethodGet:    getPublishing(owner),
			http.MethodPost:   setPublishing(owner),
			http.MethodDelete: unpublish(owner),
		},
		"publishing-grants": {
			http.MethodGet:  listGrants(production, owner),
			http.MethodPost: planGrant(production, owner),
		},
		"preview-grants": {
			http.MethodGet:  listGrants(preview, owner),
			http.MethodPost: planGrant(preview, owner),
		},
		"authentication": {
			http.MethodGet:  getAuthentication,
			http.MethodPost: setAuthentication,
		},
		"authentication-grants": {
			http.MethodGet:  listGrants(production, owner),
			http.MethodPost: planAuthenticationGrant(owner),
		},
	}}
}

// channel is one of a project's apps: its environment and binding.
type channel struct {
	environment, bindingName string
}

var (
	production = channel{environment: bindings.ProductionEnvironment, bindingName: bindings.ProductionBinding}
	preview    = channel{environment: bindings.DevelopmentEnvironment, bindingName: bindings.DevelopmentBinding}
)

// TargetView is the Instance a channel is served by.
type TargetView struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

// runtime is a channel's Instance and the access its binding asks for.
type runtime struct {
	target        TargetView
	instance      *unstructured.Unstructured
	desiredAccess string
}

var errNoRuntime = errors.New("the app is not deployed")

// binding is the channel's binding, or nil.
func (c channel) find(p *appsv1alpha1.Project) *appsv1alpha1.ProjectProviderBindingSpec {
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != c.environment {
			continue
		}
		for j := range env.Bindings {
			b := &env.Bindings[j]
			if strings.TrimSpace(b.Name) == c.bindingName && b.Kind == appsv1alpha1.ProjectBindingKindProviderResource && b.ResourceRef != nil {
				return b
			}
		}
	}
	return nil
}

// desiredAccess is the access the channel's Instance is asked for, as the
// reconciler lays it on.
func (c channel) desiredAccess(p *appsv1alpha1.Project, b *appsv1alpha1.ProjectProviderBindingSpec) string {
	if c == preview {
		return bindings.PreviewAccess(p)
	}
	if access, ok := bindings.PublishingAccess(p); ok {
		return access
	}
	values, _ := bindings.Values(*b)
	if access, _ := values[bindings.AccessField].(string); access == bindings.AccessPrivate {
		return access
	}
	return bindings.AccessPublic
}

// runtime reads the channel's Instance; errNoRuntime when it has none.
func (c channel) runtime(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (runtime, error) {
	b := c.find(p)
	if b == nil {
		return runtime{}, errNoRuntime
	}
	values, err := bindings.Values(*b)
	if err != nil {
		return runtime{}, err
	}
	name := bindings.ResourceName(p, *b, values)
	if name == "" {
		return runtime{}, errNoRuntime
	}
	instance := &unstructured.Unstructured{}
	instance.SetAPIVersion(b.ResourceRef.APIVersion)
	instance.SetKind(b.ResourceRef.Kind)
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, instance); err != nil {
		if apierrors.IsNotFound(err) {
			return runtime{}, errNoRuntime
		}
		return runtime{}, err
	}
	return runtime{
		target: TargetView{
			APIVersion: b.ResourceRef.APIVersion, Kind: b.ResourceRef.Kind, Resource: b.ResourceRef.Resource,
			Name: name, UID: string(instance.GetUID()),
		},
		instance:      instance,
		desiredAccess: c.desiredAccess(p, b),
	}, nil
}

// GrantView is one grant: its name (the binding's, what
// the console deletes to revoke it), the person, and the Instance.
type GrantView struct {
	Name string `json:"name"`
	UID  string `json:"uid,omitempty"`
	// User is the person as kcp names them.
	User string `json:"user"`
	// Email is the person's email, when kcp names them by it.
	Email       string `json:"email,omitempty"`
	Publication string `json:"publication"`
	Revoked     bool   `json:"revoked"`
	Phase       string `json:"phase,omitempty"`
}

// GrantsResponse is a list of grants.
type GrantsResponse struct {
	Items []GrantView `json:"items"`
}

// GrantRequest is a POST of a grant verb: the person, as kcp names them
// (railgrid:<email> for anyone who signs in with an email) or as an email.
type GrantRequest struct {
	User string `json:"user"`
	// AppID is authentication-grants': it must name the project's
	// production app.
	AppID string `json:"appId,omitempty"`
}

// GrantPlan answers a grant POST: the grants there are, the one asked for,
// and the objects the console writes, as the person asking, to make it.
type GrantPlan struct {
	Items []GrantView `json:"items"`
	Grant GrantView   `json:"grant"`
	Write GrantWrite  `json:"write"`
	// Exists is true when the person already holds the grant: nothing needs
	// writing.
	Exists bool `json:"exists"`
}

// GrantWrite is a grant's objects.
type GrantWrite struct {
	ClusterRole        *rbacv1.ClusterRole        `json:"clusterRole"`
	ClusterRoleBinding *rbacv1.ClusterRoleBinding `json:"clusterRoleBinding"`
}

// AccessLabelValue is the AccessLabel of the grants for instance: its name,
// or a digest of one too long for a label.
func AccessLabelValue(instance string) string {
	if len(validation.IsValidLabelValue(instance)) == 0 {
		return instance
	}
	sum := sha256.Sum256([]byte(instance))
	return "h-" + hex.EncodeToString(sum[:])[:40]
}

// ClusterRoleName is the role of instance's grants.
func ClusterRoleName(instance string) string { return grantPrefix + instance }

// BindingName is user's grant on instance.
func BindingName(instance, user string) string {
	sum := sha256.Sum256([]byte(user))
	return grantPrefix + instance + "-" + hex.EncodeToString(sum[:])[:12]
}

// NormalizeUser is the person as kcp names them: an email becomes the name
// of the account that signs in with it. A system identity (a group, a
// ServiceAccount, anonymous) is refused: an app is opened by people, and to
// everyone it is opened by publishing it.
func NormalizeUser(raw string) (string, error) {
	user := strings.TrimSpace(raw)
	if user == "" {
		return "", errors.New("user is required")
	}
	if len(user) > 320 || strings.ContainsAny(user, " \t\r\n/\\") {
		return "", errors.New("user is not a person's name or email")
	}
	if !strings.Contains(user, ":") {
		local, domain, ok := strings.Cut(user, "@")
		if !ok || local == "" || !strings.Contains(domain, ".") || strings.Contains(domain, "@") {
			return "", errors.New("user is not a person's name or email")
		}
		user = accountPrefix + user
	}
	if strings.HasPrefix(user, "system:") {
		return "", errors.New("an app is shared with people; publish it to open it to everyone")
	}
	return user, nil
}

func emailOf(user string) string {
	if rest, ok := strings.CutPrefix(user, accountPrefix); ok && strings.Contains(rest, "@") {
		return rest
	}
	return ""
}

// Grant is the objects that give user access to the Instance of rt.
func Grant(p *appsv1alpha1.Project, rt runtime, user, ownerLabelValue string) GrantWrite {
	owner := []metav1.OwnerReference{{
		APIVersion: rt.target.APIVersion, Kind: rt.target.Kind, Name: rt.target.Name, UID: types.UID(rt.target.UID),
	}}
	labels := map[string]string{ownerLabel: resolveOwner(ownerLabelValue), AccessLabel: AccessLabelValue(rt.target.Name)}
	role := &rbacv1.ClusterRole{
		TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{
			Name: ClusterRoleName(rt.target.Name), Labels: labels, OwnerReferences: owner,
			Annotations: map[string]string{bindings.ProjectLabel: p.Name},
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{instanceGroup}, Resources: []string{rt.target.Resource + "/" + accessSubresource},
				ResourceNames: []string{rt.target.Name}, Verbs: []string{"get"},
			},
			// kcp lets a person who is not the workspace's member be
			// authorized for anything in it only with access on "/", its
			// entry gate. With it they hold what the rule above grants and
			// what the workspace grants everyone signed in (discovery,
			// reviews of themselves), nothing of the members'.
			{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		},
	}
	binding := &rbacv1.ClusterRoleBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{
			Name: BindingName(rt.target.Name, user), Labels: labels, OwnerReferences: owner,
			Annotations: map[string]string{bindings.ProjectLabel: p.Name, AccessUserAnnotation: user},
		},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}},
	}
	return GrantWrite{ClusterRole: role, ClusterRoleBinding: binding}
}

// grants lists the grants on the Instance of rt: the bindings with its label
// that bind its role to one person. Anything else carrying the label is not
// a grant this add-on describes, and is left out.
func grants(ctx context.Context, reader client.Reader, rt runtime, ownerLabelValue string) ([]GrantView, error) {
	list := &rbacv1.ClusterRoleBindingList{}
	if err := reader.List(ctx, list, client.MatchingLabels{ownerLabel: resolveOwner(ownerLabelValue), AccessLabel: AccessLabelValue(rt.target.Name)}); err != nil {
		return nil, fmt.Errorf("listing the grants of %s: %w", rt.target.Name, err)
	}
	out := []GrantView{}
	for i := range list.Items {
		b := &list.Items[i]
		if b.RoleRef.Kind != "ClusterRole" || b.RoleRef.Name != ClusterRoleName(rt.target.Name) || len(b.Subjects) != 1 ||
			b.Subjects[0].Kind != rbacv1.UserKind || b.DeletionTimestamp != nil {
			continue
		}
		user := b.Subjects[0].Name
		out = append(out, GrantView{
			Name: b.Name, UID: string(b.UID), User: user, Email: emailOf(user), Publication: rt.target.Name, Phase: "Active",
		})
	}
	return out, nil
}

func listGrants(c channel, ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		rt, err := c.runtime(r.Context(), call.Workspace.Client, p)
		if errors.Is(err, errNoRuntime) {
			// Nothing deployed yet: no grants, not an error.
			verbs.WriteResult(w, r, call, GrantsResponse{Items: []GrantView{}})
			return
		}
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		items, err := grants(r.Context(), call.Workspace.Client, rt, ownerLabelValue)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		verbs.WriteResult(w, r, call, GrantsResponse{Items: items})
	}
}

func planGrant(c channel, ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		var req GrantRequest
		if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
			verbs.WriteError(w, r, call, verr)
			return
		}
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		rt, err := c.runtime(r.Context(), call.Workspace.Client, p)
		if errors.Is(err, errNoRuntime) {
			verbs.WriteError(w, r, call, verbs.BadRequest("the app is not deployed yet: there is nothing to share"))
			return
		}
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if rt.desiredAccess != bindings.AccessPrivate {
			verbs.WriteError(w, r, call, verbs.BadRequest("grants require private access; the app is currently public: switch it to workspace and invited people first"))
			return
		}
		writePlan(w, r, call, p, rt, req.User, ownerLabelValue)
	}
}

func writePlan(w http.ResponseWriter, r *http.Request, call verbs.Call, p *appsv1alpha1.Project, rt runtime, rawUser, ownerLabelValue string) {
	user, err := NormalizeUser(rawUser)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	items, err := grants(r.Context(), call.Workspace.Client, rt, ownerLabelValue)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	write := Grant(p, rt, user, ownerLabelValue)
	plan := GrantPlan{
		Items: items, Write: write,
		Grant: GrantView{Name: write.ClusterRoleBinding.Name, User: user, Email: emailOf(user), Publication: rt.target.Name, Phase: "Pending"},
	}
	for _, g := range items {
		if g.Name == plan.Grant.Name && g.User == user {
			plan.Exists, plan.Grant = true, g
		}
	}
	verbs.WriteResult(w, r, call, plan)
}

// instanceReady reads the gate's condition: false with its message when the
// access asked for cannot be served.
func accessUnavailable(instance *unstructured.Unstructured) (string, bool) {
	conditions, _, _ := unstructured.NestedSlice(instance.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != conditionAccessReady || cond["status"] != "False" {
			continue
		}
		message, _ := cond["message"].(string)
		if message = strings.TrimSpace(message); message == "" {
			message, _ = cond["reason"].(string)
		}
		return message, true
	}
	return "", false
}

// templateOf reads the project's Template, nil when it names none.
func templateOf(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (*unstructured.Unstructured, error) {
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return nil, nil
	}
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(templateinfo.InstanceAPIVersion)
	obj.SetKind("Template")
	if err := reader.Get(ctx, client.ObjectKey{Name: strings.TrimSpace(p.Spec.Template.Name)}, obj); err != nil {
		return nil, err
	}
	return obj, nil
}
