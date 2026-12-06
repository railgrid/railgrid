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
	MacOSServerResource       = "macosservers"
)

// GVRs of the connectable kinds: the ones an agent holds a tunnel open for.
var (
	KubernetesClusterGVR = SchemeGroupVersion.WithResource(KubernetesClusterResource)
	LinuxServerGVR       = SchemeGroupVersion.WithResource(LinuxServerResource)
	MacOSServerGVR       = SchemeGroupVersion.WithResource(MacOSServerResource)
)

// GetConnectionStatus makes KubernetesCluster a Connectable.
func (c *KubernetesCluster) GetConnectionStatus() *ConnectionStatus {
	return &c.Status.ConnectionStatus
}

// GetConnectionStatus makes LinuxServer a Connectable.
func (s *LinuxServer) GetConnectionStatus() *ConnectionStatus {
	return &s.Status.ConnectionStatus
}

// GetConnectionStatus makes MacOSServer a Connectable.
func (s *MacOSServer) GetConnectionStatus() *ConnectionStatus {
	return &s.Status.ConnectionStatus
}

// Server is a machine an agent connects, a LinuxServer or a MacOSServer:
// reached over SSH, offering coding harnesses. The two kinds have the same
// spec and status, field for field, and ServerSpec and ServerStatus give
// either as a LinuxServer's, so that everything about a server is handled
// with one code path. Should the two drift apart, MacOSServer's methods stop
// compiling.
//
// +k8s:deepcopy-gen=false
type Server interface {
	Connectable
	// ServerSpec is the object's spec; a change to it changes the object.
	ServerSpec() *LinuxServerSpec
	// ServerStatus is the object's status; a change to it changes the
	// object.
	ServerStatus() *LinuxServerStatus
}

// ServerSpec makes LinuxServer a Server.
func (s *LinuxServer) ServerSpec() *LinuxServerSpec { return &s.Spec }

// ServerStatus makes LinuxServer a Server.
func (s *LinuxServer) ServerStatus() *LinuxServerStatus { return &s.Status }

// ServerSpec makes MacOSServer a Server.
func (s *MacOSServer) ServerSpec() *LinuxServerSpec { return (*LinuxServerSpec)(&s.Spec) }

// ServerStatus makes MacOSServer a Server.
func (s *MacOSServer) ServerStatus() *LinuxServerStatus { return (*LinuxServerStatus)(&s.Status) }

// NewServer is an empty object of the server kind with the given resource,
// or false for a resource that is no server.
func NewServer(resource string) (Server, bool) {
	switch resource {
	case LinuxServerResource:
		return &LinuxServer{}, true
	case MacOSServerResource:
		return &MacOSServer{}, true
	}
	return nil, false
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
	{GVR: MacOSServerGVR, Kind: "MacOSServer", New: func() Connectable { return &MacOSServer{} }},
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
