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

	"golang.org/x/sys/windows"
)

// TrustedFileOwner returns true on Windows where POSIX stat ownership is
// replaced by trustedPathPermissions checking the Windows security descriptor.
func TrustedFileOwner(os.FileInfo) bool { return true }

// trustedPathPermissions verifies that path's NTFS owner is the current user,
// LocalSystem, or Administrators. Go's os.FileInfo.Mode() always reports 0666 or
// 0777 on Windows, so POSIX group/other write bits cannot be checked there.
func trustedPathPermissions(path string, _ os.FileInfo) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return false
	}
	ownerSID, _, err := sd.Owner()
	if err != nil || ownerSID == nil {
		return false
	}
	if tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && tokenUser.User.Sid != nil {
		if windows.EqualSid(ownerSID, tokenUser.User.Sid) {
			return true
		}
	}
	for _, wellKnown := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinLocalSystemSid,
		windows.WinBuiltinAdministratorsSid,
	} {
		if sid, err := windows.CreateWellKnownSid(wellKnown); err == nil && windows.EqualSid(ownerSID, sid) {
			return true
		}
	}
	return false
}
