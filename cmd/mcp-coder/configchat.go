package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/ui"
)

// The chat's password and TOTP code for a phone (TODO #336): set only here, at
// the terminal of the PC. No tool, page or chat message can set them, and the
// files they live in are among the server's own, which no tool reads.

// newTOTPSecret makes a TOTP secret; tests choose their own.
var newTOTPSecret = chatauth.NewTOTPSecret

const (
	chatPasswordUsage = "Usage: mcp-coder config chat-password [--generate | --off]"
	chatTOTPUsage     = "Usage: mcp-coder config chat-totp on|off"
)

// runConfigChatPassword asks for the password twice (without showing it at a
// terminal), makes one with --generate, or with --off keeps the chat at this
// machine. A new password signs every phone out.
func runConfigChatPassword(args []string, in io.Reader, out, errOut io.Writer) int {
	c := ui.New(errOut)
	if len(args) > 1 {
		c.Fail(chatPasswordUsage)
		return 2
	}
	dir := storedConfigDir()
	option := ""
	if len(args) == 1 {
		option = strings.ToLower(args[0])
	}
	switch option {
	case "":
		lines := bufio.NewReader(in)
		first, err := readSecret(in, lines, errOut, fmt.Sprintf("New chat password (%d characters or more): ", chatauth.MinPassword))
		if err != nil {
			c.Fail("Nothing changed: %v", err)
			return 1
		}
		second, err := readSecret(in, lines, errOut, "The same again: ")
		if err != nil {
			c.Fail("Nothing changed: %v", err)
			return 1
		}
		if first != second {
			c.Fail("The two did not match; nothing changed.")
			return 1
		}
		return saveChatPassword(dir, first, c)
	case "--generate", "generate", "new":
		password := chatauth.GeneratePassword()
		if code := saveChatPassword(dir, password, c); code != 0 {
			return code
		}
		// Alone on its line, so it can be copied; shown this once.
		_, _ = fmt.Fprintln(out, password)
		c.Note("It is shown this once: keep it in your phone's password manager.")
		return 0
	case "--off", "off":
		if err := chatauth.RemoveSecret(dir, chatauth.PasswordFile); err != nil {
			c.Fail("Cannot remove it: %v", err)
			return 1
		}
		c.OK("The chat is served to this machine only; every phone is signed out.")
		return 0
	default:
		c.Fail("Unknown option: %s", args[0])
		c.Detail(chatPasswordUsage)
		return 2
	}
}

// saveChatPassword stores password's hash and says where a phone signs in.
func saveChatPassword(dir, password string, c *ui.Printer) int {
	hash, err := chatauth.HashPassword(password)
	if err != nil {
		c.Fail("Nothing changed: %v.", err)
		return 1
	}
	if err := chatauth.SaveSecret(dir, chatauth.PasswordFile, hash); err != nil {
		c.Fail("Cannot save it: %v", err)
		return 1
	}
	c.OK("Saved. Every phone signed in before is signed out; the running server takes it at once.")
	if page := remoteChatPage(); page != "" {
		c.Detail("A phone signs in at %s", page)
	} else {
		c.Detail("A phone signs in through the tunnel at https://<its name>/chat once one runs.")
	}
	return 0
}

// remoteChatPage is the chat's address through a named tunnel (publicBaseUrl
// when it is https); empty when it is not known here.
func remoteChatPage() string {
	cfg := loadStoredConfig(io.Discard)
	if cfg == nil {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(cfg.PublicBaseURL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return ""
	}
	return "https://" + u.Host + "/chat"
}

// runConfigChatTOTP switches the code on (a new secret for an authenticator
// app, saved once a code from it checks) or off.
func runConfigChatTOTP(args []string, in io.Reader, out, errOut io.Writer) int {
	c := ui.New(errOut)
	if len(args) != 1 {
		c.Fail(chatTOTPUsage)
		return 2
	}
	dir := storedConfigDir()
	switch strings.ToLower(args[0]) {
	case "on":
		if _, err := os.Stat(filepath.Join(dir, chatauth.PasswordFile)); err != nil {
			c.Warn("No chat password is set yet: phones cannot sign in until one is (mcp-coder config chat-password).")
		}
		secret, err := newTOTPSecret()
		if err != nil {
			c.Fail("Cannot make a secret: %v", err)
			return 1
		}
		// For the authenticator app: the address (a QR code maker takes it too)
		// and the secret to type in.
		_, _ = fmt.Fprintln(out, chatauth.TOTPURI(secret, "chat"))
		_, _ = fmt.Fprintln(out, groupsOf(secret, 4))
		code, err := readSecret(nil, bufio.NewReader(in), errOut, "Add it to your authenticator app, then type the code it shows: ")
		if err != nil {
			c.Fail("Nothing changed: %v", err)
			return 1
		}
		if _, ok := chatauth.CheckTOTP(secret, code, time.Now(), 0); !ok {
			c.Fail("That code does not match (is the phone's clock right?); nothing changed.")
			return 1
		}
		if err := chatauth.SaveSecret(dir, chatauth.TOTPFile, secret); err != nil {
			c.Fail("Cannot save it: %v", err)
			return 1
		}
		c.OK("Saved: signing in from outside asks for a code from now on, and a phone stays signed in 7 days unused, 30 at most.")
		return 0
	case "off":
		if err := chatauth.RemoveSecret(dir, chatauth.TOTPFile); err != nil {
			c.Fail("Cannot remove it: %v", err)
			return 1
		}
		c.OK("No code is asked: the password alone signs a phone in.")
		return 0
	default:
		c.Fail("Unknown option: %s", args[0])
		c.Detail(chatTOTPUsage)
		return 2
	}
}

// readSecret prints prompt and reads one line: from the terminal without
// showing it when in is one, else from lines (a script, a test).
func readSecret(in io.Reader, lines *bufio.Reader, errOut io.Writer, prompt string) (string, error) {
	_, _ = fmt.Fprint(errOut, prompt)
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		secret, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(errOut)
		if err != nil {
			return "", fmt.Errorf("read it: %w", err)
		}
		return string(secret), nil
	}
	line, err := lines.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("nothing was typed")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// groupsOf splits s into groups of n, for typing.
func groupsOf(s string, n int) string {
	var groups []string
	for len(s) > n {
		groups = append(groups, s[:n])
		s = s[n:]
	}
	return strings.Join(append(groups, s), " ")
}
