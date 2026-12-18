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
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// aiBinaryEnv names the ai add-on binary under test.
	aiBinaryEnv     = "RAILGRID_AI_BIN"
	defaultAIBinary = "../../bin/railgrid-ai"
	aiExport        = "ai.providers.railgrid.ai"

	// aiAddon is the core add-on the hub under test is started with, and
	// aiWorkspace where the hub keeps it.
	aiAddon     = "ai"
	aiWorkspace = "root:railgrid:system:addons:" + aiAddon
	aiAPI       = "/apis/ai.railgrid.ai/v1alpha1"
)

var (
	modelProvidersGVR = schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "modelproviders"}
	modelsGVR         = schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "models"}
	skillsGVR         = schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "skills"}
	sharedSkillsGVR   = schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "sharedskills"}
	skillSettingsGVR  = schema.GroupVersionResource{Group: "ai.railgrid.ai", Version: "v1alpha1", Resource: "skillsettings"}
)

// fakeOpenAI is the slice of an OpenAI-compatible server the add-on calls:
// GET /v1/models, and a Switchboard's GET /v1/usage, for the one key it
// accepts.
func fakeOpenAI(key string, models ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" && r.URL.Path != "/v1/usage" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key"}}`))
			return
		}
		if r.URL.Path == "/v1/usage" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"usage","unit":"quota_tokens","limit":1000,"used":250,"remaining":750,"window":{"type":"Fixed","period_seconds":86400,"reset_time":"2030-01-01T00:00:00Z"}}`))
			return
		}
		var data []map[string]string
		for _, id := range models {
			data = append(data, map[string]string{"id": id, "object": "model"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	})
}

