package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"mcp_coder/internal/ui"
)

// generatedTokenBytes is how much randomness a generated token carries, as
// much as "openssl rand -hex 32" gives: far past what an attacker can search,
// and still one line to paste.
const generatedTokenBytes = 32

// runConfigToken prints the bearer token, or replaces it with a fresh one.
//
// Settings hide secrets so a pasted terminal cannot leak one, but that left no
// way to read the token a client must send: the config file was the only copy.
// Generating one with an outside tool was worse, because the value was never
// displayed, so a command that reported nothing but success locked out every
// client that had been working.
func runConfigToken(args []string, out, errOut io.Writer) int {
	c := ui.New(errOut)
	if len(args) > 1 {
		c.Fail("Usage: mcp-coder config token [new]")
		return 2
	}
	if len(args) == 1 {
		switch strings.ToLower(args[0]) {
		case "new", "rotate", "generate":
			return replaceAuthToken(out, errOut)
		default:
			c.Fail("Unknown token command: %s", args[0])
			c.Detail("Usage: mcp-coder config token [new]")
			return 2
		}
	}

	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	// Nothing on out and a failure: a script asking for the token gets none
	// and can tell, instead of taking the warning for it.
	if cfg.AuthToken == "" {
		c.Warn("No token is set, so every request is accepted.")
		c.Detail("Make one with:")
		c.Command("mcp-coder config token new")
		return 1
	}
	_, _ = fmt.Fprintln(out, cfg.AuthToken)
	reportTokenShadow(errOut)
	return 0
}

// replaceAuthToken stores a new token and prints it once. Printing is the point
// of the command, so it happens even though the settings table will not.
func replaceAuthToken(out, errOut io.Writer) int {
	c := ui.New(errOut)
	token, err := newAuthToken()
	if err != nil {
		c.Fail("Cannot generate a token: %v", err)
		return 1
	}

	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	replaced := cfg.AuthToken != ""
	cfg.AuthToken = token
	if err := writeConfigFile(cfg); err != nil {
		c.Fail("Cannot save: %v", err)
		return 1
	}

	// The token stays alone on its line, so it can be copied or piped.
	_, _ = fmt.Fprintln(out, token)
	c.OK("Saved %s", configFilePath(cfg))
	if replaced {
		c.Warn("The previous token no longer works; update every client that used it.")
	}
	c.Note("Restart the server to require it.")
	reportTokenShadow(errOut)
	return 0
}

// newAuthToken draws from the system source. A token that guards a remote shell
// is not the place to economise on randomness.
func newAuthToken() (string, error) {
	buffer := make([]byte, generatedTokenBytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

// reportTokenShadow warns when the environment overrides the stored token, so a
// printed value the server will not accept is never a silent surprise.
func reportTokenShadow(out io.Writer) {
	if s, ok := findSetting("authToken"); ok {
		warnIfShadowed(s, out)
	}
}
