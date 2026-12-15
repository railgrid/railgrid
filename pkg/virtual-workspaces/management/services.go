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

package management

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// A platform service's own objects (what it is configured with: its
// upstreams, policies, credentials) live in its workspace, of kinds the hub
// does not know. Managers reach them as they are, through the hub:
//
//	GET /services/management/services/<name>/kubeconfig   the service's kubeconfig
//	*   /services/management/services/<name>/proxy/...    the workspace's API, as kcp serves it
//
// proxy forwards to kcp with the hub's own credential, which administers the
// workspace: a manager is given the whole of it, and kcp's audit log shows
// the hub. Only the workspace of a provisioned SystemWorkspace is reachable,
// and only API paths in it.

const (
	// ServicesName is the name of the virtual workspace that serves
	// PathServices.
	ServicesName = "management-services"
	// PathServices is where the platform services' workspaces are reached.
	PathServices = PathPrefix + "/services"
)

// Services is what reaching a platform service's workspace needs from kcp.
// Implemented by *pkg/hub/kcp.Bootstrapper.
type Services interface {
	// SystemWorkspaceKubeconfig reads the kubeconfig the hub minted for the
	// platform service name.
	SystemWorkspaceKubeconfig(ctx context.Context, name string) ([]byte, error)
	// KCPHost is the address the hub reaches kcp by, and KCPTransport its
	// round tripper there, carrying the hub's credential.
	KCPHost() string
	KCPTransport() (http.RoundTripper, error)
}

func (h *Handler) servicesVirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return rootapiserver.NamedVirtualWorkspace{
		Name:     ServicesName,
		Patterns: []string{PathPrefix},
		VirtualWorkspace: &handler.VirtualWorkspace{
			RootPathResolver: framework.RootPathResolverFunc(func(ctx context.Context, match framework.PathMatch) (bool, string, context.Context) {
				return strings.HasPrefix(match.Path, PathServices+"/"), "", ctx
			}),
			Authorizer:   h,
			ReadyChecker: framework.ReadyFunc(func() error { return nil }),
			HandlerFactory: func(genericapiserver.CompletedConfig) (http.Handler, error) {
				return http.HandlerFunc(h.serveService), nil
			},
		},
	}
}

// proxiedRoots are the paths of a workspace's API a manager may reach.
var proxiedRoots = []string{"/api", "/apis", "/openapi", "/version"}

func (h *Handler) serveService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	info, _ := genericapirequest.UserFrom(ctx)
	found, err := h.manager(ctx, info)
	switch {
	case err != nil:
		klog.FromContext(ctx).Error(err, "Resolving the caller of the management virtual workspace failed")
		writeStatus(w, apierrors.NewInternalError(err))
		return
	case found == nil:
		writeStatus(w, apierrors.NewForbidden(systemWorkspacesResource, "", errNotManager))
		return
	}

	name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, PathServices+"/"), "/")
	notFound := func() {
		writeStatus(w, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure, Code: http.StatusNotFound, Reason: metav1.StatusReasonNotFound,
			Message: "no such management route: " + r.URL.Path,
		}})
	}
	if name == "" || h.platform == nil || h.services == nil {
		notFound()
		return
	}
	// Only a workspace the hub provisioned for a SystemWorkspace.
	sw, err := h.platform.SystemWorkspaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil || sw.Status.WorkspacePath == "" || sw.DeletionTimestamp != nil {
		if err != nil && !apierrors.IsNotFound(err) {
			writeStatus(w, apierrors.NewInternalError(err))
			return
		}
		writeStatus(w, apierrors.NewNotFound(systemWorkspacesResource, name))
		return
	}

	switch {
	case rest == "kubeconfig":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeStatus(w, apierrors.NewMethodNotSupported(systemWorkspacesResource, r.Method))
			return
		}
		config, err := h.services.SystemWorkspaceKubeconfig(ctx, name)
		if err != nil {
			if apierrors.IsNotFound(err) {
				writeStatus(w, apierrors.NewNotFound(systemWorkspacesResource, name))
				return
			}
			writeStatus(w, apierrors.NewInternalError(err))
			return
		}
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-kubeconfig.yaml"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(config)
	case rest == "proxy" || strings.HasPrefix(rest, "proxy/"):
		h.proxyService(w, r, name, "/"+strings.TrimPrefix(strings.TrimPrefix(rest, "proxy"), "/"))
	default:
		notFound()
	}
}

// proxyService forwards the request to apiPath of the workspace of the
// platform service name, as the hub.
func (h *Handler) proxyService(w http.ResponseWriter, r *http.Request, name, apiPath string) {
	// A path that does not stay where it says (a dot segment, an encoded
	// slash) is refused rather than cleaned: what is forwarded is what was
	// checked.
	allowed := apiPath == path.Clean(apiPath) && !strings.Contains(r.URL.EscapedPath(), "%")
	if allowed {
		allowed = false
		for _, root := range proxiedRoots {
			allowed = allowed || apiPath == root || strings.HasPrefix(apiPath, root+"/")
		}
	}
	if !allowed {
		writeStatus(w, apierrors.NewBadRequest("only the API of the service's workspace is reached here: "+strings.Join(proxiedRoots, ", ")))
		return
	}
	target, err := url.Parse(h.services.KCPHost())
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	transport, err := h.services.KCPTransport()
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path = target.Path + "/clusters/" + kcp.SystemServicePath(name) + apiPath
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			// The hub's credential, and nobody's word on who is asking.
			for header := range pr.Out.Header {
				canonical := http.CanonicalHeaderKey(header)
				if canonical == "Authorization" || strings.HasPrefix(canonical, "Impersonate-") || strings.HasPrefix(canonical, "X-Remote-") {
					pr.Out.Header.Del(header)
				}
			}
			// The browser's cross-origin request ends at the hub, which
			// answers it. Passed on, kcp (which allows the console's origin
			// too) answers it as well, and a response that carries
			// Access-Control-Allow-Origin twice is refused by the browser.
			pr.Out.Header.Del("Origin")
		},
		// Whatever CORS headers kcp sends anyway are its own, not the hub's.
		ModifyResponse: func(resp *http.Response) error {
			for header := range resp.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(header), "Access-Control-") {
					resp.Header.Del(header)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			klog.FromContext(r.Context()).Error(err, "Reaching the platform service's workspace failed", "service", name)
			writeStatus(w, apierrors.NewServiceUnavailable("the service's workspace could not be reached"))
		},
	}
	proxy.ServeHTTP(w, r)
}
