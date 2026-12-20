package tools

import (
	"runtime"

	"mcp_coder/internal/secretenv"
)

// runtimeIsCaseless is whether environment names ignore case, as on Windows.
var runtimeIsCaseless = runtime.GOOS == "windows"

// commandEnv is the environment a command runs with: the server's, less its
// secrets (secretenv, TODO #65).
func commandEnv() []string { return secretenv.Env() }

// childEnv drops the server's secrets from environ.
func childEnv(environ []string) []string { return secretenv.Filter(environ) }
