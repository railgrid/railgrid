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

// Package edges is what an add-on built on the SDK needs to use the edges
// add-on: the names of its API, the Use that reads a workspace's Kubernetes
// clusters and reaches their Kubernetes API, and a client configuration of
// one cluster's Kubernetes API through the edges add-on's k8s verb. It
// imports nothing of the edges add-on itself.
//
// An add-on that uses it:
//
//	addon.Addon{..., Uses: []addon.Use{edges.UseKubernetesClusters()}}
//
// then, in a reconciler or a verb, with the workspace's client
// configuration (the cluster's GetConfig, or Call.Config):
//
//	list, _ := dynamic.NewForConfig(workspace).Resource(edges.KubernetesClusters).List(ctx, metav1.ListOptions{})
//	cfg, _ := edges.KubernetesConfig(workspace, list.Items[0].GetName())
//	nodes, _ := kubernetes.NewForConfigOrDie(cfg).CoreV1().Nodes().List(ctx, metav1.ListOptions{})
package edges

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

const (
	// Addon is the edges add-on's name, a core add-on's.
	Addon = "edges"
	// Group and Version are its API.
	Group   = "edges.railgrid.ai"
	Version = "v1alpha1"
	// K8sVerb is the verb on a KubernetesCluster that proxies its Kubernetes
	// API: what follows it in the path is the Kubernetes API path.
	K8sVerb = "k8s"
)

// The edges add-on's kinds.
var (
	KubernetesClusters = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "kubernetesclusters"}
	LinuxServers       = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "linuxservers"}
	MacOSServers       = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "macosservers"}
	WindowsServers     = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "windowsservers"}
)

// UseKubernetesClusters is the Use that reads the workspace's Kubernetes
// clusters and reads through their k8s verb: GET, which is what kcp names
// get. An add-on that also writes through it (a kubectl apply, an exec)
// adds the verbs it needs to the k8s resource: create for a POST, update,
// patch and delete.
func UseKubernetesClusters() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: KubernetesClusters.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: KubernetesClusters.Resource + "/" + K8sVerb, Verbs: []string{"get"}},
		},
	}
}

// KubernetesConfig is a client configuration of the Kubernetes API of the
// workspace's KubernetesCluster name: workspace's, with its host the k8s
// verb on that cluster. workspace is the add-on's client configuration of
// the workspace (Call.Config, a reconciler's cluster GetConfig): the add-on's
// export virtual workspace, addressed at the workspace. A client built on it
// reaches whatever the edge's agent serves, as the agent's identity there,
// which the edges add-on lets the add-on use because the workspace bound the
// add-on next to edges. An edge with no agent connected answers 502.
//
// The answer is passed through as the edge cluster gave it, JSON asked for:
// a list, a get and a watch work as they do against the cluster, for as long
// as the caller keeps them open.
func KubernetesConfig(workspace *rest.Config, name string) (*rest.Config, error) {
	if workspace == nil {
		return nil, fmt.Errorf("no client configuration of the workspace")
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) > 0 {
		return nil, fmt.Errorf("KubernetesCluster %q: %s", name, strings.Join(problems, "; "))
	}
	cfg := rest.CopyConfig(workspace)
	cfg.Host = strings.TrimSuffix(workspace.Host, "/") + "/apis/" + Group + "/" + Version + "/" + KubernetesClusters.Resource + "/" + name + "/" + K8sVerb
	cfg.APIPath = ""
	cfg.GroupVersion = nil
	cfg.NegotiatedSerializer = nil
	cfg.ContentType = "application/json"
	cfg.AcceptContentTypes = "application/json"
	return cfg, nil
}
