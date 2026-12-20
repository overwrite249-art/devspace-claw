package chatauth

import (
	"errors"
	"strings"
	"testing"
)

func TestAPasswordMatchesOnlyItsHash(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Errorf("hash %q is not argon2id with the planned costs", hash)
	}
	for _, tc := range []struct {
		password string
		want     bool
	}{
		{"correct horse battery", true},
		{"correct horse batterY", false},
		{"", false},
		{"correct horse battery ", false},
	} {
		got, err := VerifyPassword(hash, tc.password)
		if err != nil || got != tc.want {
			t.Errorf("VerifyPassword(%q) = %v, %v; want %v", tc.password, got, err, tc.want)
		}
	}
	again, err := HashPassword("correct horse battery")
	if err != nil || again == hash {
		t.Errorf("the same password hashed twice gave the same hash: the salt is not fresh")
	}
}

func TestAShortPasswordIsRefused(t *testing.T) {
	if _, err := HashPassword("elevenchars"); err == nil {
		t.Error("an 11-character password was accepted")
	}
	if _, err := HashPassword("éééééééééééé"); err != nil {
		t.Errorf("12 characters (24 bytes) refused: %v", err)
	}
}

func TestADamagedOrCostlyHashIsAnError(t *testing.T) {
	good, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(good, "$")
	for name, hash := range map[string]string{
		"empty":       "",
		"bcrypt":      "$2a$10$abcdefghijklmnopqrstuuvwxyz0123456789ABCDEFGHIJKLMNO",
		"argon2i":     strings.Replace(good, "argon2id", "argon2i", 1),
		"version":     strings.Replace(good, "v=19", "v=16", 1),
		"no key":      strings.Join(parts[:5], "$"),
		"bad salt":    strings.Join([]string{"", parts[1], parts[2], parts[3], "!!!", parts[5]}, "$"),
		"4 GiB":       strings.Replace(good, "m=65536", "m=4194304", 1),
		"512 MiB":     strings.Replace(good, "m=65536", "m=524288", 1),
		"100 passes":  strings.Replace(good, "t=3", "t=100", 1),
		"no lanes":    strings.Replace(good, "p=1", "p=0", 1),
		"extra field": strings.Replace(good, "p=1", "p=1,x=2", 1),
	} {
		if _, err := VerifyPassword(hash, "correct horse battery"); !errors.Is(err, ErrBadHash) {
			t.Errorf("%s: VerifyPassword gave %v, want ErrBadHash", name, err)
		}
	}
}

func TestAGeneratedPasswordIsLongAndFresh(t *testing.T) {
	a, b := GeneratePassword(), GeneratePassword()
	if a == b {
		t.Fatal("two generated passwords are the same")
	}
	if len(a) != 23 || strings.Count(a, "-") != 3 {
		t.Errorf("%q is not four groups of five", a)
	}
	if strings.ContainsAny(a, "0189ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		t.Errorf("%q has upper case or look-alike digits", a)
	}
	if _, err := HashPassword(a); err != nil {
		t.Errorf("a generated password is refused: %v", err)
	}
}

func TestAFingerprintNamesTheHashNotThePassword(t *testing.T) {
	a, _ := HashPassword("correct horse battery")
	b, _ := HashPassword("correct horse battery")
	if Fingerprint(a) == Fingerprint(b) {
		t.Error("two hashes have one fingerprint")
	}
	if Fingerprint(a) != Fingerprint(a+"\n") {
		t.Error("a trailing newline changed the fingerprint")
	}
	if len(Fingerprint(a)) != 16 {
		t.Errorf("fingerprint %q is not 16 hex digits", Fingerprint(a))
	}
}
