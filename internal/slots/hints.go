package slots

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Declared slot hints (TODO #960, Mike #29114, Zeus #29115): a repository
// says what its commands take in a committed .mcp/slots.toml, and a machine
// may override rows in a git-ignored .mcp/slots.local.toml next to it. Only
// the main checkout's working copies count (a branch cannot loosen the queue
// for its own runs, Hestia), found by the server (tools/slothints.go). A declaration
// is a prior: it may make the queue more careful on its own, less careful
// only with learned evidence (Iris):
//   - a command counts at its declaration until every kind of it has
//     learned runs (besideLocked, estimateLocked's kind level): at the most
//     of its cold_mb, the kinds already learned and the older estimate
//     levels, never its warm_mb, which the reason shows only; a light run's
//     need never comes from it (Iris on 387ca03);
//   - a command is declared only when every kind of it has a row;
//   - the live cap never applies to a declared run;
//   - class = "light" turns a heavy ask into a light one only when each of
//     its kinds has learned heavy runs in its worktree, all at
//     UnknownLightPeak or less (lightByHintsLocked); such a run's peak is
//     learned under its kinds still (AskedHeavy), so one that grows past it
//     asks heavy again;
//   - class = "merge" is a peak only, never the lead's place.
//
// The file is a small TOML subset:
//
//	# kiri's slot hints
//	[[command]]
//	match = "build.cmd release"  # a kind: the script or program and its words;
//	                             # "kiri-tests*" matches each kind it begins
//	class = "heavy"              # light | heavy | merge (default heavy)
//	warm_mb = 1500
//	cold_mb = 4000
//
// Any error ignores the whole file (the server tells the room once per file
// and change).

// Hint limits (Iris on the #960 plan).
const (
	maxHintsBytes  = 64 << 10
	maxHintRows    = 128
	maxHintString  = 256
	maxHintMB      = 65536
	hintClassLight = "light"
	hintClassHeavy = "heavy"
	hintClassMerge = "merge"
)

// HintRow is one [[command]] row.
type HintRow struct {
	Match  string // a kind, as kindsOf writes it
	Class  string // light, heavy or merge
	WarmMB int
	ColdMB int
	Line   int // where the row starts, for the messages
}

// Hints are one checkout's declared rows, local overrides merged in.
type Hints struct {
	Path string // the committed file's path (the reason names it)
	Rows []HintRow
}

// Declared is what the hints say of one command.
type Declared struct {
	Path       string
	Cold, Warm uint64
	Light      bool // every kind's row says light
}

// ParseHints reads one hints file; any error ignores it whole.
func ParseHints(data []byte) ([]HintRow, error) {
	if len(data) > maxHintsBytes {
		return nil, fmt.Errorf("the file is %d bytes, over %d", len(data), maxHintsBytes)
	}
	var rows []HintRow
	var row *HintRow
	seen := map[string]int{}
	end := func() error {
		if row == nil {
			return nil
		}
		if row.Match == "" {
			return fmt.Errorf("line %d: a [[command]] needs match", row.Line)
		}
		if row.ColdMB == 0 {
			return fmt.Errorf("line %d: a [[command]] needs cold_mb", row.Line)
		}
		if row.WarmMB == 0 {
			row.WarmMB = row.ColdMB
		}
		if row.WarmMB > row.ColdMB {
			return fmt.Errorf("line %d: warm_mb %d is over cold_mb %d", row.Line, row.WarmMB, row.ColdMB)
		}
		if at, dup := seen[row.Match]; dup {
			return fmt.Errorf("line %d: match %q is on line %d too", row.Line, row.Match, at)
		}
		seen[row.Match] = row.Line
		rows = append(rows, *row)
		row = nil
		return nil
	}
	for n, line := range strings.Split(string(data), "\n") {
		n++
		line = strings.TrimSpace(stripHintComment(strings.TrimSuffix(line, "\r")))
		switch {
		case line == "":
			continue
		case line == "[[command]]":
			if err := end(); err != nil {
				return nil, err
			}
			if len(rows) >= maxHintRows {
				return nil, fmt.Errorf("line %d: more than %d [[command]] rows", n, maxHintRows)
			}
			row = &HintRow{Class: hintClassHeavy, Line: n}
			continue
		case strings.HasPrefix(line, "["):
			return nil, fmt.Errorf("line %d: only [[command]] tables are known, not %s", n, line)
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: want key = value", n)
		}
		if row == nil {
			return nil, fmt.Errorf("line %d: %s outside a [[command]]", n, strings.TrimSpace(key))
		}
		if err := setHint(row, strings.TrimSpace(key), strings.TrimSpace(value)); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
	}
	if err := end(); err != nil {
		return nil, err
	}
	return rows, nil
}

// stripHintComment drops a # comment outside a string.
func stripHintComment(line string) string {
	quote := byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0 && c == '\\' && quote == '"':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '#':
			return line[:i]
		}
	}
	return line
}

