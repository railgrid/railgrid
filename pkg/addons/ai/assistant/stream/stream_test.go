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

package stream

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func TestServe(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := s.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	appendEvent := func(typ assistant.EventType) {
		if _, err := s.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: typ}); err != nil {
			t.Error(err)
		}
	}
	appendEvent(assistant.EventSessionCreated)
	appendEvent(assistant.EventTurnStarted)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, s, "c", sess.ID, AfterSequence(r), Options{
			Keepalive: 10 * time.Millisecond,
			Until:     func(e assistant.Event) bool { return e.Type == assistant.EventTurnCompleted },
		})
	}))
	defer srv.Close()

	go func() {
		time.Sleep(50 * time.Millisecond)
		appendEvent(assistant.EventTurnCompleted)
	}()
	resp, err := http.Get(srv.URL + "?afterSequence=1")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if strings.Contains(got, "event: session.created") || !strings.Contains(got, "id: 2\nevent: turn.started\n") ||
		!strings.Contains(got, "id: 3\nevent: turn.completed\n") || !strings.Contains(got, ": keepalive\n\n") {
		t.Fatalf("stream:\n%s", got)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Last-Event-ID", "7")
	if AfterSequence(r) != 7 {
		t.Fatal("Last-Event-ID is not the resume point")
	}
}
