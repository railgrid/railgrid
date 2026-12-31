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

// Package addonrequests is how the Apps add-on asks the hub for the add-ons a
// project of an add-on Template (templateinfo.Info.Addon: "addon",
// "addon-database", "addon-backend") is: AddonRequests in the project's
// workspace, made as the person they are for.
//
// A project has two of them, and they are two add-ons. Its development
// add-on ("<project>-dev") is served by the project's sandbox and bound in the
// project's workspace from the start, so the developer tries every change
// there; it is reinstalled on every change, and its API churns with the code.
// Its production add-on is asked for when the project ships, served by the
// image the project's workflow built, and is what the organization's other
// workspaces bind. Keeping them apart means a schema change in development
// never reaches anyone using the released add-on. Both export the same API
// group, so one workspace can bind only one of them: the project's workspace
// binds the development add-on until it is unbound there.
package addonrequests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers hands out clients acting as caller in the workspace of logical
// cluster cluster. An AddonRequest is only ever written through one: kcp
// lets only a workspace admin create one, and its admission pins the author
// annotation to whoever kcp authenticated.
type Callers func(cluster string, caller user.Info) (dynamic.Interface, error)

// CallersFor impersonates callers from the add-on's own configuration: its
// kubeconfig says where kcp is and how to trust it. The hub lets a core
// add-on impersonate in a workspace that bound it, and nowhere else.
func CallersFor(base *rest.Config) Callers {
	return func(cluster string, caller user.Info) (dynamic.Interface, error) {
		config, err := virtualworkspace.CallerConfig(base, cluster, caller)
		if err != nil {
			return nil, err
		}
		return dynamic.NewForConfig(config)
	}
}

// GVR is the hub's AddonRequest.
var GVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonrequests")

const (
	// KubeconfigSlot is an add-on Template's secret-file slot for the
	// server's kubeconfig.
	KubeconfigSlot = "kubeconfig"

	// DevelopmentAnnotation, on a Project of an add-on Template, says why it
	// has no development add-on: what the Apps add-on could not do when it
	// asked, for the person and the assistant to act on. It is removed once
	// the sandbox has its kubeconfig.
	DevelopmentAnnotation = "apps.ai.railgrid.ai/development-addon"

	// StageLabel says which of a project's add-ons an AddonRequest asks for;
	// bindings.ProjectLabel names the project. The hub reads it too: a
	// development add-on's micro-frontend runs for its authors alone.
	StageLabel       = extensionsv1alpha1.AddonRequestStageLabel
	StageDevelopment = extensionsv1alpha1.AddonRequestStageDevelopment
	StageProduction  = "production"

	// developmentSuffix names a project's development add-on request, and
	// productionSuffix its production add-on request.
	developmentSuffix = "-dev"
	productionSuffix  = "-prod"
	// maxName is an AddonRequest's longest name.
	maxName = 63
)

// DevelopmentName is the name of the AddonRequest for project's development
// add-on.
func DevelopmentName(project string) string {
	base := strings.TrimSpace(project)
	if len(base)+len(developmentSuffix) > maxName {
		base = strings.TrimRight(base[:maxName-len(developmentSuffix)], "-")
	}
	return base + developmentSuffix
}

// DevelopmentDisplayName is how the development add-on of p shows in the
// organization's catalog: marked, so nobody mistakes it for the released one.
func DevelopmentDisplayName(p *appsv1alpha1.Project) string {
	name := strings.TrimSpace(p.Spec.DisplayName)
	if name == "" {
		name = p.Name
	}
	return name + " (dev)"
}

// ProductionName is the name of the AddonRequest a first promotion of
// project asks for its production add-on under.
func ProductionName(project string) string {
	base := strings.TrimSpace(project)
	if len(base)+len(productionSuffix) > maxName {
		base = strings.TrimRight(base[:maxName-len(productionSuffix)], "-")
	}
	return base + productionSuffix
}

