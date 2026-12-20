package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools that are thin, honest wrappers around a mature external program.
//
// The rule followed here is the opposite of the one used for grep and glob.
// There, an engine accelerates something this server already implements, so
// the output had to match the native implementation exactly. Here there is no
// native implementation to match: nothing in this repository can parse JSON
// with a jq program, count a codebase by language, or rewrite code by syntax
// tree. So these tools do not pretend to. They pass the caller's request to the
// program, return its own output, and say plainly when the program is missing
// rather than silently doing something less useful.
//
// The reason to have them at all, instead of telling an agent to use bash, is
// that bash output arrives with no structure, no path resolution, no workspace
// containment, and no record in the change journal. An ast-grep rewrite in
// particular edits files, and every other file-editing path in this server
// takes a path lock and records what it did.

const (
	jqTimeout      = 60 * time.Second
	tokeiTimeout   = 3 * time.Minute
	astGrepTimeout = 3 * time.Minute

	// engineOutputLimit bounds what one engine may print into a single result.
	engineOutputLimit = 128 * 1024
)

// engineRun is the part of a completed engine run these tools report on.
type engineRun struct {
	stdout   string
	stderr   string
	exitCode int
}

// runEngine runs an optional engine and turns the ways it can fail to run at
// all into one clear error each.
func runEngine(ctx context.Context, name, cwd string, args []string, timeout time.Duration) (engineRun, error) {
	engine := Engine(name)
	if !engine.Available {
		return engineRun{}, engineUnavailable(name)
	}
	res := runCapture(ctx, cwd, engine.Path, args, timeout, engineOutputLimit)
	switch {
	case res.startFailed:
		return engineRun{}, fmt.Errorf("cannot run %s at %s: %v", name, engine.Path, res.err)
	case res.timedOut:
		return engineRun{}, withRetryGuidance(fmt.Errorf("%s did not finish within %s", name, timeout))
	}
	return engineRun{stdout: res.stdout, stderr: res.stderr, exitCode: res.exitCode}, nil
}

// engineFailure renders a non-zero exit into a message that leads with what
// the program itself said, because that is nearly always the useful part.
func engineFailure(name string, run engineRun) error {
	detail := strings.TrimSpace(run.stderr)
	if detail == "" {
		detail = strings.TrimSpace(run.stdout)
	}
	if detail == "" {
		return fmt.Errorf("%s exited %d without printing a reason", name, run.exitCode)
	}
	return fmt.Errorf("%s exited %d: %s", name, run.exitCode, firstNonEmptyLine(detail))
}

// resolveEngineScope resolves an optional path argument to somewhere inside the
// workspace, defaulting to the workspace root.
func resolveEngineScope(wsRoot, requested string) (abs, display string, err error) {
	abs, err = resolveWorkspacePath(wsRoot, requested)
	if err != nil {
		return "", "", err
	}
	if _, statErr := os.Stat(abs); statErr != nil {
		if os.IsNotExist(statErr) {
			scope := requested
			if strings.TrimSpace(scope) == "" {
				scope = "."
			}
			return "", "", fmt.Errorf("path does not exist: %s", scope)
		}
		return "", "", fmt.Errorf("cannot inspect %s: %v", requested, statErr)
	}
	return abs, formatRemovePath(abs, wsRoot), nil
}

// JSONQueryInput represents the input for the json_query tool.
type JSONQueryInput struct {
	WorkspaceID string `json:"workspaceId"`
	Filter      string `json:"filter" jsonschema:"The jq program, e.g. .items | length."`
	Path        string `json:"path,omitempty" jsonschema:"JSON file relative to the workspace root (or json)."`
	JSON        string `json:"json,omitempty" jsonschema:"Inline JSON to query instead of a file."`
	Raw         bool   `json:"raw,omitempty" jsonschema:"Print strings without quotes, like jq -r."`
	Compact     bool   `json:"compact,omitempty" jsonschema:"One result per line, like jq -c."`
	Slurp       bool   `json:"slurp,omitempty" jsonschema:"Read the input as one array, like jq -s, for newline-delimited JSON."`
	SortKeys    bool   `json:"sortKeys,omitempty" jsonschema:"Sort object keys, like jq -S."`
}

