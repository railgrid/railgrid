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

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/preview"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// accessVerb is infrastructure's verb that answers a one-use URL signing a
// browser in to an Instance's private app.
const accessVerb = "access"

// PreviewHandoff is a one-use URL that signs the Studio's browser in to p's
// private development preview (preview.Options.Handoff): infrastructure's
// access verb on the development Instance, called as the add-on on the claim
// its export holds. A person sees a private preview by signing in themselves;
// the browser has no one to sign in, so it is let in as the add-on, which
// may already reach the app through instances/proxy.
func PreviewHandoff(ctx context.Context, sandbox PreviewResolver, call verbs.Call, p *appsv1alpha1.Project) (string, error) {
	if sandbox == nil {
		return "", errors.New("the development sandbox is not configured")
	}
	got, bound, err := sandbox.PreviewOf(ctx, call, p)
	if err != nil {
		return "", err
	}
	if !bound || got.Target.ResourceName == "" {
		return "", errors.New("the project has no development instance")
	}
	gv, err := schema.ParseGroupVersion(got.Target.APIVersion)
	if err != nil || got.Target.Resource == "" {
		return "", fmt.Errorf("the development instance %s has no API to sign in through", got.Target.ResourceName)
	}
	var result struct {
		URL string `json:"url"`
	}
	if err := verbcall.Call(ctx, call.Workspace.Config, gv.WithResource(got.Target.Resource), got.Target.ResourceName, accessVerb, struct{}{}, &result); err != nil {
		return "", err
	}
	if !strings.HasPrefix(result.URL, "https://") {
		return "", errors.New("the sign-in URL infrastructure answered is not https")
	}
	return result.URL, nil
}

// ThumbnailHandoff signs the browser taking a project card's thumbnail in to
// its private preview (preview.ThumbnailOptions.Handoff).
func (a *Assistant) ThumbnailHandoff(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ string) (string, error) {
	return PreviewHandoff(ctx, a.devSandbox(), call, p)
}

// ThumbnailOptions builds preview.ThumbnailOptions backed by sandbox,
// resolving preview targets and one-use private-preview handoffs through
// PreviewTarget and PreviewHandoff.
func ThumbnailOptions(sandbox PreviewResolver) preview.ThumbnailOptions {
	return preview.ThumbnailOptions{
		Preview: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (preview.Target, error) {
			return PreviewTarget(ctx, sandbox, call, p)
		},
		Handoff: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ string) (string, error) {
			return PreviewHandoff(ctx, sandbox, call, p)
		},
	}
}
