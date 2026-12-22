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

package safeio

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func isSymlinkOrReparse(info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	// NTFS directory junctions and mount points carry FILE_ATTRIBUTE_REPARSE_POINT
	// even when Go's ModeSymlink check does not classify every reparse tag as one.
	if attr, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return attr.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
	}
	return false
}

func stampPath(path string, mode os.FileMode, uid, gid int) error {
	if uid != 0 || gid != 0 {
		return errors.New("safeio: setting POSIX uid/gid ownership is unsupported on Windows")
	}
	if mode&0o077 == 0 {
		return RestrictOwnerOnly(path)
	}
	return nil
}

func stampFile(f *os.File, mode os.FileMode, uid, gid int) error {
	if uid != 0 || gid != 0 {
		return errors.New("safeio: setting POSIX uid/gid ownership is unsupported on Windows")
	}
	if mode&0o077 == 0 {
		return RestrictOwnerOnly(f.Name())
	}
	return nil
}

func replaceFile(tmpPath, destPath string) error {
	from, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destPath)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// RestrictOwnerOnly replaces path's DACL with a protected DACL granting full
// control only to the current process user, LocalSystem, and Administrators.
func RestrictOwnerOnly(path string) error {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("resolving current Windows user SID: %w", err)
	}
	return restrictDACL(path, true, tokenUser.User.Sid)
}

// RestrictAdminSSH replaces path's DACL with a protected DACL granting full
// control only to LocalSystem and Administrators, matching Windows OpenSSH's
// requirement for %ProgramData%\ssh\administrators_authorized_keys.
func RestrictAdminSSH(path string) error {
	return restrictDACL(path, false, nil)
}

func restrictDACL(path string, includeCurrentUser bool, userSID *windows.SID) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	var inheritance uint32 = windows.NO_INHERITANCE
	if info.IsDir() {
		inheritance = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}

	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("creating SYSTEM SID: %w", err)
	}
	adminsSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return fmt.Errorf("creating Administrators SID: %w", err)
	}

	entries := []windows.EXPLICIT_ACCESS{
		explicitFullAccess(systemSID, windows.TRUSTEE_IS_WELL_KNOWN_GROUP, inheritance),
		explicitFullAccess(adminsSID, windows.TRUSTEE_IS_ALIAS, inheritance),
	}
	if includeCurrentUser && userSID != nil && !windows.EqualSid(userSID, systemSID) {
		entries = append(entries, explicitFullAccess(userSID, windows.TRUSTEE_IS_USER, inheritance))
	}

	dacl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("building protected DACL for %s: %w", path, err)
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
}

func explicitFullAccess(sid *windows.SID, trusteeType windows.TRUSTEE_TYPE, inheritance uint32) windows.EXPLICIT_ACCESS {
	return windows.EXPLICIT_ACCESS{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inheritance,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  trusteeType,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}
}
