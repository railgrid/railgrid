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
	"crypto/sha512"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

// TestOrganizationAddonUI is an organization's own add-on's pages, as the
// console loads them: the quickstart binary serving a micro-frontend read
// from a directory the test rewrites (a rebuild). The hub runs with
// --dev-mode, so organizations' add-on pages are allowed.
//
//   - its author runs every build;
//   - a member of the workspace that bound it runs none until a workspace
//     admin approves the build the hub serves, then that one, and no new
//     build until it is approved again;
//   - nobody of another organization reaches it, by the API or by the
//     script's address.
func TestOrganizationAddonUI(t *testing.T) {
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

	alice, dave, bob := as(t, "e2e-alice"), as(t, "e2e-dave"), as(t, "e2e-bob")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Page Builders")
	team, _ := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if err := addMember(t, alice, scope, dave.name, tenancyv1alpha1.MembershipRoleMember); err != nil {
		t.Fatalf("adding dave to the team: %v", err)
	}

	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Paged Greetings"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)

	// The micro-frontend, read from disk on every request: writing main.js
	// is a new build.
	uiDir := filepath.Join(dir, "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	build := func(text string) []byte {
		script := []byte(fmt.Sprintf("/* %s */ customElements.define(document.currentScript.getAttribute('data-railgrid-element'), class extends HTMLElement {})", text))
		if err := os.WriteFile(filepath.Join(uiDir, sdkaddon.UIScript), script, 0o644); err != nil {
			t.Fatal(err)
		}
		return script
	}
	build1 := build("build 1")

	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	serverKubeconfig := filepath.Join(dir, "server.kubeconfig")
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters["addon"] = &clientcmdapi.Cluster{Server: hub.url + "/clusters/" + addonCluster, InsecureSkipTLSVerify: true}
	kubeconfig.AuthInfos["author"] = &clientcmdapi.AuthInfo{Token: alice.token}
	kubeconfig.Contexts["addon"] = &clientcmdapi.Context{Cluster: "addon", AuthInfo: "author"}
	kubeconfig.CurrentContext = "addon"
	if err := clientcmd.WriteToFile(*kubeconfig, authorKubeconfig); err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	init := exec.CommandContext(ctx, binary, "init", "--url", addonURL(ports[0]), "--write-kubeconfig", serverKubeconfig)
	init.Env = append(os.Environ(), sdkaddon.EnvKubeconfig+"="+authorKubeconfig, sdkaddon.EnvUIDir+"="+uiDir)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("quickstart init: %v\n%s", err, out)
	}
	runOrgAddon(t, binary, dir, serverKubeconfig, uiDir, ports[0])

	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}

	// The author runs it.
	author := waitForAddonUI(t, alice, scope, addon, func(ui *extensionsv1alpha1.AddonBindingUIStatus) bool {
		return ui.Access == extensionsv1alpha1.AddonUIAccessAllowed && ui.Digest == sriDigest(build1)
	})
	if !author.Author || author.Development {
		t.Fatalf("the author's status.ui is %+v", author)
	}
	if code, body := fetchScript(t, author.Script); code != http.StatusOK || body != string(build1) {
		t.Fatalf("the author's script: %d %q", code, body)
	}

	// A member does not, until an admin approves this build.
	member := addonUI(t, dave, scope, addon)
	if member.Access != extensionsv1alpha1.AddonUIAccessApprovalRequired || member.Script != "" || member.CanApprove || member.Author {
		t.Fatalf("a member's status.ui before approval is %+v", member)
	}
	if err := approveAddonUI(t, dave, scope, addon, member.Digest); !apierrors.IsForbidden(err) {
		t.Fatalf("a member approving: got %v, want Forbidden", err)
	}

	// Another organization's admin gets nothing: not the binding, not the
	// script at the author's address moved to their organization.
	strangers := createOrganization(t, bob, "Page Strangers")
	if _, err := bob.addonBindings(t, scope).Get(ctx, addon, metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("another organization's admin reading the binding: got %v, want Forbidden", err)
	}
	moved := strings.Replace(author.Script, "/"+org+"/", "/"+strangers+"/", 1)
	if code, _ := fetchScript(t, moved); code != http.StatusNotFound {
		t.Fatalf("the script's address moved to another organization: %d, want 404", code)
	}
	if code, _ := fetchScript(t, strings.Replace(author.Script, "/"+addon+"/", "/"+addon+"x/", 1)); code != http.StatusNotFound {
		t.Fatalf("the script's address moved to another add-on: %d, want 404", code)
	}

	// The workspace's admin (the author, here) approves this build.
	if err := approveAddonUI(t, alice, scope, addon, sriDigest([]byte("not the build"))); !apierrors.IsConflict(err) {
		t.Fatalf("approving a build the hub does not serve: got %v, want Conflict", err)
	}
	if err := approveAddonUI(t, alice, scope, addon, sriDigest(build1)); err != nil {
		t.Fatalf("approving: %v", err)
	}
	member = addonUI(t, dave, scope, addon)
	if member.Access != extensionsv1alpha1.AddonUIAccessAllowed {
		t.Fatalf("a member's status.ui after approval is %+v", member)
	}
	if code, body := fetchScript(t, member.Script); code != http.StatusOK || body != string(build1) {
		t.Fatalf("the member's script: %d %q", code, body)
	}

	// A new build needs a new approval; the address of the old one serves
	// nothing now.
	build2 := build("build 2")
	member = waitForAddonUI(t, dave, scope, addon, func(ui *extensionsv1alpha1.AddonBindingUIStatus) bool {
		return ui.Digest == sriDigest(build2)
	})
	if member.Access != extensionsv1alpha1.AddonUIAccessApprovalRequired {
		t.Fatalf("a member's status.ui after a new build is %+v", member)
	}
	if code, _ := fetchScript(t, author.Script); code != http.StatusNotFound {
		t.Fatalf("the old build's address after a new build: %d, want 404", code)
	}
	author = addonUI(t, alice, scope, addon)
	if author.Access != extensionsv1alpha1.AddonUIAccessAllowed || author.Digest != sriDigest(build2) {
		t.Fatalf("the author's status.ui after a new build is %+v", author)
	}
	if code, body := fetchScript(t, author.Script); code != http.StatusOK || body != string(build2) {
		t.Fatalf("the author's new script: %d %q", code, body)
	}
}

