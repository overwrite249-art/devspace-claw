package server

import (
	"bufio"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// A phone that types http:// in front of the LAN chat's address reached a
// TLS listener and got Go's bare "Client sent an HTTP request to an HTTPS
// server" (Mike via Zeus #35142, TODO #1073). The listener now looks at a
// connection's first byte before TLS does: a TLS handshake goes on as before;
// a plain HTTP request is answered with a redirect to the same address over
// https and closed, its page never served over plain HTTP; anything else is
// closed. The look happens in the connection's own goroutine (the TLS
// handshake's first read), so one slow client never holds Accept, and under
// the deadlines the server sets for the handshake.

// lanSniffListener wraps the LAN listener's raw connections before TLS.
type lanSniffListener struct{ net.Listener }

func (l lanSniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &lanSniffConn{Conn: c, br: bufio.NewReader(c)}, nil
}

// errLANPlainHTTP ends the TLS handshake of a connection that spoke plain
// HTTP (answered with the redirect) or neither.
var errLANPlainHTTP = errors.New("not a TLS handshake")

// tlsHandshakeRecord is a TLS record's first byte for a handshake.
const tlsHandshakeRecord = 0x16

// lanSniffConn reads through br, so the peeked byte stays for TLS.
type lanSniffConn struct {
	net.Conn
	br      *bufio.Reader
	decided bool
}

// Read is called by the TLS handshake (one goroutine): the first call decides.
func (c *lanSniffConn) Read(p []byte) (int, error) {
	if !c.decided {
		c.decided = true
		first, err := c.br.Peek(1)
		if err != nil {
			return 0, err
		}
		if first[0] != tlsHandshakeRecord {
			if first[0] >= 'A' && first[0] <= 'Z' { // GET, HEAD, POST...
				c.redirectToHTTPS()
			}
			return 0, errLANPlainHTTP
		}
	}
	return c.br.Read(p)
}

// redirectToHTTPS reads the plain request (bounded like the server's
// headers) and answers 308 to https at the address the connection arrived on:
// the local address, never the request's Host (no redirect elsewhere).
func (c *lanSniffConn) redirectToHTTPS() {
	target := lanHTTPSTarget(c.LocalAddr(), "")
	if req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(c.br, lanMaxHeader))); err == nil {
		target = lanHTTPSTarget(c.LocalAddr(), req.URL.EscapedPath()+query(req.URL.RawQuery))
	}
	page := fmt.Sprintf("<!doctype html><meta charset=utf-8><title>HTTPS</title><p>The chat is served over HTTPS: <a href=\"%s\">%s</a></p>\n",
		html.EscapeString(target), html.EscapeString(target))
	_, _ = fmt.Fprintf(c.Conn, "HTTP/1.1 308 Permanent Redirect\r\nLocation: %s\r\nContent-Type: text/html; charset=utf-8\r\n"+
		"Content-Length: %d\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n%s", target, len(page), page)
}

func query(raw string) string {
	if raw == "" {
		return ""
	}
	return "?" + raw
}

// lanHTTPSTarget is https://<local address><path>; a path that is not a plain
// absolute one ("//host", "", "*", an absolute URL's) becomes the chat's.
func lanHTTPSTarget(local net.Addr, pathAndQuery string) string {
	host := "localhost"
	if local != nil {
		if ap, err := netip.ParseAddrPort(local.String()); err == nil {
			host = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()).String()
		}
	}
	if !strings.HasPrefix(pathAndQuery, "/") || strings.HasPrefix(pathAndQuery, "//") ||
		strings.ContainsAny(pathAndQuery, "\r\n") {
		pathAndQuery = chatPath
	}
	return "https://" + host + pathAndQuery
}
