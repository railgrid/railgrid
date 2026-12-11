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

package readtools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

const widgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.dev
spec:
  group: example.dev
  names: {kind: Widget, listKind: WidgetList, plural: widgets, singular: widget}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

const gadgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: gadgets.example.dev
spec:
  group: example.dev
  names: {kind: Gadget, listKind: GadgetList, plural: gadgets, singular: gadget}
  scope: Namespaced
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

const otherGroupCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: things.other.dev
spec:
  group: other.dev
  names: {kind: Thing, listKind: ThingList, plural: things, singular: thing}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

var widgets = Kind{Group: "example.dev", Version: "v1", Plural: "widgets", Singular: "widget", Kind: "Widget"}

func TestKindsFromCRDs(t *testing.T) {
	kinds, err := KindsFromCRDs(fstest.MapFS{
		"example.dev_widgets.yaml": {Data: []byte(widgetCRD)},
		"example.dev_gadgets.yaml": {Data: []byte(gadgetCRD)},
		"other.dev_things.yaml":    {Data: []byte(otherGroupCRD)},
	}, "example.dev", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 2 || kinds[0].Plural != "gadgets" || !kinds[0].Namespaced || kinds[1].Plural != "widgets" || kinds[1].Namespaced {
		t.Fatalf("kinds = %+v", kinds)
	}
	if kinds[0].ListToolName() != "list_gadgets" || kinds[0].GetToolName() != "get_gadget" {
		t.Errorf("tool names %s, %s", kinds[0].ListToolName(), kinds[0].GetToolName())
	}
	if none, err := KindsFromCRDs(nil, "example.dev", "v1"); err != nil || none != nil {
		t.Errorf("no CRDs: %v, %v", none, err)
	}
}

// A hand-written export's stored kinds are read off it and the schemas
// beside it; its verbs and its virtual resources are not kinds.
func TestKindsFromExport(t *testing.T) {
	fsys := fstest.MapFS{
		"kcp/apiexport.yaml": {Data: []byte(`apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
spec:
  resources:
  - group: example.dev
    name: widgets
    schema: v1-abc.widgets.example.dev
    storage:
      crd: {}
  - group: example.dev
    name: widgets/spin
    schema: v1-abc.spin.example.dev
    storage:
      virtual: {}
  - group: example.dev
    name: mcp
    schema: v1-abc.mcp.example.dev
    storage:
      virtual: {}
`)},
		"kcp/apiresourceschema-widgets.example.dev.yaml": {Data: []byte(`apiVersion: apis.kcp.io/v1alpha1
kind: APIResourceSchema
metadata:
  name: v1-abc.widgets.example.dev
spec:
  group: example.dev
  names: {kind: Widget, plural: widgets, singular: widget}
  scope: Cluster
`)},
	}
	kinds, err := KindsFromExport(fsys, "kcp/apiexport.yaml", "example.dev", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 1 || kinds[0] != widgets {
		t.Fatalf("kinds = %+v, want the widgets", kinds)
	}
}

func widget(name string, conditions ...map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.dev/v1", "kind": "Widget",
		"metadata": map[string]any{"name": name, "generation": int64(3), "creationTimestamp": "2026-12-10T10:00:00Z",
			"managedFields": []any{map[string]any{"manager": "x"}}},
		"spec":   map[string]any{"size": int64(2)},
		"status": map[string]any{"observedGeneration": int64(3), "phase": "Pending"},
	}}
	if len(conditions) > 0 {
		list := make([]any, 0, len(conditions))
		for _, c := range conditions {
			list = append(list, c)
		}
		_ = unstructured.SetNestedSlice(obj.Object, list, "status", "conditions")
	}
	return obj
}

func fakeClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{widgets.GVR(): "WidgetList"}, objects...)
}

