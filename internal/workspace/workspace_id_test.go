package workspace

import (
	"testing"
)

// TestWorkspaceIDSurvivesARestart covers a client that saved its workspaceId
// before the server restarted: it should land on the same project, silently,
// even when another project was used more recently.
func TestWorkspaceIDSurvivesARestart(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()

	before := newTestRegistry(first, second)
	a, err := before.OpenWorkspace(second)
	if err != nil {
		t.Fatal(err)
	}

	after := newTestRegistry(first, second) // a fresh process knows no ids
	if _, err := after.OpenWorkspace(first); err != nil {
		t.Fatal(err)
	}
	ws, err := after.GetWorkspace(a.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Root != a.Workspace.Root || ws.ID != a.Workspace.ID {
		t.Fatalf("got %s (%s), want %s (%s)", ws.Root, ws.ID, a.Workspace.Root, a.Workspace.ID)
	}
	if ws.Notice != "" {
		t.Fatalf("reopening the same root needs no notice, got: %s", ws.Notice)
	}
}

func TestWorkspaceIDIsStablePerRoot(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	tests := []struct {
		name string
		a, b string
		same bool
	}{
		{name: "same root", a: first, b: first, same: true},
		{name: "trailing separator", a: first, b: first + "/", same: true},
		{name: "different roots", a: first, b: second, same: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := workspaceID(tt.a) == workspaceID(tt.b); got != tt.same {
				t.Fatalf("workspaceID(%q) == workspaceID(%q) is %v, want %v", tt.a, tt.b, got, tt.same)
			}
		})
	}
}
