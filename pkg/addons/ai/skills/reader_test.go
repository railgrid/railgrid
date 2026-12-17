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

package skills

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// The platform's skills are read from the workspace itself, and nothing else
// is: the reader they are kept from is never asked for them.
func TestWithDirectSharedSkills(t *testing.T) {
	var direct atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/ai.railgrid.ai/v1alpha1/sharedskills" {
			http.NotFound(w, r)
			return
		}
		direct.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"ai.railgrid.ai/v1alpha1","kind":"SharedSkillList","items":[` +
			`{"apiVersion":"ai.railgrid.ai/v1alpha1","kind":"SharedSkill","metadata":{"name":"humanize"},` +
			`"spec":{"document":"---\nname: humanize\ndescription: Rewrite.\n---\nBody.\n"}}]}`))
	}))
	defer server.Close()

	var cachedShared, cachedOwn atomic.Int32
	cached := fake.NewClientBuilder().WithScheme(aiScheme(t)).WithObjects(own("deploy")).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			switch list.(type) {
			case *aiv1alpha1.SharedSkillList:
				cachedShared.Add(1)
			case *aiv1alpha1.SkillList:
				cachedOwn.Add(1)
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()

	reader, err := WithDirectSharedSkills(cached, &rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := Resolve(context.Background(), ResolveOptions{Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, entry := range snapshot.Entries {
		ids[entry.QualifiedName] = true
	}
	if !ids["system:humanize"] || !ids["workspace:deploy"] || len(ids) != 2 {
		t.Errorf("resolved %v, want the platform's skill from the workspace and the workspace's own from the cache", ids)
	}
	if direct.Load() != 1 || cachedShared.Load() != 0 || cachedOwn.Load() != 1 {
		t.Errorf("platform skills: %d direct, %d cached; own skills: %d cached; want 1, 0, 1", direct.Load(), cachedShared.Load(), cachedOwn.Load())
	}

	// With no config there is nothing to read them through but the reader.
	same, err := WithDirectSharedSkills(cached, nil)
	if _, wrapped := same.(directSharedSkills); err != nil || wrapped {
		t.Errorf("a nil config: wrapped %v, %v; want the reader as it is", wrapped, err)
	}
}
