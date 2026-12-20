package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The user pastes a screenshot on the page: it is uploaded, sent with the
// message, shown back on the page, and reaches the agent as an image, not as
// a path it cannot open.
func TestTheUserShowsTheAgentAnImage(t *testing.T) {
	srv, session := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	do := func(method, path, kind string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		if method == "POST" {
			r.Header.Set("Origin", "http://127.0.0.1:7676")
			r.Header.Set("X-Chat", "1")
			r.Header.Set("Content-Type", kind)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	data := testPNG(t, 3, 2)
	w := do("POST", "/chat/api/image", "image/png", data)
	var up struct {
		Image struct{ Name string } `json:"image"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &up); err != nil || up.Image.Name == "" {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/image", "text/plain", data); w.Code != http.StatusForbidden {
		t.Errorf("an upload without an image type: %d", w.Code)
	}
	if w := do("POST", "/chat/api/image", "image/png", []byte("hello")); w.Code != http.StatusBadRequest {
		t.Errorf("an upload that is no image: %d", w.Code)
	}
	if w := do("GET", "/chat/api/image/"+up.Image.Name, "", nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), data) ||
		w.Header().Get("Content-Type") != "image/png" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("serve: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	if w := do("GET", "/chat/api/image/../chat.jsonl", "", nil); w.Code == http.StatusOK {
		t.Error("the image route served something else")
	}
	body, _ := json.Marshal(map[string]any{"text": "this button is cut off", "images": []string{up.Image.Name}})
	if w := do("POST", "/chat/api/send", "application/json", body); w.Code != http.StatusOK {
		t.Fatalf("send: %d %s", w.Code, w.Body.String())
	}
	todo, _ := json.Marshal(map[string]any{"text": "fix it", "asTodo": true, "images": []string{up.Image.Name}})
	if w := do("POST", "/chat/api/send", "application/json", todo); w.Code != http.StatusBadRequest {
		t.Errorf("a TODO item took an image: %d", w.Code)
	}

	res := callTool(t, session, "list_roots", nil, nil)
	var shown *mcp.ImageContent
	for _, c := range res.Content {
		if img, ok := c.(*mcp.ImageContent); ok {
			shown = img
		}
	}
	if shown == nil || shown.MIMEType != "image/png" || !bytes.Equal(shown.Data, data) {
		t.Fatalf("the agent did not get the image: %+v", res.Content)
	}
	if text := resultText(res); !strings.Contains(text, "this button is cut off [1 image (3x2); chat {\"image\": 1} shows them]") {
		t.Errorf("the notice does not say an image came:\n%s", text)
	}
	if again := resultText(callTool(t, session, "list_roots", nil, nil)); !strings.Contains(again, "[+1 image(s)]") {
		t.Errorf("the reminder forgets the image:\n%s", again)
	}
	res = callTool(t, session, "chat", map[string]any{"image": 1, "ack": 1}, nil)
	images := 0
	for _, c := range res.Content {
		if _, ok := c.(*mcp.ImageContent); ok {
			images++
		}
	}
	if images != 1 || !strings.Contains(resultText(res), "Files: "+srv.chat.store.ImagePath(up.Image.Name)) {
		t.Errorf("chat image showed %d images:\n%s", images, resultText(res))
	}
	// A client that shows only the structured half gets the bytes too: the
	// file is in the server's state, which read and download refuse (TODO #868).
	var out struct {
		ImageData []struct {
			Name       string `json:"name"`
			MIMEType   string `json:"mimeType"`
			Bytes      int    `json:"bytes"`
			DataBase64 string `json:"dataBase64"`
		} `json:"imageData"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil || len(out.ImageData) != 1 {
		t.Fatalf("no imageData in the structured output: %s", raw)
	}
	got, err := base64.StdEncoding.DecodeString(out.ImageData[0].DataBase64)
	if err != nil || !bytes.Equal(got, data) || out.ImageData[0].MIMEType != "image/png" || out.ImageData[0].Bytes != len(data) {
		t.Errorf("imageData is not the image: %d bytes, %q, %v", len(got), out.ImageData[0].MIMEType, err)
	}
	if strings.Contains(resultText(res), out.ImageData[0].DataBase64) {
		t.Error("the bytes are in the text as well (results.go: one half each)")
	}
	if text := resultText(callTool(t, session, "chat", map[string]any{"image": 99}, nil)); !strings.Contains(text, "No message #99") {
		t.Errorf("chat image of a missing message: %s", text)
	}
}
