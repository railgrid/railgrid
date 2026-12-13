//go:build e2e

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

// Package operator runs railgrid-operator end to end on a Kubernetes
// cluster: a Platform with embedded kcp, the managed Dex and the managed
// Postgres behind a Gateway, an add-on, a sign-in through the public URL, an
// operator restart, and what deleting it all leaves behind. Run it with
// `make e2e-operator`: that brings a kind cluster, the Gateway, the images
// and the operator's chart through hack/dev/operator-e2e.sh, and then runs
// this package with the environment `operator-e2e.sh env` prints.
//
// The suite does not install the operator. It finds one through that
// environment, creates everything else in a namespace of its own and deletes
// the namespace when it passes. A failed run keeps it, and writes the pods'
// logs to $ARTIFACTS (or a temporary directory) for a look.
//
// Everything a tenant does goes through the public URL, the way a browser
// or the CLI would: the Gateway, then kcp. The hosting cluster is read with
// the kubeconfig of the environment, as the administrator would.
package operator

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridclientset "github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	extensionsclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/extensions/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
)

// The environment hack/dev/operator-e2e.sh prints with `env`.
const (
	// kubeconfigEnv is the hosting cluster's kubeconfig.
	kubeconfigEnv = "OPERATOR_E2E_KUBECONFIG"
	// urlEnv is the console's public URL the Gateway serves, the Platform's
	// externalURL; apiURLEnv is kcp's, the Platform's apiURL.
	urlEnv    = "OPERATOR_E2E_URL"
	apiURLEnv = "OPERATOR_E2E_API_URL"
	// caEnv is the PEM file of the CA that signed the Gateway's certificate.
	caEnv = "OPERATOR_E2E_CA"
	// versionEnv is the tag the images were loaded under, the Platform's version.
	versionEnv = "OPERATOR_E2E_VERSION"
	// gatewayEnv is the Gateway, as namespace/name.
	gatewayEnv = "OPERATOR_E2E_GATEWAY"
	// operatorEnv is the operator's Deployment, as namespace/name.
	operatorEnv = "OPERATOR_E2E_OPERATOR"
	// namespaceEnv is the namespace the suite works in (railgrid-e2e).
	namespaceEnv = "OPERATOR_E2E_NAMESPACE"

	defaultNamespace = "railgrid-e2e"
	platformName     = "railgrid"
	gatewayCASecret  = "gateway-ca"
	caKey            = "ca.crt"

	// platformTimeout is how long a Platform may take to become Ready: the
	// managed Postgres, Dex, and kcp with the hub, which waits for the
	// issuer through the Gateway.
	platformTimeout = 15 * time.Minute
	// addonTimeout is how long an add-on may take: a database Job, an init
	// Job against kcp, a hub restart and its server's rollout.
	addonTimeout = 15 * time.Minute
	// eventually is for everything else asynchronous: garbage collection,
	// a hub restart, kcp applying a binding.
	eventually = 5 * time.Minute
	poll       = 2 * time.Second
)

var env struct {
	url       string
	apiURL    string
	caPEM     []byte
	version   string
	gateway   types.NamespacedName
	operator  types.NamespacedName
	namespace string
}

var (
	// c is the hosting cluster, with the operator's kinds.
	c client.Client
	// kube is the hosting cluster's core API.
	kube kubernetes.Interface
	// dyn is the hosting cluster for kinds this package has no types for:
	// the Gateway API's.
	dyn dynamic.Interface

	httpRoutesGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	workspacesGVR = tenancyv1alpha1.SchemeGroupVersion.WithResource("workspaces")
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if err := setup(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e-operator: %v\n"+
			"Run `make e2e-operator`, or `eval \"$(hack/dev/operator-e2e.sh env)\"` for a cluster operator-e2e.sh made.\n", err)
		return 1
	}
	ctx := context.Background()
	if err := removeNamespace(ctx, "an earlier run's"); err != nil {
		fmt.Fprintln(os.Stderr, "e2e-operator:", err)
		return 1
	}

	code := m.Run()
	if code != 0 {
		fmt.Fprintf(os.Stderr, "\ne2e-operator: the operator's objects in namespace %s:\n%s", env.namespace, state(ctx))
		dir := dumpLogs(ctx)
		fmt.Fprintf(os.Stderr, "e2e-operator: namespace %s is kept for a look; the pods' logs are in %s. `make e2e-operator-down` deletes the cluster.\n", env.namespace, dir)
		return code
	}
	if err := removeNamespace(ctx, "the run's"); err != nil {
		fmt.Fprintln(os.Stderr, "e2e-operator:", err)
		return 1
	}
	return 0
}