// ProductionDisplayName is how the production add-on of p shows in the
// organization's catalog: the project's name, unmarked.
func ProductionDisplayName(p *appsv1alpha1.Project) string {
	name := strings.TrimSpace(p.Spec.DisplayName)
	if name == "" {
		name = p.Name
	}
	if len(name) > maxDisplayName {
		name = strings.TrimSpace(name[:maxDisplayName])
	}
	return name
}

// maxDisplayName is the longest display name an AddonRequest takes.
const maxDisplayName = 128

// IsProductionOf reports whether ar is a request for the production add-on
// of the project named project: labelled for it, and not for its
// development add-on. An unlabelled request is nobody's.
func IsProductionOf(ar *extensionsv1alpha1.AddonRequest, project string) bool {
	return ar != nil && strings.TrimSpace(project) != "" && ar.Labels[bindings.ProjectLabel] == project && Stage(ar) == StageProduction
}

// ErrNotAdmin is a promotion of an add-on project by someone who may not
// ask for an add-on in the workspace.
var ErrNotAdmin = errors.New("only an admin of this workspace may promote an add-on project: its production add-on is asked for, and its server runs, with the authority of the person who promotes it")

// MayRequest asks kcp, as c's user, whether they may create AddonRequests
// in the workspace c addresses: what only its admins may (the hub's
// railgrid:workspace-admin role). kcp answers for the user, so the rule is
// the one it enforces on the create itself.
func MayRequest(ctx context.Context, c dynamic.Interface) (bool, error) {
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectAccessReview",
		"spec": map[string]any{"resourceAttributes": map[string]any{
			"group": GVR.Group, "version": GVR.Version, "resource": GVR.Resource, "verb": "create",
		}},
	}}
	answer, err := c.Resource(selfSubjectAccessReviewsGVR).Create(ctx, review, metav1.CreateOptions{})
	if apierrors.IsForbidden(err) {
		// Someone kcp does not even let ask may certainly not create one.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("asking kcp whether you may ask for an add-on here: %w", err)
	}
	allowed, _, _ := unstructured.NestedBool(answer.Object, "status", "allowed")
	return allowed, nil
}

var selfSubjectAccessReviewsGVR = schema.GroupVersionResource{Group: "authorization.k8s.io", Version: "v1", Resource: "selfsubjectaccessreviews"}

// EnsureProduction finds, as c's user (person), the AddonRequest of p's
// production add-on, or asks for it. recorded is the request the project
// recorded (ProjectProductionAddonStatus.Request), which is reused while it
// is this project's; without one, a production request labelled for the
// project (one asked for before promotion created them) is adopted, and
// otherwise ProductionName is asked for. It never waits: the Project
// reconciler follows the request. The request is not owned by the project
// and does not bind the add-on here: the project's workspace binds its
// development add-on, which serves the same API group.
func EnsureProduction(ctx context.Context, c dynamic.Interface, person string, p *appsv1alpha1.Project, recorded string) (*extensionsv1alpha1.AddonRequest, error) {
	requests := c.Resource(GVR)
	name := strings.TrimSpace(recorded)
	if name == "" {
		list, err := requests.List(ctx, metav1.ListOptions{LabelSelector: bindings.ProjectLabel + "=" + p.Name})
		if err != nil {
			return nil, fmt.Errorf("listing the project's add-on requests: %w", err)
		}
		var found []*extensionsv1alpha1.AddonRequest
		for i := range list.Items {
			ar, err := Decode(&list.Items[i])
			if err != nil {
				return nil, err
			}
			if IsProductionOf(ar, p.Name) && ar.DeletionTimestamp == nil {
				found = append(found, ar)
			}
		}
		switch len(found) {
		case 0:
			name = ProductionName(p.Name)
		case 1:
			return found[0], nil
		default:
			names := make([]string, 0, len(found))
			for _, ar := range found {
				names = append(names, ar.Name)
			}
			return nil, fmt.Errorf("this project has %d production add-on requests (%s); delete all but one and promote again", len(found), strings.Join(names, ", "))
		}
	}
	existing, err := requests.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		obj, err := New(name, ProductionDisplayName(p), person, StageProduction, false, p)
		if err != nil {
			return nil, err
		}
		if existing, err = requests.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			if apierrors.IsForbidden(err) {
				return nil, fmt.Errorf("%w (kcp: %v)", ErrNotAdmin, err)
			}
			return nil, fmt.Errorf("asking for the production add-on: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("reading the production add-on request %s: %w", name, err)
	}
	ar, err := Decode(existing)
	if err != nil {
		return nil, err
	}
	if !IsProductionOf(ar, p.Name) {
		return nil, fmt.Errorf("the AddonRequest %s exists and is not this project's production add-on; delete or rename it and promote again", name)
	}
	if ar.DeletionTimestamp != nil {
		return nil, fmt.Errorf("the production add-on request %s is being deleted; promote again once it is gone", name)
	}
	return ar, nil
}

