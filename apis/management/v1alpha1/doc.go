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
// +k8s:openapi-gen=true
// +groupName=management.railgrid.ai

// Package v1alpha1 contains the kinds the platform's managers write: the
// workspaces of platform services (SystemWorkspace) and what every team
// workspace gets without anyone binding it (WorkspaceSeed). They are stored
// in root:railgrid:system:management and served to managers only, by the
// management virtual workspace.
package v1alpha1