// setup reads the environment and builds the clients of the hosting
// cluster, and checks that the operator runs there.
func setup() error {
	kubeconfig := os.Getenv(kubeconfigEnv)
	if kubeconfig == "" {
		return fmt.Errorf("%s is not set", kubeconfigEnv)
	}
	var err error
	for name, into := range map[string]*string{urlEnv: &env.url, apiURLEnv: &env.apiURL, versionEnv: &env.version} {
		if *into = os.Getenv(name); *into == "" {
			return fmt.Errorf("%s is not set", name)
		}
	}
	if env.caPEM, err = os.ReadFile(os.Getenv(caEnv)); err != nil {
		return fmt.Errorf("%s: %w", caEnv, err)
	}
	if env.gateway, err = namespacedName(gatewayEnv); err != nil {
		return err
	}
	if env.operator, err = namespacedName(operatorEnv); err != nil {
		return err
	}
	if env.namespace = os.Getenv(namespaceEnv); env.namespace == "" {
		env.namespace = defaultNamespace
	}

	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return fmt.Errorf("loading %s: %w", kubeconfigEnv, err)
	}
	// A request that hangs is reported by the wait it is part of, not by
	// the suite's deadline.
	config.Timeout = time.Minute
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	if c, err = client.New(config, client.Options{Scheme: scheme}); err != nil {
		return err
	}
	if kube, err = kubernetes.NewForConfig(config); err != nil {
		return err
	}
	if dyn, err = dynamic.NewForConfig(config); err != nil {
		return err
	}

	var operator appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey(env.operator), &operator); err != nil {
		return fmt.Errorf("the operator's Deployment %s: %w (is the chart installed?)", env.operator, err)
	}
	if !rolledOut(&operator) {
		return fmt.Errorf("the operator's Deployment %s is not rolled out: %d of %d replicas ready", env.operator, operator.Status.ReadyReplicas, *operator.Spec.Replicas)
	}
	return nil
}

func namespacedName(name string) (types.NamespacedName, error) {
	namespace, object, ok := strings.Cut(os.Getenv(name), "/")
	if !ok || namespace == "" || object == "" {
		return types.NamespacedName{}, fmt.Errorf("%s is %q, want namespace/name", name, os.Getenv(name))
	}
	return types.NamespacedName{Namespace: namespace, Name: object}, nil
}

// removeNamespace deletes the suite's namespace with everything in it, the
// add-ons first and then the Platform, as the operator asks: a Platform waits
// for its add-ons, which need its kcp to unpublish themselves. What does not
// go within a few minutes is released from its finalizer: a run that broke
// kcp must not block the next.
func removeNamespace(ctx context.Context, whose string) error {
	var ns corev1.Namespace
	err := c.Get(ctx, client.ObjectKey{Name: env.namespace}, &ns)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "e2e-operator: deleting %s namespace %s\n", whose, env.namespace)
	kinds := []struct {
		object client.Object
		list   client.ObjectList
	}{
		{&operatorv1alpha1.PlatformAddon{}, &operatorv1alpha1.PlatformAddonList{}},
		{&operatorv1alpha1.Platform{}, &operatorv1alpha1.PlatformList{}},
	}
	for _, kind := range kinds {
		if err := c.DeleteAllOf(ctx, kind.object, client.InNamespace(env.namespace)); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		gone := func(ctx context.Context) (bool, error) {
			if err := c.List(ctx, kind.list, client.InNamespace(env.namespace)); err != nil {
				return false, err
			}
			items, err := meta.ExtractList(kind.list)
			return len(items) == 0, err
		}
		if err := until(ctx, eventually, gone); err == nil {
			continue
		}
		fmt.Fprintf(os.Stderr, "e2e-operator: releasing what did not go from its finalizer:\n%s", state(ctx))
		items, _ := meta.ExtractList(kind.list)
		for _, item := range items {
			if obj, ok := item.(client.Object); ok {
				_ = c.Patch(ctx, obj, client.RawPatch(types.JSONPatchType, []byte(`[{"op":"remove","path":"/metadata/finalizers"}]`)))
			}
		}
		if err := until(ctx, time.Minute, gone); err != nil {
			return fmt.Errorf("%T in namespace %s did not go: %w", kind.object, env.namespace, err)
		}
	}
	if err := c.Delete(ctx, &ns); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return until(ctx, eventually, func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, client.ObjectKey{Name: env.namespace}, &ns)
		return apierrors.IsNotFound(err), nil
	})
}

