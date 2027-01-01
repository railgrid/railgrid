// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

func TestListRepositoriesAsksForWhatTheCredentialReaches(t *testing.T) {
	for kind, want := range map[api.ConnectionCredentialType]string{
		api.CredentialTypeGitHubApp: "/installation/repositories",
		api.CredentialTypePAT:       "/user/repos",
		api.CredentialTypeOAuth:     "/user/repos",
	} {
		t.Run(string(kind), func(t *testing.T) {
			last := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, want) || r.URL.Query().Get("page") != "2" || r.URL.Query().Get("per_page") != "100" {
					t.Errorf("asked %s, want page 2 of %s", r.URL, want)
				}
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
				}
				w.Header().Set("Content-Type", "application/json")
				if !last {
					w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=3>; rel="next"`, r.Host, r.URL.Path))
				}
				list := fmt.Sprintf(`[{"name":"app","private":true,"owner":{"login":"acme"},"description":%q},{"name":"docs","fork":true,"archived":true,"owner":{"login":"partner"}}]`, strings.Repeat("é", 600))
				if kind == api.CredentialTypeGitHubApp {
					list = `{"total_count":2,"repositories":` + list + `}`
				}
				_, _ = w.Write([]byte(list))
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Type: kind, Owner: "acme", BaseURL: server.URL}}

			list, err := New().ListRepositories(context.Background(), conn, backend.Credential{Token: "test-token"}, "2")
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Items) != 2 || list.Metadata.Continue != "3" {
				t.Fatalf("list = %+v", list)
			}
			if got := list.Items[0]; got.Owner != "acme" || got.Name != "app" || !got.Private || got.Description != strings.Repeat("é", maxDescription) {
				t.Errorf("first = %+v", got)
			}
			// A repository of another account keeps its own owner.
			if got := list.Items[1]; got != (backend.AvailableRepository{Owner: "partner", Name: "docs", Fork: true, Archived: true}) {
				t.Errorf("second = %+v", got)
			}
			last = true
			if list, err = New().ListRepositories(context.Background(), conn, backend.Credential{Token: "test-token"}, "2"); err != nil || list.Metadata.Continue != "" {
				t.Errorf("the last page = %+v, %v", list, err)
			}
		})
	}
}

func TestListRepositoriesRefusesAnInventedContinue(t *testing.T) {
	conn := &api.Connection{Spec: api.ConnectionSpec{Type: api.CredentialTypePAT, Owner: "acme"}}
	for _, after := range []string{"0", "-1", "01", "x", "1001"} {
		if _, err := New().ListRepositories(context.Background(), conn, backend.Credential{Token: "t"}, after); err == nil {
			t.Errorf("continue %q was accepted", after)
		}
	}
}
