package server

import (
	"reflect"
	"testing"
)

// The room's events fold under one line (TODO #1002) that names the latest
// in a few words: slots started and freed (a failed run says how), READYs,
// joins; anything else by its first words.
func TestARoomEventInAFewWords(t *testing.T) {
	input := []string{
		"[room] Leto heavy slot #28 for #988 beside the running heavy run, with 8 jobs after waiting 9s: job_25 started in `kiri-wt/leto-uia-e2e`: `make`",
		"Leto's heavy slot #28 is free: job_25 exited 0 after 42.5s",
		"Apollo's light slot #11 is free: job_11 killed after 2m19s",
		"Boreas's light slot #20 is free: job_21 exited 1 after 1m16s",
		"Gaia's heavy slot #5 for #992 is next: it has waited 4m for the machine to empty",
		"READY R180 review/leto-uia-e2e b3ddf94 (TODO #988, Leto) for kiri's train, 8 queued.",
		"Nike joined the chat.",
		"Zeus is back.",
		"New slot runs are held for the night: 0 running go on.",
	}
	var got []string
	runChatJS(t, "// ---- Notices", "// ---- Messages", "", `
process.stdout.write(JSON.stringify(input.map(eventShort)));
`, input, &got)
	want := []string{
		"Leto heavy #28 started",
		"Leto heavy #28 free",
		"Apollo light #11 free (killed)",
		"Boreas light #20 free (exited 1)",
		"Gaia heavy #5 is next",
		"READY R180 Leto",
		"Nike joined",
		"Zeus is back",
		"New slot runs are held for the night: 0 running…",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events\n%q\nwant\n%q", got, want)
	}
}
