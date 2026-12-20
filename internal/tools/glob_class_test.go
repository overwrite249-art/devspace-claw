package tools

import "testing"

// TestGlobClassNeverMatchesASlash: a negated class compiled to "[^x]", which
// matches "/", so a pattern stepped into subfolders; shell and gitignore
// globs never let a class match the separator (TODO #84).
func TestGlobClassNeverMatchesASlash(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"a[!b]c", "a/c", false},
		{"a[!b]c", "axc", true},
		{"a[^b]c", "a/c", false},
		{"src[!_]*.go", "src/main.go", false},
		{"src[!_]*.go", "srcmain.go", true},
		{"[!.]*", "x", true},
		{"a[/]b", "a/b", false},
		{"a[/x]b", "axb", true},
		{"a[.-0]b", "a/b", false},
		{"a[.-0]b", "a.b", true},
		{"a[.-0]b", "a0b", true},
		{"a[]x]b", "a]b", true},
		{"a[a-]b", "a-b", true},
	}
	for _, c := range cases {
		if got := MatchGlob(c.pattern, c.path); got != c.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}
