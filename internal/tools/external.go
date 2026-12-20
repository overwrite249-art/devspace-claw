package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Engine ids for the external command line programs this server delegates to
// when they are installed. Each one is a mature, heavily used implementation of
// a job this server used to do on its own, so preferring them where they exist
// buys speed and correctness that a hand written walker cannot match.
const (
	EngineRipgrep = "rg"
	EngineFd      = "fd"
	EngineJq      = "jq"
	EngineTokei   = "tokei"
	EngineAstGrep = "ast-grep"
)

// RetryAfterSeconds is the single wait this server asks for before any
// transient failure is tried again.
//
// Earlier guidance capped retries at two attempts, which is the wrong shape for
// the failures that actually happen here: a locked file, a busy tree, a tunnel
// that is reconnecting, or a workspace whose id has just been recovered. Those
// clear on their own given a little time, and a hard attempt limit turns a
// waiting problem into an abandoned task. There is no attempt limit now; the
// caller is told to wait and try the same call again.
const RetryAfterSeconds = 60

// RetryGuidance is the sentence appended to transient failures.
func RetryGuidance() string {
	return fmt.Sprintf("Transient failure: wait %ds, then repeat the same call. There is no retry limit here, so keep waiting %ds between attempts while the reason above still applies; only change approach or ask the user when the reason itself changes.",
		RetryAfterSeconds, RetryAfterSeconds)
}

// withRetryGuidance decorates a transient error so every caller sees the same
// wait-and-repeat instruction instead of inventing its own retry budget.
func withRetryGuidance(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w\n%s", err, RetryGuidance())
}

// EngineInfo describes one external engine as this server currently sees it.
type EngineInfo struct {
	Name      string `json:"name" jsonschema:"Engine id: rg, fd, jq, tokei, or ast-grep."`
	Path      string `json:"path,omitempty" jsonschema:"Absolute path of the executable that was found."`
	Version   string `json:"version,omitempty" jsonschema:"Version line the executable reported."`
	Available bool   `json:"available" jsonschema:"Whether the engine is installed and answered a version probe."`
	Reason    string `json:"reason,omitempty" jsonschema:"Why the engine is unavailable, when it is."`
}

// engineSpec is how one engine is located and identified.
type engineSpec struct {
	name        string
	candidates  []string
	versionArgs []string
	env         string
	purpose     string
}

var engineSpecs = map[string]engineSpec{
	EngineRipgrep: {
		name: EngineRipgrep, candidates: []string{"rg"}, versionArgs: []string{"--version"},
		env: "MCP_CODER_RG_PATH", purpose: "content search",
	},
	EngineFd: {
		name: EngineFd, candidates: []string{"fd", "fdfind", "fd-find"}, versionArgs: []string{"--version"},
		env: "MCP_CODER_FD_PATH", purpose: "file discovery",
	},
	EngineJq: {
		name: EngineJq, candidates: []string{"jq"}, versionArgs: []string{"--version"},
		env: "MCP_CODER_JQ_PATH", purpose: "JSON queries",
	},
	EngineTokei: {
		name: EngineTokei, candidates: []string{"tokei"}, versionArgs: []string{"--version"},
		env: "MCP_CODER_TOKEI_PATH", purpose: "code statistics",
	},
	EngineAstGrep: {
		name: EngineAstGrep, candidates: []string{"ast-grep", "sg"}, versionArgs: []string{"--version"},
		env: "MCP_CODER_AST_GREP_PATH", purpose: "structural search and rewrite",
	},
}

// engineOrder keeps reports stable rather than map-random.
var engineOrder = []string{EngineRipgrep, EngineFd, EngineJq, EngineTokei, EngineAstGrep}

type engineProbe struct {
	info      EngineInfo
	checkedAt time.Time
}

// engineProbeTTL re-probes occasionally so installing a tool while the server
// runs is picked up, without paying for a process spawn on every call.
const engineProbeTTL = 2 * time.Minute

var (
	engineMu    sync.Mutex
	engineCache = map[string]engineProbe{}
)