// JSONQueryOutput represents the output for the json_query tool.
type JSONQueryOutput struct {
	Result   string `json:"-"`
	Output   string `json:"output" jsonschema:"Exactly what jq printed on standard output."`
	Path     string `json:"path,omitempty" jsonschema:"File that was queried, relative to the workspace root."`
	Filter   string `json:"filter" jsonschema:"Filter that was applied."`
	ExitCode int    `json:"exitCode" jsonschema:"jq's exit status. 0 is success."`
	Empty    bool   `json:"empty" jsonschema:"Whether jq succeeded but produced no output, which usually means the filter matched nothing."`
	Engine   string `json:"engine" jsonschema:"Version of jq that answered."`
}

// JSONQuery runs a jq program against a workspace file or inline JSON.
//
// This exists because the alternative is reading a large JSON file into the
// caller's context to answer a question about one field. A package-lock file
// can be megabytes; the answer is usually a line.
func JSONQuery(ctx context.Context, req *mcp.CallToolRequest, input JSONQueryInput, wsRoot string) (*mcp.CallToolResult, JSONQueryOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, JSONQueryOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, JSONQueryOutput{}, nil
	}

	filter := strings.TrimSpace(input.Filter)
	if filter == "" {
		return fail(fmt.Errorf("filter must not be empty; pass a jq program such as . or .items | length"))
	}
	hasPath := strings.TrimSpace(input.Path) != ""
	hasInline := input.JSON != ""
	switch {
	case hasPath && hasInline:
		return fail(fmt.Errorf("pass either path or json, not both"))
	case !hasPath && !hasInline:
		return fail(fmt.Errorf("pass path for a file in the workspace, or json for inline text"))
	}

	var (
		target  string
		display string
	)
	if hasPath {
		abs, shown, err := resolveEngineScope(wsRoot, input.Path)
		if err != nil {
			return fail(err)
		}
		if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
			return fail(fmt.Errorf("%s is a directory; jq reads a file", shown))
		}
		target, display = abs, shown
	} else {
		// Inline JSON goes through a temporary file rather than standard input,
		// so one code path covers both cases and the payload never has to be
		// escaped into a shell command.
		dir, err := os.MkdirTemp("", "mcp-coder-jq-")
		if err != nil {
			return fail(err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		target = filepath.Join(dir, "input.json")
		if err := os.WriteFile(target, []byte(input.JSON), 0o644); err != nil {
			return fail(err)
		}
	}

	args := make([]string, 0, 8)
	if input.Raw {
		args = append(args, "-r")
	}
	if input.Compact {
		args = append(args, "-c")
	}
	if input.Slurp {
		args = append(args, "-s")
	}
	if input.SortKeys {
		args = append(args, "-S")
	}
	args = append(args, "--", filter, target)

	run, err := runEngine(ctx, EngineJq, wsRoot, args, jqTimeout)
	if err != nil {
		return fail(err)
	}
	if run.exitCode != 0 {
		return fail(engineFailure(EngineJq, run))
	}

	out := JSONQueryOutput{
		Output:   run.stdout,
		Path:     display,
		Filter:   filter,
		ExitCode: run.exitCode,
		Engine:   shortVersion(Engine(EngineJq).Version),
	}
	trimmed := strings.TrimRight(run.stdout, "\r\n")
	if strings.TrimSpace(trimmed) == "" {
		out.Empty = true
		source := display
		if source == "" {
			source = "the inline JSON"
		}
		out.Result = fmt.Sprintf("jq ran successfully but printed nothing: %s produced no result for %s. The input parsed, so the filter matched nothing.", filter, source)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
	}
	out.Result = truncateOutput(trimmed)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
}

// CodeStatsInput represents the input for the code_stats tool.
type CodeStatsInput struct {
	WorkspaceID    string   `json:"workspaceId"`
	Path           string   `json:"path,omitempty" jsonschema:"File or directory to measure, relative to the workspace root; by default the whole workspace."`
	Sort           string   `json:"sort,omitempty" jsonschema:"Sort by lines, code, comments, blanks or files."`
	Exclude        []string `json:"exclude,omitempty" jsonschema:"Globs to leave out, e.g. vendor/*."`
	IncludeIgnored bool     `json:"includeIgnored,omitempty" jsonschema:"Also count hidden and .gitignored files."`
}

// CodeStatsOutput represents the output for the code_stats tool.
type CodeStatsOutput struct {
	Result string `json:"-"`
	Path   string `json:"path" jsonschema:"Scope that was measured, relative to the workspace root."`
	Engine string `json:"engine" jsonschema:"Version of tokei that answered."`
}

// CodeStats reports lines of code per language with tokei.
//
// The question this answers is "how big is this codebase, and in what", which
// an agent otherwise estimates by listing files and guessing.
func CodeStats(ctx context.Context, req *mcp.CallToolRequest, input CodeStatsInput, wsRoot string) (*mcp.CallToolResult, CodeStatsOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, CodeStatsOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, CodeStatsOutput{}, nil
	}

	abs, display, err := resolveEngineScope(wsRoot, input.Path)
	if err != nil {
		return fail(err)
	}

	args := []string{}
	if sort := strings.ToLower(strings.TrimSpace(input.Sort)); sort != "" {
		switch sort {
		case "lines", "code", "comments", "blanks", "files":
			args = append(args, "--sort", sort)
		default:
			return fail(fmt.Errorf("unknown sort %q; use lines, code, comments, blanks or files", input.Sort))
		}
	}
	for _, pattern := range input.Exclude {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			args = append(args, "--exclude", trimmed)
		}
	}
	if input.IncludeIgnored {
		args = append(args, "--no-ignore", "--hidden")
	}
	args = append(args, abs)

	protected, err := newProtectedWalk(abs)
	if err != nil {
		return fail(err)
	}
	// tokei would count the server's own files and cache folders
	// (CACHEDIR.TAG); the built-in count leaves them out, so it answers
	// whenever the scope holds any.
	if !Engine(EngineTokei).Available || !protected.empty() || len(findCacheFolders(ctx, abs)) > 0 {
		report, err := builtinCodeStats(ctx, abs, display, input.Exclude, input.IncludeIgnored)
		if err != nil {
			return fail(err)
		}
		out := CodeStatsOutput{Result: truncateOutput(report), Path: display, Engine: "built-in"}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
	}

	run, err := runEngine(ctx, EngineTokei, wsRoot, args, tokeiTimeout)
	if err != nil {
		return fail(err)
	}
	if run.exitCode != 0 {
		return fail(engineFailure(EngineTokei, run))
	}

	report := strings.TrimRight(run.stdout, "\r\n")
	if strings.TrimSpace(report) == "" {
		report = fmt.Sprintf("tokei found no countable source files under %s.", display)
	}
	out := CodeStatsOutput{
		Result: truncateOutput(report),
		Path:   display,
		Engine: shortVersion(Engine(EngineTokei).Version),
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
}

