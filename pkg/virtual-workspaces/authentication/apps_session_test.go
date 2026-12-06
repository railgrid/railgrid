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

package authentication

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A handoff session sealed by one replica is honoured by another that reads
// the same keys, until it expires, for the one app it names; a tampered or
// foreign cookie is no session.
func TestHandoffSessionsCrossReplicas(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	replica := func(keys IdentityKeySet) *AppAccess {
		return NewAppAccess(AppAccessOptions{IdentityKeys: &staticKeys{keys: keys}, Now: func() time.Time { return now }})
	}
	a, b := replica(testKeySet()), replica(testKeySet())
	ref := appRef{Cluster: testCluster, Group: AppGroup, Resource: AppResource, Name: testApp}
	value, err := a.sealSession(context.Background(), appHandoff{ref: ref, user: "system:serviceaccount:default:apps", expires: now.Add(sessionTTL)})
	if err != nil {
		t.Fatal(err)
	}
	request := func(v string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, PathAppAuthorize, nil)
		r.AddCookie(&http.Cookie{Name: handoffCookie, Value: v})
		return r
	}
	if s, ok := b.handoffSession(request(value), ref); !ok || s.user != "system:serviceaccount:default:apps" {
		t.Fatalf("the other replica did not honour the session: %+v %v", s, ok)
	}
	other := ref
	other.Name = "other-app"
	if _, ok := b.handoffSession(request(value), other); ok {
		t.Error("a session for one app signed in another")
	}
	tampered := []byte(value)
	tampered[len(tampered)-1] ^= 1
	if _, ok := b.handoffSession(request(string(tampered)), ref); ok {
		t.Error("a tampered session was honoured")
	}
	foreign := testKeySet()
	foreign.Subject = bytes.Repeat([]byte{1}, 32)
	if _, ok := replica(foreign).handoffSession(request(value), ref); ok {
		t.Error("a session sealed under other keys was honoured")
	}
	now = now.Add(sessionTTL + time.Second)
	if _, ok := b.handoffSession(request(value), ref); ok {
		t.Error("an expired session was honoured")
	}
}
