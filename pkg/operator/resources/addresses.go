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

package resources

import (
	"fmt"
	"net/url"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

const (
	// HubPort is the hub's virtual workspace listener, on its pods and its
	// Service: the backend kcp forwards the hub's /services paths to.
	HubPort int32 = 9443

	// HubWebPort is the hub's public listener, on its pods and its Service:
	// the console and everything a caller reaches before kcp knows them.
	// spec.externalURL routes to it. HubWebPortName is its name on both,
	// which a BackendTLSPolicy singles the port out by.
	HubWebPort     int32 = 8443
	HubWebPortName       = "web"

	// EmbeddedKCPPort is the port of the hub's pods and Service an embedded
	// kcp serves on, and EmbeddedKCPPortName its name on both.
	EmbeddedKCPPort     int32 = 6443
	EmbeddedKCPPortName       = "kcp"
)

// ServiceHost is the name pods reach a Service of the Platform's namespace
// by. It is one of ServiceDNSNames, so a certificate issued for those covers
// it.
func ServiceHost(platform *operatorv1alpha1.Platform, service string) string {
	return service + "." + platform.Namespace + ".svc"
}

// HubBackendURL is where a kcp that is not the hub's own process reaches the
// hub: the backend of every proxy mapping the kcp sub-reconciler renders,
// and the hub's --backend-url. It is the hub's Service, or
// spec.kcp.external.hubURL for an external kcp that cannot resolve that.
// The hub's serving certificate is issued for the host of either.
func HubBackendURL(platform *operatorv1alpha1.Platform) string {
	if external := platform.Spec.KCP.External; external != nil && external.HubURL != "" {
		return external.HubURL
	}
	return fmt.Sprintf("https://%s:%d", ServiceHost(platform, HubServiceName(platform)), HubPort)
}

// HubBackendHost is the host of spec.kcp.external.hubURL, without its port:
// the one name of HubBackendURL the hub's Service does not already have.
// Empty when the spec names none.
func HubBackendHost(platform *operatorv1alpha1.Platform) string {
	external := platform.Spec.KCP.External
	if external == nil || external.HubURL == "" {
		return ""
	}
	u, err := url.Parse(external.HubURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// EmbeddedKCPURL is where pods reach the kcp the hub runs in-process: the
// hub's Service, on kcp's port. It is status.kcp.internalURL with embedded
// kcp, the server of the admin kubeconfig the hub publishes, and a name of
// kcp's serving certificate.
func EmbeddedKCPURL(platform *operatorv1alpha1.Platform) string {
	return fmt.Sprintf("https://%s:%d", ServiceHost(platform, HubServiceName(platform)), EmbeddedKCPPort)
}

// Metering's three servers listen on the ports contrib-metering's image
// exposes; their Services use the same numbers.
const (
	// MeteringControllerPort is the controller's HTTP port: /healthz,
	// /readyz, the operator API under /api/ and the portal.
	MeteringControllerPort int32 = 8094
	// MeteringWebhookPort is the enforcement webhook's TLS port.
	MeteringWebhookPort int32 = 9443
	// MeteringAuditPort is the audit sink's port, plain HTTP in-cluster.
	MeteringAuditPort int32 = 9444
)

// MeteringControllerURL is where the hub and the operator reach metering's
// controller: what init publishes as the portal URL.
func MeteringControllerURL(platform *operatorv1alpha1.Platform) string {
	return fmt.Sprintf("http://%s:%d", ServiceHost(platform, MeteringControllerName(platform)), MeteringControllerPort)
}

// MeteringWebhookURL is the enforcement webhook's address: what every kcp
// shard's global validating webhook calls, and what init publishes.
func MeteringWebhookURL(platform *operatorv1alpha1.Platform) string {
	return fmt.Sprintf("https://%s:%d/validate", ServiceHost(platform, MeteringWebhookName(platform)), MeteringWebhookPort)
}

// MeteringAuditURL is the audit sink's address: every kcp shard's audit
// webhook backend, and what init publishes.
func MeteringAuditURL(platform *operatorv1alpha1.Platform) string {
	return fmt.Sprintf("http://%s:%d/audit", ServiceHost(platform, MeteringAuditName(platform)), MeteringAuditPort)
}
