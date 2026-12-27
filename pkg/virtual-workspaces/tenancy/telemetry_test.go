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

package tenancy

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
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

func TestTenancyTelemetryHooks(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	rec := &fakeRecorder{}
	e.mgr.WithTelemetry(rec)

	// Invalid org create records nothing.
	_, err := e.mgr.organizations().Create(as("alice"), newOrg(""), nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	if len(rec.events) != 0 {
		t.Fatalf("failed org create recorded %+v", rec.events)
	}

	// Successful org create with requestID records organization_created once; replay records nothing extra.
	orgReqID := uuid.Must(uuid.NewV7()).String()
	orgObj, err := e.mgr.organizations().Create(as("alice"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, orgReqID), nil, nil)
	wantCode(t, err, 0)
	orgName := orgObj.(*tenancyv1alpha1.Organization).Name
	e.join("alice", orgName, "", admin)
	_, err = e.mgr.organizations().Create(as("alice"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, orgReqID), nil, nil)
	wantCode(t, err, 0)

	// Invalid workspace create records nothing.
	_, err = e.mgr.workspaces().Create(as("alice", orgName), &tenancyv1alpha1.Workspace{}, nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	// Successful workspace create with requestID records workspace_created once; replay records nothing extra.
	wsReqID := uuid.Must(uuid.NewV7()).String()
	wsSpec := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{tenancyv1alpha1.RequestIDAnnotation: wsReqID}},
		Spec:       tenancyv1alpha1.WorkspaceSpec{DisplayName: "Team"},
	}
	_, err = e.mgr.workspaces().Create(as("alice", orgName), wsSpec, nil, nil)
	wantCode(t, err, 0)
	_, err = e.mgr.workspaces().Create(as("alice", orgName), wsSpec, nil, nil)
	wantCode(t, err, 0)

	want := []recordedEvent{
		{name: "organization_created"},
		{name: "workspace_created"},
	}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}

func TestMemberInvitedTelemetryHook(t *testing.T) {
	e, ms := membershipEnv(t)
	rec := &fakeRecorder{}
	e.mgr.WithTelemetry(rec)

	invite := []string{tenancyv1alpha1.InviteAnnotation, "true"}

	// Invalid email fails and records nothing.
	_, err := ms.Create(as("alice", "o1"), newMembership("not-an-email", member, invite...), nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	// Adding an existing account records nothing.
	_, err = ms.Create(as("alice", "o1"), newMembership("dave@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)

	// Org invite records once; duplicate invite records nothing extra.
	_, err = ms.Create(as("alice", "o1"), newMembership("new.person@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)
	_, err = ms.Create(as("alice", "o1"), newMembership("new.person@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)

	// Workspace invite records with scope=workspace.
	_, err = ms.Create(as("alice", "o1:w2"), newMembership("ws.person@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)

	want := []recordedEvent{
		{name: "member_invited", props: map[string]string{"scope": "org"}},
		{name: "member_invited", props: map[string]string{"scope": "workspace"}},
	}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}
