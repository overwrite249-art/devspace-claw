package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSplit(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		limit int
		want  []string
	}{
		{"empty", "  ", 10, nil},
		{"short", "hello", 10, []string{"hello"}},
		{"at a line", "aaaa bbbb\ncccc", 10, []string{"aaaa bbbb", "cccc"}},
		{"at a space", "aaaaaa bbbbbb", 10, []string{"aaaaaa", "bbbbbb"}},
		{"hard", "abcdefghijkl", 5, []string{"abcde", "fghij", "kl"}},
		{"runes", "ééééé", 5, []string{"éé", "éé", "é"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Split(tt.text, tt.limit)
			if strings.Join(got, "|") != strings.Join(tt.want, "|") || len(got) != len(tt.want) {
				t.Fatalf("Split(%q, %d) = %q, want %q", tt.text, tt.limit, got, tt.want)
			}
			for _, p := range got {
				if len(p) > tt.limit {
					t.Errorf("part %q is over %d bytes", p, tt.limit)
				}
			}
		})
	}
}

func TestClientCalls(t *testing.T) {
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/botTOKEN/") {
			t.Errorf("path %s does not carry the token", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch strings.TrimPrefix(r.URL.Path, "/botTOKEN/") {
		case "getUpdates":
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":7,"message":{"message_id":1,"from":{"id":42},"chat":{"id":42,"type":"private"},"text":"hi"}}]}`))
		case "sendMessage":
			sent = append(sent, body)
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		}
	}))
	defer srv.Close()
	c := New("TOKEN", srv.URL)
	ctx := context.Background()

	ups, err := c.Updates(ctx, 0, time.Second)
	if err != nil || len(ups) != 1 || ups[0].Message.Text != "hi" || ups[0].Message.From.ID != 42 {
		t.Fatalf("Updates = %+v, %v", ups, err)
	}
	if err := c.Send(ctx, 42, strings.Repeat("x", MaxText+10)); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || sent[0]["chat_id"].(float64) != 42 {
		t.Fatalf("a long text went as %d messages: %v", len(sent), sent)
	}
	_, err = c.Me(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 401 {
		t.Fatalf("Me error = %v, want an APIError 401", err)
	}
	if strings.Contains(err.Error(), "TOKEN") {
		t.Errorf("the error shows the token: %v", err)
	}
}

func TestReactSendsOneEmojiOrClears(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/setMessageReaction") {
			t.Errorf("called %s", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer srv.Close()
	c := New("TOKEN", srv.URL)
	if err := c.React(context.Background(), 42, 7, "👀"); err != nil {
		t.Fatal(err)
	}
	if err := c.React(context.Background(), 42, 7, ""); err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(bodies[0]["reaction"])
	second, _ := json.Marshal(bodies[1]["reaction"])
	if string(first) != `[{"emoji":"👀","type":"emoji"}]` || string(second) != "[]" || bodies[0]["message_id"] != float64(7) {
		t.Fatalf("bodies = %v", bodies)
	}
}
