//go:build !unix && !windows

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

package harness

import "os"

// TrustedFileOwner accepts files on unsupported non-Unix targets; platform ACL
// checks are implemented separately on Windows.
func TrustedFileOwner(os.FileInfo) bool { return true }

func trustedPathPermissions(string, os.FileInfo) bool { return true }
