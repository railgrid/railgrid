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

package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	policy "github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/builtinskills"
	"github.com/railgrid/railgrid/pkg/addons/ai/sharedskills"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// as serves one verb as kcp would forward it for who.
func (f fixture) as(t *testing.T, who, method, resource, name, verb, tail, query string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil {
		body = &bytes.Buffer{}
	}
	r := httptest.NewRequest(method, "/?"+query, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: resource, Name: name, Verb: verb, Tail: tail,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: who})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func upload(t *testing.T, filename, contentType string, data []byte, fields map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	header := map[string][]string{
		"Content-Disposition": {`form-data; name="file"; filename="` + filename + `"`},
		"Content-Type":        {contentType},
	}
	part, err := mw.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	return &body, mw.FormDataContentType()
}

func TestAttachments(t *testing.T) {
	f := newFixture(agent())
	blobs := objectstore.NewMemory()
	f.server.opts.Attachments = &policy.Service{Turns: f.turns, Blobs: blobs}

	body, ct := upload(t, "notes.md", "text/markdown", []byte("# hello"), map[string]string{"sessionID": "s1", "clientAttachmentID": "att-1"})
	w := f.as(t, "alice", http.MethodPost, "agents", "helper", "attachments", "", "", body, ct)
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	var receipt policy.Receipt
	_ = json.Unmarshal(w.Body.Bytes(), &receipt)
	if receipt.ID != "att-1" || receipt.Filename != "notes.md" || receipt.ContentType != "text/markdown" || receipt.SizeBytes != 7 || len(receipt.SHA256) != 64 {
		t.Errorf("receipt %+v", receipt)
	}
	// The same upload again is the same receipt.
	body, ct = upload(t, "notes.md", "text/markdown", []byte("# hello"), map[string]string{"sessionID": "s1", "clientAttachmentID": "att-1"})
	if w := f.as(t, "alice", http.MethodPost, "agents", "helper", "attachments", "", "", body, ct); w.Code != http.StatusOK {
		t.Errorf("a retried upload: %d %s", w.Code, w.Body)
	}
	// A mislabeled image is refused.
	body, ct = upload(t, "cat.png", "image/png", []byte("not a png at all"), map[string]string{"sessionID": "s1"})
	if w := f.as(t, "alice", http.MethodPost, "agents", "helper", "attachments", "", "", body, ct); w.Code != http.StatusBadRequest {
		t.Errorf("a fake png: %d %s", w.Code, w.Body)
	}

	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
	var list attachmentList
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if w.Code != http.StatusOK || len(list.Items) != 1 || list.InputCapabilities == nil || !list.InputCapabilities.Attachments {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	// Another caller sees nothing of alice's.
	w = f.as(t, "bob", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Items) != 0 {
		t.Errorf("bob lists %d of alice's", len(list.Items))
	}
	if w := f.as(t, "bob", http.MethodGet, "agents", "helper", "attachments", "att-1", "sessionID=s1", nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("bob reads alice's: %d", w.Code)
	}

	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "att-1", "sessionID=s1", nil, "")
	if w.Code != http.StatusOK || w.Body.String() != "# hello" || w.Header().Get("Content-Type") != "text/markdown" || !strings.Contains(w.Header().Get("Content-Disposition"), "notes.md") {
		t.Errorf("read: %d %q %v", w.Code, w.Body, w.Header())
	}
	if w := f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "att-1", "", nil, ""); w.Code != http.StatusBadRequest {
		t.Errorf("read without a session: %d", w.Code)
	}
	if w := f.as(t, "alice", http.MethodDelete, "agents", "helper", "attachments", "att-1", "sessionID=s1", nil, ""); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
	if blobs.Len() != 0 {
		t.Errorf("%d blobs after the delete", blobs.Len())
	}
	if w := f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "att-1", "sessionID=s1", nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("read after delete: %d", w.Code)
	}
}

func TestAttachmentsWithoutStorage(t *testing.T) {
	f := newFixture(agent())
	if w := f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, ""); w.Code != http.StatusNotImplemented {
		t.Errorf("no storage: %d", w.Code)
	}
}

