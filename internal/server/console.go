package server

import (
	"os"

	"mcp_coder/internal/ui"
)

// console returns the printer for what this process tells the person at its
// terminal. It is looked up per message, not once, because the terminal is
// whatever os.Stdout is at that moment.
func console() *ui.Printer {
	return ui.New(os.Stdout)
}
