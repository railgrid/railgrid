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

package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

type saved struct {
	mime string
	data []byte
}

func options(config *rest.Config, store *[]saved) Options {
	return Options{
		Config: func(context.Context) (*rest.Config, error) { return config, nil },
		Preview: func(context.Context) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
		},
		SaveScreenshot: func(_ context.Context, mime string, data []byte) (string, error) {
			*store = append(*store, saved{mime, data})
			return "att-1", nil
		},
	}
}

func openTools(t *testing.T, o Options) (map[string]tools.Tool, tools.Set) {
	t.Helper()
	set, err := New(o).Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if set.Close != nil {
			_ = set.Close()
		}
	})
	byName := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		if err := tool.Validate(); err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.SchemaOrEmpty(), &schema); err != nil {
			t.Fatalf("%s schema: %v", tool.Name, err)
		}
		byName[tool.Name] = tool
	}
	return byName, set
}

func run(t *testing.T, tool tools.Tool, args string) string {
	t.Helper()
	out, err := tool.Exec(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", tool.Name, err)
	}
	return out
}

func TestToolsAndEffects(t *testing.T) {
	_, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	o.Native = true
	byName, _ := openTools(t, o)
	for name, want := range map[string]assistant.ToolEffect{
		ToolInspect: assistant.ToolRead, ToolInteract: assistant.ToolWrite,
		"browser_snapshot": assistant.ToolRead, "browser_navigate": assistant.ToolRead, "browser_take_screenshot": assistant.ToolRead,
		"browser_click": assistant.ToolWrite, "browser_type": assistant.ToolWrite, "browser_press_key": assistant.ToolWrite,
	} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing %s", name)
		}
		if tool.Effect != want {
			t.Errorf("%s effect = %s, want %s", name, tool.Effect, want)
		}
		if want == assistant.ToolWrite && tool.Approval != tools.ApprovalOnRequest {
			t.Errorf("%s approval = %s, want on_request", name, tool.Approval)
		}
	}
	for _, hidden := range []string{"browser_evaluate", "browser_tabs"} {
		if _, ok := byName[hidden]; ok {
			t.Errorf("%s is offered", hidden)
		}
	}
	if !strings.Contains(byName["browser_snapshot"].Description, "server-selected current authorized preview") {
		t.Error("snapshot guidance missing")
	}
}

func TestNativeDiscoveryFailureIsAnInstruction(t *testing.T) {
	var store []saved
	o := options(&rest.Config{Host: "http://127.0.0.1:1"}, &store)
	o.Native = true
	byName, set := openTools(t, o)
	if len(byName) != 2 || len(set.Instructions) != 1 || !strings.Contains(set.Instructions[0], "Native browser tools are unavailable") {
		t.Fatalf("tools %d, instructions %q", len(byName), set.Instructions)
	}
}

func TestInspect(t *testing.T) {
	_, config := newFakeBrowser(t)
	var store []saved
	byName, _ := openTools(t, options(config, &store))
	raw := run(t, byName[ToolInspect], `{"path":"/","includeScreenshot":true,"assertions":[{"kind":"text_present","text":"Todos"},{"kind":"role_count","role":"button","min":1,"max":1},{"kind":"role_present","role":"link","text":"Missing"}]}`)
	var result Result
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "failed" || result.FailureKind != "assertion" || result.Title != "Todo" || result.FinalURL != previewOrigin+"/" {
		t.Fatalf("result = %+v", result)
	}
	if !result.Assertions[0].Passed || !result.Assertions[1].Passed || result.Assertions[2].Passed || result.Assertions[2].Name != "Missing" {
		t.Fatalf("assertions = %+v", result.Assertions)
	}
	if len(result.Console) != 2 || result.Console[0].Level != "error" {
		t.Fatalf("console = %+v", result.Console)
	}
	if result.ScreenshotStatus != ScreenshotCaptured || result.Screenshot == nil || result.Screenshot.AttachmentID != "att-1" || result.Screenshot.Width != 32 || result.Screenshot.Height != 18 {
		t.Fatalf("screenshot = %s %+v", result.ScreenshotStatus, result.Screenshot)
	}
	if len(store) != 1 || store[0].mime != "image/png" {
		t.Fatalf("stored = %d", len(store))
	}
	if strings.Contains(raw, "iVBOR") {
		t.Fatal("screenshot bytes reached the model")
	}
	if result.EvidenceScope != "rendered_state_only" || result.InteractionEvidence {
		t.Fatalf("scope = %s", result.EvidenceScope)
	}
}

