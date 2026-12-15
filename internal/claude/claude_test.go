package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func fixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptPartialLineAndConcurrentTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	initial := `{"type":"user","promptId":"p1","message":{"content":"fix it"}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"b","input":{"command":"test"}},{"type":"tool_use","name":"Edit","id":"e","input":{"file_path":"a.go"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"e","content":"ok"},{"type":"tool_result","tool_use_id":"b","is_error":true,"content":"Error: Exit code 7\n失败"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}
{"type":"system","subtype":"turn_du`
	fixture(t, path, initial)
	tr := transcript{path: path}
	if err := tr.read(); err != nil {
		t.Fatal(err)
	}
	if tr.activeID() != "p1" {
		t.Fatalf("partial record ended the turn: %+v", tr.current())
	}
	var events []control.Result
	tr.emit = func(event control.Result) { events = append(events, event) }
	fixture(t, path, initial+`ration","durationMs":8}
{"type":"user","isSidechain":true,"promptId":"side","message":{"content":"ignored"}}
{"type":"user","promptId":"p2","message":{"content":"<task-notification>"}}
`)
	if err := tr.read(); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[0]["event"] != "turnCompleted" || events[1]["origin"] != "taskNotification" {
		t.Fatalf("unexpected watch events: %v", events)
	}
	out := summarize(tr.turns, 2)
	if out["turnId"] != "p2" || out["text"] != "done" || out["commands"] != 1 || out["failedCount"] != 1 || !slices.Equal(out["filesChanged"].([]string), []string{"a.go"}) {
		t.Fatalf("unexpected turn summary: %v", out)
	}
	failed := out["failedCommands"].([]control.Result)[0]
	if failed["exitCode"] != 7 || failed["output"] != "失败" {
		t.Fatalf("unexpected command summary: %v", failed)
	}
}

