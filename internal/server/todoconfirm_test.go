package server

import (
	"strings"
	"testing"
)

// A message's "→ TODO", the TODO tab's Add, the composer's pin button and
// Ctrl+Enter ask first: a dialog shows the text's first line and offers Add (the default, so
// Enter adds) and Cancel; Esc closes it and adds nothing (Mike #9130, TODO
// #462).
func TestAMessageBecomesAnItemOnlyOnceConfirmed(t *testing.T) {
	page, script := chatAsset(t, "index.html"), chatAsset(t, "chat.js")
	for _, want := range []string{
		`<dialog id="todoConfirm"`,
		`<form method="dialog">`,
		`<button type="submit" value="add" class="primary small" autofocus>Add</button>`,
		`<button type="submit" value="cancel">Cancel</button>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	for _, want := range []string{
		`act("→ TODO", "Put it on the TODO list", () => confirmTodo(m.text, () => addTodoFromText(m.text, m.id)));`,
		`confirmTodo(v, async () => { if (await todoOp({ op: "add", text: v })) $("todoInput").value = ""; });`,
		`const sendAsTodo = () => (input.value.trim() ? confirmTodo(input.value, () => send(true)) : send(true));`,
		`$("sendTodo").onclick = sendAsTodo;`,
		`if (e.ctrlKey || e.metaKey) { e.preventDefault(); sendAsTodo(); }`,
		`if (e.repeat) e.preventDefault();`,
		`d.onclose = () => { if (d.returnValue === "add") add(); };`,
		`d.returnValue = "";`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	if strings.Contains(script, `act("→ TODO", "Put it on the TODO list", () => addTodoFromText(`) || strings.Contains(script, `$("sendTodo").onclick = () => send(true);`) || strings.Contains(script, `e.preventDefault(); send(true); }`) {
		t.Error("a button still adds at once")
	}
}
