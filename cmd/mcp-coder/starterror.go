package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"mcp_coder/internal/config"
	"mcp_coder/internal/server"
	"mcp_coder/internal/ui"
)

// reportStartError says why the server did not start, and what to do. A
// taken port is the usual reason, and mostly it is another mcp-coder, which
// /healthz names.
func reportStartError(err error, cfg *config.Config, out io.Writer) {
	c := ui.New(out)
	var listen *server.ListenError
	if !errors.As(err, &listen) {
		c.Fail("The server stopped: %v", err)
		return
	}
	switch reason := strings.ToLower(listen.Err.Error()); {
	case errors.Is(listen.Err, syscall.EADDRINUSE) || strings.Contains(reason, "address already in use") ||
		strings.Contains(reason, "only one usage of each socket address"):
		base := chatBase(cfg)
		if name, version := whoListens(base); name == "mcp-coder" {
			c.Fail("mcp-coder %s is already running on %s.", version, listen.Addr)
			c.Detail("Its chat page: %s/chat", base)
		} else {
			c.Fail("Port %d is taken: another program listens on %s.", cfg.Port, listen.Addr)
		}
		c.Detail("To run this one as well, give it another port:")
		c.Command("mcp-coder config set port %d", cfg.Port+1)
	case errors.Is(listen.Err, os.ErrPermission) || strings.Contains(reason, "permission denied"):
		c.Fail("Not allowed to listen on %s.", listen.Addr)
		c.Detail("A port under 1024 needs extra rights; one above does not:")
		c.Command("mcp-coder config set port 7676")
	default:
		c.Fail("%v", err)
		c.Detail("Check the host and the port:")
		c.Command("mcp-coder config show")
	}
}

// whoListens asks the server at base for its name and version, the way
// mcp-coder answers /healthz; empty when it is something else.
func whoListens(base string) (name, version string) {
	resp, err := (&http.Client{Timeout: time.Second}).Get(base + "/healthz")
	if err != nil {
		return "", ""
	}
	defer func() { _ = resp.Body.Close() }()
	var health struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&health) != nil {
		return "", ""
	}
	return health.Name, health.Version
}