func setHint(row *HintRow, key, value string) error {
	switch key {
	case "match", "class":
		s, err := hintString(value)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if key == "class" {
			if s != hintClassLight && s != hintClassHeavy && s != hintClassMerge {
				return fmt.Errorf("class %q: want light, heavy or merge", s)
			}
			row.Class = s
			return nil
		}
		row.Match = strings.Join(strings.Fields(strings.ToLower(s)), " ")
		if row.Match == "" || row.Match == "*" {
			return errors.New("match is empty")
		}
		if strings.Contains(strings.TrimSuffix(row.Match, "*"), "*") {
			return fmt.Errorf("match %q: a * only at the end", s)
		}
	case "warm_mb", "cold_mb":
		v, err := strconv.Atoi(strings.ReplaceAll(value, "_", ""))
		if err != nil || v < 1 || v > maxHintMB {
			return fmt.Errorf("%s = %s: want a whole number of MB, 1 to %d", key, value, maxHintMB)
		}
		if key == "warm_mb" {
			row.WarmMB = v
		} else {
			row.ColdMB = v
		}
	default:
		return fmt.Errorf("unknown key %q (match, class, warm_mb, cold_mb)", key)
	}
	return nil
}

// hintString is a TOML basic ("...", with \" and \\) or literal ('...') string.
func hintString(value string) (string, error) {
	if len(value) < 2 || (value[0] != '"' && value[0] != '\'') || value[len(value)-1] != value[0] {
		return "", errors.New("want a quoted string")
	}
	body := value[1 : len(value)-1]
	if value[0] == '"' {
		var b strings.Builder
		for i := 0; i < len(body); i++ {
			c := body[i]
			if c == '"' {
				return "", errors.New("a quote inside the string")
			}
			if c == '\\' {
				if i+1 >= len(body) || (body[i+1] != '"' && body[i+1] != '\\') {
					return "", errors.New("only \\\" and \\\\ escapes are known")
				}
				i++
				c = body[i]
			}
			b.WriteByte(c)
		}
		body = b.String()
	} else if strings.Contains(body, "'") {
		return "", errors.New("a quote inside the string")
	}
	if len(body) > maxHintString {
		return "", fmt.Errorf("the string is over %d bytes", maxHintString)
	}
	return body, nil
}

// MergeHints is the committed rows with the local ones over them, by match.
func MergeHints(path string, committed, local []HintRow) *Hints {
	h := &Hints{Path: path}
	at := map[string]int{}
	for _, rows := range [][]HintRow{committed, local} {
		for _, r := range rows {
			if i, ok := at[r.Match]; ok {
				h.Rows[i] = r
				continue
			}
			at[r.Match] = len(h.Rows)
			h.Rows = append(h.Rows, r)
		}
	}
	return h
}

// Declare is what h says of cmd: nil unless every kind of it has a row.
func (h *Hints) Declare(cmd string) *Declared {
	if h == nil {
		return nil
	}
	kinds := kindsOf(cmd)
	if len(kinds) == 0 {
		return nil
	}
	d := &Declared{Path: h.Path, Light: true}
	for _, kind := range kinds {
		r, ok := h.rowFor(kind)
		if !ok {
			return nil
		}
		d.Cold = max(d.Cold, uint64(r.ColdMB)*MB)
		d.Warm = max(d.Warm, uint64(r.WarmMB)*MB)
		d.Light = d.Light && r.Class == hintClassLight
	}
	return d
}

