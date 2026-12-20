package main

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"

	"mcp_coder/internal/config"
	"mcp_coder/internal/ui"
	"mcp_coder/internal/version"
)

// A long list of options would bury the prompt, so only the first few are printed
// and the rest are counted.
const maxListedChoices = 12

// runConfigWizard walks the settings interactively. It is what replaces the
// desktop configurator: the same fields, without a window or a GPU.
func runConfigWizard(in io.Reader, out io.Writer) int {
	cfg := loadStoredConfig(out)
	if cfg == nil {
		return 1
	}
	reader := bufio.NewReader(in)
	all := settings()
	changed := false
	// Whether every change so far is one a running server takes at once.
	live := true

	c := ui.New(out)
	c.Title("MCP_CODER configuration", version.String())
	c.Rows(ui.Row{Label: "file", Value: configFilePath(cfg)})

	// A first run has nothing to serve, so start where the answer is required
	// instead of making people find it in the list.
	if len(cfg.AllowedRoots) == 0 {
		c.Blank()
		c.Warn("No folders are allowed yet. The server cannot start without one.")
		if s, ok := findSetting("roots"); ok && editSetting(cfg, s, reader, out) {
			changed, live = true, live && s.live
		}
	}

	for {
		printWizardMenu(cfg, all, out)
		choice, err := prompt(reader, out, "Number to change, s to save, q to quit")
		if err != nil {
			// Input ended, which is what happens when this runs from a script
			// or a pipe. Printing the table is the useful half of the job.
			c.Blank()
			c.Note("No more input; nothing was saved.")
			return 0
		}

		switch strings.ToLower(choice) {
		case "":
			continue
		case "q", "quit", "exit":
			if changed {
				c.Note("Left unsaved; nothing was written.")
			}
			return 0
		case "s", "save":
			return saveFromWizard(cfg, changed, live, reader, out)
		}

		index, ok := menuIndex(choice, len(all))
		if !ok {
			c.Fail("Not one of the choices: %s", choice)
			continue
		}
		if editSetting(cfg, all[index], reader, out) {
			changed, live = true, live && all[index].live
		}
	}
}

func saveFromWizard(cfg *config.Config, changed, live bool, reader *bufio.Reader, out io.Writer) int {
	c := ui.New(out)
	// serve opens no tunnel without a token, so a tunnel saved without one
	// would not come up: offer to make one. The token is not printed here: a
	// wizard's screen is what ends up in screenshots.
	if cfg.Tunnel.Provider != config.TunnelOff && cfg.AuthToken == "" {
		c.Blank()
		c.Warn("The tunnel is on but no token is set, so serve opens no tunnel:")
		c.Detail("without one, anyone with its URL could run commands here.")
		answer, err := prompt(reader, out, "Make a token now? [Y/n]")
		if a := strings.ToLower(answer); err == nil && (a == "" || a == "y" || a == "yes") {
			token, err := newAuthToken()
			if err != nil {
				c.Fail("Cannot make a token: %v", err)
				return 1
			}
			cfg.AuthToken, changed, live = token, true, false
			c.OK("Made a token; clients send it as Authorization: Bearer <token>")
			c.Detail("Print it for a client with:")
			c.Command("mcp-coder config token")
		} else {
			c.Detail("Until then the server stays on this machine. Make one later with:")
			c.Command("mcp-coder config token new")
		}
	}
	if !changed {
		c.Note("Nothing changed, so nothing was written.")
		return 0
	}
	if err := writeConfigFile(cfg); err != nil {
		c.Fail("Cannot save: %v", err)
		return 1
	}
	c.OK("Saved %s", configFilePath(cfg))
	if len(cfg.AllowedRoots) == 0 {
		c.Warn("No folders are allowed, so the server will refuse to start.")
		return 0
	}
	whenItApplies(c, live)
	return 0
}

func printWizardMenu(cfg *config.Config, all []setting, out io.Writer) {
	c := ui.New(out)
	width := 0
	for _, s := range all {
		width = max(width, len(s.key))
	}
	c.Blank()
	for i, s := range all {
		c.Line("  %s  %s  %s", c.Accent(fmt.Sprintf("%2d", i+1)), c.Bold(fmt.Sprintf("%-*s", width, s.key)), s.listed(cfg))
	}
	printShadows(c)
	c.Blank()
}

// editSetting asks for one value and keeps asking while the answer is refused,
// which beats a wizard that starts over on a typo.
func editSetting(cfg *config.Config, s setting, reader *bufio.Reader, out io.Writer) bool {
	c := ui.New(out)
	c.Section(s.key)
	c.Line("  %s", s.help)
	rows := []ui.Row{{Label: "current", Value: s.display(cfg)}}
	if s.choices != nil {
		rows = append(rows, ui.Row{Label: "options", Value: describeChoices(s.choices(cfg))})
	}
	if s.env != "" {
		rows = append(rows, ui.Row{Label: "env", Value: s.env})
	}
	c.Rows(rows...)
	c.Blank()

	label := "New value (blank keeps it)"
	if s.generate != nil {
		label = "New value, or new makes one (blank keeps it)"
	}
	for {
		answer, err := prompt(reader, out, label)
		if err != nil || answer == "" {
			return false
		}
		if s.generate != nil && strings.EqualFold(answer, "new") {
			if answer, err = s.generate(); err != nil {
				c.Fail("Cannot make one: %v", err)
				continue
			}
		}
		if err := s.parse(cfg, answer); err != nil {
			c.Fail("%v", err)
			continue
		}
		c.OK("%s = %s", c.Bold(s.key), s.display(cfg))
		return true
	}
}

func describeChoices(choices []string) string {
	if len(choices) <= maxListedChoices {
		return strings.Join(choices, ", ")
	}
	return fmt.Sprintf("%s ... (%d in total)", strings.Join(choices[:maxListedChoices], ", "), len(choices))
}

func menuIndex(choice string, count int) (int, bool) {
	number, err := strconv.Atoi(strings.TrimSpace(choice))
	if err != nil || number < 1 || number > count {
		return 0, false
	}
	return number - 1, true
}

// prompt reads one line. A final line without a newline still counts, because
// that is how piped input usually ends.
func prompt(reader *bufio.Reader, out io.Writer, label string) (string, error) {
	c := ui.New(out)
	_, _ = fmt.Fprint(out, c.Accent("?")+" "+c.Bold(label)+": ")
	line, err := reader.ReadString('\n')
	answer := strings.TrimSpace(strings.TrimRight(line, "\r\n"))
	if err != nil && answer == "" {
		return "", err
	}
	return answer, nil
}
