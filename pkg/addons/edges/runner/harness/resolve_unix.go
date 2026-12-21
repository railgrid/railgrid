//go:build !windows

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

import (
	"os"
	"path/filepath"
)

// WellKnownBinDirs are the directories a coding agent is commonly installed
// into, searched in this order when PATH does not already resolve it.
//
// Entries beginning with "~/" are expanded against the RUNNER's home, which is
// the account the harness process itself runs as.
var WellKnownBinDirs = []string{
	"~/.local/bin",
	"~/bin",
	"/usr/local/bin",
	"/opt/homebrew/bin",
	"/opt/local/bin",
	"/usr/bin",
	"/bin",
	"/snap/bin",
	"~/.npm-global/bin",
	"~/.bun/bin",
	"~/.volta/bin",
	"~/.asdf/shims",
	"~/.nvm/current/bin",
	"~/node_modules/.bin",
	// The Codex app for macOS carries the codex CLI, app-server included.
	"/Applications/Codex.app/Contents/Resources",
}

// ResolveCandidatesInDir returns the candidate executable paths for name in dir.
func ResolveCandidatesInDir(dir, name string) []string {
	return []string{filepath.Join(dir, name)}
}

// IsExecutableFile reports whether path is a regular file this process may
// execute. A directory or a mode without any execute bit is not a candidate.
func IsExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}
