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

package preview

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// ThumbnailOptions is what CaptureThumbnail needs.
type ThumbnailOptions struct {
	// Preview resolves p's development preview, as the development verbs
	// do.
	Preview func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (Target, error)
	// Handoff signs the browser in to a private preview; nil cannot take a
	// private one.
	Handoff func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, previewURL string) (string, error)
}

// CaptureThumbnail is the thumbnail.Capturer of the project cards: the
// preview's root, opened in a fresh context of the workspace's browser on
// call.Workspace.Config and captured as PNG at the browser's viewport
// (Playwright MCP's default, 1280x720, as App Studio took it). The caller
// checks the revision the preview serves before and after.
func CaptureThumbnail(o ThumbnailOptions) thumbnail.Capturer {
	return func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ uint64) ([]byte, error) {
		if o.Preview == nil {
			return nil, errors.New("thumbnail capture needs the preview")
		}
		opts := Options{
			Config:  func(context.Context) (*rest.Config, error) { return call.Workspace.Config, nil },
			Preview: func(ctx context.Context) (Target, error) { return o.Preview(ctx, call, p) },
		}
		if o.Handoff != nil {
			opts.Handoff = func(ctx context.Context, previewURL string) (string, error) {
				return o.Handoff(ctx, call, p, previewURL)
			}
		}
		var shot []byte
		opts.SaveScreenshot = func(_ context.Context, _ string, data []byte) (string, error) {
			shot = data
			return "thumbnail", nil
		}
		result, err := opts.inspect(ctx, "/", nil, nil, true)
		if err != nil {
			return nil, err
		}
		if result.ScreenshotStatus != ScreenshotCaptured || len(shot) == 0 {
			reason := strings.TrimSpace(result.Summary)
			if reason == "" {
				reason = result.ScreenshotStatus
			}
			return nil, fmt.Errorf("preview screenshot was not captured: %s", reason)
		}
		return shot, nil
	}
}
