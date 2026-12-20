package server

import (
	"strings"
	"testing"
)

// On a phone the header is the brand, a ⋯ menu and the TODO button (TODO
// #1002): theme, notifications, sign out, clear and Stop for today move into
// the menu, the same buttons, so each keeps its handler; Esc or a tap beside
// it closes it and gives the focus back; wider, they are in the header again
// and Stop sits apart after the divider in the danger colour.
func TestThePhoneHeaderIsAMenu(t *testing.T) {
	css, page, script := chatAsset(t, "chat.css"), chatAsset(t, "index.html"), chatAsset(t, "chat.js")
	for _, want := range []string{
		`id="more" class="icon more-toggle" type="button" aria-label="More"`,
		`aria-controls="moreMenu" aria-expanded="false"`,
		`<div id="moreMenu" class="more-menu" hidden><button id="agentsOpen" type="button"`, // agent admin (TODO #1203)
		`<span class="divider" aria-hidden="true"></span>`,
		`id="dayStop" class="ghost danger day-stop"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	if strings.Index(page, `id="clear"`) > strings.Index(page, `id="dayStop"`) || strings.Index(page, `class="divider"`) > strings.Index(page, `id="dayStop"`) {
		t.Error("Stop for today is not after the divider, apart from the other buttons")
	}
	for _, want := range []string{
		`const menuButtons = ["theme", "notify", "signout", "clear", "dayStop"];`,
		`if (phone.matches) for (const id of menuButtons) menu.append($(id));`,
		`phone.addEventListener("change", placeMenu);`,
		`if (e.key === "Escape") { e.stopPropagation(); setMenu(false); $("more").focus(); }`,
		`if (b && b.id !== "clear") setMenu(false);`, // Clear's first press asks "Sure?"
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	// On every width since it holds the agents' admin (TODO #1203, d5).
	if rule := cssRule(css, ".more-toggle"); !strings.Contains(rule, "display: inline-grid") {
		t.Errorf("the ⋯ button is not shown on a wide window: %q", rule)
	}
	if rule := cssRule(cssMedia(t, css, "(max-width: 640px)"), ".more-toggle"); !strings.Contains(rule, "display: inline-grid") {
		t.Errorf("the ⋯ button is not shown on a phone: %q", rule)
	}
	if rule := cssBlock(css, ".more-menu > button"); !strings.Contains(rule, "min-height: 40px") {
		t.Errorf("a menu row is not a finger's height: %q", rule)
	}
}