// AstGrepInput represents the input for the ast_grep tool.
type AstGrepInput struct {
	WorkspaceID string `json:"workspaceId"`
	Pattern     string `json:"pattern" jsonschema:"Code in the target language with $NAME for one node and $$$ARGS for several, e.g. if err != nil { return $$$BODY }"`
	Path        string `json:"path,omitempty" jsonschema:"File or directory to search, relative to the workspace root; by default the whole workspace."`
	Language    string `json:"language,omitempty" jsonschema:"Language to parse as (go, ts, tsx, py, rust, java...); inferred from file extensions by default."`
	Rewrite     string `json:"rewrite,omitempty" jsonschema:"Replacement, reusing the pattern's holes; only a preview without apply."`
	Apply       bool   `json:"apply,omitempty" jsonschema:"Write the rewrite to disk; without it the call only shows what would change."`
	Context     int    `json:"context,omitempty" jsonschema:"Lines of code around each match, up to 10."`
}

// AstGrepOutput represents the output for the ast_grep tool.
type AstGrepOutput struct {
	Result   string `json:"-"`
	Path     string `json:"path" jsonschema:"Scope that was searched, relative to the workspace root."`
	Pattern  string `json:"pattern" jsonschema:"Pattern that was matched."`
	Mode     string `json:"mode" jsonschema:"search, preview or applied."`
	Applied  bool   `json:"applied" jsonschema:"Whether files on disk were changed."`
	ExitCode int    `json:"exitCode" jsonschema:"ast-grep's exit status."`
	Engine   string `json:"engine" jsonschema:"Version of ast-grep that answered."`
}

