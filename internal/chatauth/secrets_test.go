package chatauth

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSecretsAreReadAgainWhenTheyChange(t *testing.T) {
	dir := t.TempDir()
	s := NewSecrets(dir)
	if _, ok := s.Password(); ok {
		t.Fatal("a password without a file")
	}
	if err := SaveSecret(dir, PasswordFile, "$argon2id$first"); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Password(); !ok || got != "$argon2id$first" {
		t.Fatalf("Password() = %q, %v", got, ok)
	}
	if err := SaveSecret(dir, PasswordFile, "$argon2id$second-and-longer"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Password(); got != "$argon2id$second-and-longer" {
		t.Errorf("a changed file was not read again: %q", got)
	}
	// Windows keeps no permission bits but read-only: there the file's DACL
	// is checked instead (TestSecretsAndSessionsAreOwnerOnly).
	if info, err := os.Stat(filepath.Join(dir, PasswordFile)); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("mode %v, %v; want 0600", info.Mode().Perm(), err)
	}
	if err := RemoveSecret(dir, PasswordFile); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Password(); ok {
		t.Error("a removed password is still there")
	}
	if err := RemoveSecret(dir, PasswordFile); err != nil {
		t.Errorf("removing it twice: %v", err)
	}
	var told []string
	s.OnChange(func(name string, set bool) { told = append(told, fmt.Sprint(name, " ", set)) })
	if err := SaveSecret(dir, PasswordFile, "$argon2id$planted"); err != nil {
		t.Fatal(err)
	}
	s.Password()
	s.Password()
	if err := RemoveSecret(dir, PasswordFile); err != nil {
		t.Fatal(err)
	}
	s.Password()
	if want := []string{PasswordFile + " true", PasswordFile + " false"}; fmt.Sprint(told) != fmt.Sprint(want) {
		t.Errorf("told %v, want %v", told, want)
	}
	if fresh := NewSecrets(dir); true {
		fresh.OnChange(func(string, bool) { t.Error("a first read was told as a change") })
		fresh.Password()
	}
	if err := os.WriteFile(filepath.Join(dir, TOTPFile), []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.TOTP(); ok {
		t.Error("an empty TOTP file counts as a secret")
	}
}
