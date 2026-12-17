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
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// DynamicReader reads a workspace's skill kinds through a dynamic client, for
// Resolve: a caller that holds only a client acting as someone (an MCP
// server answering as its caller) resolves the catalog as them. It reads
// SharedSkills, Skills and SkillSettings, typed or unstructured, and nothing
// else.
func DynamicReader(client dynamic.Interface) client.Reader { return dynamicReader{client: client} }

type dynamicReader struct{ client dynamic.Interface }

var skillResources = map[string]string{
	"SharedSkill":       "sharedskills",
	"SharedSkillList":   "sharedskills",
	"Skill":             "skills",
	"SkillList":         "skills",
	"SkillSettings":     "skillsettings",
	"SkillSettingsList": "skillsettings",
}

func skillResource(object runtime.Object) (schema.GroupVersionResource, error) {
	kind := object.GetObjectKind().GroupVersionKind().Kind
	switch object.(type) {
	case *aiv1alpha1.SharedSkill:
		kind = "SharedSkill"
	case *aiv1alpha1.SharedSkillList:
		kind = "SharedSkillList"
	case *aiv1alpha1.Skill:
		kind = "Skill"
	case *aiv1alpha1.SkillList:
		kind = "SkillList"
	case *aiv1alpha1.SkillSettings:
		kind = "SkillSettings"
	case *aiv1alpha1.SkillSettingsList:
		kind = "SkillSettingsList"
	}
	resource, ok := skillResources[kind]
	if !ok {
		return schema.GroupVersionResource{}, &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: aiv1alpha1.GroupName, Kind: kind}}
	}
	return aiv1alpha1.SchemeGroupVersion.WithResource(resource), nil
}

func (r dynamicReader) Get(ctx context.Context, key client.ObjectKey, object client.Object, _ ...client.GetOption) error {
	gvr, err := skillResource(object)
	if err != nil {
		return err
	}
	got, err := r.client.Resource(gvr).Get(ctx, key.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if u, ok := object.(*unstructured.Unstructured); ok {
		u.Object = got.Object
		return nil
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(got.Object, object)
}

func (r dynamicReader) List(ctx context.Context, list client.ObjectList, _ ...client.ListOption) error {
	gvr, err := skillResource(list)
	if err != nil {
		return err
	}
	got, err := r.client.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	if u, ok := list.(*unstructured.UnstructuredList); ok {
		*u = *got
		return nil
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(got.UnstructuredContent(), list); err != nil {
		return fmt.Errorf("reading %s: %w", gvr.Resource, err)
	}
	return nil
}

// WithDirectSharedSkills is reader with the workspace's SharedSkills read
// through config instead: straight from the workspace, with no cache in
// between. An add-on's client in a workspace is backed by one cache over
// every workspace that bound it, and kcp serves SharedSkills from its cache
// server one workspace at a time, so that cache can never fill for them and
// a read through it waits for good. A nil config is reader as it is.
func WithDirectSharedSkills(reader client.Reader, config *rest.Config) (client.Reader, error) {
	if config == nil {
		return reader, nil
	}
	direct, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("a client for the workspace's platform skills: %w", err)
	}
	return directSharedSkills{Reader: reader, shared: DynamicReader(direct)}, nil
}

type directSharedSkills struct {
	client.Reader
	shared client.Reader
}

func (r directSharedSkills) Get(ctx context.Context, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
	if resource, err := skillResource(object); err == nil && resource.Resource == "sharedskills" {
		return r.shared.Get(ctx, key, object, opts...)
	}
	return r.Reader.Get(ctx, key, object, opts...)
}

func (r directSharedSkills) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if resource, err := skillResource(list); err == nil && resource.Resource == "sharedskills" {
		return r.shared.List(ctx, list, opts...)
	}
	return r.Reader.List(ctx, list, opts...)
}