// KubeconfigSecret is the Secret, in the workspace's default namespace, the
// hub writes the add-on server's kubeconfig to: known as soon as the hub has
// named the add-on, which it does before it makes anything.
func KubeconfigSecret(ar *extensionsv1alpha1.AddonRequest) string {
	if ar == nil || ar.Status.Addon == "" {
		return ""
	}
	return extensionsv1alpha1.ServerKubeconfigSecretName(ar.Status.Addon)
}

// Decode reads an AddonRequest off an object the dynamic client returned.
func Decode(obj *unstructured.Unstructured) (*extensionsv1alpha1.AddonRequest, error) {
	var ar extensionsv1alpha1.AddonRequest
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ar); err != nil {
		return nil, err
	}
	return &ar, nil
}

// Stage is which of a project's add-ons ar asks for; production for one App
// Studio did not label (asked for by hand).
func Stage(ar *extensionsv1alpha1.AddonRequest) string {
	if ar.Labels[StageLabel] == StageDevelopment {
		return StageDevelopment
	}
	return StageProduction
}

// ErrRefused is a create kcp refused for the person: they do not administer
// the workspace.
var ErrRefused = errors.New("only an admin of this workspace may ask for an add-on")

// ErrNeedsPerson is an agent asking for an add-on with no person to ask
// for: an agent never asks for one by itself, only on behalf of a person
// in whose live chat turn it acts (apps/projects OnBehalf).
var ErrNeedsPerson = errors.New("an assistant can ask for it only on behalf of the person in its chat, and none was found")

// New is the AddonRequest a person asks for: its author annotation is the
// person (kcp's admission refuses any other), labelled for the project and
// stage, and owned by the project when it is its development add-on, so that
// deleting the project takes its development add-on with it. The production
// add-on outlives the project: workspaces may bind it.
func New(name, displayName, person, stage string, bind bool, p *appsv1alpha1.Project) (*unstructured.Unstructured, error) {
	ar := &extensionsv1alpha1.AddonRequest{
		TypeMeta: metav1.TypeMeta{APIVersion: extensionsv1alpha1.SchemeGroupVersion.String(), Kind: "AddonRequest"},
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Annotations: map[string]string{extensionsv1alpha1.AddonRequestAuthorAnnotation: person},
			Labels:      map[string]string{StageLabel: stage},
		},
		Spec: extensionsv1alpha1.AddonRequestSpec{DisplayName: displayName, Bind: bind},
	}
	if p != nil {
		ar.Labels[bindings.ProjectLabel] = p.Name
		if owner := bindings.OwnerRef(p); owner != nil && stage == StageDevelopment {
			ar.OwnerReferences = []metav1.OwnerReference{*owner}
		}
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ar)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: obj}, nil
}