// until polls done until it reports true, or timeout has passed. The
// context done gets ends with the timeout, so a request that hangs ends
// the wait rather than outliving it.
func until(ctx context.Context, timeout time.Duration, done func(ctx context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		ok, err := done(ctx)
		if ok {
			return nil
		}
		if err != nil {
			last = err
		}
		select {
		case <-ctx.Done():
			if last != nil {
				return fmt.Errorf("not after %s (last error: %w)", timeout, last)
			}
			return fmt.Errorf("not after %s", timeout)
		case <-time.After(poll):
		}
	}
}

// wait is until for a test. A timeout fails it with the conditions of the
// Platform and its add-ons, where the operator says what it waits on.
func wait(t *testing.T, what string, timeout time.Duration, done func(ctx context.Context) (bool, error)) {
	t.Helper()
	if err := until(t.Context(), timeout, done); err != nil {
		t.Fatalf("%s: %v\n%s", what, err, state(t.Context()))
	}
}

// state is the conditions of the operator's objects in the namespace.
func state(ctx context.Context) string {
	var b strings.Builder
	var platforms operatorv1alpha1.PlatformList
	if err := c.List(ctx, &platforms, client.InNamespace(env.namespace)); err != nil {
		fmt.Fprintf(&b, "listing Platforms: %v\n", err)
	} else {
		for i := range platforms.Items {
			p := &platforms.Items[i]
			fmt.Fprintf(&b, "Platform %s (generation %d, observed %d, deletion %v):\n%s", p.Name, p.Generation, p.Status.ObservedGeneration, p.DeletionTimestamp != nil, conditions(p.Status.Conditions))
		}
	}
	var addons operatorv1alpha1.PlatformAddonList
	if err := c.List(ctx, &addons, client.InNamespace(env.namespace)); err != nil {
		fmt.Fprintf(&b, "listing PlatformAddons: %v\n", err)
	} else {
		for i := range addons.Items {
			a := &addons.Items[i]
			fmt.Fprintf(&b, "PlatformAddon %s (generation %d, observed %d, deletion %v):\n%s", a.Name, a.Generation, a.Status.ObservedGeneration, a.DeletionTimestamp != nil, conditions(a.Status.Conditions))
		}
	}
	return b.String()
}

func conditions(conds []metav1.Condition) string {
	var b strings.Builder
	for _, cond := range conds {
		fmt.Fprintf(&b, "  %s=%s %s: %s\n", cond.Type, cond.Status, cond.Reason, cond.Message)
	}
	return b.String()
}

// ready reports whether an object of the operator's is Ready for its current
// spec: the status observed the generation, and Ready is True for it.
func ready(generation, observed int64, conds []metav1.Condition) bool {
	cond := meta.FindStatusCondition(conds, operatorv1alpha1.ConditionReady)
	return observed == generation && cond != nil && cond.Status == metav1.ConditionTrue && cond.ObservedGeneration == generation
}

