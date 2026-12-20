package main

import (
	"io"
	"path/filepath"
	"runtime"
	"strings"

	"mcp_coder/internal/config"
	"mcp_coder/internal/ui"
	"mcp_coder/internal/workspace"
)

// runRoots is `mcp-coder roots`: list the allowed roots, or add or remove one.
// It edits config.json, and a running server takes the new list within a few
// seconds, so a root can be added without a restart.
func runRoots(args []string, out, errOut io.Writer) int {
	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	c, e := ui.New(out), ui.New(errOut)
	verb := ""
	if len(args) > 0 {
		verb = strings.ToLower(args[0])
	}
	path := strings.TrimSpace(strings.Join(args[min(1, len(args)):], " "))

	next := append([]string{}, cfg.AllowedRoots...)
	switch verb {
	case "", "list", "show":
		printRoots(c, cfg.AllowedRoots)
		return 0
	case "add":
		if path == "" {
			e.Fail("Name the folder to add: mcp-coder roots add <folder>")
			return 2
		}
		next = append(next, path)
	case "remove", "rm", "del":
		if path == "" {
			e.Fail("Name the root to remove: mcp-coder roots remove <folder>")
			return 2
		}
		want := normalRoot(path)
		kept := next[:0]
		for _, root := range cfg.AllowedRoots {
			if normalRoot(root) != want {
				kept = append(kept, root)
			}
		}
		if len(kept) == len(cfg.AllowedRoots) {
			e.Fail("%s is not an allowed root", path)
			printRoots(e, cfg.AllowedRoots)
			return 1
		}
		next = kept
	case "help", "-h", "--help":
		c.Section("Usage")
		c.Commands(
			ui.Row{Label: "mcp-coder roots", Value: "List the allowed folders"},
			ui.Row{Label: "mcp-coder roots add <folder>", Value: "Allow a folder"},
			ui.Row{Label: "mcp-coder roots remove <folder>", Value: "Stop allowing one"},
		)
		c.Blank()
		c.Para("A running server takes the change within a few seconds.")
		c.Blank()
		return 0
	default:
		e.Fail("Unknown roots command: %s", verb)
		e.Detail("It takes list, add or remove:")
		e.Command("mcp-coder roots help")
		return 2
	}

	clean, err := workspace.CleanRoots(next, cfg.AllowedRoots)
	if err != nil {
		e.Fail("%v", err)
		return 1
	}
	cfg.AllowedRoots = clean
	if err := config.Save(cfg); err != nil {
		e.Fail("Could not save %s: %v", configFilePath(cfg), err)
		return 1
	}
	c.OK("Saved to %s; a running server takes it within a few seconds.", configFilePath(cfg))
	printRoots(c, clean)
	return 0
}

func printRoots(c *ui.Printer, roots []string) {
	if len(roots) == 0 {
		c.Note("No folders are allowed yet. Allow one with:")
		c.Command("mcp-coder roots add <folder>")
		return
	}
	// One table, so every path starts in the same column.
	c.Section("Allowed roots")
	rows := make([]ui.Row, len(roots))
	for i, root := range roots {
		rows[i] = ui.Row{Value: root}
	}
	rows[0].Label = "default"
	c.Rows(rows...)
}

func normalRoot(root string) string {
	if abs, err := filepath.Abs(strings.TrimSpace(root)); err == nil {
		root = abs
	}
	key := filepath.ToSlash(filepath.Clean(root))
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}
