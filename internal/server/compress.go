package server

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// gzipWriters reuses compressors: one per response would allocate ~800 KB each.
var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return w
}}

// compressMiddleware gzips responses for clients that send Accept-Encoding:
// gzip. The machine running this server may have a slow uplink, and tool
// results (base64 file chunks above all) cross it in full, so this matters more
// than CPU. Clients that do not ask get the response unchanged.
func compressMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Accept-Encoding")
		gz := &gzipResponse{ResponseWriter: w}
		defer gz.finish()
		next.ServeHTTP(gz, r)
	})
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip, honouring
// an explicit q=0 refusal.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(fields[0]), "gzip") {
			continue
		}
		for _, param := range fields[1:] {
			p := strings.ReplaceAll(strings.TrimSpace(param), " ", "")
			if p == "q=0" || p == "q=0.0" || p == "q=0.00" || p == "q=0.000" {
				return false
			}
		}
		return true
	}
	return false
}

// gzipResponse compresses the body. The status line is held back until the
// first byte of body (or a flush), so a response without a body, or one the
// handler already encoded, goes out exactly as the handler wrote it.
type gzipResponse struct {
	http.ResponseWriter
	gz     *gzip.Writer
	status int
	sent   bool
}

func (g *gzipResponse) WriteHeader(code int) {
	if g.sent || g.status != 0 {
		return
	}
	if code < 200 { // informational: pass through, the real status follows
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.status = code
}

// start sends the held status, compressing from here on when withBody is set
// and the response is not already encoded.
func (g *gzipResponse) start(withBody bool) {
	if g.sent {
		return
	}
	g.sent = true
	if g.status == 0 {
		g.status = http.StatusOK
	}
	h := g.Header()
	if withBody && h.Get("Content-Encoding") == "" && g.status != http.StatusNoContent && g.status != http.StatusNotModified {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		gz := gzipWriters.Get().(*gzip.Writer)
		gz.Reset(g.ResponseWriter)
		g.gz = gz
	}
	g.ResponseWriter.WriteHeader(g.status)
}

func (g *gzipResponse) Write(p []byte) (int, error) {
	if len(p) == 0 && !g.sent {
		return 0, nil
	}
	g.start(true)
	if g.gz == nil {
		return g.ResponseWriter.Write(p)
	}
	return g.gz.Write(p)
}

// Flush keeps streamed responses (server-sent events) moving.
func (g *gzipResponse) Flush() {
	g.start(true)
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (g *gzipResponse) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponse) finish() {
	if !g.sent {
		if g.status != 0 {
			g.start(false)
		}
		return
	}
	if g.gz == nil {
		return
	}
	_ = g.gz.Close()
	g.gz.Reset(nil)
	gzipWriters.Put(g.gz)
	g.gz = nil
}
