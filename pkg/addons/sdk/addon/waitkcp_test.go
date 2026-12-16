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

package addon

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

// An init Job's pod can be refused by kcp for its first moments; init must
// wait for kcp to answer rather than fail on the first refusal.
func TestWaitForKCPRidesOutRefusals(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			// Not an answer: the connection is dropped, as a refused dial is.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"34","gitVersion":"v1.34.0"}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := waitForKCP(ctx, &rest.Config{Host: server.URL}); err != nil {
		t.Fatalf("waitForKCP: %v", err)
	}
	if got := calls.Load(); got < 2 {
		t.Fatalf("waitForKCP returned after %d call(s) to /version, want it to retry past the refusal", got)
	}
}

// Nothing listening at all: waitForKCP keeps waiting until ctx ends.
func TestWaitForKCPStopsWithContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := waitForKCP(ctx, &rest.Config{Host: "http://" + address}); err == nil {
		t.Fatal("waitForKCP returned nil with nothing listening; want ctx's error")
	}
}