func TestInspectWithoutAStoreSaysSo(t *testing.T) {
	_, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	o.SaveScreenshot = nil
	byName, _ := openTools(t, o)
	var result Result
	_ = json.Unmarshal([]byte(run(t, byName[ToolInspect], `{"includeScreenshot":true}`)), &result)
	if result.ScreenshotStatus != ScreenshotArtifactUnavailable || result.Screenshot.AttachmentID != "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestInspectFailures(t *testing.T) {
	_, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	byName, _ := openTools(t, o)

	var result Result
	_ = json.Unmarshal([]byte(run(t, byName[ToolInspect], `{"path":"/broken"}`)), &result)
	if result.FailureKind != "navigation" || !strings.Contains(result.Summary, "ERR_CONNECTION_REFUSED") {
		t.Fatalf("navigation = %+v", result)
	}
	if _, err := byName[ToolInspect].Exec(context.Background(), json.RawMessage(`{"path":"https://evil.example/"}`)); err == nil {
		t.Fatal("an absolute URL was opened")
	}
	if _, err := byName[ToolInspect].Exec(context.Background(), json.RawMessage(`{"assertions":[{"kind":"text_present"}]}`)); err == nil {
		t.Fatal("an invalid assertion was accepted")
	}

	stale := o
	stale.Current = func(context.Context) error { return fmt.Errorf("%w: web serves revision 3", ErrNotCurrent) }
	byName, _ = openTools(t, stale)
	result = Result{}
	_ = json.Unmarshal([]byte(run(t, byName[ToolInspect], `{}`)), &result)
	if result.FailureKind != "not_current" || !strings.HasSuffix(result.Summary, "web serves revision 3") {
		t.Fatalf("not current = %+v", result)
	}

	// A check that could not be made is not a preview behind the working
	// copy: the tool fails with what went wrong.
	unchecked := o
	unchecked.Current = func(context.Context) error { return errors.New("project workspace ledger is not configured") }
	byName, _ = openTools(t, unchecked)
	if out, err := byName[ToolInspect].Exec(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "ledger is not configured") {
		t.Fatalf("a failed check answered %q, %v", out, err)
	}

	down := options(&rest.Config{Host: "http://127.0.0.1:1"}, &store)
	byName, _ = openTools(t, down)
	result = Result{}
	_ = json.Unmarshal([]byte(run(t, byName[ToolInspect], `{"includeScreenshot":true}`)), &result)
	if result.FailureKind != "worker_unavailable" || result.ScreenshotStatus != ScreenshotBrowserUnreachable {
		t.Fatalf("down = %+v", result)
	}

	notReady := o
	notReady.Preview = func(context.Context) (Target, error) { return Target{Message: "Preview is getting ready."}, nil }
	byName, _ = openTools(t, notReady)
	if _, err := byName[ToolInspect].Exec(context.Background(), nil); err == nil || err.Error() != "Preview is getting ready." {
		t.Fatalf("not ready err = %v", err)
	}
}

func TestInspectPrivatePreview(t *testing.T) {
	f, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	o.Preview = func(context.Context) (Target, error) {
		return Target{Ready: true, PreviewURL: previewOrigin + "/", Private: true}, nil
	}
	byName, _ := openTools(t, o)
	if _, err := byName[ToolInspect].Exec(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no usable public hub URL") {
		t.Fatalf("err = %v", err)
	}
	o.Handoff = func(_ context.Context, previewURL string) (string, error) {
		return "https://hub.example/auth/apps/preview-handoff?code=one-use", nil
	}
	byName, _ = openTools(t, o)
	f.reset()
	run(t, byName[ToolInspect], `{}`)
	calls := f.called()
	if len(calls) < 2 || !strings.Contains(calls[0], "preview-handoff") || !strings.Contains(calls[1], previewOrigin) {
		t.Fatalf("calls = %q, want the handoff first", calls)
	}
}

