package slots

import (
	"path"
	"slices"
	"strings"
	"sync"
)

// A command line read the way the shell reads it, for what it builds: its
// steps, their words, and the commands an interpreter runs (TODO #939).

// maxInnerDepth caps how deep bash -c "sh -c '...'" is followed.
const maxInnerDepth = 3

var (
	// shellLead are words a step's program comes after: if make; then make
	// install; fi, while cargo test; do ...; done.
	shellLead = map[string]bool{"do": true, "then": true, "else": true, "elif": true, "if": true, "while": true,
		"until": true, "!": true, "{": true, "(": true}
	// shellControl start a step that runs no program of its own: for p in a b,
	// case $x in, done, fi (Zeus's run keyed on "for p in avx2", TODO #939).
	shellControl = map[string]bool{"for": true, "case": true, "select": true, "in": true, "done": true, "fi": true,
		"esac": true, "}": true, ")": true, "function": true, ";;": true}
	// shells take a command line after -c; cmd after /c or /k.
	shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "bash.exe": true, "sh.exe": true}
)

// buildSteps are a command's build steps in order, each its program and
// arguments as peakWords keeps them (TODO #768: an estimate goes by step). A
// shell's or cmd's command line (bash -c "make check", cmd //c "build.cmd
// release") is read for its own steps: quoted, it is still a build (Iris on
// #939).
func buildSteps(cmd string) [][]string {
	stepsMu.Lock()
	steps, ok := stepsSeen[cmd]
	stepsMu.Unlock()
	if ok {
		return steps
	}
	steps = buildStepsIn(cmd, 0, false)
	for i := range steps {
		steps[i] = slices.Clip(steps[i]) // a caller's append never writes into the memo (Hestia n2)
	}
	stepsMu.Lock()
	if len(stepsSeen) >= maxStepsSeen {
		clear(stepsSeen) // the commands of the hour come back soon enough
	}
	stepsSeen[cmd] = steps
	stepsMu.Unlock()
	return steps
}

// stepsSeen keeps the commands read: the queue reads a waiting run's command
// on each sort of the queue and each sample (peakKey, kindsOf), and reading
// one is no longer a few string replaces. Callers must not change a result.
var (
	stepsMu   sync.Mutex
	stepsSeen = map[string][][]string{}
)

const maxStepsSeen = 1024

func buildStepsIn(cmd string, depth int, cmdLine bool) [][]string {
	var steps [][]string
	split, fields := shellSteps, shellWords
	if cmdLine { // cmd /c's line: no shell quoting, and \ is a path's
		split, fields = plainSteps, cmdWords
	}
	for _, step := range split(cmd) {
		words := fields(step)
		for i, w := range words {
			if inner, ok := substitution(w); ok && depth < maxInnerDepth {
				// x=$(./build.cmd release): the build is inside (Iris n1 on #939);
				// a helper's value is no build (git, cygpath, sed: Hestia on #939).
				for _, s := range buildStepsIn(inner, depth+1, false) {
					if stepKind(s) != "" {
						steps = append(steps, s)
					}
				}
			}
			if !strings.Contains(w, "$(") {
				words[i] = strings.Trim(w, "()") // (cd x && make): '(cd', 'make)' (Iris n2)
			}
		}
		rest, lookup := programStart(words)
		if lookup {
			continue // command -v clang-format looks a program up, runs none
		}
		var kept []string
		for i := 0; i < len(rest); i++ {
			w := rest[i]
			switch {
			case isRedirection(w):
				i++ // the redirection's file goes with it
				continue
			case w == "" || strings.ContainsAny(w, "<>") || isAssignment(w) || isJobCount(w) || strings.Trim(w, "0123456789") == "":
				continue
			}
			if _, ok := substitution(w); ok {
				continue // read above
			}
			kept = append(kept, w)
		}
		if len(kept) == 0 || shellControl[kept[0]] {
			continue
		}
		if inner, isCmd, ok := innerCommand(kept); ok && depth < maxInnerDepth {
			steps = append(steps, buildStepsIn(inner, depth+1, isCmd)...)
			continue
		}
		if notABuild[strings.ToLower(path.Base(strings.ReplaceAll(kept[0], "\\", "/")))] {
			continue
		}
		steps = append(steps, kept)
	}
	return steps
}

