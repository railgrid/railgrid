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

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/safeio"
)

func currentSSHUsername() (string, error) {
	current, err := user.Current()
	if err != nil {
		return "", err
	}
	host, _ := os.Hostname()
	return normalizeWindowsSSHUsername(current.Username, host), nil
}

func protectSSHPrivateKey(path string) error {
	return safeio.RestrictOwnerOnly(path)
}

func isCurrentUserInAdmins() bool {
	adminsSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false
	}
	token := windows.GetCurrentProcessToken()
	if member, err := token.IsMember(adminsSID); err == nil && member {
		return true
	}
	// Under UAC split-token elevation, the unelevated token holds
	// Administrators as deny-only, while the linked token reveals whether the
	// account belongs to Administrators (which sshd still treats as admin).
	var linked windows.Token
	var retLen uint32
	err = windows.GetTokenInformation(token, windows.TokenLinkedToken, (*byte)(unsafe.Pointer(&linked)), uint32(unsafe.Sizeof(linked)), &retLen)
	if err == nil && linked != 0 {
		defer linked.Close() //nolint:errcheck
		if member, err := linked.IsMember(adminsSID); err == nil && member {
			return true
		}
	}
	return false
}

// authorize adds a public key line to the Windows authorized_keys location
// that OpenSSH Server reads for the current account, applying the required
// protected NTFS DACL.
func authorize(line string) error {
	if isCurrentUserInAdmins() {
		programData := os.Getenv("ProgramData")
		if programData == "" {
			programData = `C:\ProgramData`
		}
		dir := filepath.Join(programData, "ssh")
		path := filepath.Join(dir, "administrators_authorized_keys")
		if err := appendAuthorizedKey(dir, path, line, safeio.RestrictAdminSSH); err != nil {
			if errors.Is(err, os.ErrPermission) {
				return fmt.Errorf(
					"OpenSSH on Windows reads %s for administrator accounts, which requires elevated write permission: "+
						"run as a standard non-admin user, pass --ssh-password / --ssh-private-key, or pre-authorize the key in %s: %w",
					path, path, err)
			}
			return err
		}
		return nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".ssh")
	path := filepath.Join(dir, "authorized_keys")
	return appendAuthorizedKey(dir, path, line, func(p string) error {
		if err := safeio.RestrictOwnerOnly(dir); err != nil {
			return err
		}
		return safeio.RestrictOwnerOnly(p)
	})
}

func appendAuthorizedKey(dir, path, line string, protect func(string) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, have := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(have) == line {
			return protect(path)
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		line = "\n" + line
	}
	_, writeErr := file.WriteString(line + "\n")
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return protect(path)
}
