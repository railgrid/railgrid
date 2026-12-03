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
	"errors"
	"net/http"
	"regexp"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/rest"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

// KubeconfigSubresource is the workspaces subresource that serves a
// kubeconfig for kubectl and other clients:
//
//	GET /services/tenancy/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces/<name>/kubeconfig
//
// It answers with the file itself (YAML), for anyone who can get the
// workspace. The kubeconfig grants nothing: it points at the workspace's kcp
// cluster and says how to sign in. With an identity provider that is the
// kubectl oidc-login plugin; without one it carries
// kubeconfig.TokenPlaceholder where the caller's own token goes.
const KubeconfigSubresource = "kubeconfig"

type workspaceKubeconfig struct {
	mgr *Manager
}

var _ rest.Connecter = &workspaceKubeconfig{}

func (*workspaceKubeconfig) New() runtime.Object { return &tenancyv1alpha1.Workspace{} }
func (*workspaceKubeconfig) Destroy()            {}

func (*workspaceKubeconfig) ConnectMethods() []string { return []string{http.MethodGet} }

func (*workspaceKubeconfig) NewConnectOptions() (runtime.Object, bool, string) {
	return nil, false, ""
}

func (k *workspaceKubeconfig) Connect(ctx context.Context, name string, _ runtime.Object, _ rest.Responder) (http.Handler, error) {
	req, err := k.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	obj, err := k.mgr.getWorkspace(ctx, req, name)
	if err != nil {
		return nil, err
	}
	ws := obj.(*tenancyv1alpha1.Workspace)
	if ws.Status.ClusterName == "" {
		return nil, apierrors.NewConflict(workspacesResource, name, errors.New("the workspace is still being prepared; try again shortly"))
	}
	contextName := kubeconfigName(ws)
	data, err := k.mgr.kubeconfig.Write(contextName, ws.Status.ClusterName, kubeconfig.TokenPlaceholder)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Content-Disposition", `attachment; filename="`+contextName+`.kubeconfig"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	}), nil
}

var notNameRE = regexp.MustCompile(`[^a-z0-9]+`)

// kubeconfigName names the kubeconfig's context after the workspace's display
// name, so a person recognizes it in `kubectl config get-contexts`.
func kubeconfigName(ws *tenancyv1alpha1.Workspace) string {
	name := strings.Trim(notNameRE.ReplaceAllString(strings.ToLower(ws.Spec.DisplayName), "-"), "-")
	if name == "" {
		name = ws.Name
	}
	return "railgrid-" + name
}
