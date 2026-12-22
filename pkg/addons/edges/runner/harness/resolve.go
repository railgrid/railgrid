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
	"os/exec"
	"path/filepath"
	"strings"
)

const defaultWindowsPathExt = ".COM;.EXE;.BAT;.CMD"

// ResolveBinary returns the path the harness should execute for name.
//
// It prefers what the environment already resolves, so an operator who set an
// explicit path or a working PATH keeps exactly what they configured. Only
// when that fails does it search WellKnownBinDirs. A name that is already a
// path is returned untouched, and a name found nowhere is returned untouched
// too: the caller's own "not found in $PATH" error is the clearest thing a
// reader can act on, and inventing a path would only move the failure.
func ResolveBinary(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.ContainsRune(trimmed, os.PathSeparator) || strings.ContainsRune(trimmed, '/') {
		return name
	}
	if resolved, err := exec.LookPath(trimmed); err == nil {
		return resolved
	}
	home, _ := os.UserHomeDir()
	for _, dir := range WellKnownBinDirs {
		expanded := dir
		if after, found := strings.CutPrefix(dir, "~/"); found {
			if home == "" {
				continue
			}
			expanded = filepath.Join(home, filepath.FromSlash(after))
		}
		for _, candidate := range ResolveCandidatesInDir(expanded, trimmed) {
			if IsExecutableFile(candidate) {
				return candidate
			}
		}
	}
	return name
}

func windowsPathExts(pathext string) []string {
	if strings.TrimSpace(pathext) == "" {
		pathext = defaultWindowsPathExt
	}
	var exts []string
	for _, raw := range strings.Split(pathext, ";") {
		ext := strings.TrimSpace(raw)
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		exts = append(exts, strings.ToLower(ext))
	}
	if len(exts) == 0 {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	return exts
}

func expandWindowsCandidates(dir, name, pathext string) []string {
	if filepath.Ext(name) != "" {
		return []string{filepath.Join(dir, name)}
	}
	exts := windowsPathExts(pathext)
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		out = append(out, filepath.Join(dir, name+ext))
	}
	return out
}

// HasWindowsExecutableExt reports whether path carries an extension listed in
// pathext (defaulting to .COM;.EXE;.BAT;.CMD when empty), compared
// case-insensitively.
func HasWindowsExecutableExt(path, pathext string) bool {
	return hasWindowsExecutableExt(path, pathext)
}

func hasWindowsExecutableExt(path, pathext string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		return false
	}
	for _, allowed := range windowsPathExts(pathext) {
		if ext == allowed {
			return true
		}
	}
	return false
}