// BindConflict is the request of the other stage that a request of stage
// may not be bound beside: both export the project's API group. Nil when
// there is none.
func BindConflict(ctx context.Context, c dynamic.Interface, project, stage, except string) (*extensionsv1alpha1.AddonRequest, error) {
	if strings.TrimSpace(project) == "" {
		return nil, nil
	}
	list, err := c.Resource(GVR).List(ctx, metav1.ListOptions{LabelSelector: bindings.ProjectLabel + "=" + project})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		ar, err := Decode(&list.Items[i])
		if err != nil {
			return nil, err
		}
		if ar.Name == except || Stage(ar) == stage || !ar.Spec.Bind || ar.DeletionTimestamp != nil {
			continue
		}
		return ar, nil
	}
	return nil, nil
}

// RetryDevelopment deletes any failed development AddonRequest for p before
// asking again as c's user (person) through EnsureDevelopment.
func RetryDevelopment(ctx context.Context, c dynamic.Interface, person string, p *appsv1alpha1.Project, timeout time.Duration) (*extensionsv1alpha1.AddonRequest, error) {
	name := DevelopmentName(p.Name)
	requests := c.Resource(GVR)
	existing, err := requests.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case apierrors.IsForbidden(err):
		return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
	case err != nil:
		return nil, err
	default:
		ar, err := Decode(existing)
		if err != nil {
			return nil, err
		}
		if ar.Labels[bindings.ProjectLabel] != p.Name || Stage(ar) != StageDevelopment {
			return nil, fmt.Errorf("the AddonRequest %s is not this project's development add-on", name)
		}
		if ar.DeletionTimestamp != nil || ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
			uid := ar.UID
			if ar.DeletionTimestamp == nil {
				opts := metav1.DeleteOptions{}
				if uid != "" {
					opts.Preconditions = &metav1.Preconditions{UID: &uid}
				}
				if err := requests.Delete(ctx, name, opts); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
					if apierrors.IsForbidden(err) {
						return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
					}
					return nil, err
				}
			}
			waitErr := wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, 5*time.Second, true, func(ctx context.Context) (bool, error) {
				obj, getErr := requests.Get(ctx, name, metav1.GetOptions{})
				if apierrors.IsNotFound(getErr) {
					return true, nil
				}
				if getErr != nil {
					return false, getErr
				}
				if uid != "" && obj.GetUID() != uid {
					return true, nil
				}
				return false, nil
			})
			if waitErr != nil {
				if ar.DeletionTimestamp != nil {
					return nil, fmt.Errorf("the development add-on request %s is being deleted; try again once it is gone", name)
				}
				return nil, fmt.Errorf("waiting for failed AddonRequest %s deletion: %w", name, waitErr)
			}
		}
	}
	return EnsureDevelopment(ctx, c, person, p, timeout)
}