func TestInteract(t *testing.T) {
	f, config := newFakeBrowser(t)
	var store []saved
	byName, _ := openTools(t, options(config, &store))
	raw := run(t, byName[ToolInteract], `{"steps":[{"action":"type","role":"textbox","name":"new todo","value":"milk","submit":true},{"action":"click","role":"link","name":"Next"}],"assertions":[{"kind":"text_present","text":"Next page"}]}`)
	var result InteractionResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "succeeded" || len(result.Steps) != 2 || !result.Steps[1].Applied || !result.Assertions[0].Passed || !result.InteractionEvidence {
		t.Fatalf("result = %+v", result)
	}
	var typed bool
	for _, call := range f.called() {
		if strings.HasPrefix(call, "browser_type") && strings.Contains(call, `"target":"aria-ref=e3"`) && strings.Contains(call, `"text":"milk"`) {
			typed = true
		}
	}
	if !typed {
		t.Fatalf("calls = %q, want typing into e3", f.called())
	}

	raw = run(t, byName[ToolInteract], `{"steps":[{"action":"click","role":"button","name":"Delete"},{"action":"click","role":"button","name":"Add"}]}`)
	result = InteractionResult{}
	_ = json.Unmarshal([]byte(raw), &result)
	if result.FailureKind != "interaction" || len(result.Steps) != 1 || result.Steps[0].Applied || !strings.Contains(result.Steps[0].Message, `no "button" with name "Delete"`) {
		t.Fatalf("missing target = %+v", result)
	}
	if _, err := byName[ToolInteract].Exec(context.Background(), json.RawMessage(`{"steps":[]}`)); err == nil {
		t.Fatal("no steps accepted")
	}
}

func TestNativeBrowser(t *testing.T) {
	f, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	o.Native = true
	byName, _ := openTools(t, o)

	// Navigation is held to the preview's origin.
	if _, err := byName["browser_navigate"].Exec(context.Background(), json.RawMessage(`{"url":"https://evil.example/"}`)); err == nil {
		t.Fatal("off-origin navigation was sent")
	}

	// A snapshot on a fresh context opens the preview first.
	f.reset()
	snap := run(t, byName["browser_snapshot"], `{}`)
	calls := f.called()
	if !strings.HasPrefix(calls[0], "browser_navigate") || !strings.Contains(snap, "Add todo") {
		t.Fatalf("calls = %q, snapshot %s", calls, snap)
	}

	// The page was reset under the model's refs only on the first call.
	click := run(t, byName["browser_click"], `{"element":"Add","target":"aria-ref=e2"}`)
	if strings.Contains(click, "not_executed") {
		t.Fatalf("click after an established snapshot was not sent: %s", click)
	}

	// A screenshot is stored, its image replaced by the reference.
	shot := run(t, byName["browser_take_screenshot"], `{}`)
	if !strings.Contains(shot, `"attachmentID":"att-1"`) || strings.Contains(shot, "iVBOR") || strings.Contains(shot, `"image"`) {
		t.Fatalf("screenshot receipt = %s", shot)
	}

	// Clicking away from the preview is caught after the fact and the
	// context discarded; the outcome is not claimed.
	escape := run(t, byName["browser_click"], `{"element":"Away","target":"aria-ref=e5"}`)
	if !strings.Contains(escape, `"status":"outcome_unknown"`) || !strings.Contains(escape, `"sessionStatus":"discarded"`) {
		t.Fatalf("escape = %s", escape)
	}

	// The next action lands on a fresh context: it is not sent against
	// refs from a page the model no longer sees.
	f.reset()
	again := run(t, byName["browser_click"], `{"element":"Add","target":"aria-ref=e2"}`)
	if !strings.Contains(again, `"reason":"preview_context_changed"`) {
		t.Fatalf("again = %s", again)
	}
	for _, call := range f.called() {
		if strings.HasPrefix(call, "browser_click") {
			t.Fatalf("a click was sent after the reset: %q", f.called())
		}
	}
}

func TestNativeRedactsSignInURLs(t *testing.T) {
	f, config := newFakeBrowser(t)
	var store []saved
	o := options(config, &store)
	o.Native = true
	o.Preview = func(context.Context) (Target, error) {
		return Target{Ready: true, PreviewURL: previewOrigin + "/", Private: true}, nil
	}
	o.Handoff = func(context.Context, string) (string, error) {
		return "https://hub.example/auth/apps/preview-handoff?code=one-use", nil
	}
	byName, _ := openTools(t, o)
	// The handoff leaves the browser on the callback; the receipt of a
	// navigation to it is checked for origin and redacted.
	out := run(t, byName["browser_navigate"], `{"url":"/__railgrid/auth/callback?code=abc&state=xyz"}`)
	if strings.Contains(out, "abc") || strings.Contains(out, "xyz") || !strings.Contains(out, "code=[redacted]") {
		t.Fatalf("receipt = %s", out)
	}
	_ = f
}

