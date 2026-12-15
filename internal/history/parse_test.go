package history

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func parserFixture(t *testing.T, name, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOMPRewindAcrossToolsAndExit(t *testing.T) {
	path := parserFixture(t, "omp.jsonl", `
{"type":"session","cwd":"/project"}
{"type":"message","id":"prompt","timestamp":"2026-01-01T01:00:00Z","message":{"role":"user","content":"original"}}
{"type":"message","id":"call","parentId":"prompt","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","name":"edit","id":"x","arguments":{"input":"@@:open src/a.go\n@@:find\nold\n@@:rep\nnew\n@@:open src/b.go\n@@:find\nline\n@@:rep\nline2"}}]}}
{"type":"message","id":"result","parentId":"call","message":{"role":"toolResult","toolCallId":"x","content":"edited"}}
{"type":"message","id":"draft","parentId":"call","message":{"role":"assistant","content":[{"type":"text","text":"superseded"}]}}
{"type":"message","id":"abandoned","parentId":"draft","message":{"role":"user","content":"old question"}}
{"type":"message","id":"rewrite","parentId":"call","timestamp":"2026-01-01T01:01:00Z","message":{"role":"user","content":"new question"}}
{"type":"custom","customType":"session_exit"}
`)
	th, err := Load(&Entry{Agent: "omp", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if len(th.Turns) != 2 || th.Turns[0].Status != "no reply" || th.Turns[1].Items[0].Text != "new question" || th.Turns[1].Status != "interrupted" {
		t.Fatalf("wrong active conversation: %+v", th)
	}
	tool := th.Turns[0].Items[1]
	want := []Change{{Path: "/project/src/a.go", Op: "edit"}, {Path: "/project/src/b.go", Op: "edit"}}
	if tool.Output != "edited" || !slices.Equal(tool.Files, want) {
		t.Fatalf("lost parallel result or patch: %+v", tool)
	}
	if th.Updated.Sub(th.Created) != time.Minute {
		t.Fatalf("wrong activity range: %v to %v", th.Created, th.Updated)
	}
}

func TestClaudeMalformedAncestryKeepsEarlierPrompts(t *testing.T) {
	for _, parent := range []string{"missing", "leaf"} {
		rows := []map[string]any{
			{"type": "user", "uuid": "base", "parentUuid": parent},
			{"type": "user", "uuid": "sibling", "parentUuid": "base", "message": map[string]any{"content": "earlier prompt"}},
			{"type": "user", "uuid": "leaf", "logicalParentUuid": "base"},
		}
		got := activeRows(rows, "uuid", "parentUuid", "logicalParentUuid", claudeTyped)
		if len(got) != 3 || str(got[1]["uuid"]) != "sibling" {
			t.Fatalf("pruned ambiguous history with parent %q: %v", parent, got)
		}
	}
}

func TestClaudeNotificationAndCompactSummary(t *testing.T) {
	th := &Thread{}
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	claudeUser(th, ts, nil, `<command-name>/review</command-name><command-args>  src  </command-args><system-reminder>private</system-reminder>`)
	claudeUser(th, ts, nil, `<task-notification><status>done</status><summary>checks passed</summary></task-notification>`)
	summary := strings.Repeat("summary ", 100) + "searchable ending"
	claudeUser(th, ts, map[string]any{"isCompactSummary": true}, summary)
	claudeStatus(th, map[string]any{"status": "waiting", "kind": "bg"})
	if len(th.Turns) != 2 || th.Turns[0].Items[0].Text != "/review src" || th.Turns[1].Origin != "notification" || th.Turns[1].Status != "waiting" {
		t.Fatalf("unexpected turns: %+v", th)
	}
	notes := th.Turns[1].Items
	if !strings.Contains(notes[0].Text, "checks passed") || strings.Contains(notes[1].Text, "searchable ending") || notes[1].Full != summary {
		t.Fatalf("unexpected notification or summary: %+v", notes)
	}
}

func TestCodexDatabaseBranchAndMissingAncestor(t *testing.T) {
	base := parserFixture(t, "base.jsonl", `
{"type":"session_meta","ordinal":0,"payload":{"history_base":{"thread_id":"gone","end_ordinal_exclusive":1}}}
{"type":"response_item","ordinal":1,"payload":{"type":"message","role":"user","content":"original"}}
{"type":"response_item","ordinal":2,"payload":{"type":"message","role":"user","content":"discard"}}
`)
	active := parserFixture(t, "active.jsonl", `
{"type":"session_meta","ordinal":0,"payload":{"history_base":{"thread_id":"base","end_ordinal_exclusive":2}}}
{"type":"response_item","ordinal":1,"payload":{"type":"message","role":"user","content":"replacement"}}
{"type":"response_item","ordinal":2,"payload":{"type":"function_call","name":"inspect","call_id":"a","arguments":"source"}}
{"type":"response_item","ordinal":3,"payload":{"type":"function_call_output","call_id":"a","output":[{"type":"output_text","text":"files"}]}}
`)
	e := &Entry{Path: base, Files: map[string]string{"base": base, "active": active}}
	rows, segments, err := codexSegmentRows(e, "/archived/active.jsonl.zst")
	if err != nil {
		t.Fatal(err)
	}
	th := &Thread{}
	parseCodexRows(th, rows)
	if segments != 2 || len(th.Notes) != 1 || !strings.Contains(th.Notes[0], "gone") || len(th.Turns) != 2 {
		t.Fatalf("wrong branch: %d segments, %+v", segments, th)
	}
	if th.Turns[0].Items[0].Text != "original" || th.Turns[1].Items[0].Text != "replacement" || th.Turns[1].Items[1].Output != "files" {
		t.Fatalf("unexpected legacy items: %+v", th.Turns)
	}
}

func TestReadUnmatchedToolCalls(t *testing.T) {
	omp := &Thread{Entry: &Entry{}}
	pending := make(map[string]*Item)
	ompMessage(omp, time.Time{}, map[string]any{"role": "assistant", "content": []any{
		map[string]any{"type": "toolCall", "id": "a", "name": "read", "arguments": map[string]any{"path": "done"}},
		map[string]any{"type": "toolCall", "id": "b", "name": "read", "arguments": map[string]any{"path": "waiting"}},
	}}, pending)
	ompMessage(omp, time.Time{}, map[string]any{"role": "toolResult", "toolCallId": "a"}, pending)

	codex := &Thread{Entry: &Entry{}}
	parseCodexRows(codex, []map[string]any{
		{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "read", "call_id": "a", "arguments": "done"}},
		{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "read", "call_id": "b", "arguments": "waiting"}},
		{"type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": "a", "output": ""}},
	})
	for _, th := range []*Thread{omp, codex} {
		out, err := Render("read", th, Options{})
		if err != nil || !strings.Contains(out, "1 tool call: read") || !strings.Contains(out, "read waiting (no result)") || strings.Contains(out, "read done") {
			t.Fatalf("wrong tool status: %v\n%s", err, out)
		}
	}
}

func TestAgyUnconfirmedEditsExcluded(t *testing.T) {
	rows := []map[string]any{
		{"step_index": 1, "type": "PLANNER_RESPONSE", "tool_calls": []any{
			map[string]any{"name": "write_file", "args": map[string]any{"Path": "unfinished"}},
			map[string]any{"name": "write_file", "args": map[string]any{"Path": "denied"}},
			map[string]any{"name": "write_file", "args": map[string]any{"Path": "missing"}},
		}},
		{"step_index": 3, "source": "MODEL", "status": "DONE"},
		{"step_index": 2, "source": "MODEL", "status": "WAITING"},
		{"step_index": 3, "source": "MODEL", "status": "ERROR", "error": "permission denied"},
	}
	th := &Thread{}
	parseAgySteps(th, agyOrderedSteps(rows), false)
	items := th.Turns[0].Items
	if !items[0].Pending || !items[1].Failed || items[1].Output != "permission denied" || !items[2].Pending {
		t.Fatalf("results attached to wrong calls: %+v", items)
	}
	for _, item := range items {
		if len(item.Files) > 0 || item.Diff != "" {
			t.Fatalf("unconfirmed change reported: %+v", item)
		}
	}
}