// A list is each object's summary: no spec, the conditions with Ready
// lifted out; a get is the whole object without its managed fields.
func TestListAndGet(t *testing.T) {
	failed := widget("broken", map[string]any{"type": "Ready", "status": "False", "reason": "ValidationFailed", "message": strings.Repeat("x", 500)})
	fine := widget("fine", map[string]any{"type": "Ready", "status": "True", "reason": "Ready"})
	r := Reader{Client: fakeClient(failed, fine)}

	out, err := List(t.Context(), r, widgets, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Truncated {
		t.Fatalf("list = %+v", out)
	}
	byName := map[string]Summary{}
	for _, s := range out.Items {
		byName[s.Name] = s
	}
	broken := byName["broken"]
	if broken.Ready != "False" || broken.Phase != "Pending" || broken.Generation != 3 || broken.ObservedGeneration != 3 || broken.Created != "2026-12-10T10:00:00Z" {
		t.Errorf("broken = %+v", broken)
	}
	if len(broken.Conditions) != 1 || broken.Conditions[0].Reason != "ValidationFailed" || len(broken.Conditions[0].Message) != messageMax+len("…") {
		t.Errorf("broken's conditions = %+v", broken.Conditions)
	}
	if byName["fine"].Ready != "True" {
		t.Errorf("fine = %+v", byName["fine"])
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), `"size"`) {
		t.Errorf("a list summary carries the spec: %s", raw)
	}

	obj, err := Get(t.Context(), r, widgets, json.RawMessage(`{"name":"broken"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, has := obj["spec"]; !has {
		t.Errorf("get has no spec: %v", obj)
	}
	if _, has, _ := unstructured.NestedSlice(obj, "metadata", "managedFields"); has {
		t.Errorf("get carries managed fields")
	}
	if _, err := Get(t.Context(), r, widgets, json.RawMessage(`{"name":"missing"}`)); err == nil || !strings.Contains(err.Error(), "no Widget named missing") {
		t.Errorf("a missing object: %v", err)
	}
	if _, err := Get(t.Context(), r, widgets, json.RawMessage(`{}`)); err == nil {
		t.Error("a get without a name was accepted")
	}
}

// A limit is honoured and capped; the list says when there was more.
func TestListLimit(t *testing.T) {
	var objects []runtime.Object
	for i := 0; i < 5; i++ {
		objects = append(objects, widget(string(rune('a'+i))))
	}
	r := Reader{Client: fakeClient(objects...)}
	out, err := List(t.Context(), r, widgets, json.RawMessage(`{"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || !out.Truncated {
		t.Errorf("list of 2 = %d items, truncated %v", len(out.Items), out.Truncated)
	}
}

// Reading as the add-on, the caller is asked about first, and refused in the
// tool's words when kcp says no.
func TestAllowedIsAskedFirst(t *testing.T) {
	var asked []authorizationv1.ResourceAttributes
	deny := func(_ context.Context, attrs authorizationv1.ResourceAttributes) (bool, error) {
		asked = append(asked, attrs)
		return attrs.Verb == "list", nil
	}
	r := Reader{Client: fakeClient(widget("w")), Allowed: deny}
	if _, err := List(t.Context(), r, widgets, nil); err != nil {
		t.Fatal(err)
	}
	_, err := Get(t.Context(), r, widgets, json.RawMessage(`{"name":"w"}`))
	if err == nil || !strings.Contains(err.Error(), "you may not get Widget w") {
		t.Errorf("a denied get: %v", err)
	}
	if len(asked) != 2 || asked[0].Verb != "list" || asked[0].Resource != "widgets" || asked[1].Verb != "get" || asked[1].Name != "w" {
		t.Errorf("kcp was asked %+v", asked)
	}
}

func TestSummarizeTruncatesMultibyteByRunes(t *testing.T) {
	msg := strings.Repeat("界", messageMax+25)
	s := Summarize(widget("utf8", map[string]any{"type": "Ready", "status": "False", "message": msg}))
	if len(s.Conditions) != 1 {
		t.Fatalf("conditions = %+v", s.Conditions)
	}
	got := s.Conditions[0].Message
	if !utf8.ValidString(got) {
		t.Fatalf("truncated message is invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != messageMax+1 {
		t.Fatalf("rune count = %d, want %d with ellipsis suffix", utf8.RuneCountInString(got), messageMax+1)
	}
}

func TestRegisterAttachesMCPSources(t *testing.T) {
	gadgets := Kind{Group: "example.dev", Version: "v1", Plural: "gadgets", Singular: "gadget", Kind: "Gadget", Namespaced: true}
	w := widget("w-1")
	_ = unstructured.SetNestedField(w.Object, "uid-w-1", "metadata", "uid")
	_ = unstructured.SetNestedField(w.Object, "Widget One", "spec", "displayName")

	g := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.dev/v1",
		"kind":       "Gadget",
		"metadata":   map[string]any{"name": "g-1", "namespace": "ns-a", "uid": "uid-g-1"},
		"spec":       map[string]any{},
	}}

	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		widgets.GVR(): "WidgetList",
		gadgets.GVR(): "GadgetList",
	}, w, g)

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	Register(srv, []Kind{widgets, gadgets}, func(context.Context) (Reader, error) {
		return Reader{Client: dyn}, nil
	})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	listRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_widgets"})
	if err != nil {
		t.Fatal(err)
	}
	if listRes.IsError {
		t.Fatalf("list_widgets failed: %+v", listRes.Content)
	}
	listSources, err := mcpsources.FromMeta(listRes.Meta)
	if err != nil || len(listSources) != 1 {
		t.Fatalf("list_widgets sources = %+v, err=%v", listSources, err)
	}
	if listSources[0].Label != "Widget One" || listSources[0].Object != (mcpsources.Object{
		Group: "example.dev", Version: "v1", Resource: "widgets", Name: "w-1", UID: "uid-w-1",
	}) {
		t.Errorf("unexpected list source: %+v", listSources[0])
	}
	if len(listSources[0].Access) != 1 || listSources[0].Access[0].Verb != "get" || listSources[0].Access[0].Name != "w-1" {
		t.Errorf("unexpected list access: %+v", listSources[0].Access)
	}

	getRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "get_gadget",
		Arguments: map[string]any{"name": "g-1", "namespace": "ns-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if getRes.IsError {
		t.Fatalf("get_gadget failed: %+v", getRes.Content)
	}
	getSources, err := mcpsources.FromMeta(getRes.Meta)
	if err != nil || len(getSources) != 1 {
		t.Fatalf("get_gadget sources = %+v, err=%v", getSources, err)
	}
	if getSources[0].Label != "" || getSources[0].Object != (mcpsources.Object{
		Group: "example.dev", Version: "v1", Resource: "gadgets", Namespace: "ns-a", Name: "g-1", UID: "uid-g-1",
	}) {
		t.Errorf("unexpected get source: %+v", getSources[0])
	}
	if len(getSources[0].Access) != 1 || getSources[0].Access[0].Namespace != "ns-a" || getSources[0].Access[0].Verb != "get" {
		t.Errorf("unexpected get access: %+v", getSources[0].Access)
	}
}
