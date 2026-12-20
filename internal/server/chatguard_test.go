package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every route of the chat page, by method, refuses a request that is not this
// machine's own page: from another machine, through a proxy or the tunnel,
// under a foreign name; and each write without the page's Origin (none,
// another site's, https at this machine), without X-Chat, or as a form. Each
// answers 403 and changes nothing. The routes come from chatRoutes, the list
// the handler serves, so a new route cannot miss this table (TODO #350).
func TestEveryChatRouteRefusesWhatIsNotThisMachinesPage(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	picture := testPNG(t, 2, 2)
	img, err := srv.chat.store.SaveImage(picture)
	if err != nil {
		t.Fatal(err)
	}
	postUser(t, srv, "before")
	imageDir := filepath.Dir(srv.chat.store.ImagePath(img.Name))
	// A folder the good request may add as a root.
	spare := t.TempDir()
	state := func() string {
		files, _ := os.ReadDir(imageDir)
		roots := ""
		for _, root := range srv.describeRootsNow() {
			roots += root.Path + ";"
		}
		agents := ""
		for _, a := range srv.chat.store.Agents() {
			agents += a.Name + ";"
		}
		return strings.Join([]string{
			strconv.FormatInt(srv.chat.store.LastID(""), 10), strconv.Itoa(len(srv.chat.store.Todos())),
			strconv.Itoa(len(files)), roots, agents, strconv.FormatInt(srv.chat.store.Marks().Read, 10),
		}, "|")
	}
	before := state()

	type refusal struct {
		name   string
		change func(r *http.Request)
	}
	everyRequest := []refusal{
		{"another machine", func(r *http.Request) { r.RemoteAddr = "192.168.1.20:50000" }},
		{"through the tunnel", func(r *http.Request) { r.Header.Set("Cf-Ray", "8f3c2a-AMS") }},
		{"through a proxy", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.5") }},
		{"a foreign name", func(r *http.Request) { r.Host = "evil.example:7676" }},
		{"the public name", func(r *http.Request) { r.Host = "mcp.example.com" }},
	}
	writes := []refusal{
		{"no Origin", func(r *http.Request) { r.Header.Del("Origin") }},
		{"another site", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }},
		{"https at this machine", func(r *http.Request) { r.Header.Set("Origin", "https://127.0.0.1:7676") }},
		{"no X-Chat", func(r *http.Request) { r.Header.Del("X-Chat") }},
		{"a form", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
	}

	for _, route := range chatRoutes {
		method, path, _ := strings.Cut(route, " ")
		url := chatPath + path
		if strings.HasSuffix(path, "/") {
			url += img.Name
		}
		body, kind := []byte(`{"text":"x","op":"add","add":`+strconv.Quote(spare)+`,"name":"A","upTo":9,"id":1}`), "application/json"
		if path == "/api/image" {
			body, kind = picture, "image/png"
		}
		request := func() *http.Request {
			r := httptest.NewRequest(method, url, bytes.NewReader(body))
			r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
			if method == http.MethodPost {
				r.Header.Set("Origin", "http://127.0.0.1:7676")
				r.Header.Set("X-Chat", "1")
				r.Header.Set("Content-Type", kind)
			}
			return r
		}
		cases := slices.Clone(everyRequest)
		if method == http.MethodPost {
			cases = append(cases, writes...)
			if path == "/api/image" {
				cases = append(cases, refusal{"not an image", func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }})
			}
		}
		for _, c := range cases {
			r := request()
			c.change(r)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s, %s: %d, want 403", route, c.name, w.Code)
			}
			if now := state(); now != before {
				t.Fatalf("%s, %s changed the chat: %s, was %s", route, c.name, now, before)
			}
		}
		// The same request from the page itself is not refused, so the 403s above
		// are the guards' and not the route's own.
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request())
		if w.Code == http.StatusForbidden {
			t.Errorf("%s from the page itself: 403 %s", route, w.Body.String())
		}
		before = state()
	}
}

// The handler serves the listed routes only: another path is not found and
// another method is told which to use.
func TestOnlyTheListedChatRoutesAreServed(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	for _, c := range []struct {
		method, path string
		want         int
		allow        string
	}{
		{http.MethodGet, "/chat/api/nothing", http.StatusNotFound, ""},
		{http.MethodPut, "/chat/api/send", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/chat/api/poll", http.StatusMethodNotAllowed, "GET"},
		{http.MethodDelete, "/chat/api/roots", http.StatusMethodNotAllowed, "GET, POST"},
		{http.MethodGet, "/chat/api/image/", http.StatusNotFound, ""},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != c.want || w.Header().Get("Allow") != c.allow {
			t.Errorf("%s %s: %d, Allow %q; want %d, %q", c.method, c.path, w.Code, w.Header().Get("Allow"), c.want, c.allow)
		}
	}
}