func TestCaptureThumbnail(t *testing.T) {
	_, config := newFakeBrowser(t)
	var initBody []byte
	origWrap := config.WrapTransport
	config = rest.CopyConfig(config)
	config.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		if origWrap != nil {
			rt = origWrap(rt)
		}
		return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost && req.Body != nil {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				req.Body = io.NopCloser(bytes.NewReader(raw))
				if len(initBody) == 0 && strings.Contains(string(raw), `"method":"initialize"`) {
					initBody = raw
				}
			}
			return rt.RoundTrip(req)
		})
	}
	capture := CaptureThumbnail(ThumbnailOptions{
		Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
			return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
		},
	})
	call := verbs.Call{Workspace: verbs.Workspace{Config: config}}
	shot, err := capture(context.Background(), call, &appsv1alpha1.Project{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(shot)); err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	var initReq struct {
		Params struct {
			Capabilities map[string]any `json:"capabilities"`
		} `json:"params"`
	}
	if err := json.Unmarshal(initBody, &initReq); err != nil {
		t.Fatalf("decode initialize request: %v (%s)", err, string(initBody))
	}
	if _, hasRoots := initReq.Params.Capabilities["roots"]; hasRoots {
		t.Fatalf("initialize advertised roots capability (%s); Playwright MCP stalls on roots/list when DisableStandaloneSSE is true", string(initBody))
	}
	down := CaptureThumbnail(ThumbnailOptions{Preview: func(context.Context, verbs.Call, *appsv1alpha1.Project) (Target, error) {
		return Target{Ready: true, PreviewURL: previewOrigin + "/"}, nil
	}})
	if _, err := down(context.Background(), verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: "http://127.0.0.1:1"}}}, &appsv1alpha1.Project{}, 3); err == nil {
		t.Fatal("capture without a browser succeeded")
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestParsing(t *testing.T) {
	if _, err := targetURL(previewOrigin, "//evil.example/x"); err == nil {
		t.Error("protocol-relative path accepted")
	}
	if got, err := targetURL(previewOrigin+"/app/", "/a?b=1#frag"); err != nil || got != previewOrigin+"/a?b=1" {
		t.Errorf("targetURL = %q, %v", got, err)
	}
	a, err := parseAssertions(json.RawMessage(`[{"kind":"role_present","role":"button","text":"Add"}]`))
	if err != nil || a[0].Name != "Add" || a[0].Text != "" {
		t.Errorf("text alias = %+v, %v", a, err)
	}
	for _, bad := range []string{`[{"kind":"role_present","role":"button","min":1}]`, `[{"kind":"nope"}]`, `[{"kind":"text_present","text":"x","extra":1}]`, `[{"kind":"role_count","role":"x","min":3,"max":1}]`} {
		if _, err := parseAssertions(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, bad := range []string{`[{"action":"click"}]`, `[{"action":"select","role":"combobox"}]`, `[{"action":"press"}]`, `[{"action":"drag","role":"x"}]`} {
		if _, err := parseSteps(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	nodes := parseNodes(`- button "Say \"hi\"" [ref=e7]` + "\n- generic")
	if len(nodes) != 2 || nodes[0].name != `Say "hi"` || nodes[0].ref != "e7" {
		t.Errorf("nodes = %+v", nodes)
	}
	if _, ok := findTarget("- generic \"x\"", Step{Action: "click", Name: "x"}); ok {
		t.Error("a node without a ref was targeted")
	}
	if got := urlsIn("- 0: [A](https://a.example/x) - 1: [B](about:blank) see https://c.example/y."); len(got) != 3 {
		t.Errorf("urls = %q", got)
	}
	if got := redactText("go https://hub.example/services/authentication/apps/gate/authorize?state=s&code=c&cluster=x."); got != "go https://hub.example/services/authentication/apps/gate/authorize?state=[redacted]&code=c&cluster=x." {
		t.Errorf("redact = %q", got)
	}
}
