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
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
//	GET /services/management/services/<name>/exports      the workspace's APIExports
//	*   /services/management/services/<name>/exports/<export>/endpoints/<i>/clusters/<cluster|*>/...
//	                                                      the export's virtual workspace: its
//	                                                      objects in the workspaces that bind it
//
// proxy forwards to kcp with the hub's own credential, which administers the
// workspace: a manager is given the whole of it, and kcp's audit log shows
// the hub. Only the workspace of a provisioned SystemWorkspace is reachable,
// and only API paths in it.
//
// exports reaches what the service's own controllers see: the objects of its
// APIs in every tenant workspace, through the export's virtual workspace on
// each shard (<i> indexes the endpoints the exports list returns). It is the
// same credential and the same rules: API paths only, and no create, since
// what lives in a tenant workspace is made there, by the tenant or a seed.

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
	// SystemServiceExports lists the APIExports of the workspace of the
	// platform service name with their virtual workspace URLs.
	SystemServiceExports(ctx context.Context, name string) ([]kcp.ServiceExport, error)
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
	case rest == "exports":
		h.listServiceExports(w, r, name)
	case strings.HasPrefix(rest, "exports/"):
		h.proxyServiceExport(w, r, name, strings.TrimPrefix(rest, "exports/"))
	default:
		notFound()
	}
}

// proxyService forwards the request to apiPath of the workspace of the
// platform service name, as the hub.
func (h *Handler) proxyService(w http.ResponseWriter, r *http.Request, name, apiPath string) {
	if !apiPathAllowed(r, apiPath) {
		writeStatus(w, apierrors.NewBadRequest("only the API of the service's workspace is reached here: "+strings.Join(proxiedRoots, ", ")))
		return
	}
	target, err := url.Parse(h.services.KCPHost())
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	h.forward(w, r, target, "/clusters/"+kcp.SystemServicePath(name)+apiPath, "Reaching the platform service's workspace failed", name)
}

// serviceExportList is what GET .../services/<name>/exports answers.
type serviceExportList struct {
	Items []serviceExportItem `json:"items"`
}

// serviceExportItem is one APIExport of a service. The endpoints are
// addressed by their index: their URLs are kcp's shards, which a manager has
// no use for.
type serviceExportItem struct {
	Name      string `json:"name"`
	Endpoints int    `json:"endpoints"`
}

func (h *Handler) listServiceExports(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeStatus(w, apierrors.NewMethodNotSupported(systemWorkspacesResource, r.Method))
		return
	}
	exports, err := h.services.SystemServiceExports(r.Context(), name)
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	list := serviceExportList{Items: make([]serviceExportItem, 0, len(exports))}
	for _, e := range exports {
		list.Items = append(list.Items, serviceExportItem{Name: e.Name, Endpoints: len(e.Endpoints)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

// apiExportsResource names an export in errors.
var apiExportsResource = schema.GroupResource{Group: "apis.kcp.io", Resource: "apiexports"}

// exportClusterName is what may follow /clusters/ on an export's virtual
// workspace: a logical cluster, or * for every one.
var exportClusterName = regexp.MustCompile(`^(\*|[a-z0-9][a-z0-9-]{0,62})$`)

// exportMethods are what a manager may do with a tenant's objects: read and
// change them, not create them.
var exportMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPut: true, http.MethodPatch: true, http.MethodDelete: true,
}

// exportCreates reports whether r could create an object although its method
// is allowed: a server-side apply creates what does not exist. (A PUT does
// not: custom resources are not created on update.)
func exportCreates(r *http.Request) bool {
	return r.Method == http.MethodPatch && strings.HasPrefix(r.Header.Get("Content-Type"), "application/apply-patch")
}

// proxyServiceExport forwards rest, <export>/endpoints/<i>/clusters/<cluster>/<api path>,
// to that endpoint of the export of the platform service name, as the hub.
func (h *Handler) proxyServiceExport(w http.ResponseWriter, r *http.Request, name, rest string) {
	parts := strings.SplitN(rest, "/", 6)
	if len(parts) < 6 || parts[0] == "" || parts[1] != "endpoints" || parts[3] != "clusters" || !exportClusterName.MatchString(parts[4]) {
		writeStatus(w, apierrors.NewBadRequest("an export is reached at exports/<export>/endpoints/<i>/clusters/<cluster or *>/api or /apis"))
		return
	}
	exportName, cluster, apiPath := parts[0], parts[4], "/"+parts[5]
	index, err := strconv.Atoi(parts[2])
	if err != nil || index < 0 {
		writeStatus(w, apierrors.NewBadRequest("the endpoint is addressed by its index in the exports list"))
		return
	}
	if !apiPathAllowed(r, apiPath) || strings.HasPrefix(apiPath, "/openapi") || strings.HasPrefix(apiPath, "/version") {
		writeStatus(w, apierrors.NewBadRequest("only /api and /apis of the export's virtual workspace are reached here"))
		return
	}
	if !exportMethods[r.Method] {
		w.Header().Set("Allow", "GET, HEAD, PUT, PATCH, DELETE")
		writeStatus(w, apierrors.NewMethodNotSupported(systemWorkspacesResource, r.Method))
		return
	}
	if exportCreates(r) {
		writeStatus(w, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure, Code: http.StatusUnsupportedMediaType, Reason: metav1.StatusReasonUnsupportedMediaType,
			Message: "server-side apply is not accepted here, since it creates objects that do not exist: use a merge, JSON or strategic merge patch, or PUT",
		}})
		return
	}
	exports, err := h.services.SystemServiceExports(r.Context(), name)
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	var endpoints []string
	found := false
	for _, e := range exports {
		if e.Name == exportName {
			endpoints, found = e.Endpoints, true
			break
		}
	}
	if !found {
		writeStatus(w, apierrors.NewNotFound(apiExportsResource, exportName))
		return
	}
	if index >= len(endpoints) {
		writeStatus(w, apierrors.NewNotFound(apiExportsResource, exportName+" endpoint "+strconv.Itoa(index)))
		return
	}
	target, err := url.Parse(endpoints[index])
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	h.forward(w, r, target, "/clusters/"+cluster+apiPath, "Reaching the platform service's export failed", name)
}

// apiPathAllowed reports whether apiPath is under one of proxiedRoots and
// stays where it says: a dot segment or an escaped character is refused
// rather than cleaned, so what is forwarded is what was checked.
func apiPathAllowed(r *http.Request, apiPath string) bool {
	if apiPath != path.Clean(apiPath) || strings.Contains(r.URL.EscapedPath(), "%") {
		return false
	}
	for _, root := range proxiedRoots {
		if apiPath == root || strings.HasPrefix(apiPath, root+"/") {
			return true
		}
	}
	return false
}

// forward sends the request to outPath under target with the hub's
// credential and nobody's word on who is asking, and answers with kcp's
// response minus kcp's own CORS headers.
func (h *Handler) forward(w http.ResponseWriter, r *http.Request, target *url.URL, outPath, failure, service string) {
	transport, err := h.services.KCPTransport()
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		// Watches stream.
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path = strings.TrimSuffix(target.Path, "/") + outPath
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
			klog.FromContext(r.Context()).Error(err, failure, "service", service)
			writeStatus(w, apierrors.NewServiceUnavailable("the service's workspace could not be reached"))
		},
	}
	proxy.ServeHTTP(w, r)
}
