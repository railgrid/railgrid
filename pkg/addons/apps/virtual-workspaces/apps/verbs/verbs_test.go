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

package verbs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type oneWorkspace struct{}

func (oneWorkspace) For(_ context.Context, cluster string) (Workspace, error) {
	if cluster != "ws1" {
		return Workspace{}, errors.New("not bound")
	}
	return Workspace{}, nil
}

func request(method, cluster, verb, body string) *http.Request {
	r := httptest.NewRequest(method, "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/"+verb, strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: cluster, Resource: ProjectsResource, Name: "shop", Verb: verb})
	return r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"}))
}

func envelopeOf(t *testing.T, w *httptest.ResponseRecorder) Envelope {
	t.Helper()
	var env Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("answer %q: %v", w.Body.String(), err)
	}
	return env
}

func TestServe(t *testing.T) {
	type input struct {
		Mode string `json:"mode"`
	}
	table := Table{ProjectsResource: {"echo": Post(func(w http.ResponseWriter, r *http.Request, call Call) {
		var in input
		if verr := DecodeInput(w, r, 64, &in); verr != nil {
			WriteError(w, r, call, verr)
			return
		}
		WriteResult(w, r, call, map[string]string{"mode": in.Mode, "caller": call.Caller.GetName()})
	})}}

	w := httptest.NewRecorder()
	table.Serve(w, request(http.MethodPost, "ws1", "echo", `{"input":{"mode":"public"}}`), oneWorkspace{})
	env := envelopeOf(t, w)
	if w.Code != http.StatusOK || string(env.Result) != `{"caller":"alice","mode":"public"}` || env.Addon != "apps" || env.ResourceRef.Kind != "Project" || env.Verb != "echo" {
		t.Errorf("answer %d %+v", w.Code, env)
	}

	for name, tc := range map[string]struct {
		method, cluster, verb, body string
		status                      int
		code                        string
	}{
		"another method":        {http.MethodGet, "ws1", "echo", "", http.StatusMethodNotAllowed, "MethodNotAllowed"},
		"a body that is not it": {http.MethodPost, "ws1", "echo", `{"mode":"public"}`, http.StatusBadRequest, "BadRequest"},
		"a body too large":      {http.MethodPost, "ws1", "echo", `{"input":{"mode":"` + strings.Repeat("x", 100) + `"}}`, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge"},
		"a workspace not bound": {http.MethodPost, "ws2", "echo", "", http.StatusNotFound, "NotFound"},
	} {
		w := httptest.NewRecorder()
		table.Serve(w, request(tc.method, tc.cluster, tc.verb, tc.body), oneWorkspace{})
		if env := envelopeOf(t, w); w.Code != tc.status || env.Error == nil || env.Error.Code != tc.code {
			t.Errorf("%s: answer %d %+v, want %d %s", name, w.Code, env.Error, tc.status, tc.code)
		}
	}

	w = httptest.NewRecorder()
	table.Serve(w, request(http.MethodPost, "ws1", "other", ""), oneWorkspace{})
	if w.Code != http.StatusNotFound {
		t.Errorf("a verb not in the table answered %d", w.Code)
	}
	if allow := (Route{http.MethodGet: nil, http.MethodDelete: nil}).allowed(); allow != "GET, DELETE" {
		t.Errorf("Allow %q", allow)
	}
}

// An empty body is no input: a verb whose request is optional takes none.
func TestDecodeEmptyInput(t *testing.T) {
	in := struct{ Mode string }{Mode: "kept"}
	w := httptest.NewRecorder()
	if verr := DecodeInput(w, request(http.MethodPost, "ws1", "echo", ""), 0, &in); verr != nil || in.Mode != "kept" {
		t.Errorf("got %v %+v", verr, in)
	}
	if verr := DecodeInput(w, request(http.MethodPost, "ws1", "echo", `{"input":null}`), 0, &in); verr != nil || in.Mode != "kept" {
		t.Errorf("got %v %+v", verr, in)
	}
}

func TestAsError(t *testing.T) {
	gr := schema.GroupResource{Group: "apps.ai.railgrid.ai", Resource: "projects"}
	for err, want := range map[error]string{
		apierrors.NewNotFound(gr, "shop"):                   "404 NotFound",
		apierrors.NewConflict(gr, "shop", errors.New("x")):  "409 Conflict",
		apierrors.NewAlreadyExists(gr, "shop"):              "409 Conflict",
		apierrors.NewForbidden(gr, "shop", errors.New("x")): "403 Forbidden",
		apierrors.NewBadRequest("x"):                        "400 BadRequest",
		apierrors.NewServiceUnavailable("x"):                "503 ServiceUnavailable",
		errors.New("boom"):                                  "500 InternalError",
		BadRequest("no"):                                    "400 BadRequest",
	} {
		got := AsError(err)
		if fmt.Sprintf("%d %s", got.Status, got.Code) != want {
			t.Errorf("%v: %d %s, want %s", err, got.Status, got.Code, want)
		}
	}
}

func TestMergeRefusesAVerbTwice(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a verb in two tables was merged")
		}
	}()
	table := Table{ProjectsResource: {"preview": Get(nil)}}
	Merge(table, table)
}
