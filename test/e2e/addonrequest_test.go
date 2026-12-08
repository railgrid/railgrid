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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

var addonRequestsGVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonrequests")

// addonRequest is an AddonRequest as its author writes it.
func addonRequest(name, author, displayName string, bind bool) *unstructured.Unstructured {
	obj := object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonRequest", name, map[string]any{"displayName": displayName, "bind": bind})
	obj.SetAnnotations(map[string]string{extensionsv1alpha1.AddonRequestAuthorAnnotation: author})
	return obj
}

// identity is the kcp username the caller signs in as.
func (c *caller) identity(t *testing.T) string {
	t.Helper()
	me, err := c.tenancy(t, "").Users().Get(t.Context(), "me", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return me.Spec.RBACIdentity
}

// TestAddonRequestInTeamWorkspace asks for an add-on from inside a team
// workspace, through kcp alone: no bearer reaches the hub's /services. The
// workspace's admin creates an AddonRequest at /clusters/<team>; kcp lets
// only admins do that, and its admission holds the author annotation to who
// they are. The hub makes the add-on, hands its server the kubeconfig in the
// team workspace, and binds it once the quickstart binary, run from that
// kubeconfig, has published it. A member and a workspace Token are refused,
// and so is an author annotation naming someone else.
func TestAddonRequestInTeamWorkspace(t *testing.T) {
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

	org := createOrganization(t, alice, "Requested greeters")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if err := addMember(t, alice, scope, bob.name, tenancyv1alpha1.MembershipRoleMember); err != nil {
		t.Fatalf("adding bob as a member: %v", err)
	}
	wait(t, "bob entering the workspace", func(context.Context) (bool, error) { return bob.canEnter(t, teamCluster) })

	aliceIdentity, bobIdentity := alice.identity(t), bob.identity(t)
	asAlice := alice.cluster(t, teamCluster).Resource(addonRequestsGVR)

	// A member of the workspace may not ask, even as themselves.
	if _, err := bob.cluster(t, teamCluster).Resource(addonRequestsGVR).Create(ctx, addonRequest("bobs", bobIdentity, "Bob's", false), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a member asking for an add-on: got %v, want Forbidden", err)
	}

	// Nor may a Token of the workspace.
	created, err := alice.tokens(t, scope).Create(ctx, object(tenancyv1alpha1.SchemeGroupVersion.String(), "Token", "ci", nil), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating a Token: %v", err)
	}
	minted, _, _ := unstructured.NestedString(created.Object, "status", "token")
	tokenIdentity, _, _ := unstructured.NestedString(created.Object, "status", "identity")
	asToken := (&caller{token: minted}).cluster(t, teamCluster).Resource(addonRequestsGVR)
	if _, err := asToken.Create(ctx, addonRequest("tokens", tokenIdentity, "Token's", false), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a Token asking for an add-on: got %v, want Forbidden", err)
	}

	// The admin may, once the hub has granted the role (it follows the
	// memberships), but only as themselves.
	wait(t, "the workspace admin being refused an author that is not theirs", func(ctx context.Context) (bool, error) {
		_, err := asAlice.Create(ctx, addonRequest("spoofed", bobIdentity, "Spoofed", false), metav1.CreateOptions{})
		if err == nil {
			t.Fatal("an AddonRequest naming somebody else as its author was admitted")
		}
		// RBAC first (the role may not be there yet), admission after it.
		return apierrors.IsInvalid(err) || (apierrors.IsForbidden(err) && strings.Contains(err.Error(), "own username")), err
	})
	wait(t, "the workspace admin asking for an add-on", func(ctx context.Context) (bool, error) {
		_, err := asAlice.Create(ctx, addonRequest("greetings", aliceIdentity, "Greetings", true), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	if _, err := asAlice.Patch(ctx, "greetings", types.MergePatchType,
		[]byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, extensionsv1alpha1.AddonRequestAuthorAnnotation, bobIdentity)), metav1.PatchOptions{}); err == nil {
		t.Fatal("the author annotation was changed")
	}

	var request extensionsv1alpha1.AddonRequestStatus
	wait(t, "the add-on being made", func(ctx context.Context) (bool, error) {
		obj, err := asAlice.Get(ctx, "greetings", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		request = addonRequestStatus(obj)
		if request.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
			t.Fatalf("the AddonRequest failed: %s", request.Message)
		}
		return request.Phase == extensionsv1alpha1.AddonRequestPhaseReady, fmt.Errorf("status %+v", request)
	})
	addon := request.Addon
	if request.Author != alice.name || request.KubeconfigSecret != extensionsv1alpha1.ServerKubeconfigSecretName(addon) || request.ClusterName == "" {
		t.Fatalf("status: %+v", request)
	}
	if request.Binding != extensionsv1alpha1.AddonRequestBindingWaiting {
		t.Errorf("an unpublished add-on's binding: %q", request.Binding)
	}

	// The server, run from what the hub wrote into the team workspace.
	secrets := alice.kube(t, teamCluster).CoreV1().Secrets(extensionsv1alpha1.ServerKubeconfigNamespace)
	secret, err := secrets.Get(ctx, request.KubeconfigSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the server's kubeconfig: %v", err)
	}
	serverKubeconfig := filepath.Join(dir, "server.kubeconfig")
	if err := os.WriteFile(serverKubeconfig, secret.Data[extensionsv1alpha1.ServerKubeconfigKey], 0o600); err != nil {
		t.Fatal(err)
	}
	stop := runQuickstart(t, binary, dir, serverKubeconfig)

	wait(t, "the add-on being bound once it is published", func(ctx context.Context) (bool, error) {
		obj, err := asAlice.Get(ctx, "greetings", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		request = addonRequestStatus(obj)
		return request.Binding == extensionsv1alpha1.AddonRequestBindingBound, fmt.Errorf("status %+v", request)
	})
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
		return message == "Hello, World!", fmt.Errorf("status is %v", greeting.Object["status"])
	})

	// Deleting the request unbinds the add-on and removes it, with the
	// server's kubeconfig.
	stop()
	if err := asAlice.Delete(ctx, "greetings", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the AddonRequest: %v", err)
	}
	wait(t, "the AddonRequest going", func(ctx context.Context) (bool, error) {
		_, err := asAlice.Get(ctx, "greetings", metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
	wait(t, "the server's kubeconfig leaving the team workspace", func(ctx context.Context) (bool, error) {
		_, err := secrets.Get(ctx, request.KubeconfigSecret, metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Errorf("the Secret is still there (%v)", err)
	})
	if _, err := alice.extensions(t, org).Requests().Get(ctx, addon, metav1.GetOptions{}); !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
		t.Errorf("the add-on is still there: %v", err)
	}
}

func addonRequestStatus(obj *unstructured.Unstructured) extensionsv1alpha1.AddonRequestStatus {
	var s extensionsv1alpha1.AddonRequestStatus
	raw, _, _ := unstructured.NestedMap(obj.Object, "status")
	_ = runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &s)
	return s
}

// runQuickstart runs the quickstart binary with kubeconfig, as its container
// would, and returns what stops it.
func runQuickstart(t *testing.T, binary, dir, kubeconfig string) func() {
	t.Helper()
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "quickstart.log"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "run", "--url", addonURL(ports[0]))
	run.Env = append(os.Environ(),
		sdkaddon.EnvKubeconfig+"="+kubeconfig,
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
	return stop
}
