package tools

import (
	"strings"
	"testing"
)

func TestBatchReadSharesAnAggregateContentBudget(t *testing.T) {
	line := strings.Repeat("x", 80)
	content := strings.Repeat(line+"\n", 100)
	root := seedReadFiles(t, map[string]string{
		"first.txt":  content,
		"second.txt": content,
	})

	out := readIn(t, root, ReadInput{
		Paths:    []string{"first.txt", "second.txt"},
		MaxBytes: 1024,
	})

	if out.ContentBudget != 1024 {
		t.Fatalf("contentBudget = %d, want 1024", out.ContentBudget)
	}
	if out.ContentBytes > out.ContentBudget {
		t.Fatalf("read returned %d content bytes against a %d-byte budget", out.ContentBytes, out.ContentBudget)
	}
	if got := len(out.Files[0].Content) + len(out.Files[1].Content); got != out.ContentBytes {
		t.Fatalf("contentBytes = %d, but files contain %d bytes", out.ContentBytes, got)
	}
	if !out.BudgetExhausted {
		t.Fatal("budgetExhausted is false even though both files are partial")
	}
	for _, file := range out.Files {
		if !file.TruncatedByBytes || !file.IsTruncated {
			t.Errorf("%s does not report budget truncation: %+v", file.Path, file)
		}
		if file.NextLine <= 1 {
			t.Errorf("%s has unusable nextLine %d", file.Path, file.NextLine)
		}
		if len(file.Content) > file.ContentBudgetBytes {
			t.Errorf("%s returned %d bytes against its %d-byte share", file.Path, len(file.Content), file.ContentBudgetBytes)
		}
	}

	continued := readIn(t, root, ReadInput{
		Path:     out.Files[0].Path,
		Offset:   out.Files[0].NextLine,
		MaxBytes: 1024,
	})
	if continued.StartLine != out.Files[0].NextLine {
		t.Fatalf("continuation started at %d, want %d", continued.StartLine, out.Files[0].NextLine)
	}
}

func TestReadDoesNotReturnAPartialLineToMeetByteBudget(t *testing.T) {
	root := seedReadFiles(t, map[string]string{
		"long.txt": strings.Repeat("x", 2000) + "\nsecond\n",
	})

	out := readIn(t, root, ReadInput{Path: "long.txt", MaxBytes: 100})
	if out.ContentBytes != 0 || out.Files[0].Content != "" {
		t.Fatalf("read returned a misleading partial line: %q", out.Files[0].Content)
	}
	if !out.TruncatedByBytes || out.NextLine != 1 {
		t.Fatalf("long-line continuation metadata is unusable: %+v", out)
	}
	if !strings.Contains(out.Result, "no complete line fit") {
		t.Fatalf("long-line report does not explain the empty content: %s", out.Result)
	}

	full := readIn(t, root, ReadInput{Path: "long.txt", MaxBytes: 4096})
	if full.TotalLines != 2 || full.IsTruncated {
		t.Fatalf("raising maxBytes did not recover the full file: %+v", full)
	}
}

func TestReadCapsCallerSuppliedByteBudget(t *testing.T) {
	root := seedReadFiles(t, map[string]string{"small.txt": "small\n"})
	out := readIn(t, root, ReadInput{Path: "small.txt", MaxBytes: maxReadBudgetBytes * 10})
	if out.ContentBudget != maxReadBudgetBytes {
		t.Fatalf("contentBudget = %d, want cap %d", out.ContentBudget, maxReadBudgetBytes)
	}
}