// Engine reports one engine, probing it at most once per TTL.
func Engine(name string) EngineInfo {
	spec, ok := engineSpecs[name]
	if !ok {
		return EngineInfo{Name: name, Reason: "unknown engine"}
	}

	engineMu.Lock()
	cached, hit := engineCache[name]
	engineMu.Unlock()
	if hit && time.Since(cached.checkedAt) < engineProbeTTL {
		return cached.info
	}

	info := probeEngine(spec)

	engineMu.Lock()
	engineCache[name] = engineProbe{info: info, checkedAt: time.Now()}
	engineMu.Unlock()
	return info
}

// Engines reports every engine in a stable order.
func Engines() []EngineInfo {
	out := make([]EngineInfo, 0, len(engineOrder))
	for _, name := range engineOrder {
		out = append(out, Engine(name))
	}
	return out
}

// ResetEngines clears the probe cache. Tests use it; so does a caller that has
// just installed something and wants the next call to notice.
func ResetEngines() {
	engineMu.Lock()
	engineCache = map[string]engineProbe{}
	engineMu.Unlock()
}

// EngineSummary is a one-line description for startup output and status tools.
func EngineSummary() string {
	var found, missing []string
	for _, info := range Engines() {
		if info.Available {
			label := info.Name
			if info.Version != "" {
				label += " " + shortVersion(info.Version)
			}
			found = append(found, label)
			continue
		}
		missing = append(missing, info.Name)
	}

	if len(found) == 0 {
		return "external engines: none found; native implementations in use"
	}
	summary := "external engines: " + strings.Join(found, ", ")
	if len(missing) > 0 {
		summary += " (missing: " + strings.Join(missing, ", ") + ")"
	}
	return summary
}

// enginesDisabled lets an operator force the native code paths, which is the
// escape hatch when an installed engine misbehaves on some machine.
func enginesDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MCP_CODER_ENGINES"))) {
	case "off", "0", "false", "native", "disabled":
		return true
	default:
		return false
	}
}

