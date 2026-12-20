package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
)

// On the page, → TODO on a message files an item that names it, and the
// item's "from #N" shows that message however old it is (TODO #59).
func TestThePageLinksAnItemToItsMessage(t *testing.T) {
	srv, _ := chatServer(t)
	m, err := srv.chat.store.Post(chat.FromAgent, "F2: the margin collapses", "mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.routes(http.NewServeMux())
	body := fmt.Sprintf(`{"op":"add","text":"the margin collapses","from":%d}`, m.ID)
	r := httptest.NewRequest("POST", "/chat/api/todo", strings.NewReader(body))
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	for k, v := range map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "application/json"} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var answer struct {
		Todo chat.Item `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Todo.From != m.ID {
		t.Errorf("→ TODO from the page: %d %s", w.Code, w.Body.String())
	}
	script, _ := chatUI.ReadFile("chatui/chat.js")
	page, _ := chatUI.ReadFile("chatui/index.html")
	for _, want := range []string{
		`act("→ TODO", "Put it on the TODO list", () => confirmTodo(m.text, () => addTodoFromText(m.text, m.id)));`, // asks first (TODO #462)
		`"from #" + item.from`,
		`"/chat/api/history?limit=1&before=" + (id + 1)`,
		`$("msgDialog").showModal()`,
	} {
		if !strings.Contains(string(script), want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	if !strings.Contains(string(page), `<dialog id="msgDialog"`) {
		t.Error("the page has no dialog to show a message in")
	}
}
