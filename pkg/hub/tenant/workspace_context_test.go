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

package tenant

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

func TestWorkspaceMembershipGenerationPrefersDirectWorkspaceEntry(t *testing.T) {
	index := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", UID: types.UID("umi-uid")},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "org", Role: tenancyv1alpha1.MembershipRoleAdmin, AccessGeneration: "org-generation"},
			{OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyv1alpha1.MembershipRoleMember, AccessGeneration: "workspace-generation"},
		}},
	}

	got, err := WorkspaceMembershipGeneration(index, "org", "ws")
	if err != nil {
		t.Fatalf("WorkspaceMembershipGeneration: %v", err)
	}
	if got != "workspace-generation" {
		t.Fatalf("generation = %q, want direct workspace generation", got)
	}
}

func TestWorkspaceMembershipGenerationUsesOrgAdminOnlyWithoutDirectRow(t *testing.T) {
	index := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", UID: types.UID("umi-uid")},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "org", Role: tenancyv1alpha1.MembershipRoleAdmin, AccessGeneration: "org-generation"},
		}},
	}

	got, err := WorkspaceMembershipGeneration(index, "org", "ws")
	if err != nil {
		t.Fatalf("WorkspaceMembershipGeneration: %v", err)
	}
	if got != "org-generation" {
		t.Fatalf("generation = %q, want implicit org-admin generation", got)
	}
}

func TestWorkspaceMembershipGenerationFailsClosed(t *testing.T) {
	now := metav1.Now()
	tests := []struct {
		name  string
		index *tenancyv1alpha1.UserMembershipIndex
		want  error
	}{
		{
			name:  "missing index UID",
			index: &tenancyv1alpha1.UserMembershipIndex{Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyv1alpha1.MembershipRoleMember}}}},
			want:  ErrMembershipIndexUIDRequired,
		},
		{
			name:  "no membership",
			index: &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{UID: types.UID("umi-uid")}},
			want:  ErrWorkspaceMembershipRequired,
		},
		{
			name: "org member has no implicit workspace membership",
			index: &tenancyv1alpha1.UserMembershipIndex{
				ObjectMeta: metav1.ObjectMeta{UID: types.UID("umi-uid")},
				Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{OrgUUID: "org", Role: tenancyv1alpha1.MembershipRoleMember}}},
			},
			want: ErrWorkspaceMembershipRequired,
		},
		{
			name: "soft-deleted direct row is not current",
			index: &tenancyv1alpha1.UserMembershipIndex{
				ObjectMeta: metav1.ObjectMeta{UID: types.UID("umi-uid")},
				Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
					{OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyv1alpha1.MembershipRoleMember, AccessGeneration: "old", SoftDeletedAt: &now},
				}},
			},
			want: ErrWorkspaceMembershipRequired,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := WorkspaceMembershipGeneration(tt.index, "org", "ws")
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestWorkspaceMembershipGenerationLegacyFallbackIsStableAndIndexBound(t *testing.T) {
	index := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{UID: types.UID("umi-one")},
		Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyv1alpha1.MembershipRoleMember}}},
	}
	first, err := WorkspaceMembershipGeneration(index, "org", "ws")
	if err != nil {
		t.Fatalf("first generation: %v", err)
	}
	second, err := WorkspaceMembershipGeneration(index, "org", "ws")
	if err != nil {
		t.Fatalf("second generation: %v", err)
	}
	if first != second || len(first) != len("legacy:")+64 || first[:len("legacy:")] != "legacy:" {
		t.Fatalf("legacy generation = %q then %q; want stable legacy-prefixed digest", first, second)
	}

	recreated := index.DeepCopy()
	recreated.UID = types.UID("umi-two")
	third, err := WorkspaceMembershipGeneration(recreated, "org", "ws")
	if err != nil {
		t.Fatalf("recreated generation: %v", err)
	}
	if third == first {
		t.Fatalf("recreated index reused legacy generation %q", first)
	}
}

func TestResolveWorkspaceMembershipGenerationReadsCurrentIndex(t *testing.T) {
	index := &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{UID: types.UID("umi-uid")},
		Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
			{OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyv1alpha1.MembershipRoleMember, AccessGeneration: "current"},
		}},
	}
	lookup := MembershipLookupFunc(func(_ context.Context, name string) (*tenancyv1alpha1.UserMembershipIndex, error) {
		if name != "alice" {
			t.Fatalf("lookup account = %q, want alice", name)
		}
		return index, nil
	})

	got, err := ResolveWorkspaceMembershipGeneration(context.Background(), lookup, "alice", "org", "ws")
	if err != nil || got != "current" {
		t.Fatalf("resolved generation = %q, err = %v", got, err)
	}

	notFound := MembershipLookupFunc(func(context.Context, string) (*tenancyv1alpha1.UserMembershipIndex, error) {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "usermembershipindices"}, "alice")
	})
	if _, err := ResolveWorkspaceMembershipGeneration(context.Background(), notFound, "alice", "org", "ws"); !errors.Is(err, ErrWorkspaceMembershipRequired) {
		t.Fatalf("missing index error = %v, want membership required", err)
	}
}