// runOrgAddon runs the quickstart binary as the add-on's server.
func runOrgAddon(t *testing.T, binary, dir, kubeconfig, uiDir string, port int) {
	t.Helper()
	metricsPort, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "quickstart.log"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "run", "--url", addonURL(port))
	run.Env = append(os.Environ(),
		sdkaddon.EnvKubeconfig+"="+kubeconfig,
		fmt.Sprintf("%s=%d", sdkaddon.EnvPort, port),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", metricsPort[0]),
		sdkaddon.EnvTLSCertFile+"="+hub.addons.ServingCertFile,
		sdkaddon.EnvTLSKeyFile+"="+hub.addons.ServingKeyFile,
		sdkaddon.EnvKCPClientCAFile+"="+hub.addons.CAFile,
		sdkaddon.EnvUIDir+"="+uiDir,
	)
	run.Stdout, run.Stderr = logFile, logFile
	if err := run.Start(); err != nil {
		t.Fatalf("starting the quickstart add-on: %v", err)
	}
	t.Cleanup(func() {
		_ = run.Process.Signal(os.Interrupt)
		_ = run.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the quickstart log:\n%s", tail(logFile.Name(), 40))
		}
	})
}

func sriDigest(script []byte) string {
	sum := sha512.Sum384(script)
	return "sha384-" + base64.StdEncoding.EncodeToString(sum[:])
}

// addonUI is status.ui of the workspace's binding of addon, as who reads it.
func addonUI(t *testing.T, who *caller, scope, addon string) *extensionsv1alpha1.AddonBindingUIStatus {
	t.Helper()
	ui, err := readAddonUI(t.Context(), t, who, scope, addon)
	if err != nil {
		t.Fatalf("%s reading the binding of %s: %v", who.token, addon, err)
	}
	return ui
}

func readAddonUI(ctx context.Context, t *testing.T, who *caller, scope, addon string) (*extensionsv1alpha1.AddonBindingUIStatus, error) {
	obj, err := who.addonBindings(t, scope).Get(ctx, addon, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var binding extensionsv1alpha1.AddonBinding
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &binding); err != nil {
		return nil, err
	}
	if binding.Status.UI == nil {
		return nil, fmt.Errorf("the binding has no status.ui")
	}
	return binding.Status.UI, nil
}

func waitForAddonUI(t *testing.T, who *caller, scope, addon string, done func(*extensionsv1alpha1.AddonBindingUIStatus) bool) *extensionsv1alpha1.AddonBindingUIStatus {
	t.Helper()
	var last *extensionsv1alpha1.AddonBindingUIStatus
	wait(t, fmt.Sprintf("%s's view of %s's pages", who.token, addon), func(ctx context.Context) (bool, error) {
		ui, err := readAddonUI(ctx, t, who, scope, addon)
		if err != nil {
			return false, err
		}
		last = ui
		return done(ui), fmt.Errorf("status.ui is %+v", ui)
	})
	return last
}

// approveAddonUI approves the build of digest for the workspace, as who.
func approveAddonUI(t *testing.T, who *caller, scope, addon, digest string) error {
	_, err := who.addonBindings(t, scope).Patch(t.Context(), addon, types.MergePatchType,
		[]byte(fmt.Sprintf(`{"spec":{"ui":{"approvedDigest":%q}}}`, digest)), metav1.PatchOptions{})
	return err
}

// fetchScript loads an add-on script's address the way the console's
// <script> element does: no credential.
func fetchScript(t *testing.T, path string) (int, string) {
	t.Helper()
	if path == "" {
		t.Fatal("no script address")
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the e2e hub's certificate is self-signed
	resp, err := client.Get(hub.console + path)
	if err != nil {
		t.Fatalf("loading %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}
