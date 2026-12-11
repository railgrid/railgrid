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

package install

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

// A server that comes up a moment after init starts dialing: the first
// connections are refused, then it answers. Init must wait, not fail.
func TestWaitReachableWaitsOutARefusedDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	// Close it so that dials are refused, then reopen the same address shortly.
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		_ = server.Serve(l)
	}()
	defer func() { _ = server.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if err := waitReachable(ctx, &rest.Config{Host: "http://" + addr}); err != nil {
		t.Fatalf("waitReachable: %v", err)
	}
	if time.Since(start) < time.Second {
		t.Fatalf("returned after %s, before the server was listening", time.Since(start))
	}
}

// A server that answers, with whatever status, is reachable: init does not
// wait for it to say yes.
func TestWaitReachableReturnsOnAnyAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	start := time.Now()
	if err := waitReachable(context.Background(), &rest.Config{Host: server.URL}); err != nil {
		t.Fatalf("waitReachable: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("waited %s on a server that answered", time.Since(start))
	}
}

// A cancelled context ends the wait with the last dial error attached.
func TestWaitReachableStopsWithTheContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = waitReachable(ctx, &rest.Config{Host: "http://" + addr})
	if err == nil {
		t.Fatal("waitReachable returned nil for a server nobody runs")
	}
	if !strings.Contains(err.Error(), "connect") {
		t.Fatalf("error does not carry the dial error: %v", err)
	}
}
