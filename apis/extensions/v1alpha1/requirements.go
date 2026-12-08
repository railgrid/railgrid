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

// RequiredAddonLabel marks the APIBinding, in an add-on's workspace, of an
// add-on its Addon requires (spec.requires), with that add-on's name. The hub
// keeps one for every requirement and deletes it once the add-on is no
// longer required; the add-on's init reads the identity of the required
// add-on's APIExport off it.
const RequiredAddonLabel = "extensions.railgrid.ai/required-addon"
