package workspace

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMsysDrivePath(t *testing.T) {
	tests := []struct {
		in, want string
		windows  bool
	}{
		{"/c/Users/x", "C:/Users/x", true},
		{"/d", "D:/", true},
		{"/d/", "D:/", true},
		{`\e\work`, "E:/work", true},
		{"/c/Users/x", "/c/Users/x", false},
		{"/cc/x", "/cc/x", true},
		{"/1/x", "/1/x", true},
		{`\\server\share`, `\\server\share`, true},
		{"c/x", "c/x", true},
		{"C:/x", "C:/x", true},
		{"/", "/", true},
	}
	for _, tt := range tests {
		if got := msysDrivePath(tt.in, tt.windows); got != tt.want {
			t.Errorf("msysDrivePath(%q, %v) = %q, want %q", tt.in, tt.windows, got, tt.want)
		}
	}
}

// A Git Bash path to a file inside the root resolves to that file; one outside is refused
// instead of being nested under the working directory.
func TestResolvePathAcceptsMsysDrivePaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive paths are Windows only")
	}
	root := t.TempDir()
	vol := filepath.VolumeName(root)
	msys := "/" + strings.ToLower(vol[:1]) + filepath.ToSlash(root[len(vol):]) + "/sub/file.txt"
	got, err := ResolvePath(msys, root, []string{root})
	if err != nil {
		t.Fatalf("ResolvePath(%q): %v", msys, err)
	}
	if want := filepath.Join(root, "sub", "file.txt"); !strings.EqualFold(got, want) {
		t.Fatalf("ResolvePath(%q) = %q, want %q", msys, got, want)
	}
	outside := "/" + strings.ToLower(vol[:1]) + "/Windows/win.ini"
	if got, err := ResolvePath(outside, root, []string{root}); err == nil {
		t.Fatalf("ResolvePath(%q) = %q, want an outside-root error", outside, got)
	}
}

func TestBackslashesSeparateOnEverySystem(t *testing.T) {
	tests := []struct {
		in, want string
		windows  bool
	}{
		{`..\..\x`, "../../x", false},
		{`src\a.go`, "src/a.go", false},
		{"plain/path", "plain/path", false},
		{`..\..\x`, `..\..\x`, true},
	}
	for _, tt := range tests {
		if got := backslashesSeparate(tt.in, tt.windows); got != tt.want {
			t.Errorf("backslashesSeparate(%q, %v) = %q, want %q", tt.in, tt.windows, got, tt.want)
		}
	}

	root := t.TempDir()
	if _, err := ResolvePath(`..\..\etc\passwd`, root, []string{root}); err == nil {
		t.Error("a climb written with backslashes was let out of the root")
	}
	got, err := ResolvePath(`sub\file.txt`, root, []string{root})
	if err != nil || filepath.ToSlash(got) != filepath.ToSlash(filepath.Join(root, "sub", "file.txt")) {
		t.Errorf("sub\\file.txt resolved to %q, %v", got, err)
	}
	if runtime.GOOS == "windows" && !strings.HasPrefix(got, root) {
		t.Errorf("%q is not under %q", got, root)
	}
}
