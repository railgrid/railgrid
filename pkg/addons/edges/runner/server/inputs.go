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

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const folderInputsDir = ".inputs"

func stagedInputDir(stateDir, attemptID string) string {
	return filepath.Join(stateDir, "input-staging", attemptID)
}

func stagedInputPath(stateDir, attemptID, id string) string {
	return filepath.Join(stagedInputDir(stateDir, attemptID), id+".bin")
}

func folderMaterializedInputDir(stateDir, attemptID string) string {
	return filepath.Join(stateDir, "worktrees", folderInputsDir, attemptID)
}

func materializedInputRoot(stateDir, workdir, attemptID string, folderWorkspace bool) (string, []string) {
	if folderWorkspace {
		return filepath.Join(stateDir, "worktrees"), []string{folderInputsDir, attemptID}
	}
	return workdir, []string{".railgrid", "inputs", attemptID}
}

func materializedInputDir(workdir, attemptID string) string {
	return filepath.Join(workdir, ".railgrid", "inputs", attemptID)
}

func materializedInputPath(workdir, attemptID string, file runner.InputFile) string {
	return materializedInputPathFor("", workdir, attemptID, false, file)
}

func materializedInputPathFor(stateDir, workdir, attemptID string, folderWorkspace bool, file runner.InputFile) string {
	root, base := materializedInputRoot(stateDir, workdir, attemptID, folderWorkspace)
	components := append([]string{root}, base...)
	components = append(components, inputDirectoryComponents(file)...)
	components = append(components, path.Base(inputRelativePath(file)))
	return filepath.Join(components...)
}

func inputRelativePath(file runner.InputFile) string {
	if file.RelativePath != "" {
		return file.RelativePath
	}
	return file.Name
}

func inputDirectoryComponents(file runner.InputFile) []string {
	group := file.ID
	if file.GroupID != "" {
		group = "group-" + file.GroupID
	}
	components := []string{group}
	if parent := path.Dir(inputRelativePath(file)); parent != "." {
		components = append(components, strings.Split(parent, "/")...)
	}
	return components
}

func verifyInputFile(path string, ref runner.InputFile) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() != ref.Size {
		return errors.New("staged input is not the expected regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return errors.New("staged input changed while it was opened")
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(io.Discard, hash), io.LimitReader(f, runner.MaxInputFileBytes+1))
	if err != nil {
		return err
	}
	if written != ref.Size || "sha256:"+hex.EncodeToString(hash.Sum(nil)) != ref.Digest {
		return errors.New("staged input size or digest does not match its manifest")
	}
	return nil
}

// ensureInputDirectory creates a path below workdir without following a
// symlink at any component. Workspaces are writable by the harness, so the
// input destination must never trust a preexisting .railgrid symlink.
func ensureInputDirectory(workdir string, components ...string) (string, error) {
	root, err := filepath.Abs(workdir)
	if err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("input workdir is not a real directory")
	}
	current := root
	for _, component := range components {
		if component == "" || component == "." || component == ".." || filepath.Base(component) != component {
			return "", errors.New("input destination contains an unsafe path component")
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(current, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("input destination contains a non-directory or symlink")
		}
	}
	return current, nil
}

func existingInputDirectory(workdir string, components ...string) (string, error) {
	root, err := filepath.Abs(workdir)
	if err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("input workdir is not a real directory")
	}
	current := root
	for _, component := range components {
		if component == "" || component == "." || component == ".." || filepath.Base(component) != component {
			return "", errors.New("input destination contains an unsafe path component")
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("input destination contains a non-directory or symlink")
		}
	}
	return current, nil
}