func TestHarnessInputCapabilities(t *testing.T) {
	// Model agent supports steering.
	modelAgent := agent()
	fModel := newFixture(modelAgent)
	fModel.server.opts.Attachments = &policy.Service{Turns: fModel.turns, Blobs: objectstore.NewMemory()}
	wModel := fModel.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
	if wModel.Code != http.StatusOK {
		t.Fatalf("model list: %d %s", wModel.Code, wModel.Body)
	}
	var modelList attachmentList
	if err := json.Unmarshal(wModel.Body.Bytes(), &modelList); err != nil {
		t.Fatalf("decode model: %v", err)
	}
	if caps := modelList.InputCapabilities; caps == nil || !caps.Attachments || !caps.Skills || !caps.Resources || !caps.Steer {
		t.Fatalf("model InputCapabilities = %+v, want all true", caps)
	}

	// All ACP harness agents (claude, codex, antigravity) enable attachments and steering.
	for _, tc := range []struct {
		name    string
		harness agentsv1alpha1.HarnessName
	}{
		{"claude", agentsv1alpha1.HarnessClaude},
		{"codex", agentsv1alpha1.HarnessCodex},
		{"antigravity", agentsv1alpha1.HarnessAntigravity},
	} {
		hAgent := agent()
		hAgent.Spec.Runtime = agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				Harness: tc.harness,
			},
		}
		f := newFixture(hAgent)
		f.server.opts.Attachments = &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()}
		w := f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s list: %d %s", tc.name, w.Code, w.Body)
		}
		var list attachmentList
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode %s: %v", tc.name, err)
		}
		if caps := list.InputCapabilities; caps == nil || !caps.Attachments || !caps.Skills || !caps.Resources || !caps.Steer || caps.Reason != "" {
			t.Fatalf("%s harness InputCapabilities = %+v, want attachments=true skills=true resources=true steer=true reason=\"\"", tc.name, caps)
		}
		// Upload and list round-trip on a harness agent.
		var body bytes.Buffer
		mp := multipart.NewWriter(&body)
		_ = mp.WriteField("sessionID", "s1")
		part, err := mp.CreateFormFile("file", "note.txt")
		if err != nil {
			t.Fatalf("%s form file: %v", tc.name, err)
		}
		_, _ = part.Write([]byte("hello harness"))
		_ = mp.Close()
		up := f.as(t, "alice", http.MethodPost, "agents", "helper", "attachments", "", "", &body, mp.FormDataContentType())
		if up.Code != http.StatusCreated {
			t.Fatalf("%s upload: %d %s", tc.name, up.Code, up.Body)
		}
		w2 := f.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
		var list2 attachmentList
		if err := json.Unmarshal(w2.Body.Bytes(), &list2); err != nil {
			t.Fatalf("decode %s list2: %v", tc.name, err)
		}
		if len(list2.Items) != 1 || list2.InputCapabilities == nil || !list2.InputCapabilities.Attachments {
			t.Fatalf("%s list2 = %+v, want 1 item with attachments=true", tc.name, list2)
		}
	}

	// Harness agent without a resolvable harness provider fails closed.
	missingAgent := agent()
	missingAgent.Spec.Runtime = agentsv1alpha1.AgentRuntime{
		Type:    agentsv1alpha1.RuntimeHarness,
		Harness: &agentsv1alpha1.AgentHarnessRuntime{},
	}
	fMissing := newFixture(missingAgent)
	fMissing.server.opts.Attachments = &policy.Service{Turns: fMissing.turns, Blobs: objectstore.NewMemory()}
	wMissing := fMissing.as(t, "alice", http.MethodGet, "agents", "helper", "attachments", "", "sessionID=s1", nil, "")
	if wMissing.Code != http.StatusOK {
		t.Fatalf("missing list: %d %s", wMissing.Code, wMissing.Body)
	}
	var missingList attachmentList
	if err := json.Unmarshal(wMissing.Body.Bytes(), &missingList); err != nil {
		t.Fatalf("decode missing: %v", err)
	}
	if caps := missingList.InputCapabilities; caps == nil || caps.Attachments || !caps.Skills || !caps.Resources || caps.Steer || caps.Reason == "" {
		t.Fatalf("missing-provider harness InputCapabilities = %+v, want attachments=false skills=true resources=true steer=false reason!=\"\"", caps)
	}
}

