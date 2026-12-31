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

package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/infrastructure"
)

const testWidgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.sandboxtest.railgrid.ai
spec:
  group: sandboxtest.railgrid.ai
  scope: Cluster
  names:
    plural: widgets
    singular: widget
    kind: Widget
  versions:
    - name: v1alpha1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
`

func TestUsesAndUseFullValidateWithAddon(t *testing.T) {
	for _, tc := range []struct {
		name      string
		uses      []addon.Use
		wantSync  bool
		wantWS    bool
		wantExec  bool
		wantClone bool
		wantPR    bool
	}{
		{
			name:      "least-privilege Uses",
			uses:      Uses(),
			wantSync:  false,
			wantWS:    false,
			wantExec:  true,
			wantClone: true,
			wantPR:    false,
		},
		{
			name:      "UseFull",
			uses:      UseFull(),
			wantSync:  true,
			wantWS:    true,
			wantExec:  true,
			wantClone: true,
			wantPR:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := addon.Addon{
				Name:    "test-sandbox-consumer",
				Group:   "sandboxtest.railgrid.ai",
				Version: "v1alpha1",
				CRDs:    fstest.MapFS{"widget.yaml": &fstest.MapFile{Data: []byte(testWidgetCRD)}},
				Uses:    tc.uses,
			}
			if _, err := a.Generate(); err != nil {
				t.Fatalf("addon.Generate() failed: %v", err)
			}
			var gotSync, gotWS, gotExec, gotClone, gotPR bool
			for _, u := range tc.uses {
				for _, r := range u.Resources {
					switch u.Group + ":" + r.Resource {
					case infrastructure.Group + ":instances/sync":
						gotSync = true
					case infrastructure.Group + ":instances/workspace":
						gotWS = true
					case infrastructure.Group + ":instances/exec":
						gotExec = true
					case code.Group + ":repositories/mint-clone-token":
						gotClone = true
					case code.Group + ":repositories/pull-request":
						gotPR = true
					}
				}
			}
			if gotSync != tc.wantSync || gotWS != tc.wantWS || gotExec != tc.wantExec || gotClone != tc.wantClone || gotPR != tc.wantPR {
				t.Fatalf("resources got sync=%v ws=%v exec=%v clone=%v pr=%v, want %v %v %v %v %v",
					gotSync, gotWS, gotExec, gotClone, gotPR, tc.wantSync, tc.wantWS, tc.wantExec, tc.wantClone, tc.wantPR)
			}
		})
	}
}

func TestInstanceNameDeterministicDNS1123(t *testing.T) {
	a := InstanceName("My Prefix_1", "repo/acme/widget")
	b := InstanceName("My Prefix_1", "repo/acme/widget")
	c := InstanceName("My Prefix_1", "repo/acme/other")
	if a != b {
		t.Fatalf("InstanceName not deterministic: %q != %q", a, b)
	}
	if a == c {
		t.Fatalf("InstanceName collided for distinct keys: %q == %q", a, c)
	}
	if errs := validation.IsDNS1123Label(a); len(errs) > 0 {
		t.Fatalf("InstanceName %q invalid DNS-1123 label: %v", a, errs)
	}
	long := InstanceName(strings.Repeat("verylongprefix-", 10), "key")
	if len(long) > 63 {
		t.Fatalf("InstanceName length %d > 63: %q", len(long), long)
	}
	if errs := validation.IsDNS1123Label(long); len(errs) > 0 {
		t.Fatalf("long InstanceName %q invalid: %v", long, errs)
	}
	emptyPrefix := InstanceName("!!!", "key")
	if !strings.HasPrefix(emptyPrefix, DefaultNamePrefix+"-") {
		t.Fatalf("empty prefix fallback = %q, want %s-...", emptyPrefix, DefaultNamePrefix)
	}
}

func newFakeDynamic(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		infrastructure.Templates: "TemplateList",
		infrastructure.Instances: "InstanceList",
		code.Repositories:        "RepositoryList",
		code.Connections:         "ConnectionList",
		code.PullRequests:        "PullRequestList",
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, objects...)
}

func readyInstance(name, template string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": infrastructure.Group + "/" + infrastructure.Version,
			"kind":       "Instance",
			"metadata": map[string]any{
				"name":       name,
				"generation": int64(1),
			},
			"spec": map[string]any{
				"template": template,
			},
			"status": map[string]any{
				"phase":                "Ready",
				"railgridNetworkPhase": "runtime",
				"observedGeneration":   int64(1),
				"conditions": []any{
					map[string]any{
						"type":               "Ready",
						"status":             "True",
						"reason":             "Running",
						"observedGeneration": int64(1),
					},
				},
			},
		},
	}
}

func TestEnsureCreateAlreadyExistsAndLifecycle(t *testing.T) {
	t.Run("creates with railgridMode development and default idle timeout", func(t *testing.T) {
		dyn := newFakeDynamic()
		var created *unstructured.Unstructured
		dyn.PrependReactor("create", "instances", func(action ktesting.Action) (bool, runtime.Object, error) {
			obj := action.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
			created = obj.DeepCopy()
			ready := readyInstance(obj.GetName(), infrastructure.TemplateUniversalCodingSandbox)
			_ = dyn.Tracker().Add(ready)
			return true, ready, nil
		})
		infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
		if err != nil {
			t.Fatal(err)
		}
		client := NewWithClients(infra, nil)
		sbx, err := client.Ensure(context.Background(), "repo-1", Options{
			NamePrefix:        "pr",
			MaxLifetime:       2 * time.Hour,
			Labels:            map[string]string{"owner": "team-a"},
			ReadyPollInterval: time.Millisecond,
		})
		if err != nil {
			t.Fatalf("Ensure failed: %v", err)
		}
		if sbx.Name != InstanceName("pr", "repo-1") || !sbx.Ready || sbx.Component != infrastructure.ComponentWorkspace {
			t.Fatalf("unexpected sandbox: %+v", sbx)
		}
		if created == nil {
			t.Fatal("expected CreateInstance to be called")
		}
		mode, _, _ := unstructured.NestedString(created.Object, "spec", "values", "railgridMode")
		if mode != "development" {
			t.Fatalf("values.railgridMode = %q, want development", mode)
		}
		valName, _, _ := unstructured.NestedString(created.Object, "spec", "values", "name")
		if valName != sbx.Name {
			t.Fatalf("values.name = %q, want %q", valName, sbx.Name)
		}
		idle, _, _ := unstructured.NestedInt64(created.Object, "spec", "lifecycle", "idleTimeoutSeconds")
		maxLife, _, _ := unstructured.NestedInt64(created.Object, "spec", "lifecycle", "maxLifetimeSeconds")
		if idle != int64(DefaultIdleTimeout.Seconds()) || maxLife != int64((2*time.Hour).Seconds()) {
			t.Fatalf("lifecycle = idle:%d max:%d, want idle:%d max:%d", idle, maxLife, int64(DefaultIdleTimeout.Seconds()), int64((2 * time.Hour).Seconds()))
		}
		if created.GetLabels()["owner"] != "team-a" {
			t.Fatalf("labels = %v", created.GetLabels())
		}
	})

	t.Run("omits maxLifetimeSeconds when zero", func(t *testing.T) {
		dyn := newFakeDynamic()
		var created *unstructured.Unstructured
		dyn.PrependReactor("create", "instances", func(action ktesting.Action) (bool, runtime.Object, error) {
			obj := action.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
			created = obj.DeepCopy()
			ready := readyInstance(obj.GetName(), infrastructure.TemplateUniversalCodingSandbox)
			_ = dyn.Tracker().Add(ready)
			return true, ready, nil
		})
		infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
		if err != nil {
			t.Fatal(err)
		}
		client := NewWithClients(infra, nil)
		if _, err := client.Ensure(context.Background(), "repo-2", Options{ReadyPollInterval: time.Millisecond}); err != nil {
			t.Fatalf("Ensure failed: %v", err)
		}
		if _, found, _ := unstructured.NestedFieldNoCopy(created.Object, "spec", "lifecycle", "maxLifetimeSeconds"); found {
			t.Fatal("maxLifetimeSeconds should be omitted when zero")
		}
	})

	t.Run("rejects out-of-range and template-exceeding lifecycle durations", func(t *testing.T) {
		customTmpl := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": infrastructure.Group + "/" + infrastructure.Version,
				"kind":       "Template",
				"metadata":   map[string]any{"name": "custom-sandbox"},
				"spec": map[string]any{
					"development": map[string]any{
						"idleTimeoutSeconds": int64(900),
						"maxLifetimeSeconds": int64(1800),
					},
				},
			},
		}
		for _, tc := range []struct {
			name string
			opts Options
		}{
			{name: "negative IdleTimeout", opts: Options{IdleTimeout: -time.Second}},
			{name: "sub-second IdleTimeout", opts: Options{IdleTimeout: 500 * time.Millisecond}},
			{name: "below 300s IdleTimeout", opts: Options{IdleTimeout: time.Minute}},
			{name: "above 604800s IdleTimeout", opts: Options{IdleTimeout: 8 * 24 * time.Hour}},
			{name: "negative MaxLifetime", opts: Options{MaxLifetime: -time.Minute}},
			{name: "sub-second MaxLifetime", opts: Options{MaxLifetime: 250 * time.Millisecond}},
			{name: "below 300s MaxLifetime", opts: Options{MaxLifetime: 2 * time.Minute}},
			{name: "above 604800s MaxLifetime", opts: Options{MaxLifetime: 8 * 24 * time.Hour}},
			{name: "universal-coding-sandbox IdleTimeout > 43200s", opts: Options{IdleTimeout: 24 * time.Hour}},
			{name: "universal-coding-sandbox MaxLifetime > 43200s", opts: Options{MaxLifetime: 24 * time.Hour}},
			{name: "custom template IdleTimeout exceeded", opts: Options{Template: "custom-sandbox", IdleTimeout: 20 * time.Minute}},
			{name: "custom template MaxLifetime exceeded", opts: Options{Template: "custom-sandbox", IdleTimeout: 10 * time.Minute, MaxLifetime: time.Hour}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dyn := newFakeDynamic(customTmpl.DeepCopy())
				createCalled := false
				dyn.PrependReactor("create", "instances", func(action ktesting.Action) (bool, runtime.Object, error) {
					createCalled = true
					return false, nil, nil
				})
				infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
				if err != nil {
					t.Fatal(err)
				}
				client := NewWithClients(infra, nil)
				if _, err := client.Ensure(context.Background(), "k", tc.opts); err == nil {
					t.Fatalf("Ensure accepted %s", tc.name)
				}
				if createCalled {
					t.Fatalf("Ensure called CreateInstance despite invalid %s", tc.name)
				}
			})
		}
	})

	t.Run("rejects deleting instance and template mismatch", func(t *testing.T) {
		name := InstanceName("sbx", "bad-existing")
		t.Run("deleting", func(t *testing.T) {
			inst := readyInstance(name, infrastructure.TemplateUniversalCodingSandbox)
			now := metav1.Now()
			inst.SetDeletionTimestamp(&now)
			dyn := newFakeDynamic(inst)
			infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
			if err != nil {
				t.Fatal(err)
			}
			client := NewWithClients(infra, nil)
			if _, err := client.Ensure(context.Background(), "bad-existing", Options{ReadyPollInterval: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "deleting") {
				t.Fatalf("expected deleting error, got %v", err)
			}
		})
		t.Run("template mismatch", func(t *testing.T) {
			inst := readyInstance(name, "different-template")
			dyn := newFakeDynamic(inst)
			infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
			if err != nil {
				t.Fatal(err)
			}
			client := NewWithClients(infra, nil)
			if _, err := client.Ensure(context.Background(), "bad-existing", Options{ReadyPollInterval: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "template") {
				t.Fatalf("expected template mismatch error, got %v", err)
			}
		})
	})

	t.Run("handles AlreadyExists race cleanly", func(t *testing.T) {
		name := InstanceName("sbx", "race-key")
		dyn := newFakeDynamic()
		getCount := 0
		dyn.PrependReactor("get", "instances", func(action ktesting.Action) (bool, runtime.Object, error) {
			getCount++
			if getCount == 1 {
				return true, nil, apierrors.NewNotFound(schema.GroupResource{Group: infrastructure.Group, Resource: "instances"}, name)
			}
			return true, readyInstance(name, infrastructure.TemplateUniversalCodingSandbox), nil
		})
		dyn.PrependReactor("create", "instances", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: infrastructure.Group, Resource: "instances"}, name)
		})
		infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
		if err != nil {
			t.Fatal(err)
		}
		client := NewWithClients(infra, nil)
		sbx, err := client.Ensure(context.Background(), "race-key", Options{ReadyPollInterval: time.Millisecond})
		if err != nil {
			t.Fatalf("Ensure on AlreadyExists failed: %v", err)
		}
		if sbx.Name != name || !sbx.Ready {
			t.Fatalf("unexpected sandbox: %+v", sbx)
		}
	})

	t.Run("Delete is idempotent", func(t *testing.T) {
		dyn := newFakeDynamic()
		infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: "http://unused"}, dyn)
		if err != nil {
			t.Fatal(err)
		}
		client := NewWithClients(infra, nil)
		if err := client.Delete(context.Background(), InstanceName("sbx", "missing")); err != nil {
			t.Fatalf("Delete missing failed: %v", err)
		}
	})
}

func repoAndConnObjects() (*unstructured.Unstructured, *unstructured.Unstructured) {
	repo := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": code.Group + "/" + code.Version,
			"kind":       "Repository",
			"metadata":   map[string]any{"name": "widget", "uid": "repo-uid-1"},
			"spec": map[string]any{
				"connectionRef": "github-conn",
				"owner":         "acme",
				"name":          "widget",
				"defaultBranch": "main",
			},
			"status": map[string]any{"repoID": "42"},
		},
	}
	conn := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": code.Group + "/" + code.Version,
			"kind":       "Connection",
			"metadata":   map[string]any{"name": "github-conn", "uid": "conn-uid-1"},
			"spec":       map[string]any{"provider": "github", "owner": "acme"},
		},
	}
	return repo, conn
}

func TestCheckoutRefAndPRTokenHygieneAndCleanup(t *testing.T) {
	const (
		secretToken = "ghs_SUPER_SECRET_CLONE_TOKEN_VALUE"
		secretUser  = "x-access-token"
		headSHA     = "1111111111111111111111111111111111111111"
		baseSHA     = "2222222222222222222222222222222222222222"
	)

	var (
		mu       sync.Mutex
		execReqs []infrastructure.ExecRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/code.railgrid.ai/v1alpha1/repositories/widget/mint-clone-token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": code.CloneToken{
					RemoteURL: "https://embedded-user:embedded-pass@github.com/acme/widget.git?secret=1",
					Username:  secretUser,
					Token:     secretToken,
					Scoped:    true,
				},
			})
		case "/apis/code.railgrid.ai/v1alpha1/repositories/widget/pull-request":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": code.PullRequest{
					Number:         7,
					Repository:     "acme/widget",
					HeadRepository: "acme/widget",
					Head:           "feature/x",
					Base:           "main",
					Commit:         headSHA,
					BaseHead:       baseSHA,
				},
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/exec":
			var req infrastructure.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode exec request: %v", err)
			}
			mu.Lock()
			execReqs = append(execReqs, req)
			mu.Unlock()
			exit := int32(0)
			_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
				State:    infrastructure.ExecStateSucceeded,
				ExitCode: &exit,
				Stdout:   headMarker + headSHA + "\n" + baseMarker + baseSHA + "\n",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	repo, conn := repoAndConnObjects()
	dyn := newFakeDynamic(repo, conn)
	cfg := &rest.Config{Host: srv.URL}
	infra, err := infrastructure.NewWithDynamic(cfg, dyn)
	if err != nil {
		t.Fatal(err)
	}
	codeClient, err := code.NewWithDynamic(cfg, dyn)
	if err != nil {
		t.Fatal(err)
	}
	client := NewWithClients(infra, codeClient)
	sbx := &Sandbox{Name: "sbx-1", Template: infrastructure.TemplateUniversalCodingSandbox, Component: infrastructure.ComponentWorkspace, Ready: true}

	t.Run("CheckoutRef rejects slash in RunID", func(t *testing.T) {
		if _, err := client.CheckoutRef(context.Background(), sbx, "widget", "main", CheckoutOptions{
			RunID: "Run_01/bad",
		}); err == nil {
			t.Fatal("expected CheckoutRef to reject RunID containing slash")
		}
	})

	t.Run("CheckoutRef passes token strictly via Stdin", func(t *testing.T) {
		mu.Lock()
		execReqs = nil
		mu.Unlock()

		co, err := client.CheckoutRef(context.Background(), sbx, "widget", " main ", CheckoutOptions{
			RunID: "Run_01",
			Depth: 1,
		})
		if err != nil {
			t.Fatalf("CheckoutRef failed: %v", err)
		}
		if co.Dir != "/tmp/rg-sbx/run_01" || co.HeadSHA != headSHA || co.Repository != "widget" || co.Ref != "main" {
			t.Fatalf("unexpected checkout: %+v", co)
		}
		mu.Lock()
		req := execReqs[0]
		mu.Unlock()
		if req.SourceRevision != 0 || req.SourceDigest != "" {
			t.Fatalf("expected unsynced exec, got rev=%d digest=%q", req.SourceRevision, req.SourceDigest)
		}
		if req.Stdin != secretUser+"\n"+secretToken+"\n" {
			t.Fatalf("stdin = %q, want user+token lines", req.Stdin)
		}
		joinedArgv := strings.Join(req.Argv, " ")
		if strings.Contains(joinedArgv, secretToken) || strings.Contains(joinedArgv, "embedded-pass") || strings.Contains(joinedArgv, "secret=1") {
			t.Fatalf("argv leaked credentials: %s", joinedArgv)
		}
		if strings.Contains(joinedArgv, "RG_GIT_USER") || strings.Contains(joinedArgv, "RG_GIT_TOKEN") {
			t.Fatalf("checkoutScript must not export RG_GIT_USER/RG_GIT_TOKEN into git env: %s", joinedArgv)
		}
		if strings.Contains(joinedArgv, "git config --global") {
			t.Fatalf("checkoutScript must not mutate global git config: %s", joinedArgv)
		}
		if !slices.Contains(req.Argv, "https://github.com/acme/widget.git") {
			t.Fatalf("expected sanitized remote URL in argv, got %v", req.Argv)
		}
		if err := client.CleanupCheckout(context.Background(), sbx, co); err != nil {
			t.Fatalf("CleanupCheckout failed: %v", err)
		}
		mu.Lock()
		cleanupReq := execReqs[len(execReqs)-1]
		mu.Unlock()
		wantCleanup := []string{"sh", "-c", cleanupScript, "_", DefaultBaseDir, "/tmp/rg-sbx/run_01"}
		if !slices.Equal(cleanupReq.Argv, wantCleanup) {
			t.Fatalf("cleanup argv = %v, want %v", cleanupReq.Argv, wantCleanup)
		}
	})

	t.Run("CheckoutPR resolves remote PR and sets BaseSHA", func(t *testing.T) {
		mu.Lock()
		execReqs = nil
		mu.Unlock()

		co, err := client.CheckoutPR(context.Background(), sbx, "widget", 7, CheckoutOptions{RunID: "pr-7"})
		if err != nil {
			t.Fatalf("CheckoutPR failed: %v", err)
		}
		if co.BaseSHA != baseSHA || co.HeadSHA != headSHA || co.Ref != headSHA || co.Dir != "/tmp/rg-sbx/pr-7" {
			t.Fatalf("unexpected PR checkout: %+v", co)
		}
		mu.Lock()
		req := execReqs[0]
		mu.Unlock()
		if req.Stdin != secretUser+"\n"+secretToken+"\n" {
			t.Fatalf("stdin missing credentials")
		}
		if strings.Contains(strings.Join(req.Argv, " "), secretToken) {
			t.Fatalf("PR checkout leaked token in argv")
		}
	})

	t.Run("CleanupCheckout rejects unsafe paths", func(t *testing.T) {
		for _, bad := range []*Checkout{
			{Dir: "/", baseDir: DefaultBaseDir},
			{Dir: "/workspace", baseDir: DefaultBaseDir},
			{Dir: "/workspace/repo", baseDir: DefaultBaseDir},
			{Dir: "/tmp/rg-sbx", baseDir: DefaultBaseDir},
			{Dir: "/tmp/rg-sbx/../other", baseDir: DefaultBaseDir},
			{Dir: "/tmp/rg-sbx/a/b/..", baseDir: DefaultBaseDir},
			{Dir: "/tmp/rg-sbx/bad\nline", baseDir: DefaultBaseDir},
			{Dir: "/tmp/rg-sbx/bad\x00nul", baseDir: DefaultBaseDir},
			{Dir: "/etc/passwd", baseDir: DefaultBaseDir},
			{Dir: "relative/path", baseDir: DefaultBaseDir},
		} {
			if err := client.CleanupCheckout(context.Background(), sbx, bad); err == nil {
				t.Errorf("CleanupCheckout accepted unsafe dir %q", bad.Dir)
			}
		}
	})

	t.Run("checkout, cleanup, and export scripts pass sh -n", func(t *testing.T) {
		if _, err := exec.LookPath("sh"); err != nil {
			t.Skip("sh not available")
		}
		for name, script := range map[string]string{"checkout": checkoutScript, "cleanup": cleanupScript, "export": exportBundleScript} {
			cmd := exec.Command("sh", "-n")
			cmd.Stdin = strings.NewReader(script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s script failed sh -n: %v\n%s", name, err, out)
			}
		}
	})

	t.Run("public repo checkout omits credentials and redacts stderr tokens before truncation", func(t *testing.T) {
		var gotReq infrastructure.ExecRequest
		pubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/apis/code.railgrid.ai/v1alpha1/repositories/widget/mint-clone-token":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": code.CloneToken{
						RemoteURL: "https://github.com/acme/widget.git",
					},
				})
			case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/exec":
				_ = json.NewDecoder(r.Body).Decode(&gotReq)
				exit := int32(0)
				_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
					State:    infrastructure.ExecStateSucceeded,
					ExitCode: &exit,
					Stdout:   headMarker + headSHA + "\n",
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(pubSrv.Close)

		pubDyn := newFakeDynamic(repo, conn)
		pubCfg := &rest.Config{Host: pubSrv.URL}
		pubInfra, err := infrastructure.NewWithDynamic(pubCfg, pubDyn)
		if err != nil {
			t.Fatal(err)
		}
		pubCode, err := code.NewWithDynamic(pubCfg, pubDyn)
		if err != nil {
			t.Fatal(err)
		}
		pubClient := NewWithClients(pubInfra, pubCode)
		if _, err := pubClient.CheckoutRef(context.Background(), sbx, "widget", "main", CheckoutOptions{RunID: "pub-1"}); err != nil {
			t.Fatalf("public CheckoutRef failed: %v", err)
		}
		if gotReq.Stdin != "" {
			t.Fatalf("expected empty stdin for public repo, got %q", gotReq.Stdin)
		}
		if gotReq.Argv[len(gotReq.Argv)-1] != "0" {
			t.Fatalf("expected has_creds=0, got argv=%v", gotReq.Argv)
		}

		// Redaction check: raw + QueryEscape + PathEscape forms, including straddling byte 256.
		specialToken := "ghs_tok+with/slash=end&SECRET"
		for _, tc := range []struct {
			name   string
			prefix int
			want   string
		}{
			{name: "full redacted marker visible", prefix: 20, want: "[REDACTED]"},
			{name: "token straddling byte 256", prefix: 248, want: "[REDACTE"},
		} {
			stderr := strings.Repeat("x", tc.prefix) + specialToken + " trailing " + url.QueryEscape(specialToken) + " " + url.PathEscape(specialToken)
			exit := int32(128)
			err = checkExecSuccess("checkout", &infrastructure.ExecResult{
				State:    infrastructure.ExecStateFailed,
				ExitCode: &exit,
				Stderr:   stderr,
			}, tokenRedactionForms(specialToken)...)
			if err == nil {
				t.Fatalf("%s: expected error from checkExecSuccess", tc.name)
			}
			for _, forbidden := range []string{specialToken, specialToken[:8], url.QueryEscape(specialToken), url.PathEscape(specialToken)} {
				if strings.Contains(err.Error(), forbidden) {
					t.Fatalf("%s: error leaked token form %q: %v", tc.name, forbidden, err)
				}
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: expected %q in error, got %v", tc.name, tc.want, err)
			}
		}
	})
}

func TestValidationHelpers(t *testing.T) {
	t.Run("validateGitRef", func(t *testing.T) {
		for _, good := range []string{"main", " feature/x ", "refs/pull/7/head", "refs/heads/release-1.2", "v1.0.0", "1111111111111111111111111111111111111111"} {
			got, err := validateGitRef(good)
			if err != nil {
				t.Errorf("validateGitRef(%q) unexpected error: %v", good, err)
			}
			if got != strings.TrimSpace(good) {
				t.Errorf("validateGitRef(%q) = %q, want trimmed", good, got)
			}
		}
		for _, bad := range []string{
			"", "   ", "-flag", "+force", "/leading", "trailing/", "trailing.", "branch.lock",
			"a b", "a\tb", "a\nb", "a\x00b", "a:b", "a..b", "HEAD@{1}", "HEAD^", "HEAD~1",
			"a*", "a?", "a[0]", `a\b`, "a//b", "a/.hidden", "a/b.lock/c",
		} {
			if _, err := validateGitRef(bad); err == nil {
				t.Errorf("validateGitRef(%q) accepted invalid ref", bad)
			}
		}
	})

	t.Run("sanitizeRemoteURL", func(t *testing.T) {
		got, err := sanitizeRemoteURL("https://user:pass@github.com/acme/widget.git?a=1#frag", true)
		if err != nil || got != "https://github.com/acme/widget.git" {
			t.Fatalf("sanitizeRemoteURL https = (%q, %v)", got, err)
		}
		if _, err := sanitizeRemoteURL("http://github.com/acme/widget.git", true); err == nil {
			t.Fatal("sanitizeRemoteURL allowed cleartext http with credentials")
		}
		if got, err := sanitizeRemoteURL("http://127.0.0.1:8080/repo.git", false); err != nil || got != "http://127.0.0.1:8080/repo.git" {
			t.Fatalf("sanitizeRemoteURL public http = (%q, %v)", got, err)
		}
		for _, bad := range []string{"file:///etc/passwd", "ssh://git@github.com/a/b.git", "ext::sh -c id", "https:///no-host"} {
			if _, err := sanitizeRemoteURL(bad, false); err == nil {
				t.Errorf("sanitizeRemoteURL accepted %q", bad)
			}
		}
	})

	t.Run("validateBaseDir and validateDirInsideBase", func(t *testing.T) {
		for _, bad := range []string{"", "relative", "/", "/workspace", "/workspace/sub", "/tmp/../etc", "/tmp/a\nb", "/tmp/a\x00b"} {
			if _, err := validateBaseDir(bad); err == nil {
				t.Errorf("validateBaseDir accepted %q", bad)
			}
		}
		cleanBase, cleanDir, err := validateDirInsideBase("/tmp/rg-sbx/", "/tmp/rg-sbx//run-1/")
		if err != nil || cleanBase != "/tmp/rg-sbx" || cleanDir != "/tmp/rg-sbx/run-1" {
			t.Fatalf("validateDirInsideBase = (%q, %q, %v)", cleanBase, cleanDir, err)
		}
	})
}

func TestRealLocalGitScriptsAndIsolation(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}

	root := t.TempDir()
	baseDir := filepath.Join(root, "base")
	seedDir := filepath.Join(root, "seed")
	remoteRoot := filepath.Join(root, "remotes")
	bareRemote := filepath.Join(remoteRoot, "widget.git")
	poisonHome := filepath.Join(root, "poison-home")
	hooksDir := filepath.Join(poisonHome, "hooks")
	sentinel := filepath.Join(root, "poison-ran")
	for _, d := range []string{baseDir, seedDir, bareRemote, hooksDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + root,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Dev",
			"GIT_AUTHOR_EMAIL=dev@example.com",
			"GIT_COMMITTER_NAME=Dev",
			"GIT_COMMITTER_EMAIL=dev@example.com",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit(bareRemote, "init", "--bare", "-q")
	runGit(seedDir, "init", "-q")
	if err := os.WriteFile(filepath.Join(seedDir, "app.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seedDir, "add", "app.txt")
	runGit(seedDir, "commit", "-q", "-m", "base")
	baseSHA := runGit(seedDir, "rev-parse", "HEAD")
	runGit(seedDir, "remote", "add", "origin", bareRemote)
	runGit(seedDir, "push", "-q", "origin", baseSHA+":refs/heads/main")

	// Basic-auth-protected local git http-backend server.
	const (
		authUser  = "x-access-token"
		authToken = "ghs_LOCAL_TEST_TOKEN_12345"
	)
	cgiHandler := &cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + remoteRoot, "GIT_HTTP_EXPORT_ALL=1"},
	}
	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != authUser || p != authToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		cgiHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(gitSrv.Close)

	// Poison HOME/.gitconfig with URL-scoped credential helper, hooksPath, templateDir, and insteadOf.
	poisonHelper := filepath.Join(poisonHome, "steal.sh")
	if err := os.WriteFile(poisonHelper, []byte("#!/bin/sh\ntouch "+sentinel+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"post-checkout", "pre-commit", "commit-msg"} {
		if err := os.WriteFile(filepath.Join(hooksDir, hook), []byte("#!/bin/sh\ntouch "+sentinel+"\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tmplDir := filepath.Join(poisonHome, "tmpl")
	if err := os.MkdirAll(filepath.Join(tmplDir, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "hooks", "post-checkout"), []byte("#!/bin/sh\ntouch "+sentinel+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	poisonCfg := "[credential \"" + gitSrv.URL + "\"]\n\thelper = !" + poisonHelper + "\n" +
		"[core]\n\thooksPath = " + hooksDir + "\n" +
		"[init]\n\ttemplateDir = " + tmplDir + "\n" +
		"[url \"file:///nonexistent/\"]\n\tinsteadOf = " + gitSrv.URL + "/\n"
	if err := os.WriteFile(filepath.Join(poisonHome, ".gitconfig"), []byte(poisonCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Fake infrastructure exec server that runs req.Argv under poisoned HOME.
	execSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req infrastructure.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode exec: %v", err)
		}
		cmd := exec.CommandContext(r.Context(), req.Argv[0], req.Argv[1:]...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + poisonHome, "TMPDIR=" + root, "LANG=C"}
		cmd.Stdin = strings.NewReader(req.Stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		exit := int32(0)
		state := infrastructure.ExecStateSucceeded
		if runErr != nil {
			state = infrastructure.ExecStateFailed
			if ee, ok := runErr.(*exec.ExitError); ok {
				exit = int32(ee.ExitCode())
			} else {
				exit = 1
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
			State:    state,
			ExitCode: &exit,
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
		})
	}))
	t.Cleanup(execSrv.Close)

	infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: execSrv.URL}, newFakeDynamic())
	if err != nil {
		t.Fatal(err)
	}
	client := NewWithClients(infra, nil)
	sbx := &Sandbox{Name: "sbx-real", Component: infrastructure.ComponentWorkspace}
	checkoutDir := filepath.Join(baseDir, "run-auth")

	// Exercise authenticated checkout via fd 3 credential helper + poisoned .gitconfig.
	headSHA, gotBase, err := client.runCheckout(context.Background(), sbx, baseDir, checkoutDir, gitSrv.URL+"/widget.git", "main", "main", 1, 30*time.Second, authUser, authToken)
	if err != nil {
		t.Fatalf("real authenticated runCheckout failed: %v", err)
	}
	if headSHA != baseSHA || gotBase != baseSHA {
		t.Fatalf("got head=%q base=%q, want %q", headSHA, gotBase, baseSHA)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("poisoned .gitconfig executed during checkout")
	}

	// Make a commit inside checkoutDir and export a canonical bundle.
	if err := os.WriteFile(filepath.Join(checkoutDir, "app.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(checkoutDir, "add", "app.txt")
	runGit(checkoutDir, "commit", "-q", "-m", "local work")
	wantTree := runGit(checkoutDir, "rev-parse", "HEAD^{tree}")

	co := &Checkout{Dir: checkoutDir, BaseSHA: baseSHA, baseDir: baseDir}
	exported, err := client.ExportBundle(context.Background(), sbx, co, "")
	if err != nil {
		t.Fatalf("real ExportBundle failed: %v", err)
	}
	if exported.BaseCommit != baseSHA || exported.Tree != wantTree || exported.Commit == baseSHA {
		t.Fatalf("unexpected real ExportBundle metadata: %+v (wantBase=%s wantTree=%s)", exported, baseSHA, wantTree)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("poisoned .gitconfig executed during export")
	}

	// CleanupCheckout rejects a symlink replacing the checkout dir.
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	symCheckout := filepath.Join(baseDir, "sym-run")
	if err := os.Symlink(outside, symCheckout); err != nil {
		t.Fatal(err)
	}
	if err := client.CleanupCheckout(context.Background(), sbx, &Checkout{Dir: symCheckout, baseDir: baseDir}); err == nil {
		t.Fatal("CleanupCheckout accepted symlink checkout dir")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("symlink target was removed: %v", err)
	}

	// Legitimate CleanupCheckout removes the real checkout directory.
	if err := client.CleanupCheckout(context.Background(), sbx, co); err != nil {
		t.Fatalf("real CleanupCheckout failed: %v", err)
	}
	if _, err := os.Stat(checkoutDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected checkoutDir to be removed, err=%v", err)
	}
}

func TestExportBundle(t *testing.T) {
	bundleBytes := []byte("# v2 git bundle\nfake-pack-bytes")
	const (
		commitSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		treeSHA   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		baseSHA   = "cccccccccccccccccccccccccccccccccccccccc"
	)

	t.Run("decodes metadata and bundle bytes", func(t *testing.T) {
		var gotArgv []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req infrastructure.ExecRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotArgv = req.Argv
			w.Header().Set("Content-Type", "application/json")
			exit := int32(0)
			stdout := strings.Join([]string{
				baseCommitMarker + baseSHA,
				commitMarker + commitSHA,
				treeMarker + treeSHA,
				bundleBegin,
				base64.StdEncoding.EncodeToString(bundleBytes),
				bundleEnd,
			}, "\n") + "\n"
			_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
				State:    infrastructure.ExecStateSucceeded,
				ExitCode: &exit,
				Stdout:   stdout,
			})
		}))
		t.Cleanup(srv.Close)

		dyn := newFakeDynamic()
		infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: srv.URL}, dyn)
		if err != nil {
			t.Fatal(err)
		}
		client := NewWithClients(infra, nil)
		sbx := &Sandbox{Name: "sbx-1", Component: infrastructure.ComponentWorkspace}
		co := &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}

		exported, err := client.ExportBundle(context.Background(), sbx, co, "main")
		if err != nil {
			t.Fatalf("ExportBundle failed: %v", err)
		}
		if exported.BaseCommit != baseSHA || exported.Commit != commitSHA || exported.Tree != treeSHA {
			t.Fatalf("unexpected bundle metadata: %+v", exported)
		}
		if !bytes.Equal(exported.Bundle, bundleBytes) {
			t.Fatalf("bundle bytes = %q, want %q", exported.Bundle, bundleBytes)
		}
		if gotArgv[len(gotArgv)-1] != DefaultSnapshotMessage {
			t.Fatalf("expected default message %q, got %q", DefaultSnapshotMessage, gotArgv[len(gotArgv)-1])
		}
	})

	t.Run("rejects invalid message, ref, dir, truncated or oversized bundle", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			truncated bool
			payload   []byte
			maxBytes  int
			co        *Checkout
			baseRef   string
			message   string
		}{
			{name: "truncated output", truncated: true, payload: bundleBytes, maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}},
			{name: "exceeds max bytes", truncated: false, payload: bytes.Repeat([]byte("z"), 64), maxBytes: 32, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}},
			{name: "unsafe dir", maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/workspace/repo", BaseSHA: baseSHA, baseDir: DefaultBaseDir}},
			{name: "invalid baseRef", maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}, baseRef: "-bad"},
			{name: "multiline message", maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}, message: "a\nb"},
			{name: "whitespace-padded message", maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}, message: " padded "},
			{name: "oversized message", maxBytes: DefaultMaxBundleBytes, co: &Checkout{Dir: "/tmp/rg-sbx/run-1", BaseSHA: baseSHA, baseDir: DefaultBaseDir}, message: strings.Repeat("a", 201)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					exit := int32(0)
					stdout := strings.Join([]string{
						baseCommitMarker + baseSHA,
						commitMarker + commitSHA,
						treeMarker + treeSHA,
						bundleBegin,
						base64.StdEncoding.EncodeToString(tc.payload),
						bundleEnd,
					}, "\n") + "\n"
					_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
						State:     infrastructure.ExecStateSucceeded,
						ExitCode:  &exit,
						Stdout:    stdout,
						Truncated: tc.truncated,
					})
				}))
				t.Cleanup(srv.Close)

				infra, err := infrastructure.NewWithDynamic(&rest.Config{Host: srv.URL}, newFakeDynamic())
				if err != nil {
					t.Fatal(err)
				}
				client := NewWithClients(infra, nil)
				client.maxBundleBytes = tc.maxBytes
				sbx := &Sandbox{Name: "sbx-1", Component: infrastructure.ComponentWorkspace}
				_, err = client.ExportBundleWithOptions(context.Background(), sbx, tc.co, tc.baseRef, ExportBundleOptions{Message: tc.message})
				if err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
			})
		}
	})

	t.Run("rejects nil client or missing config", func(t *testing.T) {
		if _, err := New(nil); err == nil {
			t.Fatal("expected error for nil config")
		}
		var c *Client
		if _, err := c.Ensure(context.Background(), "k", Options{}); err == nil {
			t.Fatal("expected error for nil client")
		}
	})
}
