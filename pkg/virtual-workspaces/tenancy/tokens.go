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

package tenancy

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

var tokensResource = tenancyv1alpha1.Resource("tokens")

// maxTokenDescription bounds a Token's description.
const maxTokenDescription = 256

// tokens serves the long-lived credentials of one team workspace, addressed
// through /clusters/<organization>:<workspace>, for any member of it:
//
//	list    the workspace's Tokens
//	get     one of them
//	create  a new one; the answer carries the bearer, this once
//	delete  revoke one
//
// A Token is never stored here: it is a ServiceAccount of the workspace,
// labelled as a Token. Creating one writes that ServiceAccount and nothing
// else; the hub's reconcile of the workspace gives it a token Secret it owns
// and binds it to the workspace's tools role, which the hub keeps in step
// with the add-ons bound there, and create waits for the bearer. Deleting one
// deletes the ServiceAccount, and the rest follows. A member could make the
// same by hand with kubectl; this is the same thing with a name, a
// description and the right role.
func (m *Manager) tokens() *resource.Storage {
	return m.newStorage(tokensResource, "token",
		func() runtime.Object { return &tenancyv1alpha1.Token{} },
		func() runtime.Object { return &tenancyv1alpha1.TokenList{} },
		[]resource.Column{
			{Name: "Description", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Token).Spec.Description }},
			{Name: "Identity", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Token).Status.Identity }},
			{Name: "Created By", Value: func(o runtime.Object) string { return o.(*tenancyv1alpha1.Token).Status.CreatedBy }},
		},
		resource.Operations{
			List:   m.listTokens,
			Get:    m.getToken,
			Create: m.createToken,
			Delete: m.deleteToken,
		})
}

// requireTokenScope refuses a request that does not address a team workspace
// the caller belongs to.
func requireTokenScope(req *resource.Request) error {
	if err := req.RequireWorkspaceScope(tokensResource); err != nil {
		return err
	}
	if kcp.IsAddonWorkspace(req.Scope.Workspace) {
		return apierrors.NewBadRequest("tokens belong to a team workspace, not to an add-on's own workspace")
	}
	if req.WorkspaceRole(req.Scope.Org, req.Scope.Workspace) == "" {
		return resource.Forbidden(tokensResource, "", "you are not a member of this workspace")
	}
	return nil
}

func servedToken(t *kcp.WorkspaceToken, bearer string) *tenancyv1alpha1.Token {
	return &tenancyv1alpha1.Token{
		ObjectMeta: metav1.ObjectMeta{Name: t.Name, UID: t.UID, ResourceVersion: t.ResourceVersion, CreationTimestamp: t.CreatedAt},
		Spec:       tenancyv1alpha1.TokenSpec{Description: t.Description},
		Status:     tenancyv1alpha1.TokenStatus{Token: bearer, Identity: t.Identity(), CreatedBy: t.CreatedBy},
	}
}

func (m *Manager) listTokens(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
	if err := requireTokenScope(req); err != nil {
		return nil, err
	}
	tokens, err := m.bootstrapper.ListWorkspaceTokens(ctx, req.Scope.Org, req.Scope.Workspace)
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("listing tokens: %w", err))
	}
	out := &tenancyv1alpha1.TokenList{Items: []tenancyv1alpha1.Token{}}
	for i := range tokens {
		out.Items = append(out.Items, *servedToken(&tokens[i], ""))
	}
	return out, nil
}

func (m *Manager) getToken(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
	if err := requireTokenScope(req); err != nil {
		return nil, err
	}
	token, err := m.bootstrapper.GetWorkspaceToken(ctx, req.Scope.Org, req.Scope.Workspace, name)
	if apierrors.IsNotFound(err) {
		return nil, apierrors.NewNotFound(tokensResource, name)
	}
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("reading token %s: %w", name, err))
	}
	return servedToken(token, ""), nil
}

func (m *Manager) createToken(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
	if err := requireTokenScope(req); err != nil {
		return nil, err
	}
	in, ok := obj.(*tenancyv1alpha1.Token)
	if !ok {
		return nil, apierrors.NewBadRequest("expected a Token")
	}
	var errs field.ErrorList
	// The name names the ServiceAccount and the objects around it.
	if problems := validation.IsDNS1123Label(in.Name); len(problems) > 0 {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), in.Name, strings.Join(problems, "; ")))
	}
	description := strings.TrimSpace(in.Spec.Description)
	if len(description) > maxTokenDescription {
		errs = append(errs, field.TooLong(field.NewPath("spec", "description"), description, maxTokenDescription))
	}
	if len(errs) > 0 {
		return nil, apierrors.NewInvalid(tenancyv1alpha1.SchemeGroupVersion.WithKind("Token").GroupKind(), in.Name, errs)
	}
	token, bearer, err := m.bootstrapper.CreateWorkspaceToken(ctx, req.Scope.Org, req.Scope.Workspace, in.Name, description, req.User)
	if apierrors.IsAlreadyExists(err) {
		return nil, apierrors.NewAlreadyExists(tokensResource, in.Name)
	}
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("creating token %s: %w", in.Name, err))
	}
	return servedToken(token, bearer), nil
}

func (m *Manager) deleteToken(ctx context.Context, req *resource.Request, name string) error {
	if err := requireTokenScope(req); err != nil {
		return err
	}
	if _, err := m.bootstrapper.GetWorkspaceToken(ctx, req.Scope.Org, req.Scope.Workspace, name); err != nil {
		if apierrors.IsNotFound(err) {
			return apierrors.NewNotFound(tokensResource, name)
		}
		return apierrors.NewInternalError(fmt.Errorf("reading token %s: %w", name, err))
	}
	if err := m.bootstrapper.DeleteWorkspaceToken(ctx, req.Scope.Org, req.Scope.Workspace, name); err != nil {
		return apierrors.NewInternalError(fmt.Errorf("deleting token %s: %w", name, err))
	}
	return nil
}
