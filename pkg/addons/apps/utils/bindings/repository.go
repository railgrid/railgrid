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

package bindings

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// RepositoryGVK is the code add-on's Repository.
var RepositoryGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Repository"}

// A project's claim on a code Repository: ProjectLabel names the project and
// RepositoryProjectUIDAnnotation its incarnation, so a project deleted and
// recreated under the same name does not inherit its predecessor's
// repository.
const (
	RepositoryProjectUIDAnnotation = "apps.ai.railgrid.ai/project-uid"
	// RepositoryAdoptedAnnotation marks a Repository a project imported
	// rather than created. It is never deleted with the project.
	RepositoryAdoptedAnnotation = "apps.ai.railgrid.ai/adopted"
	// RepositoryCreateOnlyAnnotation asks the code add-on to create the
	// remote and never to take over one that exists: a name already taken
	// on the host is a RepositoryIdentityConflict rather than someone
	// else's code.
	RepositoryCreateOnlyAnnotation = "code.railgrid.ai/create-only"
)

// On the Project.
const (
	// SupersededRepositoryAnnotation names a Repository the project moved
	// away from and still has to release. It survives a failure between the
	// Project write and the Repository write.
	SupersededRepositoryAnnotation = "apps.ai.railgrid.ai/superseded-repository"
	// RepositoryNameAttemptsAnnotation counts the automatic renames after a
	// name conflict on the git host, up to MaxRepositoryNameAttempts.
	RepositoryNameAttemptsAnnotation = "apps.ai.railgrid.ai/repository-name-attempts"
	// InitializeRepositoryAnnotation asks for the project's working copy to
	// be committed whole into the named, new Repository, after a rename
	// replaced the one it was going to go to. It is the working-copy commit
	// flow's to read, and that flow is not ported yet: until it is, the
	// intent is recorded and nothing acts on it.
	InitializeRepositoryAnnotation = "apps.ai.railgrid.ai/initialize-repository"
)

// MaxRepositoryNameAttempts bounds the automatic renames.
const MaxRepositoryNameAttempts = 5
