package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/chatauth"
)

// storedHash is the chat password's hash in dir, or empty.
func storedHash(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, chatauth.PasswordFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func TestAChatPasswordIsAskedTwiceAndKeptAsAHash(t *testing.T) {
	dir := useTempConfig(t)
	var out, errOut strings.Builder
	code := runConfig([]string{"chat-password"}, strings.NewReader("correct horse battery\ncorrect horse battery\n"), &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	hash := storedHash(t, dir)
	if ok, err := chatauth.VerifyPassword(hash, "correct horse battery"); !ok || err != nil {
		t.Fatalf("stored %q does not verify: %v", hash, err)
	}
	if strings.Contains(out.String()+errOut.String()+hash, "correct horse") {
		t.Error("the password itself was printed or stored")
	}
	if !strings.Contains(errOut.String(), "signed out") {
		t.Errorf("not told that phones are signed out:\n%s", errOut.String())
	}
}

func TestAChatPasswordThatDoesNotMatchOrIsShortChangesNothing(t *testing.T) {
	for name, typed := range map[string]string{
		"mismatch": "correct horse battery\ncorrect horse batterY\n",
		"short":    "too short\ntoo short\n",
		"nothing":  "",
	} {
		dir := useTempConfig(t)
		var out, errOut strings.Builder
		if code := runConfig([]string{"chat-password"}, strings.NewReader(typed), &out, &errOut); code != 1 {
			t.Errorf("%s: exit %d", name, code)
		}
		if storedHash(t, dir) != "" {
			t.Errorf("%s: a password was stored", name)
		}
	}
}

func TestAGeneratedChatPasswordIsPrintedOnceAndWorks(t *testing.T) {
	dir := useTempConfig(t)
	var out, errOut strings.Builder
	if code := runConfig([]string{"chat-password", "--generate"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	printed := strings.TrimSpace(out.String())
	if ok, _ := chatauth.VerifyPassword(storedHash(t, dir), printed); !ok || len(printed) != 23 {
		t.Errorf("printed %q does not sign in", printed)
	}
	if code := runConfig([]string{"chat-password", "--off"}, strings.NewReader(""), &out, &errOut); code != 0 || storedHash(t, dir) != "" {
		t.Errorf("--off: exit %d, hash %q", code, storedHash(t, dir))
	}
	if code := runConfig([]string{"chat-password", "--bogus"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Errorf("an unknown option: exit %d", code)
	}
}

func TestTOTPIsSavedOnlyOnceACodeFromTheAppChecks(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	saved := newTOTPSecret
	newTOTPSecret = func() (string, error) { return secret, nil }
	t.Cleanup(func() { newTOTPSecret = saved })
	stored := func(dir string) string {
		data, _ := os.ReadFile(filepath.Join(dir, chatauth.TOTPFile))
		return strings.TrimSpace(string(data))
	}

	dir := useTempConfig(t)
	var out, errOut strings.Builder
	if code := runConfig([]string{"chat-totp", "on"}, strings.NewReader("000000\n"), &out, &errOut); code != 1 || stored(dir) != "" {
		t.Fatalf("a wrong code: exit %d, stored %q", code, stored(dir))
	}
	code, _ := chatauth.TOTPCode(secret, time.Now())
	out.Reset()
	if exit := runConfig([]string{"chat-totp", "on"}, strings.NewReader(code+"\n"), &out, &errOut); exit != 0 || stored(dir) != secret {
		t.Fatalf("the right code: exit %d, stored %q: %s", exit, stored(dir), errOut.String())
	}
	if !strings.Contains(out.String(), "otpauth://totp/") || !strings.Contains(out.String(), "GEZD GNBV") {
		t.Errorf("the app's address and the secret to type are not printed:\n%s", out.String())
	}
	if exit := runConfig([]string{"chat-totp", "off"}, strings.NewReader(""), &out, &errOut); exit != 0 || stored(dir) != "" {
		t.Errorf("off: exit %d, stored %q", exit, stored(dir))
	}
	if exit := runConfig([]string{"chat-totp"}, strings.NewReader(""), &out, &errOut); exit != 2 {
		t.Errorf("no option: exit %d", exit)
	}
}

func TestGroupsOf(t *testing.T) {
	if got := groupsOf("ABCDEFGHIJ", 4); got != "ABCD EFGH IJ" {
		t.Errorf("%q", got)
	}
}
