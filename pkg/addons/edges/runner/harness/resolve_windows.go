//go:build windows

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

// WellKnownBinDirs are the directories a coding agent or toolchain is commonly
// installed into on Windows, searched in this order when PATH does not already
// resolve it.
var WellKnownBinDirs = windowsWellKnownBinDirs() //nolint:gochecknoglobals

func windowsWellKnownBinDirs() []string {
	progFiles := os.Getenv("ProgramFiles")
	if progFiles == "" {
		progFiles = `C:\Program Files`
	}
	localAppData := os.Getenv("LocalAppData")
	dirs := []string{
		"~/.local/bin",
		"~/bin",
		"~/AppData/Roaming/npm",
		"~/AppData/Local/Programs",
		"~/AppData/Local/Microsoft/WinGet/Links",
		"~/scoop/shims",
		"~/.bun/bin",
		"~/.volta/bin",
		"~/.cargo/bin",
		"~/node_modules/.bin",
	}
	if localAppData != "" {
		dirs = append(dirs,
			filepath.Join(localAppData, "Programs"),
			filepath.Join(localAppData, "Microsoft", "WinGet", "Links"),
		)
	}
	dirs = append(dirs,
		filepath.Join(progFiles, "Git", "cmd"),
		filepath.Join(progFiles, "Git", "usr", "bin"),
		filepath.Join(progFiles, "nodejs"),
		filepath.Join(progFiles, "Go", "bin"),
		filepath.Join(progFiles, "Docker", "Docker", "resources", "bin"),
	)
	return dirs
}

// ResolveCandidatesInDir expands name in dir across PATHEXT extensions when
// name has no extension.
func ResolveCandidatesInDir(dir, name string) []string {
	return expandWindowsCandidates(dir, name, os.Getenv("PATHEXT"))
}

// IsExecutableFile reports whether path is a regular file with an executable
// Windows extension (.exe, .cmd, .bat, .com, or an entry from PATHEXT).
func IsExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return hasWindowsExecutableExt(path, os.Getenv("PATHEXT"))
}
