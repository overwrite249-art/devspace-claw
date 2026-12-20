package server

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// chatAsset is one of the chat page's files, as the server serves it.
func chatAsset(t *testing.T, name string) string {
	t.Helper()
	data, err := chatUI.ReadFile("chatui/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// cssBlock is the rule for selector, from its brace to the next closing
// one, on one line or several; "" when the sheet has none.
func cssBlock(css, selector string) string {
	for _, open := range []string{"\n" + selector + " {", "\n  " + selector + " {"} {
		if start := strings.Index(css, open); start >= 0 {
			body := css[start+1:]
			if end := strings.Index(body, "}"); end >= 0 {
				return body[:end+1]
			}
		}
	}
	return ""
}

// The page fills the window and never scrolls itself: only the log and the
// side's panes do (Mike, TODO #85). The status line that screen readers hear,
// at the foot of the body, kept a paragraph's 16 px margins, so the page was
// that much taller than the window, and showing a TODO item with
// scrollIntoView, which scrolls every scroller above it, slid the header out
// of view.
func TestChatPageNeverScrollsItself(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	for _, tc := range []struct{ name, selector, want string }{
		{"the page is the window's height", "html, body", "height: 100%"},
		{"and has nothing to scroll", "html, body", "overflow: hidden"},
		{"the app fills what a phone shows, its toolbars aside", ".app", "height: 100dvh"},
		{"a line only screen readers hear takes no room", ".sr-only", "margin: -1px"},
		{"nor its padding", ".sr-only", "padding: 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	if strings.Contains(script, "scrollIntoView(") {
		t.Error("chat.js scrolls with scrollIntoView, which scrolls the page too: reveal(el, box) scrolls the one box")
	}
	if !strings.Contains(script, "function reveal(el, box)") {
		t.Error("chat.js has no reveal(el, box) to show an element in its own scroller")
	}
}

// One scrollbar per pane, the theme's own, and none on the window's edge
// (Mike, TODO #86): with the page's own bar gone (TODO #85), the TODO pane's
// sits a little in from the edge, keeps its room when the list grows past
// the pane (no jump of the items), and both scrollers draw a thin thumb in
// the theme's colour on no track.
func TestChatPanesScrollWithOneBarEach(t *testing.T) {
	css := chatAsset(t, "chat.css")
	for _, tc := range []struct{ name, selector, want string }{
		{"the log and the panes draw a thin bar", ".scroll, .pane", "scrollbar-width: thin"},
		{"in the theme's colour", ".scroll, .pane", "scrollbar-color: var(--thumb) transparent"},
		{"the pane keeps the bar's room", ".pane", "scrollbar-gutter: stable"},
		{"and keeps it off the window's edge", ".pane", "margin-right: 3px"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	for _, theme := range []string{":root {", `:root[data-theme="dark"] {`} {
		if vars := cssVars(t, css, theme); vars["thumb"] == "" {
			t.Errorf("%s sets no --thumb for the scrollbars", theme)
		}
	}
}

// A message is never wider than its column: a bubble was as wide as its
// widest unbreakable line, so a long line of code made a message 1273 px
// wide in a 720 px column and the whole log scrolled sideways (TODO #97).
// The bubble keeps to the message's width and the code block scrolls in it.
func TestChatMessageKeepsToItsColumn(t *testing.T) {
	css := chatAsset(t, "chat.css")
	for _, tc := range []struct{ name, selector, want string }{
		{"a bubble keeps to its message", ".bubble", "max-width: 100%"},
		{"a code block scrolls in it", ".bubble pre", "overflow-x: auto"},
		{"and a table", ".table", "overflow-x: auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
}

// The page wears Nocturne, Mike's desktop theme (TODO #94): its dark side is
// Nocturne's own colours and its agents take hues from Nocturne's terminal
// colours, and both sides are flat and minimal (TODO #98): no shadow or
// gradient, corners of 3 px (Mike: "refined, not too round"), and no emoji in the page's own words and
// buttons, whose glyphs are drawn in the text's colour. People's messages
// keep their emoji: that is what they wrote.
func TestChatThemeIsFlatNocturne(t *testing.T) {
	css, page, script := chatAsset(t, "chat.css"), chatAsset(t, "index.html"), chatAsset(t, "chat.js")
	dark := cssVars(t, css, `:root[data-theme="dark"] {`)
	for name, want := range map[string]string{
		"bg": "#1a1c23", "surface": "#16181e", "surface-2": "#272a34", "edge": "#0d0e11",
		"text": "#eeeeec", "muted": "#9a9eab", "accent": "#5c9aff",
		// Its red is lifted a touch to read on its elements (TODO #99).
		"good": "#4fb37f", "warn": "#e5b454", "bad": "#f06a62",
	} {
		if dark[name] != want {
			t.Errorf("dark --%s is %q, Nocturne's is %s", name, dark[name], want)
		}
	}
	// Red, green, magenta, cyan and yellow first: the hues of Nocturne's
	// ANSI colours, blue left to the user.
	hues := regexp.MustCompile(`const hues = \[([\d, ]+)\];`).FindStringSubmatch(script)
	if hues == nil || !strings.HasPrefix(hues[1], "26, 158, 303, 210, 82") {
		t.Errorf("the agents' hues are not Nocturne's: %q", hues)
	}
	for _, flat := range []string{"box-shadow", "gradient(", "text-shadow"} {
		if strings.Contains(css, flat) {
			t.Errorf("chat.css still draws a %s", flat)
		}
	}
	for _, m := range regexp.MustCompile(`border-radius: (\d+)px`).FindAllStringSubmatch(css, -1) {
		if n, _ := strconv.Atoi(m[1]); n > 3 {
			t.Errorf("a %s px corner: the page's are 3 px at most", m[1])
		}
	}
	if radius := cssVars(t, css, ":root {")["radius"]; radius != "3px" {
		t.Errorf("--radius is %q, want 3px", radius)
	}
	// The ticks are a font's glyph, and the Markdown's task boxes are what a
	// message says.
	allowed := map[rune]bool{'✓': true, '☐': true, '☑': true}
	for name, text := range map[string]string{"index.html": page, "chat.js": script, "chat.css": css} {
		for at, r := range text {
			emoji := r >= 0x1F000 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF || r == 0xFE0F
			if emoji && !allowed[r] {
				t.Errorf("%s has %q at byte %d: an emoji in the page's own UI", name, r, at)
			}
		}
	}
}

// The page reads in Univers Next and its code in Berkeley Mono, the faces
// Mike uses (TODO #93). They are installed on this machine and asked for by
// name, the page being local: no font files go with it. Univers Next has
// Light, Regular, Medium and Bold, so the page asks for those weights alone
// (a 600 or a 650 fell to Bold), and ids are set in the mono face as code is.
func TestChatPageUsesMikesFonts(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	vars := cssVars(t, css, ":root {")
	if !strings.HasPrefix(vars["font"], `"Univers Next W1G", "Univers Next", `) {
		t.Errorf("--font is %s, want Univers Next first", vars["font"])
	}
	if !strings.HasPrefix(vars["mono"], `"Berkeley Mono", `) {
		t.Errorf("--mono is %s, want Berkeley Mono first", vars["mono"])
	}
	for _, m := range regexp.MustCompile(`font-weight: (\d+)`).FindAllStringSubmatch(css, -1) {
		switch m[1] {
		case "300", "400", "500", "700":
		default:
			t.Errorf("font-weight %s: Univers Next has 300, 400, 500 and 700", m[1])
		}
	}
	for _, bundled := range []string{"@font-face", "url("} {
		if strings.Contains(css, bundled) {
			t.Errorf("chat.css has %s: the faces are the machine's, by name", bundled)
		}
	}
	if rule := cssBlock(css, ".item-id"); !strings.Contains(rule, "font-family: var(--mono)") {
		t.Errorf("an item's id is not in the mono face: %q", rule)
	}
	if !strings.Contains(script, `make("span", "item-id", "#" + item.id)`) {
		t.Error("an item's id is not marked .item-id")
	}
}

// A TODO notice in the chat is one quiet line (Mike, TODO #87): who did what
// to which item, and the item's text, cut at the edge; a click or Enter
// opens the whole notice, note and all, in place, and three notices or more
// in a row fold into one line that opens. They were wide grey cards holding
// whole notes, so a few of them pushed the talk off the screen.
func TestChatTodoNoticesAreOneLine(t *testing.T) {
	type summary struct {
		ID    int      `json:"id"`
		What  []string `json:"what"`
		Title string   `json:"title"`
		From  int      `json:"from"`
	}
	cases := []struct {
		text string
		want summary
	}{
		{"Marked TODO #82 in work: devspace-go chat (Circe F16): a retract line\nNoted on TODO #82: Finder: Circe\nWhere: store.go\nTODO #82 came from message #2083\nGave TODO #82 to Demeter: devspace-go chat (Circe F16): a retract line",
			summary{82, []string{"marked #82 in work", "noted", "gave it to Demeter"}, "devspace-go chat (Circe F16): a retract line", 2083}},
		{"Noted on TODO #73: 12-05 Circe: re-checked 4260505: OK.", summary{73, []string{"noted on #73"}, "12-05 Circe: re-checked 4260505: OK.", 0}},
		{"Added TODO #90: devspace-go chat (Zeus F1): notes told in full", summary{90, []string{"added #90"}, "devspace-go chat (Zeus F1): notes told in full", 0}},
		{"Took TODO #12 back from Athena: Sayumi review", summary{12, []string{"took #12 back from Athena"}, "Sayumi review", 0}},
		{"Changed TODO #4 to: a better title", summary{4, []string{"changed #4"}, "a better title", 0}},
		{"Cleared the note on TODO #5", summary{5, []string{"cleared the note on #5"}, "", 0}},
		{"Deleted TODO #3: old", summary{3, []string{"deleted #3"}, "old", 0}},
		// What TODO #90 and #92 added: a note that grew, one rewritten, and
		// the note told to the item's new owner (TODO #101).
		{"Noted on TODO #73 (added): 12-05 Circe: OK", summary{73, []string{"noted on #73"}, "12-05 Circe: OK", 0}},
		{"Rewrote the note on TODO #5 (1840 characters; todo lists it): Finder: Circe", summary{5, []string{"rewrote the note on #5"}, "Finder: Circe", 0}},
		{"The note on TODO #92: Finder: Demeter\nWhere: todo.go", summary{92, []string{"sent the note on #92"}, "Finder: Demeter", 0}},
	}
	texts := make([]string, len(cases))
	for i, c := range cases {
		texts[i] = c.text
	}
	var got []summary
	runChatJS(t, "// ---- Notices", "// ---- Messages", "", `
process.stdout.write(JSON.stringify(input.map(noticeOf)));
`, texts, &got)
	for i, c := range cases {
		if i >= len(got) || !reflect.DeepEqual(got[i], c.want) {
			t.Errorf("case %d: %+v, want %+v", i, got, c.want)
		}
	}

	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	for _, tc := range []struct{ name, selector, want string }{
		{"a notice is one line", ".note-head", "white-space: nowrap"},
		{"read from the left", ".note-head", "text-align: left"},
		{"its text cut at the edge", ".note-title", "text-overflow: ellipsis"},
		{"the whole opens below it", ".note-body", "white-space: pre-wrap"},
		{"and breaks long words", ".note-body", "overflow-wrap: anywhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	for _, want := range []string{
		`head.setAttribute("aria-expanded", "false");`,                                                              // a screen reader hears it opens
		`if (fold ? run.length > 1 : run.length >= 2 || (run.length === 1 && run[0].classList.contains("room"))) {`, // two in a row fold, a lone job event too (TODO #1203)
		`n.onclick = (e) => { if (e.target === n) head.click(); };`,                                                 // Enter on the line opens it
		`notes.some((n) => state.open.has("f" + n.dataset.id))`,                                                     // a fold stays open as it grows
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
}

// The strip under the header is a chip per agent (Mike, TODO #88): its colour,
// its name and its state in a word or two ("running bash 3m", "waiting",
// "idle 1h"), the busy first, then the waiting, then the idle, the agent with
// no name after the named ones. It was one long sentence cut off at the
// window's edge, so most agents were never seen, the nameless one first.
// Two rows at most; the rest are a scroll of the strip away, and a chip opens
// the Agents tab at its agent.
func TestChatActivityIsAChipPerAgent(t *testing.T) {
	input := map[string]any{
		"at": "2026-12-05T18:00:00Z",
		"agents": []map[string]string{
			{"name": "Zeus", "seen": "2026-12-05T17:59:00Z"},
			{"name": "Hermes", "seen": "2026-12-05T17:58:00Z"},
			{"name": "Iris", "seen": "2026-12-05T17:30:00Z"},
			{"name": "Apollo"},
			{"name": "Circe", "seen": "2026-12-05T17:00:00Z"},
		},
		"working": []map[string]string{
			{"agent": "Hermes", "tool": "bash", "started": "2026-12-05T17:57:00Z"},
			{"agent": "Zeus", "tool": "chat", "summary": "waiting for your message", "started": "2026-12-05T17:59:48Z"},
			{"agent": "", "tool": "bash", "started": "2026-12-05T17:59:50Z"},
			{"agent": "Iris", "tool": "edit", "started": "2026-12-05T17:59:30Z"},
		},
	}
	var got [][2]string
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify(chipsOf(input.agents, input.working, Date.parse(input.at)).map((c) => [c.name, c.label])));
`, input, &got)
	want := [][2]string{
		{"Hermes", "running bash 3m"},
		{"Iris", "running edit 30s"},
		{"Agent", "running bash 10s"},
		{"Zeus", "waiting"},
		{"Circe", "idle 1h"},
		{"Apollo", "no calls yet"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chips %v, want %v", got, want)
	}

	// Since TODO #1002 they are the Now column's Agents rows: two columns of
	// name and state, cut at the edge, and a row opens the Agents tab.
	css, page, script := chatAsset(t, "chat.css"), chatAsset(t, "index.html"), chatAsset(t, "chat.js")
	for _, tc := range []struct{ name, selector, want string }{
		{"the agents take columns", ".sec-body.agents", "grid-template-columns: repeat(auto-fill, minmax(128px, 1fr))"},
		{"an agent's words stay on its line", ".ag", "white-space: nowrap"},
		{"its state is cut at the edge", ".ag-what", "text-overflow: ellipsis"},
		{"the column scrolls on its own", ".now", "overflow-y: auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	if !strings.Contains(script, `onclick: () => showAgent(x.name)`) {
		t.Error("an agent's row does not open the Agents tab at its agent")
	}
	if strings.Contains(page, "activity-text") || strings.Contains(page, "agents-row") {
		t.Error("the page still holds the old strip")
	}
}

// A TODO item on the panel is its title, two lines at most, its state, owner
// and age (Mike, TODO #89); its note opens in place from the item, or from
// its Note button, which says whether it is open. Every item showed its whole
// text and note, paths and Where/What/Fix/Test, so three filled the panel and
// the twenty in work could not be scanned. The title is edited from the Edit
// button, or by a double click.
func TestChatTodoItemsAreCompact(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	for _, tc := range []struct{ name, selector, want string }{
		{"a title takes two lines at most", ".item-text", "line-clamp: 2"},
		{"in every engine", ".item-text", "-webkit-line-clamp: 2"},
		{"an open item shows it whole", ".item.open .item-text", "-webkit-line-clamp: none"},
		{"the panel is a little wider on a wide window", ":root {", "--side: clamp(340px, 24vw, 400px)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := cssBlock(css, tc.selector)
			if tc.selector == ":root {" {
				rule = css[strings.Index(css, ":root {"):]
				rule = rule[:strings.Index(rule, "}")]
			}
			if !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	for _, want := range []string{
		`note.hidden = !item.note || !on;`,
		`toggle.setAttribute("aria-expanded", String(on));`,
		`const flip = () => { show(!row.classList.contains("open"));`,
		// The title's own clicks and keys, not those of the field that edits
		// it inside: a space typed in the title was taken (TODO #104).
		`text.onclick = (e) => { if (e.target === text) flip(); };`,
		`text.ondblclick = (e) => { if (e.target === text) inlineEdit(text, item.text, false`,
		`note.ondblclick = (e) => { if (e.target === note) inlineEdit(note,`,
		// The title is a button too, so the keys unfold one with no note
		// (TODO #102).
		`text.setAttribute("role", "button");`,
		`text.setAttribute("aria-expanded", String(on));`,
		`if (e.target === text && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); flip(); }`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
}

// On a phone the composer's field says only "Message…": the picker beside
// it names who the message goes to, and "Message Zeus…" wrapped to a second
// line that the one-line field cut in half (TODO #103).
func TestChatComposerFitsAPhone(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	for _, want := range []string{
		`const phone = window.matchMedia("(max-width: 640px)");`,
		`phone.matches ? "Message…" : "Message " + target + "…"`,
		`phone.addEventListener("change", renderTo);`,
		// and the picker says the lead's name alone there
		`new Option(phone.matches ? lead : lead + " (lead)", "")`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	if rule := cssRule(cssMedia(t, css, "(max-width: 640px)"), ".to-pick"); !strings.Contains(rule, "max-width: 110px") {
		t.Errorf("the picker keeps its width on a phone: %q", rule)
	}
}

// A long train name or several trains pushed the waiting slots off the header's row (Mike #29124, TODO
// #961). In the Now column (TODO #1002) a lane, a train or the queue is a row of its own: its words are cut
// with an ellipsis, never wrapped or pushed out, and a train's tooltip starts with its whole line.
func TestTheNowColumnNeverPushesALaneOut(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	for _, tc := range []struct{ name, selector, want string }{
		{"a row's middle can shrink", ".lane", "grid-template-columns: 56px minmax(0, 1fr) auto"},
		{"who is cut, not wrapped", ".lane-who", "white-space: nowrap"},
		{"with an ellipsis", ".lane-who", "text-overflow: ellipsis"},
		{"the command line too", ".lane-sub", "text-overflow: ellipsis"},
		{"and the queue's", ".queue, .now-warn, .now-job", "text-overflow: ellipsis"},
		{"the one line over the chat never wraps", ".activity", "white-space: nowrap"},
		{"it is cut at the edge", ".strip-text", "text-overflow: ellipsis"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	if !strings.Contains(script, `title: [t.repo + ": " + n + " READY" + (t.train ? " · train " + t.train + " " + t.state : ""), ...(t.readies || [])].join`) {
		t.Error("a train row's tooltip doesn't start with its whole line")
	}
}