// rolledOut reports whether a Deployment runs its current spec with every
// replica ready.
func rolledOut(d *appsv1.Deployment) bool {
	replicas := int32(1)
	if d.Spec.Replicas != nil {
		replicas = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation &&
		d.Status.UpdatedReplicas == replicas &&
		d.Status.ReadyReplicas == replicas &&
		d.Status.UnavailableReplicas == 0
}

// dumpLogs writes the operator's log and the logs of every pod of the
// namespace to $ARTIFACTS, or a temporary directory, and returns it.
func dumpLogs(ctx context.Context) string {
	dir := os.Getenv("ARTIFACTS")
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "railgrid-e2e-operator-"); err != nil {
			return "nowhere: " + err.Error()
		}
	}
	write := func(namespace, selector, prefix string) {
		pods, err := kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			fmt.Fprintf(os.Stderr, "e2e-operator: listing pods in %s: %v\n", namespace, err)
			return
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			for _, container := range pod.Spec.Containers {
				log, err := kube.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container.Name}).DoRaw(ctx)
				if err != nil {
					log = []byte(err.Error())
				}
				name := filepath.Join(dir, prefix+pod.Name+"-"+container.Name+".log")
				if err := os.WriteFile(name, log, 0o600); err != nil {
					fmt.Fprintf(os.Stderr, "e2e-operator: %v\n", err)
				}
			}
		}
	}
	var operator appsv1.Deployment
	if err := c.Get(ctx, client.ObjectKey(env.operator), &operator); err == nil && operator.Spec.Selector != nil {
		write(env.operator.Namespace, metav1.FormatLabelSelector(operator.Spec.Selector), "operator-")
	}
	write(env.namespace, "", "")
	return dir
}

// --- the public URL --------------------------------------------------------

// httpClient trusts the Gateway's CA. Without follow, a redirect is returned
// rather than followed.
func httpClient(jar http.CookieJar, follow bool) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(env.caPEM)
	hc := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		Jar:       jar,
		Timeout:   30 * time.Second,
	}
	if !follow {
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return hc
}

// get fetches a URL through the Gateway, as the bearer of token when one is
// given, and returns the status and the body.
func get(ctx context.Context, url, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpClient(nil, true).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

// callback is where the hub sends a sign-in started for a CLI on port 1. It is
// not followed: the hub's answer is in its query.
const callback = "http://127.0.0.1:1/callback"

// signIn signs in as a Dex user the way a browser does: the hub's authorize
// endpoint, Dex's login form, and the redirects back to the hub's callback,
// which answers with an ID token for the hub. A first sign-in creates the
// User and their organization.
func signIn(ctx context.Context, email, password string) (string, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", err
	}
	verifier := make([]byte, 32)
	if _, err := rand.Read(verifier); err != nil {
		return "", err
	}
	start := env.apiURL + "/services/authentication/oidc/authorize?p=1&s=e2e&v=" + hex.EncodeToString(verifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, start, nil)
	if err != nil {
		return "", err
	}
	// The hub redirects to Dex, which lands on its login form.
	resp, err := httpClient(jar, true).Do(req)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the login form at %s answered %d", resp.Request.URL, resp.StatusCode)
	}

	// Posting the form leads, over a few redirects, to the callback. The
	// redirects are taken one by one: the last is not to be followed.
	noFollow := httpClient(jar, false)
	form := url.Values{"login": {email}, "password": {password}}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, resp.Request.URL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = noFollow.Do(req)
	if err != nil {
		return "", err
	}
	next, err := redirect(resp)
	if err != nil {
		return "", fmt.Errorf("signing in as %s (wrong password?): %w", email, err)
	}
	for hop := 0; !strings.HasPrefix(next, callback); hop++ {
		if hop == 6 {
			return "", fmt.Errorf("the login did not come back to %s after %d redirects: %s", callback, hop, next)
		}
		if req, err = http.NewRequestWithContext(ctx, http.MethodGet, next, nil); err != nil {
			return "", err
		}
		if resp, err = noFollow.Do(req); err != nil {
			return "", err
		}
		if next, err = redirect(resp); err != nil {
			return "", err
		}
	}

	answer, err := url.Parse(next)
	if err != nil {
		return "", err
	}
	data, err := base64.URLEncoding.DecodeString(answer.Query().Get("response"))
	if err != nil {
		return "", fmt.Errorf("decoding the login's answer: %w", err)
	}
	var login tenancyv1alpha1.LoginResponse
	if err := json.Unmarshal(data, &login); err != nil {
		return "", fmt.Errorf("reading the login's answer: %w", err)
	}
	if login.IDToken == "" {
		return "", fmt.Errorf("the login answered without an ID token: %s", data)
	}
	return login.IDToken, nil
}