// rowFor is kind's row: the one that matches it whole, else the longest
// prefix row ("kiri-tests*" for kiri-tests-app).
func (h *Hints) rowFor(kind string) (HintRow, bool) {
	best, found := HintRow{}, false
	for _, r := range h.Rows {
		if r.Match == kind {
			return r, true
		}
		if prefix, ok := strings.CutSuffix(r.Match, "*"); ok && strings.HasPrefix(kind, prefix) && (!found || len(r.Match) > len(best.Match)) {
			best, found = r, true
		}
	}
	return best, found
}

// declaredLocked is r's declared cold peak within the queue's bounds
// ([kindFloor, UnknownHeavyPeak]) and the reason's words; false when r has
// no declaration.
func (q *Queue) declaredLocked(r Request) (uint64, string, bool) {
	d := r.Declared
	if d == nil || d.Cold == 0 {
		return 0, "", false
	}
	peak := min(max(d.Cold, kindFloor), max(q.rules.UnknownHeavyPeak, kindFloor))
	return peak, fmt.Sprintf("its declaration in %s (%d MB cold, %d warm)", d.Path, d.Cold/MB, d.Warm/MB), true
}

// standInLocked is what a running run with no count of its own counts at
// in growthLocked, so it no longer holds the third heavy place for its
// whole run (Hermes #29872, TODO #965): its declaration's cold_mb (within
// the queue's bounds), the most of its kinds' runs here or in its folder for
// the kinds that have some, and its top and a quarter more. Max-type levels
// only, never the estimate's medians, and only when one of its kinds has
// learned runs, which hold a chain's peak (Iris): without a declaration or
// any of them it has none, and the third waits as before.
func (q *Queue) standInLocked(g *Ticket) (uint64, bool) {
	peak, _, ok := q.declaredLocked(g.Request)
	if !ok {
		return 0, false
	}
	learned := false
	for _, kind := range kindsOf(g.Command) {
		here, folder := kindKeys(g.Request, kind)
		for _, runs := range [][]uint64{q.kindPeaks[here], q.kindPeaks[folder]} {
			if len(runs) > 0 {
				peak, learned = max(peak, slices.Max(runs)), true
			}
		}
	}
	if !learned {
		return 0, false // the file alone never loosens the queue: one kind's runs carry the chain's peak (Iris)
	}
	return max(peak, g.Top+g.Top/4), true
}

// partialStandInLocked is the stand-in besideWhyLocked takes when not every
// kind of r has runs (TODO #966): with a declaration and one kind learned,
// the most of its declaration's cold_mb (within the bounds) and its kinds'
// runs here, else in its folder (folderToo), a fresh build by the folder's
// whole history.
func (q *Queue) partialStandInLocked(r Request, folderToo bool) (uint64, bool) {
	peak, _, ok := q.declaredLocked(r)
	if !ok {
		return 0, false
	}
	fresh, learned := freshBuild(r.Command), false
	for _, kind := range kindsOf(r.Command) {
		here, folder := kindKeys(r, kind)
		if here == "" {
			return 0, false
		}
		runs := q.kindPeaks[here]
		if len(runs) == 0 || fresh {
			runs = nil
			if folderToo {
				runs = q.kindPeaks[folder]
			}
		}
		if len(runs) > 0 {
			peak, learned = max(peak, slices.Max(runs), kindFloor), true
		}
	}
	return peak, learned
}

// RunsLight reports whether a heavy ask r runs as a light one by its
// declaration (lightByHintsLocked); the server asks before it queues r.
func (q *Queue) RunsLight(r Request) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.lightByHintsLocked(r)
}

// lightByHintsLocked reports whether a heavy ask r runs as a light one: its
// declaration says light and each of its kinds has learned heavy runs in its
// worktree, all at UnknownLightPeak or less (Iris: never on the declaration
// alone).
func (q *Queue) lightByHintsLocked(r Request) bool {
	if r.Class != Heavy || r.Declared == nil || !r.Declared.Light || r.Lead || r.Seed {
		return false
	}
	kinds := kindsOf(r.Command)
	if len(kinds) == 0 {
		return false
	}
	for _, kind := range kinds {
		here, _ := kindKeys(r, kind)
		runs := q.kindPeaks[here]
		if here == "" || len(runs) == 0 || slices.Max(runs) > q.rules.UnknownLightPeak {
			return false
		}
	}
	return true
}
