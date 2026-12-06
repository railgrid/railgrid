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

package controllers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

func session(name, project string, projectUID types.UID, model string) *appsv1alpha1.Session {
	s := &appsv1alpha1.Session{
		ObjectMeta: metav1.ObjectMeta{Name: name, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: "Project", Name: project, UID: projectUID,
		}}},
		Spec: appsv1alpha1.SessionSpec{ProjectRef: project, ThreadID: name},
	}
	if model != "" {
		s.Annotations = map[string]string{appsv1alpha1.SessionModelAnnotation: model}
	}
	return s
}

// A Project's ServiceAccount is granted `use` on the Model assigned to it
// and on every Model one of its own Sessions names, and on nothing else.
func TestProjectUses(t *testing.T) {
	project := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "todo", UID: "p-1"}, Status: appsv1alpha1.ProjectStatus{Model: "house"}}
	objects := []client.Object{
		project,
		&appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}, Spec: appsv1alpha1.StudioSpec{DefaultModel: "house"}},
		session("s-a", "todo", "p-1", "gpt-6-sol"),
		session("s-b", "todo", "p-1", ""),
		session("s-c", "todo", "p-1", "house"),
		// Another project's, and a predecessor's of the same name.
		session("s-d", "other", "p-2", "elsewhere"),
		session("s-e", "todo", "p-0", "stale"),
	}
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(objects...).Build()
	grants, err := ProjectUses(context.Background(), c, project)
	if err != nil {
		t.Fatal(err)
	}
	findAddons := rbacv1.PolicyRule{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: []string{"get", "list"}}
	readCatalog := rbacv1.PolicyRule{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"clusterroles"}, ResourceNames: []string{"railgrid:workspace-tools"}, Verbs: []string{"get"}}
	want := []rbacv1.PolicyRule{{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"models"}, ResourceNames: []string{"gpt-6-sol", "house"}, Verbs: []string{"use"}}, findAddons, readCatalog}
	if got := workloadidentity.Rules(grants); !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("rules = %+v, want %+v", got, want)
	}

	// No Model assigned and no Session naming one: no rule on Models.
	project.Status.Model = ""
	bare := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(project, session("s-b", "todo", "p-1", "")).Build()
	grants, err = ProjectUses(context.Background(), bare, project)
	if err != nil {
		t.Fatal(err)
	}
	if got := workloadidentity.Rules(grants); !equality.Semantic.DeepEqual(got, []rbacv1.PolicyRule{findAddons, readCatalog}) {
		t.Errorf("rules = %+v, want only finding the add-ons and their verbs", got)
	}
}

// An action a person approved on an integration is a rule of the role:
// create on "<resource>/<verb>" of that object, by name. A revoked action,
// one of another version, and one without its approval record are not; and
// with an action in force the project may call its own integration-actions.
func TestProjectUsesIntegrations(t *testing.T) {
	approved := func(name, version string) appsv1alpha1.ProjectProviderActionSpec {
		at := metav1.Now()
		return appsv1alpha1.ProjectProviderActionSpec{Name: name, Version: version, SchemaDigest: "sha256:" + strings.Repeat("a", 64), GrantedBy: "alice", GrantedAt: &at}
	}
	revoked := approved("restart", "v1alpha1")
	revoked.Revoked = true
	unrecorded := approved("log", "v1alpha1")
	unrecorded.GrantedBy = ""
	project := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "todo", UID: "p-1"},
		Spec: appsv1alpha1.ProjectSpec{Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
			Name: "development",
			Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
				Name: "db", Provider: "infrastructure", Kind: appsv1alpha1.ProjectBindingKindProviderReference,
				ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Name: "orders-db", APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"},
				AllowedActions: []appsv1alpha1.ProjectProviderActionSpec{
					approved("runtime-status", "v1alpha1"), approved("env", "v1alpha1"), approved("exec", "v2"), revoked, unrecorded,
				},
			}},
		}}},
	}
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(project).Build()
	grants, err := ProjectUses(context.Background(), c, project)
	if err != nil {
		t.Fatal(err)
	}
	rules := workloadidentity.Rules(grants)
	var got []string
	for _, rule := range rules {
		got = append(got, fmt.Sprintf("%s %s %v %v", rule.APIGroups[0], rule.Resources[0], rule.ResourceNames, rule.Verbs))
	}
	want := []string{
		"apis.kcp.io apibindings [] [get list]",
		"apps.ai.railgrid.ai projects [todo] [get]",
		"apps.ai.railgrid.ai projects/integration-actions [todo] [create]",
		"infrastructure.railgrid.ai instances/env [orders-db] [create]",
		"infrastructure.railgrid.ai instances [orders-db] [get]",
		"infrastructure.railgrid.ai instances/runtime-status [orders-db] [create]",
		"rbac.authorization.k8s.io clusterroles [railgrid:workspace-tools] [get]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rules =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func model(name string, created int64, ready, isDefault bool) *aiv1alpha1.Model {
	m := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.Unix(created, 0)},
		Spec:       aiv1alpha1.ModelSpec{Default: isDefault},
	}
	if ready {
		m.Status.Conditions = []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()}}
	}
	return m
}

// The Model a project runs on is a person's choice, else the Studio's
// default, else the workspace's default, else the oldest Ready one; none is
// said, not guessed.
func TestAssignModel(t *testing.T) {
	scheme := appsscheme.NewScheme()
	if err := aiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	studio := func(name string) *appsv1alpha1.Studio {
		return &appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}, Spec: appsv1alpha1.StudioSpec{DefaultModel: name}}
	}
	for name, tc := range map[string]struct {
		spec    string
		objects []client.Object
		want    string
		reason  string
	}{
		"chosen":            {spec: "b", objects: []client.Object{model("a", 1, true, true), model("b", 2, false, false)}, want: "b", reason: "Chosen"},
		"chosen but absent": {spec: "zz", objects: []client.Object{model("a", 1, true, true)}, reason: "ModelNotFound"},
		"studio":            {objects: []client.Object{studio("b"), model("a", 1, true, true), model("b", 2, true, false)}, want: "b", reason: "StudioDefault"},
		"studio's absent":   {objects: []client.Object{studio("zz"), model("a", 1, true, false), model("b", 2, true, true)}, want: "b", reason: "WorkspaceDefault"},
		"oldest ready":      {objects: []client.Object{model("c", 3, true, false), model("a", 1, false, false), model("b", 2, true, false)}, want: "b", reason: "FirstReady"},
		"none":              {objects: []client.Object{model("a", 1, false, false)}, reason: "NoModel"},
	} {
		t.Run(name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "todo"}, Spec: appsv1alpha1.ProjectSpec{Model: tc.spec}}
			got, reason, message, err := assignModel(context.Background(), c, p)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want || reason != tc.reason || message == "" {
				t.Errorf("assigned %q (%s: %s), want %q (%s)", got, reason, message, tc.want, tc.reason)
			}
		})
	}
}