// AstGrepRun searches or rewrites code by syntax tree with ast-grep.
//
// A regular expression cannot reliably express "every call to this function
// whose second argument is nil", and an agent that tries usually either misses
// cases or matches comments and strings. ast-grep matches the parse tree, so
// the pattern means what it looks like it means.
//
// Rewrites are read-only unless apply is set, and an applied rewrite takes the
// same path lock the write and edit tools take and lands in the change journal,
// so recent_changes can still explain the resulting dirty tree.
func AstGrepRun(ctx context.Context, req *mcp.CallToolRequest, input AstGrepInput, wsRoot string) (*mcp.CallToolResult, AstGrepOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, AstGrepOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, AstGrepOutput{}, nil
	}

	pattern := strings.TrimSpace(input.Pattern)
	if pattern == "" {
		return fail(fmt.Errorf("pattern must not be empty"))
	}
	rewrite := input.Rewrite
	if input.Apply && strings.TrimSpace(rewrite) == "" {
		return fail(fmt.Errorf("apply needs a rewrite pattern; without one there is nothing to write"))
	}

	abs, display, err := resolveEngineScope(wsRoot, input.Path)
	if err != nil {
		return fail(err)
	}

	mode := "search"
	switch {
	case input.Apply:
		mode = "applied"
	case strings.TrimSpace(rewrite) != "":
		mode = "preview"
	}

	args := []string{"run", "--pattern", pattern, "--color", "never"}
	if lang := strings.TrimSpace(input.Language); lang != "" {
		args = append(args, "--lang", lang)
	}
	if strings.TrimSpace(rewrite) != "" {
		args = append(args, "--rewrite", rewrite)
	}
	// The server's own files are left out, anchored at the working
	// directory (the workspace root), where the target is display.
	protected, err := newProtectedWalk(abs)
	if err != nil {
		return fail(err)
	}
	for _, glob := range protected.excludeGlobs(display) {
		args = append(args, "--globs", glob)
	}
	// Cache folders (CACHEDIR.TAG) are left out as the other walkers do.
	if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
		prefix := ""
		if display != "." && display != "" {
			prefix = strings.TrimSuffix(display, "/") + "/"
		}
		for _, rel := range findCacheFolders(ctx, abs) {
			args = append(args, "--globs", "!/"+escapeGlob(prefix+rel))
		}
	}
	// The dry pass that lists the files an applied rewrite will change.
	listArgs := append(slices.Clone(args), "--json=stream")
	if input.Apply {
		args = append(args, "--update-all")
	}
	if input.Context > 0 {
		contextLines := input.Context
		if contextLines > maxGrepContextLines {
			contextLines = maxGrepContextLines
		}
		args = append(args, "--context", strconv.Itoa(contextLines))
	}
	// Hand ast-grep the workspace-relative path, since it already runs with the
	// workspace root as its working directory. Passing the absolute path made
	// every match line start with the machine's full path, which the caller then
	// has to strip before it can pass anything to read or edit. grep and glob
	// both cite workspace-relative paths, and this now matches them.
	target := display
	if strings.TrimSpace(target) == "" {
		target = "."
	}
	args = append(args, target)
	listArgs = append(listArgs, target)

	// An applied rewrite is a write, so it queues behind any other agent
	// holding this path the same way write and edit do.
	var (
		targets    []astGrepTarget
		targetsErr error
	)
	if input.Apply {
		release, lockErr := lockPath(ctx, abs, CallerName(ctx), defaultLockWait)
		if lockErr != nil {
			return fail(lockErr)
		}
		defer release()
		// Listed under the lock, so the files cannot change between the
		// listing and the rewrite through this server's own tools.
		targets, targetsErr = astGrepRewriteTargets(ctx, wsRoot, listArgs)
	}

	run, err := runEngine(ctx, EngineAstGrep, wsRoot, args, astGrepTimeout)
	if err != nil {
		return fail(err)
	}
	// ast-grep exits 1 to say "no matches", printing nothing at all. That is an
	// answer, not a failure, and returning it as an error was worse than useless:
	// the caller saw "ast-grep exited 1 without printing a reason" and had no way
	// to tell a working search with no hits from a broken tool. A real failure,
	// such as an unsupported language, exits 2 and explains itself on stderr.
	quietNoMatch := run.exitCode == 1 &&
		strings.TrimSpace(run.stderr) == "" &&
		strings.TrimSpace(run.stdout) == ""
	if run.exitCode != 0 && !quietNoMatch {
		return fail(engineFailure(EngineAstGrep, run))
	}

	report := strings.TrimRight(run.stdout, "\r\n")
	if input.Apply {
		return astGrepApplied(ctx, wsRoot, display, pattern, run, targets, targetsErr)
	}
	if strings.TrimSpace(report) == "" {
		report = fmt.Sprintf("No matches for the pattern under %s.", display)
		if strings.TrimSpace(input.Language) == "" {
			report += " If the scope holds files of several languages, set language so the pattern is parsed the way you meant."
		}
		// A pattern ast-grep cannot parse cleanly still exits 0 and matches
		// nothing, with the reason on stderr only. Carry that reason through: it
		// is the difference between "no such code here" and "your pattern was
		// never valid in the first place".
		if note := firstNonEmptyLine(strings.TrimSpace(run.stderr)); note != "" {
			report += "\nast-grep also said: " + note
		}
	}

	out := AstGrepOutput{
		Path:     display,
		Pattern:  pattern,
		Mode:     mode,
		Applied:  input.Apply,
		ExitCode: run.exitCode,
		Engine:   shortVersion(Engine(EngineAstGrep).Version),
	}

	if mode == "preview" {
		out.Result = truncateOutput(fmt.Sprintf("Preview only, nothing was written. Call again with apply true to write this.\n\n%s", report))
	} else {
		out.Result = truncateOutput(report)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
}

