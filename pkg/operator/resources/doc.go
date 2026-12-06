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

// Package resources holds what every reconciler of the operator shares: the
// names of the objects the operator creates, their labels and owner
// references, how an image is resolved, and the create-or-update helper.
//
// A name is decided here and nowhere else. One reconciler creates an object
// and another reads it, and the two agree because both call the same
// function.
package resources
