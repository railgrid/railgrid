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

// +k8s:deepcopy-gen=package,register
// +groupName=operator.railgrid.ai

// Package v1alpha1 contains the API of the railgrid operator: a Platform is
// one installation of Railgrid on a Kubernetes cluster, a PlatformAddon is one
// add-on running for it, and a RuntimeCluster is a cluster add-ons deploy
// workloads to.
//
// These are kinds of the hosting cluster, installed there as CRDs
// (config/operator/crds). They are not served through kcp: they never become
// APIResourceSchemas and are in no APIExport.
package v1alpha1
