package server

import "testing"

// The activity line shows each job's slot and memory, and a sparkline of
// free memory (TODO #75).
func TestTheActivityLineShowsSlotsAndMemory(t *testing.T) {
	type input struct {
		Jobs  []map[string]any `json:"jobs"`
		Spark []int            `json:"spark"`
	}
	var got struct {
		Labels []string `json:"labels"`
		Points string   `json:"points"`
		Empty  string   `json:"empty"`
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify({
  labels: input.jobs.map(jobLabel),
  points: sparkPoints(input.spark, 16000, 60, 14),
  empty: sparkPoints([], 16000, 60, 14),
}));
`, input{
		Jobs: []map[string]any{
			{"jobId": "job_7", "class": "heavy", "item": "#59", "memoryBytes": 3 << 29, "elapsedMs": 125000},
			{"jobId": "job_8", "elapsedMs": 4000},
		},
		Spark: []int{16000, 8000, 0},
	}, &got)
	if len(got.Labels) != 2 || got.Labels[0] != "job_7 heavy #59 1.5 GB 2m 05s" || got.Labels[1] != "job_8 4s" {
		t.Errorf("labels %q", got.Labels)
	}
	if got.Points != "0.0,0.0 30.0,7.0 60.0,14.0" || got.Empty != "" {
		t.Errorf("sparkline points %q, empty %q", got.Points, got.Empty)
	}
}