// EnginesInput represents the input for server_status (refreshEngines).
type EnginesInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"Probe every engine again instead of using the cached result, after installing something."`
}

// EnginesOutput represents the output for server_status (refreshEngines).
type EnginesOutput struct {
	Result    string       `json:"-"`
	Engines   []EngineInfo `json:"engines" jsonschema:"One entry per engine this server can use."`
	Summary   string       `json:"summary" jsonschema:"One line summary, the same one the server prints at startup."`
	Available int          `json:"available" jsonschema:"How many engines are installed and answered a version probe."`
}

// EnginesReport says which external engines are present and what each changes.
//
// This is worth a tool of its own because the honest answer to "why was that
// search slow" or "why is json_query unavailable" is usually that a program
// is not installed, and that is otherwise invisible from the outside.
func EnginesReport(ctx context.Context, req *mcp.CallToolRequest, input EnginesInput) (*mcp.CallToolResult, EnginesOutput, error) {
	if input.Refresh {
		ResetEngines()
	}

	infos := Engines()
	available := 0
	for _, info := range infos {
		if info.Available {
			available++
		}
	}

	use := map[string]string{
		EngineRipgrep: "accelerates grep; the native walk is used when it is absent",
		EngineFd:      "accelerates glob; the native walk is used when it is absent",
		EngineJq:      "required by json_query",
		EngineTokei:   "required by code_stats",
		EngineAstGrep: "required by ast_grep",
	}

	var report strings.Builder
	report.WriteString(EngineSummary())
	report.WriteString("\n")
	for _, info := range infos {
		if info.Available {
			version := shortVersion(info.Version)
			if version == "" {
				version = "present"
			}
			fmt.Fprintf(&report, "\n  %-9s %-10s %s\n             %s", info.Name, version, info.Path, use[info.Name])
			continue
		}
		reason := info.Reason
		if reason == "" {
			reason = "not found"
		}
		fmt.Fprintf(&report, "\n  %-9s %s\n             %s", info.Name, reason, use[info.Name])
	}
	report.WriteString("\n\nEvery engine is optional. Set MCP_CODER_ENGINES=off to ignore all of them and use the native implementations.")

	out := EnginesOutput{
		Result:    report.String(),
		Engines:   infos,
		Summary:   EngineSummary(),
		Available: available,
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Result}}}, out, nil
}
