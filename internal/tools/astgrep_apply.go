package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// astGrepTarget is one file an applied rewrite is expected to change, with its
// hash beforehand so only the files that really changed are journaled.
type astGrepTarget struct {
	rel    string
	abs    string
	before string
}

// astGrepRewriteTargets runs the rewrite as a dry pass in ast-grep's JSON
// stream and returns every file it would change. ast-grep's own apply output
// is only a count, and journaling the scope instead of the files left
// recent_changes unable to explain them.
func astGrepRewriteTargets(ctx context.Context, wsRoot string, args []string) ([]astGrepTarget, error) {
	engine := Engine(EngineAstGrep)
	if !engine.Available {
		return nil, engineUnavailable(EngineAstGrep)
	}
	var (
		targets  []astGrepTarget
		seen     = map[string]bool{}
		parseErr error
	)
	res := streamLines(ctx, wsRoot, engine.Path, args, astGrepTimeout, func(line string) bool {
		if strings.TrimSpace(line) == "" {
			return true
		}
		var match struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal([]byte(line), &match); err != nil {
			parseErr = fmt.Errorf("reading ast-grep's match list: %w", err)
			return false
		}
		rel := normalizeRelativePath(filepath.ToSlash(match.File))
		if rel == "" || seen[rel] {
			return true
		}
		seen[rel] = true
		abs := filepath.Join(wsRoot, filepath.FromSlash(rel))
		state, err := statFile(abs)
		if err != nil {
			parseErr = fmt.Errorf("hashing %s before the rewrite: %w", rel, err)
			return false
		}
		targets = append(targets, astGrepTarget{rel: rel, abs: abs, before: state.Sha256})
		return true
	})
	switch {
	case parseErr != nil:
		return nil, parseErr
	case res.startFailed:
		return nil, fmt.Errorf("cannot run ast-grep: %w", res.err)
	case res.timedOut:
		return nil, fmt.Errorf("listing the files to rewrite took longer than %s", astGrepTimeout)
	case res.err != nil && res.exitCode != 1:
		// Exit 1 is "no matches"; anything else is reported by the real run.
		return nil, fmt.Errorf("listing the files to rewrite failed: %w", res.err)
	}
	return targets, nil
}

// astGrepApplied journals and reports an applied rewrite file by file.
func astGrepApplied(ctx context.Context, wsRoot, display, pattern string, run engineRun, targets []astGrepTarget, targetsErr error) (*mcp.CallToolResult, AstGrepOutput, error) {
	out := AstGrepOutput{
		Path:     display,
		Pattern:  pattern,
		Mode:     "applied",
		ExitCode: run.exitCode,
		Engine:   shortVersion(Engine(EngineAstGrep).Version),
	}

	var message strings.Builder
	if targetsErr != nil {
		// Without the list the scope is all there is to journal; say so.
		recordChange(ctx, ChangeEdit, wsRoot, display, 0, "ast-grep rewrite")
		out.Applied = true
		fmt.Fprintf(&message, "Applied an ast-grep rewrite under %s, but could not list the files it changed (%v); git status will show which.", display, targetsErr)
	} else {
		var changed []string
		for _, target := range targets {
			state, err := statFile(target.abs)
			if err != nil || state.Sha256 == target.before {
				continue
			}
			recordChange(ctx, ChangeEdit, wsRoot, target.rel, state.Size, "ast-grep rewrite")
			changed = append(changed, target.rel)
		}
		out.Applied = len(changed) > 0
		if len(changed) == 0 {
			fmt.Fprintf(&message, "No file under %s was changed: the pattern matched nothing to rewrite.", display)
		} else {
			fmt.Fprintf(&message, "Applied an ast-grep rewrite under %s: %d file(s) changed.", display, len(changed))
			for _, rel := range changed {
				message.WriteString("\n  " + rel)
			}
		}
	}
	if note := firstNonEmptyLine(strings.TrimSpace(run.stderr)); note != "" {
		message.WriteString("\nast-grep said: " + note)
	}
	if report := strings.TrimSpace(run.stdout); report != "" {
		message.WriteString("\n\n" + report)
	}
	out.Result = truncateOutput(message.String())
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
}
