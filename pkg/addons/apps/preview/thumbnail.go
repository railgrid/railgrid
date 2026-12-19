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
	"net/url"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/browser"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const accessVerb = "access"

// Target is a project's development preview target as resolved by the
// development sandbox.
type Target struct {
	Ready      bool
	PreviewURL string
	Message    string
	Private    bool
}

// PreviewResolver resolves a project's development preview target
// (development.Server.PreviewOf).
type PreviewResolver interface {
	PreviewOf(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (development.AuthorizePreviewResponse, bool, error)
}

// ThumbnailOptions configures CaptureThumbnail.
type ThumbnailOptions struct {
	// Browser is where the browser that takes the picture is.
	Browser browser.Backend
	Preview func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (Target, error)
	Handoff func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, previewURL string) (string, error)
}

// PreviewTarget resolves p's development preview target through sandbox.
func PreviewTarget(ctx context.Context, sandbox PreviewResolver, call verbs.Call, p *appsv1alpha1.Project) (Target, error) {
	if sandbox == nil {
		return Target{}, errors.New("the development sandbox is not configured")
	}
	got, bound, err := sandbox.PreviewOf(ctx, call, p)
	if err != nil {
		return Target{}, err
	}
	if !bound {
		return Target{Message: "The project has no development preview yet: it has no development template."}, nil
	}
	return Target{
		Ready:      got.Ready,
		PreviewURL: got.PreviewURL,
		Message:    got.Message,
		Private:    got.DesiredAccess == bindings.AccessPrivate || got.ObservedAccess == bindings.AccessPrivate,
	}, nil
}

// PreviewHandoff requests a one-use sign-in URL for p's private development
// preview using infrastructure's access verb.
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

// NewThumbnailOptions builds ThumbnailOptions backed by sandbox, for the
// browser at backend.
func NewThumbnailOptions(sandbox PreviewResolver, backend browser.Backend) ThumbnailOptions {
	return ThumbnailOptions{
		Browser: backend,
		Preview: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (Target, error) {
			return PreviewTarget(ctx, sandbox, call, p)
		},
		Handoff: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ string) (string, error) {
			return PreviewHandoff(ctx, sandbox, call, p)
		},
	}
}

// CaptureThumbnail returns a thumbnail.Capturer that opens the project's
// preview root in the Studio's browser and captures a PNG screenshot.
func CaptureThumbnail(o ThumbnailOptions) thumbnail.Capturer {
	return func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ uint64) ([]byte, error) {
		if o.Preview == nil {
			return nil, errors.New("thumbnail capture needs the preview")
		}
		target, err := o.Preview(ctx, call, p)
		if err != nil {
			return nil, err
		}
		if !target.Ready || strings.TrimSpace(target.PreviewURL) == "" {
			msg := strings.TrimSpace(target.Message)
			if msg == "" {
				msg = "development preview is not ready"
			}
			return nil, errors.New(msg)
		}
		targetURL, err := rootTargetURL(target.PreviewURL)
		if err != nil {
			return nil, err
		}
		if call.Workspace.Config == nil {
			return nil, errors.New("preview browser: no client config")
		}
		unlock, err := lock(ctx, call.Workspace.Config)
		if err != nil {
			return nil, err
		}
		defer unlock()
		s, err := connect(ctx, o.Browser, call.Workspace.Config)
		if err != nil {
			return nil, fmt.Errorf("preview screenshot was not captured: %w", err)
		}
		defer s.close()
		if target.Private {
			if o.Handoff == nil {
				return nil, errors.New("private preview capture is unavailable: no handoff configured")
			}
			handoff, err := o.Handoff(ctx, call, p, target.PreviewURL)
			if err != nil {
				return nil, fmt.Errorf("prepare private preview browser session: %w", err)
			}
			res, err := s.call(ctx, toolNavigate, map[string]any{"url": handoff})
			if err != nil {
				return nil, err
			}
			if res.isError {
				return nil, fmt.Errorf("preview browser session handoff: %s", navigationSummary(redactText(res.text), "the hub handoff did not load"))
			}
		}
		nav, err := s.call(ctx, toolNavigate, map[string]any{"url": targetURL})
		if err != nil {
			return nil, err
		}
		if nav.isError {
			return nil, fmt.Errorf("preview screenshot was not captured: %s", navigationSummary(redactText(nav.text), "the preview did not load"))
		}
		shot, err := s.call(ctx, toolScreenshot, map[string]any{"type": "png"})
		if err != nil {
			return nil, err
		}
		if shot.isError || len(shot.image) == 0 {
			return nil, errors.New("preview screenshot was not captured: capture_failed")
		}
		return shot.image, nil
	}
}