// redirect is where a response redirects to, resolved against its request.
func redirect(resp *http.Response) (string, error) {
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	location := resp.Header.Get("Location")
	if resp.StatusCode/100 != 3 || location == "" {
		return "", fmt.Errorf("%s answered %d instead of a redirect: %.300s", resp.Request.URL, resp.StatusCode, body)
	}
	next, err := resp.Request.URL.Parse(location)
	if err != nil {
		return "", err
	}
	return next.String(), nil
}

// --- a tenant --------------------------------------------------------------

// user is a signed-in user of the platform.
type user struct {
	token string
}

// config reaches kcp through the Gateway at path, as the user.
func (u user) config(path string) *rest.Config {
	return &rest.Config{
		Host:            env.apiURL + path,
		BearerToken:     u.token,
		TLSClientConfig: rest.TLSClientConfig{CAData: env.caPEM},
		Timeout:         2 * time.Minute,
	}
}

// tenancy is the tenancy API: "" for organizations, "<organization>" for its
// workspaces.
func (u user) tenancy(t *testing.T, scope string) tenancyclient.TenantsV1alpha1Interface {
	t.Helper()
	path := "/services/tenancy"
	if scope != "" {
		path += "/clusters/" + scope
	}
	cs, err := railgridclientset.NewForConfig(u.config(path))
	if err != nil {
		t.Fatal(err)
	}
	return cs.TenantsV1alpha1()
}

// workspaces is the workspaces of one organization. Workspace is served only
// by the virtual workspace and has no generated client.
func (u user) workspaces(t *testing.T, org string) dynamic.ResourceInterface {
	t.Helper()
	d, err := dynamic.NewForConfig(u.config("/services/tenancy/clusters/" + org))
	if err != nil {
		t.Fatal(err)
	}
	return d.Resource(workspacesGVR)
}

// extensions is the extensions API of one workspace, "<organization>:<workspace>":
// its catalog and bindings.
func (u user) extensions(t *testing.T, scope string) (extensionsclient.ExtensionsV1alpha1Interface, dynamic.ResourceInterface) {
	t.Helper()
	config := u.config("/services/extensions/clusters/" + scope)
	cs, err := railgridclientset.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	d, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	return cs.ExtensionsV1alpha1(), d.Resource(schema.GroupVersionResource{Group: "extensions.railgrid.ai", Version: "v1alpha1", Resource: "addonbindings"})
}

// teamWorkspace is the user's organization and its first workspace, with
// that workspace's kcp cluster. A first sign-in provisions them in the
// background.
func teamWorkspace(t *testing.T, u user) (org, workspace, cluster string) {
	t.Helper()
	wait(t, "the user's organization", eventually, func(ctx context.Context) (bool, error) {
		list, err := u.tenancy(t, "").Organizations().List(ctx, metav1.ListOptions{})
		if err != nil || len(list.Items) == 0 {
			return false, err
		}
		o := &list.Items[0]
		if o.Annotations[tenancyv1alpha1.InitialWorkspacePendingAnnotation] == "true" || o.Status.DefaultWorkspace == "" {
			return false, nil
		}
		org, workspace = o.Name, o.Status.DefaultWorkspace
		return true, nil
	})
	wait(t, "workspace "+workspace+" of organization "+org+" becoming ready", eventually, func(ctx context.Context) (bool, error) {
		obj, err := u.workspaces(t, org).Get(ctx, workspace, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		var ws tenancyv1alpha1.Workspace
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ws); err != nil {
			return false, err
		}
		cluster = ws.Status.ClusterName
		return ws.Status.Phase == tenancyv1alpha1.WorkspacePhaseReady && cluster != "", nil
	})
	return org, workspace, cluster
}

// object is an unstructured object with a name.
func object(apiVersion, kind, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
	}}
}
