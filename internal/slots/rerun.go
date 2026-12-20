package slots

import (
	"slices"
	"strings"
)

// Re-queue after a memory stop (TODO #972): only a command that can run
// again with no harm comes back by itself: every build step of it a known
// idempotent kind, git only read, nothing through a variable (Iris, Hestia:
// an allow-list; make dist writes dist/, a script has its own side effects).
// The server adds that its redirects stay inside its folder.

// rerunKinds are the kinds that may run twice: a prefix of the kind's words.
var rerunKinds = []string{"build.cmd", "link.cmd", "perf.cmd", "cmake", "make check", "make test", "make tidy",
	"make release", "make debug", "make asan", "make clang", "make lint", "make vet", "make race", "make build",
	"go build", "go test", "go vet", "cargo build", "cargo test", "cargo check", "cargo clippy", "zig build",
	"kiri-tests"}

// writers are programs that change things outside a build's own output or
// fetch: a step of one makes the command not re-runnable, though the queue's
// reading drops them as no build (rm, cp...).
var writers = map[string]bool{"rm": true, "del": true, "rmdir": true, "rd": true, "mv": true, "move": true, "cp": true,
	"copy": true, "robocopy": true, "xcopy": true, "curl": true, "wget": true, "invoke-webrequest": true, "scp": true,
	"rsync": true, "dd": true, "truncate": true, "shred": true, "mklink": true, "ln": true,
	"remove-item": true, "move-item": true, "copy-item": true, "set-content": true, "out-file": true}

// readOnlyGit are the git subcommands a re-run command may use.
var readOnlyGit = map[string]bool{"log": true, "status": true, "diff": true, "show": true, "rev-parse": true,
	"describe": true}

// Rerunnable reports whether cmd may be asked again by itself after the
// memory guard stopped it.
func Rerunnable(cmd string) bool {
	if hasWriter(cmd, 0, false) {
		return false
	}
	steps := buildSteps(cmd)
	if len(steps) == 0 {
		return false
	}
	for _, step := range steps {
		if strings.ContainsAny(step[0], "$()`") {
			return false
		}
		kind := stepKind(step)
		if kind == "" {
			prog := strings.TrimSuffix(baseName(step[0]), ".exe")
			switch {
			case prog == "git":
				if len(step) < 2 || !readOnlyGit[strings.ToLower(step[1])] {
					return false
				}
			case lightSteps[prog]:
				// a formatter: in its own folder
			default:
				if !lightKinds[kindWords(prog, step[1:])] {
					return false
				}
			}
			continue
		}
		if strings.HasPrefix(kind, "zig build install") || !rerunKind(kind) {
			return false
		}
		if strings.HasPrefix(kind, "cmake") && !slices.Contains(step, "--build") {
			return false // cmake -E rm, --install, -P: not a build (Iris on #972)
		}
	}
	return true
}

// hasWriter reports whether any step of cmd runs a writer, read the way
// buildSteps reads it: inside a shell's or cmd's command line and $( ) too
// (Iris on baf4e36: bash -c "rm -rf x && make check"); a line nested past
// maxInnerDepth counts as one.
func hasWriter(cmd string, depth int, cmdLine bool) bool {
	split, fields := shellSteps, shellWords
	if cmdLine {
		split, fields = plainSteps, cmdWords
	}
	for _, step := range split(cmd) {
		words := fields(step)
		for _, w := range words {
			if inner, ok := substitution(w); ok && (depth >= maxInnerDepth || hasWriter(inner, depth+1, false)) {
				return true
			}
		}
		rest, _ := programStart(words)
		for i := range rest {
			if !strings.Contains(rest[i], "$(") {
				rest[i] = strings.Trim(rest[i], "()")
			}
		}
		if len(rest) == 0 || rest[0] == "" {
			continue
		}
		if inner, isCmd, ok := innerCommand(rest); ok {
			if depth >= maxInnerDepth || hasWriter(inner, depth+1, isCmd) {
				return true
			}
			continue
		}
		prog := strings.TrimSuffix(baseName(rest[0]), ".exe")
		switch {
		case writers[prog]:
			return true
		case prog == "cmake" && slices.ContainsFunc(rest[1:], func(a string) bool { return a == "-E" || a == "--install" || a == "-P" }):
			return true
		case prog == "git" && (len(rest) < 2 || !readOnlyGit[strings.ToLower(rest[1])]):
			return true
		case (prog == "cd" || prog == "pushd") && (len(rest) == 1 || rest[1] == "-"):
			return true // to $HOME, or back to wherever (Hestia on 20295eb)
		case (prog == "cd" || prog == "pushd" || prog == "tee") && slices.ContainsFunc(rest[1:], outsidePath):
			// Its writes would land outside the run's own folder on a re-run (Hestia #30472).
			return true
		case (prog == "sed" || prog == "perl") && slices.ContainsFunc(rest[1:], inPlace) && slices.ContainsFunc(rest[1:], outsidePath):
			return true
		}
	}
	return false
}

// outsidePath is an argument that names a place outside the run's folder,
// or may: an absolute path (/x, C:\x, \\srv, ~) or one that climbs (..).
func outsidePath(a string) bool {
	a = strings.Trim(a, "\"'")
	if a == "" || a == "-" || (strings.HasPrefix(a, "-") && !strings.Contains(a, "=")) {
		return false // a flag
	}
	if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "-") {
		a = v // --output=x
	}
	return strings.HasPrefix(a, "/") || strings.HasPrefix(a, "\\") || strings.HasPrefix(a, "~") ||
		(len(a) >= 2 && a[1] == ':') || strings.Contains(a, "..")
}

// inPlace is sed's or perl's edit-in-place flag (-i, -i.bak, -pi).
func inPlace(a string) bool {
	return strings.HasPrefix(a, "--in-place") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i"))
}

func rerunKind(kind string) bool {
	for _, p := range rerunKinds {
		if kind == p || strings.HasPrefix(kind, p+" ") || strings.HasPrefix(kind, p+"-") {
			return true
		}
	}
	return false
}
