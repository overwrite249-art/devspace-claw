//go:build windows

package chatauth

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// privateDir makes dir this user's alone: a protected DACL (nothing
// inherited) granting only this user and SYSTEM, inherited by what is made
// in it. Windows keeps no 0700; a folder outside the profile inherited
// "Authenticated Users: Modify", so any local account could read the
// password hash and sessions, or replace the password file (TODO #70).
//
// A folder that is already so is left alone: setting it again re-applies
// the inherited entries to everything in it (the chat's images), on every
// sessions save.
func privateDir(dir string) error {
	if ownerOnly(dir) {
		return nil
	}
	return ownerOnlyDACL(dir, windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
}

// privateFile gives path the same DACL, for itself alone.
func privateFile(path string) error {
	return ownerOnlyDACL(path, windows.NO_INHERITANCE)
}

// ownerOnly reports whether path's DACL is protected and allows only this
// user and SYSTEM.
func ownerOnly(path string) bool {
	user, system, err := ownerSIDs()
	if err != nil {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount == 0 {
		return false
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user) && !sid.Equals(system) {
			return false
		}
	}
	return true
}

// ownerSIDs are this user's SID and SYSTEM's.
func ownerSIDs() (user, system *windows.SID, err error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, fmt.Errorf("find this user: %w", err)
	}
	system, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, nil, fmt.Errorf("find SYSTEM: %w", err)
	}
	return token.User.Sid, system, nil
}

func ownerOnlyDACL(path string, inheritance uint32) error {
	user, system, err := ownerSIDs()
	if err != nil {
		return err
	}
	grant := func(sid *windows.SID, kind windows.TRUSTEE_TYPE) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  kind,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		}
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		grant(user, windows.TRUSTEE_IS_USER),
		grant(system, windows.TRUSTEE_IS_WELL_KNOWN_GROUP),
	}, nil)
	if err != nil {
		return fmt.Errorf("build an owner-only ACL: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("make %s this user's alone: %w", path, err)
	}
	return nil
}