func rootTargetURL(baseURL string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (!strings.EqualFold(base.Scheme, "http") && !strings.EqualFold(base.Scheme, "https")) || base.Host == "" {
		return "", errors.New("development preview URL is invalid")
	}
	ref := &url.URL{Path: "/"}
	target := base.ResolveReference(ref)
	if !strings.EqualFold(target.Scheme, base.Scheme) || !strings.EqualFold(target.Host, base.Host) {
		return "", errors.New("preview path cannot change the preview origin")
	}
	return target.String(), nil
}

func navigationSummary(text, fallback string) string {
	var first, substantive string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimLeft(strings.TrimSpace(raw), "-* \t")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			continue
		}
		lower := strings.ToLower(line)
		switch strings.TrimSuffix(strings.TrimSpace(lower), ":") {
		case "result", "error", "navigation", "navigation failed", "call log", "page url", "page title", "page snapshot":
			continue
		}
		if strings.HasPrefix(lower, "page url:") || strings.HasPrefix(lower, "page title:") || strings.HasPrefix(lower, "page snapshot:") {
			continue
		}
		if first == "" {
			first = line
		}
		if strings.HasPrefix(lower, "error:") || strings.Contains(lower, "net::") || strings.Contains(lower, "err_") ||
			strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout") || strings.Contains(lower, "failed") || strings.Contains(lower, "refused") {
			substantive = line
			break
		}
	}
	if substantive == "" {
		substantive = first
	}
	if substantive == "" {
		return fallback
	}
	if runes := []rune(substantive); len(runes) > 240 {
		substantive = strings.TrimSpace(string(runes[:237])) + "..."
	}
	return substantive
}

var authURL = regexp.MustCompile(`(?i)(https?://[^/\s"'<>]+)?(/services/authentication/apps/gate/authorize|/services/authentication/apps/handoff|/__railgrid/auth/callback|/auth/apps/preview-handoff)(\?[^\s"'<>]*)?`)

func redactText(text string) string {
	return authURL.ReplaceAllStringFunc(text, func(match string) string {
		parts := authURL.FindStringSubmatch(match)
		if len(parts) != 4 || parts[3] == "" {
			return match
		}
		query := strings.TrimPrefix(parts[3], "?")
		fragment := ""
		if i := strings.IndexByte(query, '#'); i >= 0 {
			query, fragment = query[:i], query[i:]
		}
		suffix := ""
		for len(query) > 0 && strings.ContainsRune(".,;:!?)]}", rune(query[len(query)-1])) {
			suffix, query = query[len(query)-1:]+suffix, query[:len(query)-1]
		}
		if query == "" {
			return match
		}
		path := strings.ToLower(parts[2])
		pairs := strings.Split(query, "&")
		for i, pair := range pairs {
			key, _, _ := strings.Cut(pair, "=")
			if decoded, err := url.QueryUnescape(key); err == nil {
				key = decoded
			}
			if strings.EqualFold(key, "state") || (path != "/services/authentication/apps/gate/authorize" && strings.EqualFold(key, "code")) {
				pairs[i] = strings.SplitN(pair, "=", 2)[0] + "=[redacted]"
			}
		}
		return parts[1] + parts[2] + "?" + strings.Join(pairs, "&") + fragment + suffix
	})
}
