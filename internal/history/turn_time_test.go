package history

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTurnEndTimes(t *testing.T) {
	const claudePrompt = `{"type":"user","timestamp":"2026-01-01T01:00:00Z","message":{"content":"go"}}` + "\n"
	const claudeDone = `{"type":"assistant","timestamp":"2026-01-01T01:03:27Z","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
	const codexStart = `{"type":"event_msg","timestamp":"2026-01-01T01:00:00Z","payload":{"type":"task_started","turn_id":"a"}}` + "\n"
	const ompPrompt = `{"type":"message","timestamp":"2026-01-01T01:00:00Z","message":{"role":"user","content":"go"}}` + "\n"
	for _, tc := range []struct {
		name, agent, data, status string
		ms                        int64 // -1 means no end time
	}{
		{"claude marker", "claude", claudePrompt + claudeDone + `{"type":"system","subtype":"turn_duration","timestamp":"2026-01-01T01:03:28Z"}`, "completed", 208000},
		{"claude without marker", "claude", claudePrompt + claudeDone, "completed", 207000},
		{"claude continued after end_turn", "claude", claudePrompt + claudeDone + `{"type":"assistant","timestamp":"2026-01-01T01:04:00Z","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"x","name":"Bash"}]}}`, "", -1},
		{"claude interrupted", "claude", claudePrompt + `{"type":"user","timestamp":"2026-01-01T01:00:09Z","message":{"content":"[Request interrupted by user]"}}`, "interrupted", 9000},
		{"codex complete", "codex", codexStart + `{"type":"event_msg","timestamp":"2026-01-01T01:00:05.250Z","payload":{"type":"task_complete","turn_id":"a","completed_at":1767229205}}`, "completed", 5250},
		{"codex aborted", "codex", codexStart + `{"type":"event_msg","timestamp":"2026-01-01T01:00:05Z","payload":{"type":"turn_aborted","turn_id":"a"}}`, "aborted (interrupted)", 5000},
		{"codex open", "codex", codexStart, "", -1},
		{"omp completedAt", "omp", ompPrompt + `{"type":"message","timestamp":"2026-01-01T01:00:01Z","message":{"role":"assistant","stopReason":"stop","completedAt":1767229210500}}`, "completed", 10500},
		{"omp without completedAt", "omp", ompPrompt + `{"type":"message","timestamp":"2026-01-01T01:00:01Z","message":{"role":"assistant","stopReason":"aborted"}}`, "aborted", 1000},
		{"omp tool call", "omp", ompPrompt + `{"type":"message","timestamp":"2026-01-01T01:00:01Z","message":{"role":"assistant","stopReason":"toolUse","completedAt":1767229210500}}`, "", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := parserFixture(t, "session.jsonl", tc.data)
			var th *Thread
			if tc.agent == "codex" {
				rows, err := Rows(path)
				if err != nil {
					t.Fatal(err)
				}
				th = &Thread{Entry: &Entry{}}
				parseCodexRows(th, rows)
			} else {
				var err error
				if th, err = Load(&Entry{Agent: tc.agent, Path: path}); err != nil {
					t.Fatal(err)
				}
			}
			if len(th.Turns) != 1 {
				t.Fatalf("got %d turns", len(th.Turns))
			}
			turn := th.Turns[0]
			if tc.status != "" && turn.Status != tc.status {
				t.Errorf("status %q, want %q", turn.Status, tc.status)
			}
			out, err := renderThreadJSON(th, nil, true, false)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Turns []struct {
					End      *string `json:"end_ts"`
					Duration *int64  `json:"duration_ms"`
				}
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			end, duration := got.Turns[0].End, got.Turns[0].Duration
			if tc.ms < 0 {
				if end != nil || duration != nil {
					t.Fatalf("unfinished turn has an end: %s", out)
				}
			} else if end == nil || duration == nil || *duration != tc.ms {
				t.Fatalf("want %d ms: %s", tc.ms, out)
			}
		})
	}
}

func TestTurnHeadingTimes(t *testing.T) {
	start := time.Date(2026, 12, 22, 23, 50, 0, 0, time.Local)
	for _, tc := range []struct {
		took         time.Duration
		status, want string
	}{
		{0, "completed", "12-22 23:50 → 23:50 · <1s"},
		{3*time.Minute + 27*time.Second, "completed", "12-22 23:50 → 23:53 · 3m 27s"},
		{65 * time.Minute, "interrupted", "12-22 23:50 → 12-23 00:55 · 1h 5m · interrupted"},
		{time.Minute, "open", "12-22 23:50 · in progress"},
		{-time.Minute, "completed", "12-22 23:50"},
	} {
		turn := &Turn{Index: 1, TS: start, End: start.Add(tc.took), Status: tc.status}
		if got := renderTurnHeading(selectedTurn{Turn: turn}); strings.TrimSpace(got) != "## turn 1 · "+tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