// innerCommand is the command line a shell runs with -c (any -xc mix such as
// -ec, -lc), or cmd with /c or /k (//c from Git Bash; isCmd).
func innerCommand(words []string) (line string, isCmd, ok bool) {
	if len(words) < 3 {
		return "", false, false
	}
	prog := strings.ToLower(path.Base(strings.ReplaceAll(words[0], "\\", "/")))
	flag := strings.ToLower(words[1])
	switch {
	case shells[prog] && strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.HasSuffix(flag, "c"):
		return words[2], false, true
	case (prog == "cmd" || prog == "cmd.exe") && (flag == "/c" || flag == "//c" || flag == "/k" || flag == "//k"):
		return strings.Join(words[2:], " "), true, true
	}
	return "", false, false
}

// wrapperFlags are the wrappers' flags that take the next word as their
// value; wrapperArgs how many words a wrapper takes before the program
// (timeout's duration).
var (
	wrapperFlags = map[string]map[string]bool{
		"nice":    {"-n": true, "--adjustment": true},
		"env":     {"-u": true, "--unset": true, "-C": true, "--chdir": true},
		"timeout": {"-s": true, "--signal": true, "-k": true, "--kill-after": true},
		"stdbuf":  {"-i": true, "-o": true, "-e": true},
		"time":    {"-f": true, "-o": true},
		"xargs":   {"-I": true, "-n": true, "-P": true, "-L": true, "-d": true, "-E": true, "-s": true, "-a": true},
	}
	wrapperArgs = map[string]int{"timeout": 1}
)

// programStart is a step's words from its program on: past assignments, the
// lead words (if, do, then, ...) and wrappers with their flags and values
// (nice -n 10 make, time -p ./build.cmd, env -u X make, timeout 5m make): a
// build behind them is still the build (Iris on 17c3d6f). lookup: command -v
// or -V, which names a program and runs none.
func programStart(words []string) (rest []string, lookup bool) {
	i := 0
	for {
		for i < len(words) && (isAssignment(words[i]) || shellLead[words[i]]) {
			i++
		}
		if i >= len(words) {
			return nil, false
		}
		wrapper := strings.ToLower(path.Base(strings.ReplaceAll(words[i], "\\", "/")))
		if !wrappers[wrapper] {
			return words[i:], false
		}
		i++
		for i < len(words) && strings.HasPrefix(words[i], "-") && words[i] != "-" {
			flag := words[i]
			i++
			if flag == "--" {
				break
			}
			if wrapper == "command" && (flag == "-v" || flag == "-V") {
				return nil, true
			}
			if wrapperFlags[wrapper][flag] && i < len(words) {
				i++ // its value
			}
		}
		for n := wrapperArgs[wrapper]; n > 0 && i < len(words); n-- {
			i++
		}
	}
}

// substitution is the command line inside a word that is, or assigns, a
// command substitution: $(...) or backquotes (x=$(git rev-parse HEAD),
// out=`make`).
func substitution(w string) (string, bool) {
	if start := strings.Index(w, "$("); start >= 0 {
		if end := strings.LastIndex(w, ")"); end > start+2 {
			return w[start+2 : end], true
		}
	}
	if start := strings.IndexByte(w, '`'); start >= 0 {
		if end := strings.LastIndexByte(w, '`'); end > start+1 {
			return w[start+1 : end], true
		}
	}
	return "", false
}

// cmdWords are a cmd line's words, their quotes trimmed.
func cmdWords(step string) []string {
	var words []string
	for _, f := range strings.Fields(step) {
		words = append(words, strings.Trim(f, "\"'"))
	}
	return words
}

// escapes says whether \ before c escapes it for the shell. Before anything
// else it is kept as written: a Windows path (build\release\x.exe) stays one.
func escapes(c rune) bool {
	return strings.ContainsRune("\\\"'$` |&;<>()\t\n", c)
}

