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

import (
	"context"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// PreviewOf is authorize-development-preview's answer for p. bound is false
// when p has no development environment at all: no Template, or no
// development binding.
func (d *Server) PreviewOf(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (AuthorizePreviewResponse, bool, error) {
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" || developmentInstanceName(p) == "" {
		return AuthorizePreviewResponse{}, false, nil
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return AuthorizePreviewResponse{}, true, err
	}
	preview, err := d.s.developmentPreview(ctx, call.Workspace.Client, target)
	if err != nil {
		return AuthorizePreviewResponse{}, true, err
	}
	return authorizeState(p, target, preview), true, nil
}
