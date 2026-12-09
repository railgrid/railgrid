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

// Package scheme builds the runtime.Scheme the agents add-on's managers and
// clients share: its own kinds, the ai.railgrid.ai kinds an Agent names,
// core/v1 (Secrets, ServiceAccounts) and the kcp kinds the APIExport
// provider watches. An edges LinuxServer or MacOSServer is read
// unstructured: the add-on only asks whether one is there.
package scheme

import (
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"

	apiskcpv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apiskcpv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	corev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// NewScheme returns the scheme. It panics on a registration error, which is a
// programming mistake.
func NewScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(corev1alpha1.AddToScheme(s))
	utilruntime.Must(apiskcpv1alpha1.AddToScheme(s))
	utilruntime.Must(apiskcpv1alpha2.AddToScheme(s))
	utilruntime.Must(aiv1alpha1.AddToScheme(s))
	utilruntime.Must(agentsv1alpha1.AddToScheme(s))
	utilruntime.Must(appsv1alpha1.AddToScheme(s))
	return s
}
