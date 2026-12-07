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

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

// TestQuickstartAddonHubIdentity is an organization's add-on whose server is
// run with nothing but what the hub hands it: the request names the team
// workspace the server runs in, the hub writes the kubeconfig of the
// server's identity there, and the quickstart binary runs with that
// kubeconfig. No author runs init, and no author's credential reaches the
// server. Deleting the request takes the kubeconfig with it.
func TestQuickstartAddonHubIdentity(t *testing.T) {
	binary := os.Getenv(quickstartBinaryEnv)
	if binary == "" {
		binary = defaultQuickstartBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no quickstart binary (%v). Run `make e2e`, or build it and set %s.", err, quickstartBinaryEnv)
	}

	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Hub-run greeters")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team

	// Somebody who does not administer the workspace cannot have it.
	if _, err := bob.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Greetings", Server: &extensionsv1alpha1.RequestServer{Workspace: team}},
	}, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a stranger naming the workspace for a server: got %v, want Forbidden", err)
	}

	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Greetings", Server: &extensionsv1alpha1.RequestServer{Workspace: team}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on with a server: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	if request.Status.Server == nil || request.Status.Server.SecretName != extensionsv1alpha1.ServerKubeconfigSecretName(addon) {
		t.Fatalf("status.server of the request: %+v (message %q)", request.Status.Server, request.Status.Message)
	}

	// The kubeconfig, as the workspace's admin reads it.
	secrets := alice.kube(t, teamCluster).CoreV1().Secrets(extensionsv1alpha1.ServerKubeconfigNamespace)
	secret, err := secrets.Get(ctx, request.Status.Server.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the server's kubeconfig: %v", err)
	}
	for k, v := range extensionsv1alpha1.ServerKubeconfigLabels(addon) {
		if secret.Labels[k] != v {
			t.Fatalf("the kubeconfig Secret is labelled %v, want %v", secret.Labels, extensionsv1alpha1.ServerKubeconfigLabels(addon))
		}
	}
	data := secret.Data[extensionsv1alpha1.ServerKubeconfigKey]
	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatalf("the server's kubeconfig: %v", err)
	}
	if current := config.Contexts[config.CurrentContext]; current == nil || config.Clusters[current.Cluster].Server != hub.url+"/clusters/"+addonCluster {
		t.Fatalf("the server's kubeconfig does not address the add-on workspace at %s: %+v", hub.url, config.Clusters)
	}
	serverKubeconfig := filepath.Join(dir, "server.kubeconfig")
	if err := os.WriteFile(serverKubeconfig, data, 0o600); err != nil {
		t.Fatal(err)
	}

	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	server := addonURL(ports[0])
	logFile, err := os.Create(filepath.Join(dir, "quickstart.log"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "run", "--url", server)
	run.Env = append(os.Environ(),
		sdkaddon.EnvKubeconfig+"="+serverKubeconfig,
		fmt.Sprintf("%s=%d", sdkaddon.EnvPort, ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		sdkaddon.EnvTLSCertFile+"="+hub.addons.ServingCertFile,
		sdkaddon.EnvTLSKeyFile+"="+hub.addons.ServingKeyFile,
		sdkaddon.EnvKCPClientCAFile+"="+hub.addons.CAFile,
	)
	run.Stdout, run.Stderr = logFile, logFile
	if err := run.Start(); err != nil {
		t.Fatalf("starting the quickstart add-on: %v", err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = run.Process.Signal(syscall.SIGTERM)
		_ = run.Wait()
	}
	t.Cleanup(func() {
		stop()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the quickstart log:\n%s", tail(logFile.Name(), 40))
		}
	})

	wait(t, "the add-on installing itself with the hub's kubeconfig", func(context.Context) (bool, error) {
		got := catalog(t, alice, scope)
		return slices.Contains(got, "Greetings"), fmt.Errorf("the catalog is %v", got)
	})
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}
	greetings := alice.cluster(t, teamCluster).Resource(greetingsGVR)
	wait(t, "the add-on's API being served in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := greetings.Create(ctx, object(quickstartv1alpha1.SchemeGroupVersion.String(), "Greeting", "world", map[string]any{"name": "World"}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	wait(t, "the add-on greeting the world", func(ctx context.Context) (bool, error) {
		greeting, err := greetings.Get(ctx, "world", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		message, _, _ := unstructured.NestedString(greeting.Object, "status", "message")
		return message == "Hello, World!" && conditionTrue(greeting, quickstartv1alpha1.ConditionReady), fmt.Errorf("status is %v", greeting.Object["status"])
	})

	// Deleting the request, once nothing binds the add-on, removes the
	// kubeconfig from the team workspace.
	stop()
	if err := alice.addonBindings(t, scope).Delete(ctx, addon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding the add-on: %v", err)
	}
	wait(t, "the add-on request being deleted", func(ctx context.Context) (bool, error) {
		err := alice.extensions(t, org).Requests().Delete(ctx, addon, metav1.DeleteOptions{})
		if status, ok := err.(apierrors.APIStatus); ok && status.Status().Code == http.StatusConflict {
			return false, err
		}
		return err == nil || apierrors.IsNotFound(err), err
	})
	wait(t, "the server's kubeconfig leaving the team workspace", func(ctx context.Context) (bool, error) {
		_, err := secrets.Get(ctx, request.Status.Server.SecretName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("the Secret is still there (%v)", err)
	})
}
