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

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}

// attachmentCall serves the attachments verb as caller, tail and body
// as given.
func (f *fixture) attachmentCall(caller, method, tail string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	f.t.Helper()
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/projects/" + projectName + "/" + AttachmentsVerb
	if tail != "" {
		target += "/" + tail
	}
	if body == nil {
		body = &bytes.Buffer{}
	}
	r := httptest.NewRequest(method, target, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version,
		Resource: verbs.ProjectsResource, Name: projectName, Verb: AttachmentsVerb, Tail: tail})
	r = r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller}))
	w := httptest.NewRecorder()
	f.table.Serve(w, r, f)
	return w
}

func multipartFile(t *testing.T, filename, contentType string, data []byte, fields map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	h.Set("Content-Type", contentType)
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	return body, mw.FormDataContentType()
}

func (f *fixture) receipts(caller string) []attachmentReceipt {
	f.t.Helper()
	var out struct {
		Items []attachmentReceipt `json:"items"`
	}
	f.result(f.attachmentCall(caller, http.MethodGet, "", nil, ""), &out)
	return out.Items
}

// A person attaches a picture and a note, App Studio's receipts come back,
// only they see them, and a turn carrying the note shows it to the model
// inline and binds both to the session.
func TestAttachments(t *testing.T) {
	f := newFixture(t)

	body, ct := multipartFile(t, "shot.png", "image/png", pngBytes, map[string]string{"clientAttachmentID": "att-shot", "draft": "true"})
	w := f.attachmentCall("alice", http.MethodPost, "", body, ct)
	if w.Code != http.StatusCreated || !strings.HasSuffix(w.Header().Get("Location"), "/projects/shop/attachments/att-shot") {
		t.Fatalf("upload: %d %s, Location %q", w.Code, w.Body.String(), w.Header().Get("Location"))
	}
	var env struct {
		Result attachmentReceipt `json:"result"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if got := env.Result; got.ID != "att-shot" || got.Kind != "image" || !got.Draft || got.ExpiresAt == nil || got.ContentType != "image/png" {
		t.Fatalf("receipt %+v", got)
	}
	// A retry of the same id is the same upload, 200.
	body, ct = multipartFile(t, "shot.png", "image/png", pngBytes, map[string]string{"clientAttachmentID": "att-shot"})
	if w := f.attachmentCall("alice", http.MethodPost, "", body, ct); w.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", w.Code, w.Body.String())
	}
	body, ct = multipartFile(t, "notes.md", "text/markdown", []byte("remember the milk"), map[string]string{"clientAttachmentID": "att-notes"})
	if w := f.attachmentCall("alice", http.MethodPost, "", body, ct); w.Code != http.StatusCreated {
		t.Fatalf("note: %d %s", w.Code, w.Body.String())
	}
	body, ct = multipartFile(t, "x.png", "image/png", pngBytes, map[string]string{"draft": "false"})
	if w := f.attachmentCall("alice", http.MethodPost, "", body, ct); w.Code != http.StatusBadRequest {
		t.Fatalf("a permanent upload: %d", w.Code)
	}

	if got := f.receipts("alice"); len(got) != 2 {
		t.Fatalf("alice's uploads: %+v", got)
	}
	if got := f.receipts("bob"); len(got) != 0 {
		t.Fatalf("bob sees %+v", got)
	}
	if w := f.attachmentCall("bob", http.MethodGet, "att-shot", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("bob read alice's upload: %d", w.Code)
	}
	w = f.attachmentCall("alice", http.MethodGet, "att-shot", nil, "")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), pngBytes) || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("bytes: %d %q", w.Code, w.Header().Get("Content-Type"))
	}

	session := f.createSession("alice", nil)
	var sawNote, sawImage bool
	f.model.script(func(input []*schema.Message, _ []*schema.ToolInfo) (*schema.Message, error) {
		for _, m := range input {
			if strings.Contains(m.Content, "remember the milk") {
				sawNote = true
			}
			for _, part := range m.UserInputMultiContent {
				if strings.Contains(part.Text, "remember the milk") {
					sawNote = true
				}
				if part.Type == schema.ChatMessagePartTypeImageURL && part.Image != nil && part.Image.MIMEType == "image/png" {
					sawImage = true
				}
			}
		}
		return schema.AssistantMessage("noted", nil), nil
	})
	turn := f.startTurn("alice", session.ID, turnRequest{Content: "look", Attachments: []string{"att-shot", "att-notes"}})
	f.wait(f.a, turn, assistant.TurnCompleted)
	if !sawNote || !sawImage {
		t.Errorf("the model was shown the note %v, the image %v", sawNote, sawImage)
	}
	for _, r := range f.receipts("alice") {
		if r.Draft {
			t.Errorf("%s is still a draft after the turn took it", r.ID)
		}
	}
	if w := f.attachmentCall("alice", http.MethodDelete, "att-notes", nil, ""); w.Code != http.StatusConflict {
		t.Errorf("deleting a sent attachment: %d", w.Code)
	}
	// Bob's turn cannot carry alice's upload.
	bobs := f.createSession("bob", nil)
	if w := f.serve("bob", http.MethodPost, verbs.SessionsResource, bobs.ID, "turn", "", turnRequest{Content: "x", Attachments: []string{"att-shot"}}); w.Code == http.StatusOK {
		t.Errorf("bob's turn took alice's upload: %s", w.Body.String())
	}

	body, ct = multipartFile(t, "draft.txt", "text/plain", []byte("draft"), nil)
	w = f.attachmentCall("alice", http.MethodPost, "", body, ct)
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if w := f.attachmentCall("alice", http.MethodDelete, env.Result.ID, nil, ""); w.Code != http.StatusNoContent {
		t.Errorf("deleting a draft: %d %s", w.Code, w.Body.String())
	}
}

// A turn's preview screenshot is kept bound to the turn, readable by its
// person through the verb (the capture an action row names), and what
// import_attachment reads.
func TestScreenshotIsAnAttachmentOfTheTurn(t *testing.T) {
	f := newFixture(t)
	session := f.createSession("alice", nil)
	f.model.script(say("hi"))
	turn := f.startTurn("alice", session.ID, turnRequest{Content: "hi"})
	f.wait(f.a, turn, assistant.TurnCompleted)

	ta := turnAttachments{svc: f.uploads, scope: scopeOf(testCluster, f.project()), actor: "alice", session: session.ID, turn: turn.ID}
	id, err := ta.saveScreenshot(context.Background(), "image/png", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.store.GetAttachment(context.Background(), ta.scope, id)
	if err != nil || got.SessionID != session.ID || got.TurnID != turn.ID || !strings.HasPrefix(got.Filename, "preview-") {
		t.Fatalf("stored %+v, %v", got, err)
	}
	if w := f.attachmentCall("alice", http.MethodGet, id, nil, ""); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), pngBytes) {
		t.Fatalf("reading the capture: %d", w.Code)
	}
	if _, data, err := ta.open(context.Background(), id); err != nil || !bytes.Equal(data, pngBytes) {
		t.Fatalf("import reads %v", err)
	}
	bob := ta
	bob.actor = "bob"
	if _, _, err := bob.open(context.Background(), id); err == nil {
		t.Error("bob's turn read alice's capture")
	}
}

// A deleted project's conversations and uploads are purged: every session,
// archived ones too, the drafts and the files a turn took, receipts and
// bytes.
func TestPurgeProject(t *testing.T) {
	f := newFixture(t)
	scope := scopeOf(testCluster, f.project())
	session := f.createSession("alice", nil)
	body, ct := multipartFile(t, "notes.md", "text/markdown", []byte("remember"), map[string]string{"clientAttachmentID": "att-taken"})
	if w := f.attachmentCall("alice", http.MethodPost, "", body, ct); w.Code != http.StatusCreated {
		t.Fatalf("upload: %d", w.Code)
	}
	f.model.script(say("ok"))
	turn := f.startTurn("alice", session.ID, turnRequest{Content: "look", Attachments: []string{"att-taken"}})
	f.wait(f.a, turn, assistant.TurnCompleted)
	body, ct = multipartFile(t, "draft.md", "text/markdown", []byte("draft"), map[string]string{"clientAttachmentID": "att-draft"})
	if w := f.attachmentCall("bob", http.MethodPost, "", body, ct); w.Code != http.StatusCreated {
		t.Fatalf("upload: %d", w.Code)
	}
	archived := f.createSession("bob", nil)
	archivedFlag := true
	if _, err := f.store.UpdateSession(context.Background(), scope, archived.ID, assistantstore.SessionUpdate{Archived: &archivedFlag}); err != nil {
		t.Fatal(err)
	}
	taken, err := f.store.GetAttachment(context.Background(), scope, "att-taken")
	if err != nil {
		t.Fatal(err)
	}

	// The purge is the deleting Project's teardown: its Sessions get no
	// conversation created again meanwhile.
	p := f.project()
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	if err := f.client.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Delete(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	purge := PurgeProject(f.store, f.uploads)
	if err := purge(context.Background(), testCluster, projectName, projectUID); err != nil {
		t.Fatal(err)
	}
	system := assistant.Viewer{System: true}
	for _, archived := range []bool{false, true} {
		page, err := f.store.ListSessions(context.Background(), scope, system, assistantstore.ListSessionsOptions{Archived: archived})
		if err != nil || len(page.Sessions) != 0 {
			t.Errorf("sessions (archived %v) after the purge: %+v, %v", archived, page.Sessions, err)
		}
	}
	left, err := f.store.ListAttachments(context.Background(), scope, assistantstore.AttachmentFilter{})
	if err != nil || len(left) != 0 {
		t.Errorf("attachments after the purge: %+v, %v", left, err)
	}
	if _, err := f.uploads.Blobs.Get(context.Background(), taken.BlobRef); err == nil {
		t.Error("the bytes of a file a turn took are still there")
	}
	// Again is nothing to do.
	if err := purge(context.Background(), testCluster, projectName, projectUID); err != nil {
		t.Errorf("a second purge: %v", err)
	}
}
