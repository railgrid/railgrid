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

package edges

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// A Kubernetes client on KubernetesConfig asks the edge cluster's API below
// the k8s verb of the cluster, in the workspace the configuration addresses,
// as the add-on, for JSON.
func TestKubernetesConfig(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Accept"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"NodeList","apiVersion":"v1","items":[{"metadata":{"name":"node-1"},"status":{"capacity":{"cpu":"4","memory":"8Gi"}}}]}`))
	}))
	t.Cleanup(server.Close)

	workspace := &rest.Config{Host: server.URL + "/services/apiexport/root:addons:stats/stats.example.dev/clusters/abc123", BearerToken: "add-on"}
	cfg, err := KubernetesConfig(workspace, "kind")
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := client.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cpu := nodes.Items[0].Status.Capacity.Cpu().String(); cpu != "4" {
		t.Fatalf("cpu = %s", cpu)
	}
	want := "/services/apiexport/root:addons:stats/stats.example.dev/clusters/abc123/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/kind/k8s/api/v1/nodes Bearer add-on application/json"
	if len(paths) != 1 || paths[0] != want {
		t.Fatalf("requests = %q, want %q", paths, want)
	}
	if workspace.Host != server.URL+"/services/apiexport/root:addons:stats/stats.example.dev/clusters/abc123" {
		t.Fatal("the workspace's configuration was changed")
	}

	for _, name := range []string{"", "Kind", "a/b", "../x"} {
		if _, err := KubernetesConfig(workspace, name); err == nil {
			t.Errorf("the cluster name %q was taken", name)
		}
	}
}

// The Use reads the clusters and gets through their k8s verb.
func TestUseKubernetesClusters(t *testing.T) {
	use := UseKubernetesClusters()
	if use.Addon != "edges" || use.Group != Group || len(use.Resources) != 2 || use.Resources[1].Resource != "kubernetesclusters/k8s" {
		t.Fatalf("use = %+v", use)
	}
}
