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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

func TestWorkspaceKubeconfig(t *testing.T) {
	e := newEnv(t)
	e.mgr.WithKubeconfig(kubeconfig.Options{ExternalURL: "https://kcp.example.com"})
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2", func(ws *tenancyv1alpha1.Workspace) { ws.Status = tenancyv1alpha1.WorkspaceStatus{} })
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("carol", "o1", "", member)
	sub := &workspaceKubeconfig{mgr: e.mgr}

	// Whoever can get the workspace can get its kubeconfig.
	_, err := sub.Connect(as("carol", "o1"), "w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("alice", "o1"), "missing", nil, nil)
	wantCode(t, err, http.StatusNotFound)
	_, err = sub.Connect(as("alice"), "w1", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	// There is no cluster to point at yet.
	_, err = sub.Connect(as("alice", "o1"), "w2", nil, nil)
	wantCode(t, err, http.StatusConflict)

	handler, err := sub.Connect(as("bob", "o1"), "w1", nil, nil)
	wantCode(t, err, 0)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := resp.Header().Get("Content-Disposition"); !strings.Contains(got, `filename="railgrid-workspace-w1.kubeconfig"`) {
		t.Errorf("Content-Disposition: %s", got)
	}
	config, err := clientcmd.Load(resp.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	name := "railgrid-workspace-w1"
	if config.CurrentContext != name || config.Clusters[name].Server != "https://kcp.example.com/clusters/cluster-w1" {
		t.Errorf("kubeconfig: %s", resp.Body.String())
	}
	// The hub has no token to hand out.
	if config.AuthInfos[name].Token != kubeconfig.TokenPlaceholder {
		t.Errorf("token: %q", config.AuthInfos[name].Token)
	}
}
