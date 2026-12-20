//go:build !unix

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

package harnessplane

import "os"

// accessibleBy has no POSIX ownership to evaluate here; the runner runs as the
// agent's own account on these platforms, so an executable file is usable.
// AccessibleBy reports whether uid/gid can traverse and execute path.
func AccessibleBy(path string, uid, gid int) bool { return accessibleBy(path, uid, gid) }

func accessibleBy(string, int, int) bool { return true }

func isRootOwnedDir(os.FileInfo) bool { return false }
