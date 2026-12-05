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
	// GroupName is the API group of the apps add-on.
	GroupName = "apps.ai.railgrid.ai"
	// Version is the served and stored version.
	Version = "v1alpha1"
	// APIExportName is the APIExport the add-on publishes this group in.
	APIExportName = "apps.providers.railgrid.ai"

	// OwnerLabel and Owner mark an object the apps add-on wrote into a
	// workspace that bound it. The export claims ServiceAccounts, and each
	// Project's ClusterRole and ClusterRoleBinding, only with OwnerLabel=Owner
	// as their defaultSelector (assets/kcp/apiexport.yaml), so kcp shows the
	// add-on exactly those; its Secrets claim reaches the ai add-on's too.
	OwnerLabel = "railgrid.ai/owner"
	Owner      = "apps"

	// SessionModelAnnotation, on a Session, is the Model its conversation
	// runs on, as the add-on last saw the engine's session name it; none
	// runs on the Studio's defaultModel. The Project's ServiceAccount is
	// granted `use` on every Model its Sessions name.
	SessionModelAnnotation = "apps.ai.railgrid.ai/model"
)

var (
	SchemeGroupVersion = schema.GroupVersion{Group: GroupName, Version: Version}
	SchemeBuilder      = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion,
		&Project{},
		&ProjectList{},
		&Session{},
		&SessionList{},
		&Studio{},
		&StudioList{},
		&EndpointSlice{},
		&EndpointSliceList{},
	)
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}