func TestSkillCatalog(t *testing.T) {
	helper := agent()
	helper.Spec.Skills = []agentsv1alpha1.LocalObjectReference{{Name: "deploy"}}
	// The platform's skills, as `ai init` seeds them and a bound workspace
	// reads them.
	shared, err := sharedskills.Load(builtinskills.FS)
	if err != nil {
		t.Fatal(err)
	}
	objects := []client.Object{helper}
	for i := range shared {
		objects = append(objects, &shared[i])
	}
	f := newFixture(append(objects,
		&aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "deploy"}, Spec: aiv1alpha1.SkillSpec{
			Document:  "---\nname: deploy\ndescription: Ship it safely.\n---\nAlways run the checks.",
			Resources: []aiv1alpha1.SkillResource{{Name: "checks.md", Content: "make verify"}},
		}},
		&aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "review"}, Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: review\ndescription: Read the diff.\n---\nRead every line.",
		}},
	)...)
	w := f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-catalog", "", "", nil, "")
	var catalog skillCatalogResponse
	_ = json.Unmarshal(w.Body.Bytes(), &catalog)
	if w.Code != http.StatusOK || len(catalog.Skills) != 12 || catalog.CatalogDigest == "" {
		t.Fatalf("catalog: %d %s", w.Code, w.Body)
	}
	enabled := map[string]bool{}
	pinned := map[string]bool{}
	ids := map[string]string{}
	for _, s := range catalog.Skills {
		enabled[s.ID] = s.Enabled
		pinned[s.ID] = s.Pinned
		ids[s.ID] = s.ID
	}
	// Every skill of the workspace is on; the one the agent names is pinned.
	for _, wantEnabled := range []string{"system:build-app", "system:build-addon", "system:build-skill", "system:generative-ui", "system:grill-me", "system:humanize", "system:learn", "system:railgrid-auth", "system:railgrid-embed", "system:slide-design", "workspace:deploy", "workspace:review"} {
		if !enabled[wantEnabled] {
			t.Errorf("expected %s enabled in catalog; enabled=%v", wantEnabled, enabled)
		}
	}
	if !pinned["workspace:deploy"] || pinned["workspace:review"] || pinned["system:build-app"] {
		t.Errorf("expected only workspace:deploy pinned; pinned=%v", pinned)
	}
	id := ids["workspace:deploy"]

	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-detail", "", "skillID=system:build-app", nil, "")
	var buildAppDetail struct {
		skillView
		Instructions string `json:"instructions"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &buildAppDetail)
	if w.Code != http.StatusOK || !strings.Contains(buildAppDetail.Instructions, "simple-webapp") {
		t.Errorf("system:build-app detail: %d %s", w.Code, w.Body)
	}
	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-detail", "", "skillID=system:build-app&resource=templates.md", nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "simple-webapp") {
		t.Errorf("system:build-app resource templates.md: %d %s", w.Code, w.Body)
	}

	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-detail", "", "skillID="+id, nil, "")
	var detail struct {
		skillView
		Instructions string `json:"instructions"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &detail)
	if w.Code != http.StatusOK || !strings.Contains(detail.Instructions, "Always run the checks.") || len(detail.Resources) != 1 || detail.Resources[0].Content != "make verify" {
		t.Errorf("detail: %d %s", w.Code, w.Body)
	}
	w = f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-detail", "", "skillID="+id+"&resource=checks.md&offset=5", nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"content":"verify"`) {
		t.Errorf("a resource range: %d %s", w.Code, w.Body)
	}
	if w := f.as(t, "alice", http.MethodGet, "agents", "helper", "skill-detail", "", "skillID=nope", nil, ""); w.Code != http.StatusNotFound {
		t.Errorf("a missing skill: %d", w.Code)
	}
}

func TestRunTakesOptionsAndWaits(t *testing.T) {
	f := newFixture(agent())
	w := f.call(t, http.MethodPost, "agents", "helper", "run", "",
		`{"task":"count","resultSchema":{"type":"object"},"callback":{"url":"https://example.com/done","secret":"s"},"idempotencyKey":"k"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	var out runResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	opts, ok, _ := f.server.opts.Store.GetRunOptions(context.Background(), fakes.Cluster, out.RunID)
	if !ok || string(opts.ResultSchema) != `{"type":"object"}` || opts.Callback == nil || opts.Callback.Secret != "s" {
		t.Errorf("options kept: %+v, %v", opts, ok)
	}
	input, _, _ := f.server.opts.Store.GetRunInput(context.Background(), fakes.Cluster, out.RunID)
	if !strings.HasPrefix(input, "count") || !strings.Contains(input, "JSON Schema") {
		t.Errorf("the task does not carry the schema: %q", input)
	}
	for _, bad := range []string{
		`{"task":"x","resultSchema":{"$ref":"https://example.com/s"}}`,
		`{"task":"x","callback":{"url":"ftp://example.com"}}`,
		`{"task":"x","wait":-1}`,
	} {
		if w := f.call(t, http.MethodPost, "agents", "helper", "run", "", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}

	// A settled run is answered at once by wait.
	run := &agentsv1alpha1.Run{}
	_ = f.client.Get(context.Background(), client.ObjectKey{Name: out.RunID}, run)
	run.Status.Phase = agentsv1alpha1.RunPhaseSucceeded
	if err := f.client.Status().Update(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	w = f.call(t, http.MethodGet, "runs", out.RunID, "wait", "", "")
	var waited agentsv1alpha1.Run
	_ = json.Unmarshal(w.Body.Bytes(), &waited)
	if w.Code != http.StatusOK || waited.Status.Phase != agentsv1alpha1.RunPhaseSucceeded {
		t.Errorf("wait: %d %s", w.Code, w.Body)
	}
	// And by a run asked again with its key and a wait.
	w = f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"count","idempotencyKey":"k","wait":5}`)
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || out.Run == nil || out.Phase != agentsv1alpha1.RunPhaseSucceeded {
		t.Errorf("a waited run: %d %s", w.Code, w.Body)
	}

	// Harness run rejects invalid model IDs at admission.
	hAgent := agent()
	hAgent.Spec.Runtime = agentsv1alpha1.AgentRuntime{
		Type: agentsv1alpha1.RuntimeHarness,
		Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness: agentsv1alpha1.HarnessClaude,
		},
	}
	fh := newFixture(hAgent)
	if w := fh.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"x","model":"opus\nbad"}`); w.Code != http.StatusBadRequest {
		t.Errorf("invalid harness run model: %d %s, want 400", w.Code, w.Body)
	}
	if w := fh.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"x","model":"`+strings.Repeat("a", 254)+`"}`); w.Code != http.StatusBadRequest {
		t.Errorf("oversized harness run model: %d %s, want 400", w.Code, w.Body)
	}
}
