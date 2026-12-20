// Package redact masks secrets in a command line before it is shown: the
// room's slot lines, job notices, the chat page's machine payload (Iris
// #31881/#31887, TODO #1003, #1011). Name-based, as CI log masking is: a
// value is hidden by what it is called, never guessed from how random it
// looks (a commit hash or a path would be masked as well).
package redact

import (
	"regexp"
	"strings"
	"sync/atomic"
)

// Mask replaces a hidden value.
const Mask = "***"

// secretWords are the name segments (split on _ . - and lowercased) that
// make a name a secret's; a segment ending in one of secretEndings is one
// too (DBPASSWORD, AUTHTOKEN). "auth" counts whole only: --author is not.
var (
	secretWords = map[string]bool{
		"token": true, "secret": true, "password": true, "passwd": true, "pwd": true, "pass": true,
		"key": true, "apikey": true, "accesskey": true, "privatekey": true, "secretkey": true,
		"auth": true, "authorization": true, "credential": true, "credentials": true, "cookie": true,
		"passphrase": true, "pat": true,
	}
	secretEndings = []string{"token", "secret", "password", "passwd"}
)

// Secret reports whether name (a variable, flag, header or JSON key) holds a
// secret.
func Secret(name string) bool {
	name = strings.TrimLeft(strings.ToLower(name), "-$")
	name = strings.TrimPrefix(name, "env:")
	for _, seg := range strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' || r == '-' }) {
		if secretWords[seg] {
			return true
		}
		for _, end := range secretEndings {
			if strings.HasSuffix(seg, end) {
				return true
			}
		}
	}
	return false
}

// value is a shell word: quoted, or up to the next blank, quote or
// separator; never one that starts like a flag or a redirection.
const value = `(?:"[^"]*"|'[^']*'|[^\s;&|"'<>\-][^\s;&|"'<>]*)`

// A rule finds candidates: group name is the name checked with Secret (0:
// always a secret), group val the part replaced by Mask.
type rule struct {
	re        *regexp.Regexp
	name, val int
	// ok, when set, must accept the value too.
	ok func(value string) bool
}

// tokenLike is a value that looks like a credential, not a word of prose:
// 16 characters or more, one with a digit, or capitals past its first
// letter, as base64 has (Leto #1011 n2).
func tokenLike(v string) bool {
	return len(v) >= 16 || strings.ContainsAny(v, "0123456789") || (len(v) > 1 && strings.ToLower(v[1:]) != v[1:])
}

var rules = []rule{
	// scheme://userinfo@host: the whole userinfo, a token as the user too
	// (Iris #1012 m1)
	{regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://([^\s/@'"]+)@`), 0, 1, nil},
	// well-known token shapes wherever they stand (fixed prefixes, as
	// GitHub's push protection: Iris #1012 m2)
	{regexp.MustCompile(`\b((?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{22,}|glpat-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9_-]{20,}|sk_(?:live|test)_[A-Za-z0-9]{16,}|xox[abposr]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`), 0, 1, nil},
	// curl/wget -u user:pass, --user user:pass, --user=user:pass
	{regexp.MustCompile(`(?:^|\s)(?:-u|--user)(?:=|\s+)['"]?[^\s:'"]+:([^\s'"]+)`), 0, 1, nil},
	// Authorization: Bearer x (or Basic, token, or the value alone)
	{regexp.MustCompile(`(?i)\bauthorization\s*[:=]\s*((?:(?:bearer|basic|token)\s+)?[^\s'"]+)`), 0, 1, nil},
	// a bare Bearer x / Basic x
	{regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9._~+/=-]{8,})`), 0, 1, tokenLike},
	// openssl -passin/-passout pass:x
	{regexp.MustCompile(`(?:^|\s)-pass(?:in|out)?\s+pass:([^\s'"]+)`), 0, 1, nil},
	// a header named like a secret: X-Api-Key: v
	{regexp.MustCompile(`(?:^|[\s'"])([A-Za-z][A-Za-z0-9-]*)\s*:\s+([^\s'"]+)`), 1, 2, nil},
	// JSON "password": "v" (also with the shell's \" escapes)
	{regexp.MustCompile(`\\?"([A-Za-z0-9_.-]+)\\?"\s*:\s*\\?"([^"\\]*)\\?"`), 1, 2, nil},
	// os.environ['API_TOKEN'] = 'x', a map's ["key"] = "x"
	{regexp.MustCompile(`\[\s*['"]([A-Za-z0-9_.-]+)['"]\s*\]\s*=\s*(` + value + `)`), 1, 2, nil},
	// --password=x, --token x, -password x: a flag of its own (start or blank before)
	{regexp.MustCompile(`(?:^|\s)(--?[A-Za-z][A-Za-z0-9_.-]*)(?:=|\s+)(` + value + `)`), 1, 2, nil},
	// NAME=x, export NAME=x, set NAME=x, $env:NAME="x", NAME:=x
	{regexp.MustCompile(`(?:^|[\s;&|('"])((?:\$env:)?[A-Za-z_][A-Za-z0-9_.-]*)\s*:?=\s*(` + value + `)`), 1, 2, nil},
	// aws configure set aws_secret_access_key x, git config user.password x
	{regexp.MustCompile(`(?i)\b(?:configure\s+set|config(?:\s+--\w+)*)\s+([A-Za-z0-9_.-]+)\s+(` + value + `)`), 1, 2, nil},
}

// minValue is the shortest secret value masked wherever it appears: a
// shorter one would mask ordinary words.
const minValue = 8

// known masks the server's own secret values (SetValues).
var known atomic.Pointer[strings.Replacer]

// SetValues registers the server's own secrets (its token, the tunnel's,
// the TOTP secret): each is masked wherever it appears, whatever it is called
// (Iris #1012 m3, as Actions' registered secrets). Values under 8 characters
// are left out. A later call replaces the set.
func SetValues(values ...string) {
	var pairs []string
	seen := map[string]bool{}
	for _, v := range values {
		if v = strings.TrimSpace(v); len(v) >= minValue && !seen[v] {
			seen[v] = true
			pairs = append(pairs, v, Mask)
		}
	}
	if len(pairs) == 0 {
		known.Store(nil)
		return
	}
	known.Store(strings.NewReplacer(pairs...))
}

// Known is text with the server's own secret values (SetValues) masked, and
// nothing else changed: for prose such as chat messages, where the command
// rules would mask ordinary words (Iris n1 on #1003, TODO #1017).
func Known(text string) string {
	if r := known.Load(); r != nil {
		return r.Replace(text)
	}
	return text
}

// Command is command with every secret it names replaced by Mask. Call it
// before any clip, so a cut never leaves half a secret behind. Not caught: a
// quoted value with an escaped quote inside ends at that quote (the rest
// shows), and positional secrets no rule names (Iris #1012 n1).
func Command(command string) string {
	if r := known.Load(); r != nil {
		command = r.Replace(command)
	}
	for _, r := range rules {
		command = r.apply(command)
	}
	return command
}

func (r rule) apply(s string) string {
	matches := r.re.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		if r.name > 0 && (m[2*r.name] < 0 || !Secret(s[m[2*r.name]:m[2*r.name+1]])) {
			continue
		}
		from, to := m[2*r.val], m[2*r.val+1]
		if from < 0 || from < last || (r.ok != nil && !r.ok(s[from:to])) {
			continue
		}
		b.WriteString(s[last:from])
		b.WriteString(Mask)
		last = to
	}
	b.WriteString(s[last:])
	return b.String()
}