// EnsureDevelopment asks for the development add-on of p as c's user
// (person), or finds the request made before, and waits up to wait for the
// hub to name the add-on: then the Secret its kubeconfig goes to is known
// (KubeconfigSecret). The request binds the add-on in this workspace unless
// the project's production add-on is bound here. A create kcp refuses for
// the person is ErrRefused.
func EnsureDevelopment(ctx context.Context, c dynamic.Interface, person string, p *appsv1alpha1.Project, timeout time.Duration) (*extensionsv1alpha1.AddonRequest, error) {
	name := DevelopmentName(p.Name)
	requests := c.Resource(GVR)
	existing, err := requests.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		conflict, err := BindConflict(ctx, c, p.Name, StageDevelopment, name)
		if err != nil && !apierrors.IsForbidden(err) {
			return nil, err
		}
		obj, err := New(name, DevelopmentDisplayName(p), person, StageDevelopment, conflict == nil, p)
		if err != nil {
			return nil, err
		}
		if existing, err = requests.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			if apierrors.IsAlreadyExists(err) {
				if existing, err = requests.Get(ctx, name, metav1.GetOptions{}); err != nil {
					if apierrors.IsForbidden(err) {
						return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
					}
					return nil, err
				}
			} else {
				if apierrors.IsForbidden(err) {
					return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
				}
				return nil, err
			}
		}
	case apierrors.IsForbidden(err):
		return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
	case err != nil:
		return nil, err
	}
	ar, err := Decode(existing)
	if err != nil {
		return nil, err
	}
	if ar.Labels[bindings.ProjectLabel] != p.Name || Stage(ar) != StageDevelopment {
		return nil, fmt.Errorf("the AddonRequest %s is not this project's development add-on", name)
	}
	if ar.DeletionTimestamp != nil {
		return nil, fmt.Errorf("the development add-on request %s is being deleted; try again once it is gone", name)
	}
	if ar.Status.Addon != "" || ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
		return ar, nil
	}
	// The hub names the add-on on its first pass, before it makes anything.
	err = wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, timeout, true, func(ctx context.Context) (bool, error) {
		obj, err := requests.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if ar, err = Decode(obj); err != nil {
			return false, err
		}
		if ar.DeletionTimestamp != nil {
			return false, fmt.Errorf("the development add-on request %s is being deleted; try again once it is gone", name)
		}
		return ar.Status.Addon != "" || ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed, nil
	})
	if err != nil && !wait.Interrupted(err) {
		return nil, err
	}
	return ar, nil
}

// Problem says, for a person, why the development add-on of a request is not
// what the sandbox serves; empty when it is (or will be, once the hub has
// written the kubeconfig).
func Problem(ar *extensionsv1alpha1.AddonRequest) string {
	switch {
	case ar.DeletionTimestamp != nil:
		return "the development add-on request " + ar.Name + " is being deleted; retry once it has finished."
	case ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed:
		return "the hub refused the development add-on: " + ar.Status.Message + " A workspace admin can retry the development add-on from the project card."
	case ar.Status.Addon == "":
		return "the hub has not taken up the development add-on request " + ar.Name + " yet; check again shortly or retry from the project card."
	}
	return ""
}

// Record writes onto p what asking for its development add-on came to: the
// Secret with the add-on's kubeconfig in the sandbox's secret files, or, when
// there is none to name (failed is why the request could not be made, or ar
// is not far enough), the reason in DevelopmentAnnotation and the sandbox
// left without one. It reports whether p changed.
func Record(p *appsv1alpha1.Project, ar *extensionsv1alpha1.AddonRequest, failed error) (bool, error) {
	problem := ""
	switch {
	case failed != nil:
		// A refusal says who may ask, never kcp's RBAC text (identities,
		// role names): that is for the log the caller keeps.
		reason := failed.Error()
		switch {
		case errors.Is(failed, ErrNeedsPerson):
			reason = ErrNeedsPerson.Error()
		case errors.Is(failed, ErrRefused):
			reason = ErrRefused.Error()
		}
		problem = "the development add-on was not asked for: " + reason + "."
		if errors.Is(failed, ErrRefused) || errors.Is(failed, ErrNeedsPerson) {
			problem += " The sandbox generates, builds and tests without it; a workspace admin can request or retry it from the project card."
		}
	case ar == nil:
		problem = "the development add-on was not asked for."
	default:
		problem = Problem(ar)
	}
	changed := false
	if problem == "" {
		set, err := bindings.SetDevelopmentSecretFile(p, KubeconfigSlot, KubeconfigSecret(ar))
		if err != nil {
			return false, err
		}
		changed = set
	}
	annotations := p.GetAnnotations()
	if annotations[DevelopmentAnnotation] != problem {
		if annotations == nil {
			annotations = map[string]string{}
		}
		if problem == "" {
			delete(annotations, DevelopmentAnnotation)
		} else {
			annotations[DevelopmentAnnotation] = problem
		}
		p.SetAnnotations(annotations)
		changed = true
	}
	return changed, nil
}
