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

// Package addonrequests is how App Studio asks the hub for the add-ons a
// project built from the add-on scaffold is: AddonRequests in the project's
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
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// GVR is the hub's AddonRequest.
var GVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonrequests")

const (
	// Template is the infrastructure Template an add-on's server runs as
	// (pkg/addons/infrastructure/assets/templates/addon.yaml), and the
	// development Template a new add-on project starts from.
	Template = "addon"
	// KubeconfigSlot is its secret-file slot for the server's kubeconfig.
	KubeconfigSlot = "kubeconfig"

	// DevelopmentAnnotation, on a Project of the add-on Template, says why it
	// has no development add-on: what App Studio could not do when it
	// asked, for the person and the assistant to act on. It is removed once
	// the sandbox has its kubeconfig.
	DevelopmentAnnotation = "apps.ai.railgrid.ai/development-addon"

	// StageLabel says which of a project's add-ons an AddonRequest asks for;
	// bindings.ProjectLabel names the project.
	StageLabel       = "apps.ai.railgrid.ai/addon-stage"
	StageDevelopment = "development"
	StageProduction  = "production"

	// developmentSuffix names a project's development add-on request.
	developmentSuffix = "-dev"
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
			if apierrors.IsForbidden(err) {
				return nil, fmt.Errorf("%w (kcp: %v)", ErrRefused, err)
			}
			return nil, err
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
	if ar.Labels[bindings.ProjectLabel] != p.Name {
		return nil, fmt.Errorf("the AddonRequest %s is not this project's development add-on", name)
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
	case ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed:
		return "the hub refused the development add-on: " + ar.Status.Message + " Delete the AddonRequest " + ar.Name + " and ask again (request_addon with development: true)."
	case ar.Status.Addon == "":
		return "the hub has not taken up the development add-on request " + ar.Name + " yet; ask again shortly (request_addon with development: true)."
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
		problem = "the development add-on was not asked for: " + failed.Error() + "."
		if errors.Is(failed, ErrRefused) {
			problem += " The sandbox generates, builds and tests without it; a workspace admin can ask for it (the assistant's request_addon with development: true)."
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