func probeEngine(spec engineSpec) EngineInfo {
	if enginesDisabled() {
		return EngineInfo{Name: spec.name, Reason: "external engines disabled by MCP_CODER_ENGINES"}
	}

	path := ""
	if override := strings.TrimSpace(os.Getenv(spec.env)); override != "" {
		resolved, err := exec.LookPath(override)
		if err != nil {
			return EngineInfo{Name: spec.name, Reason: fmt.Sprintf("%s=%s is not executable: %v", spec.env, override, err)}
		}
		path = resolved
	}
	if path == "" {
		for _, candidate := range spec.candidates {
			if resolved, err := exec.LookPath(candidate); err == nil {
				path = resolved
				break
			}
		}
	}
	if path == "" {
		return EngineInfo{
			Name:   spec.name,
			Reason: fmt.Sprintf("not found on PATH (looked for %s); set %s to point at it", strings.Join(spec.candidates, ", "), spec.env),
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, spec.versionArgs...)
	cmd.Env = commandEnv()
	out, err := cmd.CombinedOutput()
	if err != nil && len(bytes.TrimSpace(out)) == 0 {
		return EngineInfo{
			Name:   spec.name,
			Path:   path,
			Reason: fmt.Sprintf("version probe failed: %v", err),
		}
	}

	return EngineInfo{
		Name:      spec.name,
		Path:      path,
		Version:   firstNonEmptyLine(string(out)),
		Available: true,
	}
}

func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// shortVersion keeps just the version number out of a version banner.
func shortVersion(version string) string {
	fields := strings.Fields(version)
	for _, field := range fields {
		if field == "" {
			continue
		}
		if field[0] >= '0' && field[0] <= '9' {
			return field
		}
		if strings.HasPrefix(field, "v") && len(field) > 1 && field[1] >= '0' && field[1] <= '9' {
			return strings.TrimPrefix(field, "v")
		}
	}
	if len(fields) > 1 {
		return fields[1]
	}
	return version
}

// boundedBuffer collects output up to a limit and counts what it dropped, so a
// misbehaving engine cannot spend the whole response budget.
type boundedBuffer struct {
	mu      sync.Mutex
	limit   int
	buf     bytes.Buffer
	dropped int64
}

func newBoundedBuffer(limit int) *boundedBuffer {
	if limit <= 0 {
		limit = 8 * 1024
	}
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	room := b.limit - b.buf.Len()
	switch {
	case room <= 0:
		b.dropped += int64(len(p))
	case len(p) <= room:
		b.buf.Write(p)
	default:
		b.buf.Write(p[:room])
		b.dropped += int64(len(p) - room)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dropped == 0 {
		return b.buf.String()
	}
	return fmt.Sprintf("%s\n[%d more bytes omitted]", b.buf.String(), b.dropped)
}

func (b *boundedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// captureResult is one finished external engine run.
type captureResult struct {
	stdout      string
	stderr      string
	exitCode    int
	timedOut    bool
	startFailed bool
	err         error
}

// runCapture runs an engine and keeps stdout and stderr apart, which the shared
// shell runner deliberately does not do. Machine readable output has to stay
// clean of warning text, or every JSON parse becomes a guess.
func runCapture(ctx context.Context, cwd, name string, args []string, timeout time.Duration, stdoutLimit int) captureResult {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = commandEnv() // no secrets for an engine either (TODO #201)
	configureProcessGroup(cmd)

	stdout := newBoundedBuffer(stdoutLimit)
	stderr := newBoundedBuffer(16 * 1024)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := startProcessTree(cmd); err != nil {
		return captureResult{exitCode: -1, startFailed: true, err: err}
	}

	stopWatch := watchForCancel(runCtx, cmd)
	err := cmd.Wait()
	releaseProcessTree(cmd)
	stopWatch()

	result := captureResult{
		stdout:   stdout.String(),
		stderr:   strings.TrimSpace(stderr.String()),
		exitCode: exitCodeOf(err),
		err:      err,
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		result.timedOut = true
	}
	return result
}

// streamResult describes a streamed engine run.
type streamResult struct {
	stderr      string
	exitCode    int
	timedOut    bool
	stopped     bool
	startFailed bool
	err         error
}

// streamLines runs an engine and hands stdout to onLine one line at a time.
// Returning false from onLine stops the run immediately, which is how a search
// can honour a match cap without waiting for a whole repository to be scanned.
func streamLines(ctx context.Context, cwd, name string, args []string, timeout time.Duration, onLine func(string) bool) streamResult {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = commandEnv()
	configureProcessGroup(cmd)

	stderr := newBoundedBuffer(16 * 1024)
	cmd.Stderr = stderr

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return streamResult{exitCode: -1, startFailed: true, err: err}
	}
	if err := startProcessTree(cmd); err != nil {
		return streamResult{exitCode: -1, startFailed: true, err: err}
	}

	stopWatch := watchForCancel(runCtx, cmd)

	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	stopped := false
	for scanner.Scan() {
		if !onLine(scanner.Text()) {
			stopped = true
			break
		}
	}
	scanErr := scanner.Err()

	if stopped {
		killProcessTree(cmd)
	}
	// Draining keeps the child from blocking on a full pipe while it dies.
	_, _ = io.Copy(io.Discard, pipe)
	waitErr := cmd.Wait()
	releaseProcessTree(cmd)
	stopWatch()

	result := streamResult{
		stderr:   strings.TrimSpace(stderr.String()),
		exitCode: exitCodeOf(waitErr),
		stopped:  stopped,
		err:      waitErr,
	}
	if scanErr != nil && result.err == nil {
		result.err = scanErr
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		result.timedOut = true
	}
	if stopped {
		// A cap we chose is not a failure of the engine.
		result.err = nil
		result.exitCode = 0
	}
	return result
}

// watchForCancel terminates the whole process tree when the context ends, and
// returns a function that stops watching once the command is reaped.
func watchForCancel(ctx context.Context, cmd *exec.Cmd) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killProcessTree(cmd)
		case <-done:
		}
	}()

	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// engineUnavailable is the shared explanation for a tool that needs an engine
// which is not installed. It names the executable and the override variable so
// the fix does not require reading the source.
func engineUnavailable(name string) error {
	info := Engine(name)
	spec := engineSpecs[name]
	reason := info.Reason
	if reason == "" {
		reason = "not available"
	}
	return fmt.Errorf("this tool needs %s (%s) but it is %s; install it and put it on PATH, or set %s to its full path",
		name, spec.purpose, reason, spec.env)
}