// TestAIAddon installs ai as a core add-on, the way whoever operates the
// platform does, and takes a model as far as it goes against a fake
// OpenAI-compatible server: `init` into the workspace the hub keeps for it, a
// workspace binding it from the catalog, a ModelProvider whose key the server
// probes once its labelled Secret is there, a Model validated against the
// models the provider listed, the test verb reaching the server through kcp
// for a saved provider and for a draft, and the workspace's MCP endpoint
// listing the model. A second organization binds the same export and sees
// nothing of the first.
func TestAIAddon(t *testing.T) {
	binary := os.Getenv(aiBinaryEnv)
	if binary == "" {
		binary = defaultAIBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no ai binary (%v). Run `make e2e`, or build it and set %s.", err, aiBinaryEnv)
	}

	alice := as(t, "e2e-alice")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "AI")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if slices.Contains(catalog(t, alice, scope), "AI") {
		t.Fatal("the catalog offers AI before init")
	}

	// init, as the platform's operator: kcp's admin kubeconfig, pointed at
	// the add-on's workspace.
	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	serveKubeconfig := filepath.Join(dir, "serve.kubeconfig")
	kubeconfig, err := clientcmd.LoadFromFile(hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	current := kubeconfig.Contexts[kubeconfig.CurrentContext]
	admin := kubeconfig.Clusters[current.Cluster].DeepCopy()
	admin.Server = hub.url + "/clusters/" + aiWorkspace
	kubeconfig.Clusters["addon"] = admin
	kubeconfig.Contexts["addon"] = &clientcmdapi.Context{Cluster: "addon", AuthInfo: current.AuthInfo}
	kubeconfig.CurrentContext = "addon"
	if err := clientcmd.WriteToFile(*kubeconfig, authorKubeconfig); err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	server := addonURL(ports[0])
	init := exec.CommandContext(ctx, binary, "init", "--url", server, "--write-kubeconfig", serveKubeconfig)
	init.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("ai init: %v\n%s", err, out)
	}

	if !slices.Contains(catalog(t, alice, scope), "AI") {
		t.Fatalf("the catalog after init is %v, want AI in it", catalog(t, alice, scope))
	}
	apiBindings := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	bind := func(who *caller, scope, cluster string) {
		t.Helper()
		if _, err := who.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", aiAddon, nil), metav1.CreateOptions{}); err != nil {
			t.Fatalf("binding the ai add-on in %s: %v", scope, err)
		}
		wait(t, "the binding in "+scope+" to be bound with its permission claims applied", func(ctx context.Context) (bool, error) {
			binding, err := kcpAdmin(t, cluster).Resource(apiBindings).Get(ctx, aiAddon, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			// Claims apply before the bound APIs are established; until
			// the binding is Bound, requests for its resources are denied.
			if phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase"); phase != "Bound" {
				return false, nil
			}
			applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
			export, err := kcpAdmin(t, aiWorkspace).Resource(apiExportsGVR).Get(ctx, aiExport, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			declared, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
			return len(declared) > 0 && len(applied) == len(declared), nil
		})
	}
	bind(alice, scope, teamCluster)
	entry(t, alice, aiWorkspace, false)

	// The model server the providers of this test point at.
	openai := httptest.NewServer(fakeOpenAI("sk-alice", "gpt-5", "gpt-5-mini"))
	t.Cleanup(openai.Close)

	logFile, err := os.Create(filepath.Join(dir, "ai.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.Command(binary, "serve")
	serve.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		"RAILGRID_PROVIDER_KUBECONFIG="+serveKubeconfig,
		// The fake model server is on loopback, which the add-on refuses
		// to dial unless told otherwise.
		"RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=true",
	)
	serve.Env = append(serve.Env, addonServing("ai")...)
	serve.Stdout, serve.Stderr = logFile, logFile
	if err := serve.Start(); err != nil {
		t.Fatalf("starting the ai server: %v", err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGTERM)
		_ = serve.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the ai server log:\n%s", tail(logFile.Name(), 40))
		}
	})
	addonUIServedThroughKCP(t, aiAddon, aiWorkspace, "ai.railgrid.ai", server)

	// A provider first, its key after: Ready waits for the Secret, and the
	// Secret's arrival (a watch, not a timer) is what makes it Ready.
	providers := alice.cluster(t, teamCluster).Resource(modelProvidersGVR)
	if _, err := providers.Create(ctx, object("ai.railgrid.ai/v1alpha1", "ModelProvider", "gateway", map[string]any{
		"type": "openai-compatible", "baseURL": openai.URL + "/v1", "secretRef": map[string]any{"name": "gateway-key"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a ModelProvider: %v", err)
	}
	var provider *unstructured.Unstructured
	wait(t, "the server to say the provider's Secret is missing", func(ctx context.Context) (bool, error) {
		provider, err = providers.Get(ctx, "gateway", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return slices.Contains(conditions(provider), "Ready=False/SecretUnresolved"), fmt.Errorf("conditions: %v", conditions(provider))
	})
	if _, err := alice.kube(t, teamCluster).CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway-key", Labels: map[string]string{"railgrid.ai/owner": "ai"}},
		StringData: map[string]string{"apiKey": "sk-alice"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the provider's Secret: %v", err)
	}
	wait(t, "the server to probe the provider", func(ctx context.Context) (bool, error) {
		provider, err = providers.Get(ctx, "gateway", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return conditionTrue(provider, "Ready"), fmt.Errorf("conditions: %v", conditions(provider))
	})
	if listed, _, _ := unstructured.NestedStringSlice(provider.Object, "status", "models"); !slices.Equal(listed, []string{"gpt-5", "gpt-5-mini"}) {
		t.Fatalf("the provider lists %v, want what the server serves", listed)
	}

	// A Model the provider serves is Ready; one it does not is not, and says
	// why.
	models := alice.cluster(t, teamCluster).Resource(modelsGVR)
	for name, id := range map[string]string{"gpt-5": "gpt-5", "gpt-9": "gpt-9"} {
		if _, err := models.Create(ctx, object("ai.railgrid.ai/v1alpha1", "Model", name, map[string]any{
			"providerRef": map[string]any{"name": "gateway"}, "model": id, "default": true,
		}), metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating Model %s: %v", name, err)
		}
	}
	wait(t, "the server to validate the models", func(ctx context.Context) (bool, error) {
		served, err := models.Get(ctx, "gpt-5", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		unserved, err := models.Get(ctx, "gpt-9", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return conditionTrue(served, "Ready") && slices.Contains(conditions(unserved), "Ready=False/ModelNotServed") &&
				conditionTrue(served, "Default") && slices.Contains(conditions(unserved), "Default=False/DefaultOverridden"),
			fmt.Errorf("gpt-5: %v, gpt-9: %v", conditions(served), conditions(unserved))
	})

	// The test verb is a request to kcp, which forwards it to the server.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	verb := func(path, token string, input map[string]any) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"input": input})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, hub.url+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		raw, _ := io.ReadAll(resp.Body)
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		return resp.StatusCode, envelope
	}
	testSaved := "/clusters/" + teamCluster + aiAPI + "/modelproviders/gateway/test"
	var envelope map[string]any
	wait(t, "kcp to forward the test verb to the server", func(context.Context) (bool, error) {
		code, got := verb(testSaved, alice.token, map[string]any{})
		envelope = got
		return code == http.StatusOK, fmt.Errorf("test answered %d: %v", code, got)
	})
	if result, _ := envelope["result"].(map[string]any); fmt.Sprint(result["models"]) != "[gpt-5 gpt-5-mini]" {
		t.Fatalf("test = %v, want the server's models", envelope)
	}
	// A draft is tested before it is saved, under a name not taken yet; a
	// wrong key is refused by the provider, and says so.
	testDraft := "/clusters/" + teamCluster + aiAPI + "/modelproviders/not-saved/test"
	draft := map[string]any{"type": "openai-compatible", "baseURL": openai.URL + "/v1", "apiKey": "sk-wrong"}
	if code, got := verb(testDraft, alice.token, draft); code != http.StatusBadGateway || !strings.Contains(fmt.Sprint(got["error"]), "401") {
		t.Fatalf("a draft with a wrong key: %d %v, want 502 naming the provider's 401", code, got)
	}
	draft["apiKey"] = "sk-alice"
	if code, got := verb(testDraft, alice.token, draft); code != http.StatusOK {
		t.Fatalf("a draft with the right key: %d %v", code, got)
	}

	// The usage verb is forwarded the same way, and asks the provider what is
	// left of the saved key's allowance.
	usageSaved := "/clusters/" + teamCluster + aiAPI + "/modelproviders/gateway/usage"
	wait(t, "kcp to forward the usage verb to the server", func(context.Context) (bool, error) {
		code, got := verb(usageSaved, alice.token, map[string]any{})
		envelope = got
		return code == http.StatusOK, fmt.Errorf("usage answered %d: %v", code, got)
	})
	usage, _ := envelope["result"].(map[string]any)
	windows, _ := usage["windows"].([]any)
	if usage["supported"] != true || usage["source"] != "switchboard" || len(windows) != 1 {
		t.Fatalf("usage = %v, want the provider's allowance", envelope)
	}
	if window, _ := windows[0].(map[string]any); fmt.Sprint(window["remaining"]) != "750" || window["renewal"] != "fixed" {
		t.Fatalf("usage = %v, want 750 left of a fixed window", envelope)
	}

	// The workspace's MCP endpoint lists the models, as the caller.
	aiMCP := "/clusters/" + teamCluster + aiAPI + "/mcp"
	var session *mcp.ClientSession
	wait(t, "kcp to forward the workspace's MCP endpoint to the server", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, alice, aiMCP)
		if err != nil {
			return false, err
		}
		session = s
		return true, nil
	})
	defer session.Close() //nolint:errcheck
	for _, want := range []string{"list_models", "list_skills", "get_skill", "list_tool_connections"} {
		if tools := mcpTools(t, session); !slices.Contains(tools, want) {
			t.Fatalf("the workspace's MCP tools are %v, want %s among them", tools, want)
		}
	}
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_models", Arguments: map[string]any{}})
	if err != nil || listed.IsError {
		t.Fatalf("list_models: %v %+v", err, listed)
	}
	if text := mcpText(listed); !strings.Contains(text, `"gpt-5"`) || !strings.Contains(text, `"default":true`) {
		t.Fatalf("list_models = %s, want gpt-5 as the default", text)
	}

	// The platform's skills: SharedSkills init seeded into the add-on's own
	// workspace, which the workspace that bound the add-on lists through
	// kcp's cache, and cannot write.
	sharedSkills := alice.cluster(t, teamCluster).Resource(sharedSkillsGVR)
	wait(t, "the workspace to list the platform's skills from kcp's cache", func(ctx context.Context) (bool, error) {
		list, err := sharedSkills.List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		var names []string
		for _, item := range list.Items {
			names = append(names, item.GetName())
		}
		return slices.Contains(names, "build-app") && slices.Contains(names, "grill-me"), fmt.Errorf("the workspace lists the SharedSkills %v", names)
	})
	if _, err := sharedSkills.Create(ctx, object("ai.railgrid.ai/v1alpha1", "SharedSkill", "mine", map[string]any{
		"document": "---\nname: mine\ndescription: Not the platform's.\n---\nbody",
	}), metav1.CreateOptions{}); err == nil {
		t.Fatal("a workspace wrote one of the platform's skills")
	}

	// The workspace's catalog, as the add-on's MCP tools resolve it for the
	// caller: the platform's skills and the workspace's own, each on until
	// the workspace's SkillSettings turn it off.
	if _, err := alice.cluster(t, teamCluster).Resource(skillsGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "Skill", "house-style", map[string]any{
		"document": "---\nname: house-style\ndescription: How we write.\ntags: [writing]\n---\nShort sentences.",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Skill: %v", err)
	}
	enabledSkills := func() (map[string]bool, string) {
		t.Helper()
		listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_skills", Arguments: map[string]any{}})
		if err != nil || listed.IsError {
			t.Fatalf("list_skills: %v %+v", err, listed)
		}
		var out struct {
			Skills []struct {
				ID      string   `json:"id"`
				Source  string   `json:"source"`
				Tags    []string `json:"tags"`
				Enabled bool     `json:"enabled"`
			} `json:"skills"`
		}
		text := mcpText(listed)
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("list_skills = %s: %v", text, err)
		}
		enabled := map[string]bool{}
		for _, skill := range out.Skills {
			enabled[skill.ID] = skill.Enabled
			if skill.ID == "workspace:house-style" && (skill.Source != "user" || !slices.Equal(skill.Tags, []string{"writing"})) {
				t.Fatalf("the workspace's skill is listed as %+v", skill)
			}
		}
		return enabled, text
	}
	wait(t, "the catalog to list the platform's and the workspace's skills, on", func(context.Context) (bool, error) {
		enabled, text := enabledSkills()
		return enabled["system:build-app"] && enabled["system:grill-me"] && enabled["workspace:house-style"], fmt.Errorf("list_skills = %s", text)
	})
	if _, err := alice.cluster(t, teamCluster).Resource(skillSettingsGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "SkillSettings", "other", nil), metav1.CreateOptions{}); err == nil {
		t.Fatal("a workspace has a second SkillSettings")
	}
	if _, err := alice.cluster(t, teamCluster).Resource(skillSettingsGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "SkillSettings", "default", map[string]any{
		"overrides": []any{
			map[string]any{"id": "system:grill-me", "enabled": false},
			map[string]any{"id": "workspace:house-style", "enabled": false},
		},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the workspace's SkillSettings: %v", err)
	}
	wait(t, "the workspace's SkillSettings to turn the two skills off", func(context.Context) (bool, error) {
		enabled, text := enabledSkills()
		_, platform := enabled["system:grill-me"]
		_, own := enabled["workspace:house-style"]
		return platform && own && !enabled["system:grill-me"] && !enabled["workspace:house-style"] && enabled["system:build-app"], fmt.Errorf("list_skills = %s", text)
	})
	read, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_skill", Arguments: map[string]any{"name": "system:build-app"}})
	if err != nil || read.IsError || !strings.Contains(mcpText(read), "templates.md") {
		t.Fatalf("get_skill system:build-app: %v %s, want its instructions and files", err, mcpText(read))
	}
	// A skill the workspace turned off is listed as off, and not read.
	if off, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_skill", Arguments: map[string]any{"name": "system:grill-me"}}); err != nil || !off.IsError {
		t.Fatalf("get_skill of a skill that is turned off: %v %s, want it refused", err, mcpText(off))
	}

	// The same catalog through the hub's endpoint for the workspace, where
	// any agent finds skills with two tools, and where the console reads it
	// whole, the skills that are off included.
	workspaceMCP, err := mcpConnect(ctx, alice, "/services/mcp/clusters/"+teamCluster+"/mcp")
	if err != nil {
		t.Fatalf("connecting to the hub's MCP endpoint: %v", err)
	}
	defer workspaceMCP.Close() //nolint:errcheck
	if tools := mcpTools(t, workspaceMCP); !slices.Contains(tools, "skills_search") || !slices.Contains(tools, "skills_read") {
		t.Fatalf("the hub's MCP endpoint serves %v, want skills_search and skills_read", tools)
	}
	found, err := workspaceMCP.CallTool(ctx, &mcp.CallToolParams{Name: "skills_search", Arguments: map[string]any{"limit": 25}})
	if err != nil || found.IsError || !strings.Contains(mcpText(found), `"system:build-app"`) ||
		strings.Contains(mcpText(found), `"system:grill-me"`) || strings.Contains(mcpText(found), `"workspace:house-style"`) {
		t.Fatalf("skills_search through the hub: %v %s, want the skills that are on and not the two turned off", err, mcpText(found))
	}
	read, err = workspaceMCP.CallTool(ctx, &mcp.CallToolParams{Name: "skills_read", Arguments: map[string]any{"id": "system:build-app"}})
	if err != nil || read.IsError || !strings.Contains(mcpText(read), "templates.md") {
		t.Fatalf("skills_read system:build-app through the hub: %v %s, want its instructions and files", err, mcpText(read))
	}
	if off, err := workspaceMCP.CallTool(ctx, &mcp.CallToolParams{Name: "skills_read", Arguments: map[string]any{"id": "system:grill-me"}}); err != nil || !off.IsError {
		t.Fatalf("skills_read of a skill the workspace turned off: %v %s", err, mcpText(off))
	}
	catalogRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+"/services/mcp/clusters/"+teamCluster+"/skills", nil)
	if err != nil {
		t.Fatal(err)
	}
	catalogResponse, err := (&http.Client{Transport: &bearerTransport{token: alice.token}}).Do(catalogRequest)
	if err != nil {
		t.Fatalf("reading the skill catalog: %v", err)
	}
	var catalog struct {
		Skills []struct {
			ID      string `json:"id"`
			Source  string `json:"source"`
			Enabled bool   `json:"enabled"`
		} `json:"skills"`
	}
	err = json.NewDecoder(catalogResponse.Body).Decode(&catalog)
	_ = catalogResponse.Body.Close()
	if err != nil || catalogResponse.StatusCode != http.StatusOK {
		t.Fatalf("the skill catalog: %s %v", catalogResponse.Status, err)
	}
	inCatalog := map[string]bool{}
	for _, skill := range catalog.Skills {
		inCatalog[skill.ID+"/"+skill.Source] = skill.Enabled
	}
	if on, ok := inCatalog["system:build-app/platform"]; !ok || !on {
		t.Fatalf("the skill catalog = %v, want system:build-app on", inCatalog)
	}
	if on, ok := inCatalog["system:grill-me/platform"]; !ok || on {
		t.Fatalf("the skill catalog = %v, want system:grill-me listed and off", inCatalog)
	}
	if on, ok := inCatalog["workspace:house-style/user"]; !ok || on {
		t.Fatalf("the skill catalog = %v, want workspace:house-style listed and off", inCatalog)
	}

	// Another organization binds the same export and sees nothing of the
	// first: not its providers, not their verb.
	bob := as(t, "e2e-bob")
	bobOrg := createOrganization(t, bob, "AI too")
	bobTeam, bobCluster := firstWorkspace(t, bob, bobOrg)
	bind(bob, bobOrg+":"+bobTeam, bobCluster)
	if _, err := bob.cluster(t, teamCluster).Resource(modelProvidersGVR).Get(ctx, "gateway", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("one organization reading another's provider: got %v, want Forbidden", err)
	}
	if code, _ := verb(testSaved, bob.token, map[string]any{}); code == http.StatusOK {
		t.Fatal("bob tested a provider in alice's workspace")
	}
	if list, err := bob.cluster(t, bobCluster).Resource(modelProvidersGVR).List(ctx, metav1.ListOptions{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("bob's own workspace lists %v, %v; want no providers", list, err)
	}
	// The platform's skills are every workspace's; one workspace's settings
	// are its own.
	if list, err := bob.cluster(t, bobCluster).Resource(sharedSkillsGVR).List(ctx, metav1.ListOptions{}); err != nil || len(list.Items) == 0 {
		t.Fatalf("bob's workspace lists the SharedSkills %v, %v; want the platform's", list, err)
	}
	if list, err := bob.cluster(t, bobCluster).Resource(skillSettingsGVR).List(ctx, metav1.ListOptions{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("bob's workspace lists the SkillSettings %v, %v; want none", list, err)
	}
}
