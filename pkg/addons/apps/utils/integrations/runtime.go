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

package integrations

// What the generated application needs to call its approved actions: the
// address, App Studio's RAILGRID_ACTIONS_BASE_URL (its server-side Actions
// SDK posts {action, actionVersion, input} to <base>/<alias>), and a token
// of the project's ServiceAccount at RAILGRID_ACTIONS_TOKEN_FILE. The add-on
// mints the token and hands it to infrastructure's actions-credential verb
// on the development Instance, which keeps it beside the workload; the
// Instance records only until when the token handed over is good.

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

const (
	// CredentialVerb is infrastructure's verb on instances that takes the
	// token into the running application.
	CredentialVerb = "actions-credential"
	// DeliveredAnnotation, on an Instance, is when the token last handed
	// to CredentialVerb expires (RFC 3339): the hand-over's one clock. It is
	// a time, never the token.
	DeliveredAnnotation = "apps.ai.railgrid.ai/actions-token-expires-at"
	// TokenRefreshBefore is how long before it expires a token is minted
	// again: half a token's life, which is what workloadidentity hands out
	// again too. The kubelet takes up to a minute or so to show a new
	// Secret in the pod, well inside it.
	TokenRefreshBefore = workloadidentity.TokenTTL / 2
	// maxCABundleBytes bounds the CA bundle laid on the Instance.
	maxCABundleBytes = 64 << 10
)

// HandOver gives the running application of instance its token, as apps, in
// the workspace config addresses. Neither the token nor what infrastructure
// answers is put into an error.
func HandOver(ctx context.Context, config *rest.Config, instance, token string, expires time.Time) error {
	return verbcall.Call(ctx, config, pullcredential.InstancesGVR, instance, CredentialVerb,
		map[string]any{"token": token, "expiresAt": expires.UTC().Format(time.RFC3339)}, nil)
}

// Clear takes the token away from the running application of instance.
func Clear(ctx context.Context, config *rest.Config, instance string) error {
	return verbcall.Call(ctx, config, pullcredential.InstancesGVR, instance, CredentialVerb, map[string]any{}, nil)
}

// DeliveredUntil is when the token last handed to the Instance expires; false
// when none was handed over, or none is recorded.
func DeliveredUntil(inst *unstructured.Unstructured) (time.Time, bool) {
	raw, ok := inst.GetAnnotations()[DeliveredAnnotation]
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		// Recorded but unreadable: due now, and cleared with the rest.
		return time.Time{}, true
	}
	return at, true
}

// CABundle is the public trust material the application needs to reach kcp
// at the external address: the certificate authority the add-on trusts kcp
// with (config's), which is what makes a private or self-signed kcp
// certificate, the dev one, verifiable from the sandbox. Empty when config
// names none, or when what it names is not a PEM bundle of certificates.
func CABundle(config *rest.Config) (string, error) {
	if config == nil {
		return "", nil
	}
	trust := &rest.Config{TLSClientConfig: rest.TLSClientConfig{CAFile: config.CAFile, CAData: config.CAData}}
	if err := rest.LoadTLSFiles(trust); err != nil {
		return "", fmt.Errorf("reading the CA kcp is trusted with: %w", err)
	}
	bundle := strings.TrimSpace(strings.ReplaceAll(string(trust.CAData), "\r\n", "\n"))
	if bundle == "" {
		return "", nil
	}
	if len(bundle) > maxCABundleBytes {
		return "", fmt.Errorf("the CA kcp is trusted with is over %d bytes", maxCABundleBytes)
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(bundle)) {
		return "", fmt.Errorf("the CA kcp is trusted with holds no PEM certificate")
	}
	return bundle + "\n", nil
}

// ValidateExternalURL is the origin the generated application reaches kcp
// at (RAILGRID_ACTIONS_EXTERNAL_URL): an absolute HTTPS URL with nothing but
// a host and, optionally, a path prefix kcp is served under.
func ValidateExternalURL(raw string) (string, error) {
	origin := strings.TrimRight(strings.TrimSpace(raw), "/")
	if origin == "" {
		return "", nil
	}
	u, err := url.Parse(origin)
	if err != nil || !u.IsAbs() || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("RAILGRID_ACTIONS_EXTERNAL_URL must be an absolute HTTPS URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("RAILGRID_ACTIONS_EXTERNAL_URL must use HTTPS")
	}
	return origin, nil
}

// BaseURL is the project's integration-actions verb at origin: what the
// application posts <base>/<alias> to. Empty when origin is.
func BaseURL(origin, cluster string, p *appsv1alpha1.Project) string {
	if origin == "" || cluster == "" || p == nil || p.Name == "" {
		return ""
	}
	return origin + "/clusters/" + cluster + "/apis/" + appsv1alpha1.GroupName + "/" + appsv1alpha1.Version +
		"/projects/" + url.PathEscape(p.Name) + "/" + ActionsVerb
}

// TokenDue reports whether a token that expires at expires is to be minted
// again at now, and when it next is.
func TokenDue(expires, now time.Time) (bool, time.Duration) {
	if expires.IsZero() {
		return true, 0
	}
	left := expires.Sub(now) - TokenRefreshBefore
	if left <= 0 {
		return true, 0
	}
	return false, left
}
