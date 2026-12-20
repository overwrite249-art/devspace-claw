package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompressMiddleware(t *testing.T) {
	body := strings.Repeat(`{"jsonrpc":"2.0","result":{"dataBase64":"QUJD"}}`, 200)
	handler := compressMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/empty":
			w.WriteHeader(http.StatusAccepted)
		case "/encoded":
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, "raw")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "999")
			_, _ = io.WriteString(w, body)
		}
	}))

	tests := []struct {
		name     string
		path     string
		accept   string
		wantGzip bool
		want     string
	}{
		{name: "client asks for gzip", path: "/mcp", accept: "gzip, deflate", wantGzip: true, want: body},
		{name: "client does not ask", path: "/mcp", accept: "", wantGzip: false, want: body},
		{name: "client refuses gzip", path: "/mcp", accept: "gzip;q=0, identity", wantGzip: false, want: body},
		{name: "other encodings only", path: "/mcp", accept: "br", wantGzip: false, want: body},
		{name: "already encoded", path: "/encoded", accept: "gzip", wantGzip: false, want: "raw"},
		{name: "202 without a body", path: "/empty", accept: "gzip", wantGzip: true, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, nil)
			if tt.accept != "" {
				req.Header.Set("Accept-Encoding", tt.accept)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			gotGzip := rec.Header().Get("Content-Encoding") == "gzip"
			if tt.path == "/empty" {
				gotGzip = tt.wantGzip // a bodiless status is never encoded; checked below
				if rec.Header().Get("Content-Encoding") != "" || rec.Body.Len() != 0 {
					t.Fatalf("a 202 must stay bodiless and unencoded, got %q %d bytes", rec.Header().Get("Content-Encoding"), rec.Body.Len())
				}
			}
			if gotGzip != tt.wantGzip {
				t.Fatalf("gzip = %v, want %v", gotGzip, tt.wantGzip)
			}
			got := rec.Body.String()
			if rec.Header().Get("Content-Encoding") == "gzip" {
				if rec.Header().Get("Content-Length") != "" {
					t.Fatal("a compressed response must not keep the uncompressed Content-Length")
				}
				zr, err := gzip.NewReader(rec.Body)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(zr)
				if err != nil {
					t.Fatal(err)
				}
				got = string(raw)
				if rec.Body.Len() >= len(body) {
					t.Fatalf("compressed %d bytes into %d", len(body), rec.Body.Len())
				}
			}
			if got != tt.want {
				t.Fatalf("body mismatch: got %d bytes, want %d", len(got), len(tt.want))
			}
		})
	}
}
