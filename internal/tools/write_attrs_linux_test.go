//go:build linux

package tools

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// TestWriteNewFileHonoursTheUmask: a new file gets the mode the process would
// give any file it creates, not a fixed 0644.
func TestWriteNewFileHonoursTheUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })

	root := t.TempDir()
	runWrite(t, root, WriteInput{Path: "private.txt", Content: "secret\n"})

	info, err := os.Stat(filepath.Join(root, "private.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("new file mode = %o, want 600 under umask 077", got)
	}
}

// TestEditKeepsGroupAndACL: an edit replaces the file through a rename, so it
// must carry the group and the POSIX ACL over to the new inode.
func TestEditKeepsGroupAndACL(t *testing.T) {
	root, path := writeFixture(t, "shared.txt", "one\n")

	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	wantGid := -1
	for _, gid := range groups {
		if gid != os.Getgid() && os.Chown(path, -1, gid) == nil {
			wantGid = gid
			break
		}
	}
	setfacl, lookErr := exec.LookPath("setfacl")
	if lookErr == nil {
		if out, err := exec.Command(setfacl, "-m", "u:"+strconv.Itoa(os.Getuid())+":rw", path).CombinedOutput(); err != nil {
			t.Logf("setfacl failed, ACL not checked: %v %s", err, out)
			lookErr = err
		}
	}
	if wantGid < 0 && lookErr != nil {
		t.Skip("no supplementary group and no setfacl here")
	}
	wantACL := readXattr(t, path, aclAccessXattr)

	runEdit(t, root, EditInput{Path: "shared.txt", Edits: []EditBlock{{OldText: "one", NewText: "two"}}})

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if wantGid >= 0 {
		if got := int(info.Sys().(*syscall.Stat_t).Gid); got != wantGid {
			t.Errorf("group = %d, want %d", got, wantGid)
		}
	}
	if lookErr == nil {
		if got := readXattr(t, path, aclAccessXattr); !bytes.Equal(got, wantACL) || len(got) == 0 {
			t.Errorf("ACL = %x, want %x", got, wantACL)
		}
	}
}

func readXattr(t *testing.T, path, name string) []byte {
	t.Helper()
	buf := make([]byte, 4096)
	n, err := syscall.Getxattr(path, name, buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}
