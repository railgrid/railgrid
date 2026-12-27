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
	"context"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

type recordedEvent struct {
	name  string
	props map[string]string
}

type fakeRecorder struct {
	events []recordedEvent
}

func (f *fakeRecorder) Record(_ context.Context, name string, props map[string]string) {
	f.events = append(f.events, recordedEvent{name: name, props: props})
}

func TestTokenLoginRecordsSignupOnce(t *testing.T) {
	client := fake.NewSimpleClientset().TenantsV1alpha1()
	rec := &fakeRecorder{}
	p := NewTokenLogin(client, []string{"tok"}, "https://kcp.example", false)
	p.SetTelemetry(rec)

	id := identity.NewStaticToken("tok")
	if _, err := p.ensureStaticTokenUser(t.Context(), id); err != nil {
		t.Fatalf("first login: %v", err)
	}
	if _, err := p.ensureStaticTokenUser(t.Context(), id); err != nil {
		t.Fatalf("second login: %v", err)
	}

	want := []recordedEvent{{name: "user_signed_up", props: map[string]string{"method": "token", "source": "organic"}}}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}

func TestOIDCRecordsSignupOnce(t *testing.T) {
	client := fake.NewSimpleClientset().TenantsV1alpha1()
	rec := &fakeRecorder{}
	h := &Handler{railgridClient: client, oidcConfig: &OIDCConfig{}}
	h.SetTelemetry(rec)

	id := oidcIdentity{
		Issuer:        "https://idp.example",
		Subject:       "sub-123",
		Email:         "alice@example.com",
		EmailVerified: true,
		Name:          "Alice",
	}
	if _, _, err := h.seedUser(t.Context(), id); err != nil {
		t.Fatalf("first sign-in: %v", err)
	}
	if _, _, err := h.seedUser(t.Context(), id); err != nil {
		t.Fatalf("second sign-in: %v", err)
	}

	want := []recordedEvent{{name: "user_signed_up", props: map[string]string{"method": "oidc", "source": "organic"}}}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}

func TestOIDCAdoptedInvitedUserRecordsSignupOnce(t *testing.T) {
	client := fake.NewSimpleClientset().TenantsV1alpha1()
	_, err := client.Users().Create(t.Context(), &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "invited-bob",
			Labels: map[string]string{"tenants.railgrid.ai/invited": "true"},
		},
		Spec: tenancyv1alpha1.UserSpec{Email: "bob@example.com", Name: "Bob"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("seed invited user: %v", err)
	}

	rec := &fakeRecorder{}
	h := &Handler{railgridClient: client, oidcConfig: &OIDCConfig{}}
	h.SetTelemetry(rec)

	id := oidcIdentity{
		Issuer:        "https://idp.example",
		Subject:       "sub-bob",
		Email:         "bob@example.com",
		EmailVerified: true,
		Name:          "Bob",
	}
	if _, _, err := h.seedUser(t.Context(), id); err != nil {
		t.Fatalf("first sign-in (adopt): %v", err)
	}
	if _, _, err := h.seedUser(t.Context(), id); err != nil {
		t.Fatalf("second sign-in: %v", err)
	}

	want := []recordedEvent{{name: "user_signed_up", props: map[string]string{"method": "oidc", "source": "invited"}}}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}

func TestOIDCLinkedIdentityDoesNotDuplicateSignup(t *testing.T) {
	client := fake.NewSimpleClientset().TenantsV1alpha1()
	rec := &fakeRecorder{}
	h := &Handler{
		railgridClient: client,
		oidcConfig: &OIDCConfig{
			LinkVerifiedEmailIssuers: []string{"https://idp-two.example"},
		},
	}
	h.SetTelemetry(rec)

	first := oidcIdentity{
		Issuer:        "https://idp-one.example",
		Subject:       "sub-carol-1",
		Email:         "carol@example.com",
		EmailVerified: true,
		Name:          "Carol",
	}
	second := oidcIdentity{
		Issuer:        "https://idp-two.example",
		Subject:       "sub-carol-2",
		Email:         "carol@example.com",
		EmailVerified: true,
		Name:          "Carol",
	}
	if _, _, err := h.seedUser(t.Context(), first); err != nil {
		t.Fatalf("first sign-in: %v", err)
	}
	if _, _, err := h.seedUser(t.Context(), second); err != nil {
		t.Fatalf("second IdP link sign-in: %v", err)
	}

	want := []recordedEvent{{name: "user_signed_up", props: map[string]string{"method": "oidc", "source": "organic"}}}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}
