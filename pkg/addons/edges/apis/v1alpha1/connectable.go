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

package v1alpha1

import "k8s.io/apimachinery/pkg/runtime/schema"

// Resource / URL path segments for the group's kinds.
const (
	KubernetesClusterResource = "kubernetesclusters"
	LinuxServerResource       = "linuxservers"
)

// GVRs of the connectable kinds: the ones an agent holds a tunnel open for.
var (
	KubernetesClusterGVR = SchemeGroupVersion.WithResource(KubernetesClusterResource)
	LinuxServerGVR       = SchemeGroupVersion.WithResource(LinuxServerResource)
)

// GetConnectionStatus makes KubernetesCluster a Connectable.
func (c *KubernetesCluster) GetConnectionStatus() *ConnectionStatus {
	return &c.Status.ConnectionStatus
}

// GetConnectionStatus makes LinuxServer a Connectable.
func (s *LinuxServer) GetConnectionStatus() *ConnectionStatus {
	return &s.Status.ConnectionStatus
}

// ConnectableKind is one kind an agent holds a tunnel open for.
//
// +k8s:deepcopy-gen=false
// +kubebuilder:object:generate=false
type ConnectableKind struct {
	GVR  schema.GroupVersionResource
	Kind string
	// New builds an empty object of the kind.
	New func() Connectable
}

// Connectables are the connectable kinds. Everything that handles "an edge"
// handles each of these with one code path.
var Connectables = []ConnectableKind{
	{GVR: KubernetesClusterGVR, Kind: "KubernetesCluster", New: func() Connectable { return &KubernetesCluster{} }},
	{GVR: LinuxServerGVR, Kind: "LinuxServer", New: func() Connectable { return &LinuxServer{} }},
}

// ConnectableFor is the connectable kind with the given resource.
func ConnectableFor(resource string) (ConnectableKind, bool) {
	for _, kind := range Connectables {
		if kind.GVR.Resource == resource {
			return kind, true
		}
	}
	return ConnectableKind{}, false
}
