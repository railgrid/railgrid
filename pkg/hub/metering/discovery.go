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

package metering

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
)

const (
	// endpointsConfigMap and adminTokenSecret are what metering's own init
	// publishes in the default namespace of its workspace: where the
	// deployment is, and the operator token its /billing/ routes ask for.
	endpointsConfigMap = "metering-endpoints"
	adminTokenSecret   = "metering-admin"

	// discoveryTTL is how long one reading of the two is good for. They change
	// when metering is installed, moved or its token rotated.
	discoveryTTL = 15 * time.Second

	// WebhookPathPrefix is the one path of the hub's that is not a virtual
	// workspace: the payment provider's webhook, relayed to metering.
	WebhookPathPrefix = "/services/billing"
	// WebhookPath is where the payment provider delivers.
	WebhookPath = WebhookPathPrefix + "/webhook"
)

var (
	gvrConfigMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	gvrSecrets    = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// Endpoints is what the hub learned about the metering deployment.
type Endpoints struct {
	// PortalURL is where the deployment's HTTP API is, /billing/ included.
	PortalURL string
	token     string
}

// Installed answers where metering is; Discovery implements it and tests
// substitute a constant.
type Installed interface {
	// Current returns the deployment's endpoints, and false when metering is
	// not installed.
	Current(ctx context.Context) (Endpoints, bool)
}

// Discovery reads what metering published about itself in its workspace.
type Discovery struct {
	store dynamic.Interface

	mu      sync.Mutex
	current *Endpoints
	known   bool
	until   time.Time
}

// NewDiscovery returns a Discovery over a client for metering's workspace.
func NewDiscovery(store dynamic.Interface) *Discovery {
	return &Discovery{store: store}
}

// Current implements Installed. Only a definite answer moves the state: the
// ConfigMap present, or kcp saying it is not there. Any other failure keeps
// the last answer, so one failed read does not turn billing off.
func (d *Discovery) Current(ctx context.Context) (Endpoints, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.known || time.Now().After(d.until) {
		d.refresh(ctx)
	}
	if d.current == nil {
		return Endpoints{}, false
	}
	return *d.current, true
}

func (d *Discovery) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cm, err := d.store.Resource(gvrConfigMaps).Namespace(metav1.NamespaceDefault).Get(ctx, endpointsConfigMap, metav1.GetOptions{})
	switch {
	case err == nil:
	case apierrors.IsNotFound(err), apierrors.IsForbidden(err), meta.IsNoMatchError(err):
		// No such object, or no such workspace: kcp answers for a workspace
		// that does not exist with either.
		d.current, d.known, d.until = nil, true, time.Now().Add(discoveryTTL)
		return
	default:
		klog.FromContext(ctx).V(2).Info("Metering's endpoints are not readable; keeping the last answer", "error", err.Error())
		return
	}
	portalURL, _, _ := unstructured.NestedString(cm.Object, "data", "portalURL")
	e := &Endpoints{PortalURL: strings.TrimRight(portalURL, "/")}
	if e.PortalURL == "" {
		d.current, d.known, d.until = nil, true, time.Now().Add(discoveryTTL)
		return
	}
	if s, err := d.store.Resource(gvrSecrets).Namespace(metav1.NamespaceDefault).Get(ctx, adminTokenSecret, metav1.GetOptions{}); err == nil {
		encoded, _, _ := unstructured.NestedString(s.Object, "data", "token")
		if raw, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			e.token = strings.TrimSpace(string(raw))
		}
	}
	d.current, d.known, d.until = e, true, time.Now().Add(discoveryTTL)
}

// WithWebhook serves WebhookPath in front of next: the payment provider's
// deliveries, which carry no credential of the platform's and so cannot pass
// the virtual workspaces' authentication. Anything else under
// WebhookPathPrefix is not found.
func WithWebhook(billing *Billing, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != WebhookPathPrefix && !strings.HasPrefix(p, WebhookPathPrefix+"/") {
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case p != WebhookPath || r.URL.RawPath != "":
			http.NotFound(w, r)
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		default:
			billing.ForwardWebhook(w, r)
		}
	})
}
