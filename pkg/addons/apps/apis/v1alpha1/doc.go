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
// +groupName=apps.ai.railgrid.ai

// Package v1alpha1 is the API of the apps add-on: App Studio, an AI
// workspace for building an application, from a template, in a repository,
// with a development sandbox, previews and releases.
//
//	Project   one application: its template, repository, environments and
//	          the infrastructure Instances behind them, and its identity
//	Session   one conversation with the project's assistant, private to the
//	          person who started it
//	Studio    the workspace's shared services (search, a preview browser)
//	          and the model a project's assistant uses unless told otherwise
//
// Every kind is the workspace's own and cluster-scoped. What a Project runs
// on belongs to other add-ons and is reached through their APIs: Instances of
// infrastructure, Repositories of code, Models and Skills of ai.
package v1alpha1