func TestLaunchSettingsPreserveParentObjectsAndStringEnvironment(t *testing.T) {
	env := control.Result{"OLD": "old"}
	r := control.Request{Message: "-x prompt", Tier: "priority", Config: control.Result{"env": env, "env.EXTRA": true, "permissions.defaultMode": "plan"}, Env: map[string]string{"OLD": "false"}, CompactAt: 150000}
	args, err := launchArgs(r)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args[len(args)-2:], []string{"--", r.Message}) {
		t.Fatalf("prompt could be interpreted as a flag: %v", args)
	}
	var cfg control.Result
	if err := json.Unmarshal([]byte(args[slices.Index(args, "--settings")+1]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["fastMode"] != true || object(cfg["env"])["OLD"] != "false" || object(cfg["env"])["EXTRA"] != true || object(cfg["permissions"])["defaultMode"] != "plan" || env["OLD"] != "old" {
		t.Fatalf("incorrect nested settings: %v, original %v", cfg, env)
	}
	r.Config = control.Result{"a": false, "a.b": 1}
	if _, err := launchArgs(r); err == nil {
		t.Fatal("conflicting overrides silently accepted")
	}
}

func TestStartRetainsHandoffOnWaitError(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	bin := filepath.Join(root, "claude")
	t.Setenv("C3TL_CLAUDE", bin)
	fixture(t, bin, `#!/bin/sh
if [ "$1" = --bg ]; then
    echo 'backgrounded · abcd'
elif [ ! -f "$CLAUDE_CONFIG_DIR/listed" ]; then
    touch "$CLAUDE_CONFIG_DIR/listed"
    echo '[{"sessionId":"session","id":"abcd","pid":100,"status":"busy"}]'
else
    echo 'lookup failed' >&2
    exit 1
fi
`)
	if err := os.Chmod(bin, 0700); err != nil {
		t.Fatal(err)
	}
	fixture(t, filepath.Join(root, "projects", "test", "session.jsonl"), `{"type":"user","promptId":"p1","message":{"content":"hello"}}
`)
	out, err := Run(t.Context(), control.Request{Command: "start", Cwd: root, Message: "hello", Wait: time.Second})
	if err == nil || !strings.Contains(err.Error(), "lookup failed") || out["threadId"] != "session" || out["turnId"] != "p1" {
		t.Fatalf("lost launched session: %v, %v", out, err)
	}
}

func TestReviewCancelledDuringPollKeepsIDs(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	t.Setenv("C3TL_POLL", "30")
	bin := filepath.Join(root, "claude")
	t.Setenv("C3TL_CLAUDE", bin)
	fixture(t, bin, `#!/bin/sh
echo '[{"sessionId":"session","pid":42,"status":"busy"}]'
`)
	if err := os.Chmod(bin, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out, err := waitReview(ctx, control.Request{}, session{ID: "session"}, &transcript{id: "session"}, time.Now(), time.Now().Add(time.Minute), control.Result{"threadId": "session", "turnId": "p1"})
	if err != context.DeadlineExceeded || out["threadStatus"] != "active" || out["threadId"] != "session" || out["turnId"] != "p1" {
		t.Fatalf("lost review handoff: %v, %v", out, err)
	}
}

func TestWaitingOnTasksKeepsOpenTurn(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	tr := &transcript{turns: []turn{{id: "p1", status: "inProgress", items: []control.Result{{"type": "agentMessage", "text": "working"}}}}}
	s := session{PID: 42, Status: "idle"}
	s.job.InFlight = control.Result{"tasks": float64(1)}
	tr.settle(s.activity())
	snapshot := status(control.Request{}, s, tr)
	last, err := result(tr)
	if err != nil || snapshot["activeTurnId"] != "p1" || last["turnStatus"] != "inProgress" {
		t.Fatalf("false interruption: %v, %v, %v", snapshot, last, err)
	}
}

func TestWaitStatesAndDeadlines(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("C3TL_GRACE", "10")
	s := session{ID: "session", Short: "abc", PID: 10, Status: "idle"}
	tr := &transcript{id: s.ID, turns: []turn{{id: "p1", status: "inProgress"}}}
	check := func(state string, finished bool) control.Result {
		t.Helper()
		out, err := waitFor(context.Background(), control.Request{}, s, tr, time.Now().Add(-time.Second), 0)
		if err != nil || out["threadStatus"] != state || out["finished"] != finished {
			t.Fatalf("want %s finished=%v, got %v, %v", state, finished, out, err)
		}
		return out
	}
	s.job.InFlight = control.Result{"tasks": float64(1)}
	check("waitingOnTasks", false)
	s.job.InFlight = control.Result{"queued": float64(1)}
	check("idle", false)
	if tr.activeID() != "p1" {
		t.Fatal("idle launch race marked the open turn interrupted")
	}
	s.Status, s.job.Needs = "waiting", "approve Write"
	out := check("blocked", false)
	if object(array(out["errors"])[0])["needs"] != "approve Write" {
		t.Fatalf("missing person request: %v", out)
	}
	s.PID = 0
	if check("notLoaded", true)["turnStatus"] != "interrupted" {
		t.Fatal("stopped turn was not interrupted")
	}
}

func TestJobFlagsRedactSessionEnvironment(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	fixture(t, filepath.Join(home(), "jobs", "abc", "state.json"), `{"respawnFlags":["--effort","high","--settings","{\"env\":{\"TOKEN\":\"secret\"}}"]}`)
	s := session{Short: "abc"}
	s.readJob()
	if s.Effort != "high" || strings.Contains(strings.Join(s.job.RespawnFlags, " "), "secret") {
		t.Fatalf("unexpected launch options %v", s.job.RespawnFlags)
	}
}

func TestReviewUsesSkillLogNotParentOrOtherFork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	base := filepath.Join(dir, "agent-a")
	fixture(t, base+".forked-skill.json", `{"skillName":"code-review"}`)
	fixture(t, base+".jsonl", `{"type":"assistant","message":{"content":[{"type":"text","text":"draft"},{"type":"tool_use","name":"ReportFindings","input":{"findings":[{"file":"a.go"}]}}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"final"}]}}
`)
	fixture(t, filepath.Join(dir, "agent-b.forked-skill.json"), `{"skillName":"other"}`)
	fixture(t, filepath.Join(dir, "agent-b.jsonl"), `{"type":"assistant","message":{"content":[{"type":"text","text":"wrong"}]}}
`)
	if out, err := reviewOutput(path, time.Time{}, false); err != nil || out != nil {
		t.Fatalf("review reported complete before metadata: %v, %v", out, err)
	}
	fixture(t, base+".meta.json", `{"finished":true}`)
	out, err := reviewOutput(path, time.Time{}, false)
	if err != nil || out["review"] != "final" || len(array(out["findings"])) != 1 || object(array(out["findings"])[0])["file"] != "a.go" {
		t.Fatalf("incorrect review: %v, %v", out, err)
	}
}
