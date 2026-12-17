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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// GroupName is the API group of the ai add-on.
	GroupName = "ai.railgrid.ai"
	// Version is the served and stored version.
	Version = "v1alpha1"
	// APIExportName is the APIExport the add-on publishes this group in.
	APIExportName = "ai.providers.railgrid.ai"

	// OwnerLabel and Owner mark a Secret as one for the ai add-on. The export
	// claims Secrets only with OwnerLabel=Owner as its defaultSelector
	// (assets/kcp/apiexport.yaml), so kcp shows the add-on exactly the Secrets
	// that carry it: a key written without it is invisible to the add-on.
	OwnerLabel = "railgrid.ai/owner"
	Owner      = "ai"

	// SecretNamespace is where every Secret a kind of this group names lives,
	// in the workspace of the object naming it.
	SecretNamespace = "default"
)

var (
	SchemeGroupVersion = schema.GroupVersion{Group: GroupName, Version: Version}
	SchemeBuilder      = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion,
		&ModelProvider{},
		&ModelProviderList{},
		&Model{},
		&ModelList{},
		&Skill{},
		&SkillList{},
		&SharedSkill{},
		&SharedSkillList{},
		&SkillSettings{},
		&SkillSettingsList{},
		&ToolConnection{},
		&ToolConnectionList{},
		&EndpointSlice{},
		&EndpointSliceList{},
	)
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}