// shellSteps splits a command line at the separators between its steps
// (&&, ||, ;, |, & and new lines), but not inside quotes ('...', "...",
// $'...'), $(...) or backquotes, nor an escaped one: grep -E
// 'error|warning' is one step, not a step "warning'" that keyed and kinded a
// build by a grep pattern's word (Zeus F3, TODO #939). With a quote or a $(
// left open it splits as before, at every separator: a command it cannot read
// is never cheaper than it was (Iris on #939).
func shellSteps(cmd string) []string {
	var steps []string
	var step strings.Builder
	end := func() {
		if s := strings.TrimSpace(step.String()); s != "" {
			steps = append(steps, s)
		}
		step.Reset()
	}
	rs := []rune(cmd)
	quote := rune(0) // ' or " while inside one
	ansi := false    // inside $'...', where \ escapes
	subst := 0       // $( depth
	backquote := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && (quote == 0 || quote == '"' || ansi) && i+1 < len(rs) && (ansi || escapes(rs[i+1])):
			step.WriteRune(c)
			i++
			c = rs[i] // an escaped character is the character
		case quote != 0:
			if c == quote {
				quote, ansi = 0, false
			}
		case c == '\'' || c == '"':
			quote = c
			ansi = c == '\'' && i > 0 && rs[i-1] == '$'
		case c == '`':
			backquote = !backquote
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			subst++
			step.WriteRune(c)
			i++
			c = rs[i]
		case c == '(' && subst > 0: // $( (cd a && make) ): a ( inside nests (Hestia n1)
			subst++
		case c == ')' && subst > 0:
			subst--
		case subst > 0 || backquote:
		case c == '&' && i+1 < len(rs) && rs[i+1] == '>': // &> file
		case c == '&' && i > 0 && (rs[i-1] == '>' || rs[i-1] == '<'): // 2>&1
		case c == '&' || c == '|' || c == ';' || c == '\n':
			end()
			continue
		}
		step.WriteRune(c)
	}
	if quote != 0 || subst > 0 || backquote {
		return plainSteps(cmd)
	}
	end()
	return steps
}

// plainSteps splits at every separator, quoted or not: the reading before
// TODO #939, for a command line whose quotes don't close.
func plainSteps(cmd string) []string {
	for _, sep := range []string{"&&", "||", ";", "|", "\n"} {
		cmd = strings.ReplaceAll(cmd, sep, "\x00")
	}
	var steps []string
	for _, s := range strings.Split(cmd, "\x00") {
		if s = strings.TrimSpace(s); s != "" {
			steps = append(steps, s)
		}
	}
	return steps
}

// shellWords are a step's words with their quotes taken off: a quoted word
// with spaces ("make check") is one word, $(...) and backquotes stay inside
// the word they are in. A quote left open: the words as strings.Fields sees
// them, their quotes trimmed (as before TODO #939).
func shellWords(step string) []string {
	var words []string
	var w strings.Builder
	in := false // a word started
	rs := []rune(step)
	quote := rune(0)
	subst := 0
	backquote := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && quote != '\'' && i+1 < len(rs) && escapes(rs[i+1]):
			i++
			w.WriteRune(rs[i])
			in = true
			continue
		case quote != 0:
			if c == quote {
				quote = 0
				if subst == 0 && !backquote {
					continue
				}
			}
		case c == '\'' || c == '"':
			quote, in = c, true
			if subst == 0 && !backquote {
				continue
			} // inside $( ) or backquotes the quotes stay: the line is read again
		case c == '`':
			backquote = !backquote
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			subst++
			w.WriteRune(c)
			i++
			c = rs[i]
		case c == '(' && subst > 0:
			subst++
		case c == ')' && subst > 0:
			subst--
		case subst == 0 && !backquote && (c == ' ' || c == '\t'):
			if in {
				words = append(words, w.String())
				w.Reset()
				in = false
			}
			continue
		}
		w.WriteRune(c)
		in = true
	}
	if quote != 0 || subst > 0 || backquote {
		return cmdWords(step)
	}
	if in {
		words = append(words, w.String())
	}
	return words
}
