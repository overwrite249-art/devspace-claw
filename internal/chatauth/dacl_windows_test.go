//go:build windows

package chatauth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// assertOwnerOnly fails t unless path's DACL is protected (nothing inherited from
// its folder) and grants only this user and SYSTEM: Windows keeps no 0600,
// and a config folder elsewhere than the profile (C:\tools\devspace) gave
// Authenticated Users Modify, so any local account could read the hashes or
// write a password of its own (TODO #70).
func assertOwnerOnly(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("read %s's DACL: %v", path, err)
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Errorf("%s inherits its folder's DACL (control %#x, %v)", path, control, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("%s has no DACL (everyone may do anything): %v", path, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user.User.Sid) && !sid.Equals(system) {
			t.Errorf("%s grants %s (mask %#x)", path, sid, ace.Mask)
		}
	}
}

// WritePrivate's file is owner-only with its content (TODO #1006).
func TestWritePrivateIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "chat", "lan-key.pem")
	if err := WritePrivate(path, []byte("key")); err != nil {
		t.Fatal(err)
	}
	assertOwnerOnly(t, path)
	assertOwnerOnly(t, filepath.Dir(path))
	if !OwnerOnly(path) {
		t.Error("OwnerOnly does not know WritePrivate's file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "key" {
		t.Errorf("content %q, %v", data, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestSecretsAndSessionsAreOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	if err := SaveSecret(dir, PasswordFile, "$argon2id$x"); err != nil {
		t.Fatal(err)
	}
	assertOwnerOnly(t, dir)
	assertOwnerOnly(t, filepath.Join(dir, PasswordFile))

	path := filepath.Join(t.TempDir(), "state", "chat", "sessions.json")
	s, err := OpenSessions(path, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Start("pw", "203.0.113.5", "test", false); err != nil {
		t.Fatal(err)
	}
	assertOwnerOnly(t, filepath.Dir(path))
	assertOwnerOnly(t, path)

	// A folder that is already owner-only is not set again (that re-applies
	// its entries to all it holds, the chat's images too, on every save):
	// privateDir skips one that ownerOnly accepts, and only that one.
	if !ownerOnly(filepath.Dir(path)) {
		t.Error("ownerOnly does not know the folder privateDir made")
	}
	if ownerOnly(t.TempDir()) {
		t.Error("ownerOnly takes an inherited folder for an owner-only one")
	}
}
