package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/samuelhe52/thread/internal/control"
)

// A private Unix listener also catches attempts to use a TCP or real daemon.
// Send notifications *before* the RPC response to exercise subscription races.
func daemon(t *testing.T, handler func(string, object) (object, []object)) string {
	t.Helper()
	return daemonWithCapabilities(t, false, handler)
}

func daemonWithCapabilities(t *testing.T, experimental bool, handler func(string, object) (object, []object)) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "thread-codex-") // Darwin has short socket paths
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "app.sock")
	t.Setenv("CODEXCTL_SOCK", path)
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.Close()
		for {
			var req message
			if ws.ReadJSON(&req) != nil {
				return
			}
			if req.Method == "initialized" {
				continue
			}
			var result object
			var notifications []object
			if req.Method == "initialize" {
				if enabled := obj(req.Params["capabilities"])["experimentalApi"] == true; enabled != experimental {
					t.Errorf("experimentalApi = %v, want %v", enabled, experimental)
				}
			} else {
				result, notifications = handler(req.Method, req.Params)
			}
			for _, n := range notifications {
				if ws.WriteJSON(n) != nil {
					return
				}
			}
			resp := object{"id": req.ID, "result": result}
			if failure, ok := result["rpcFailure"]; ok {
				if failure == nil {
					return
				} // connection lost before acknowledgment
				resp = object{"id": req.ID, "error": object{"message": failure}}
			}
			if ws.WriteJSON(resp) != nil || result["disconnectAfterReply"] == true {
				return
			}
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return dir
}

func TestStopTrackedTerminals(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		plain, deny bool
	}{
		{"plain interrupt", "active", true, false},
		{"interrupt then clean", "active", false, false},
		{"clean after turn", "idle", false, false},
		{"already unloaded", "notLoaded", false, false},
		{"rejected after interrupt", "active", false, true},
		{"rejected while idle", "idle", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active := tc.state == "active"
			interrupted := false
			daemonWithCapabilities(t, !tc.plain, func(method string, p object) (object, []object) {
				if p["threadId"] != "t" || tc.state == "notLoaded" && method != "thread/read" {
					t.Errorf("unexpected %s: %v", method, p)
				}
				switch method {
				case "thread/read":
					return object{"thread": object{"status": object{"type": tc.state}}}, nil
				case "thread/turns/list":
					if active {
						return object{"data": []object{{"id": "u", "status": "inProgress"}}}, nil
					}
					return object{"data": []object{}}, nil
				case "turn/interrupt":
					if !active || p["turnId"] != "u" {
						t.Errorf("unexpected interrupt: %v", p)
					}
					interrupted = true
				case "thread/backgroundTerminals/clean":
					if tc.plain || interrupted != active {
						t.Errorf("unexpected cleanup after interrupt=%v", interrupted)
					}
					if tc.deny {
						return object{"rpcFailure": "method unavailable"}, nil
					}
				case "thread/backgroundTerminals/list":
					if active {
						return object{"data": []object{}}, nil
					}
					return object{"data": []object{{"processId": "123"}}}, nil
				default:
					t.Errorf("unexpected stop RPC %s", method)
				}
				return object{}, nil
			})
			out, err := Run(t.Context(), control.Request{Command: "stop", ID: "t", KillProcesses: !tc.plain})
			if out["interrupted"] != active || out["processesKilled"] != nil {
				t.Fatalf("incorrect stop outcome: %v, %v", out, err)
			}
			if tc.deny {
				want := "no turn was interrupted"
				if active {
					want = "turn already interrupted"
				}
				if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "method unavailable") || out["cleanupRequested"] == true {
					t.Fatalf("lost cleanup refusal: %v, %v", out, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tc.plain && (out["cleanupRequested"] != (tc.state != "notLoaded") || (out["trackedTerminalsEmpty"] == true) != (tc.state != "idle")) {
				t.Fatalf("incorrect cleanup outcome: %v", out)
			}
		})
	}
}

func TestConcurrentQueueCannotSteer(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"status": object{"type": "idle"}}}, nil
		case "thread/turns/list":
			return object{"data": []any{}}, nil
		case "turn/start":
			if obj(list(p["input"])[0])["text"] == "first" {
				close(started)
				<-release
			}
			return object{"turn": object{"id": "accepted"}}, nil
		default:
			t.Errorf("unexpected RPC %s", method)
			return nil, nil
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, control.Request{Command: "queue", ID: "t", Message: "first", Previous: time.Second})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first queue exited: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, otherErr := Run(ctx, control.Request{Command: "queue", ID: "other", Message: "other"})
	out, err := Run(ctx, control.Request{Command: "queue", ID: "t", Message: "second"})
	close(release)
	if firstErr := <-done; firstErr != nil || otherErr != nil || err == nil || out["queued"] == true {
		t.Fatalf("first=%v other=%v conflicting submission=%v err=%v", firstErr, otherErr, out, err)
	}
}

func TestQueueFailureLeavesPermissionsUnchanged(t *testing.T) {
	for _, failure := range []any{"invalid model", nil} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			daemon(t, func(method string, p object) (object, []object) {
				switch method {
				case "thread/read":
					return object{"thread": object{"status": object{"type": "idle"}}}, nil
				case "thread/turns/list":
					return object{}, nil
				case "turn/start":
					if p["model"] == "bad" {
						return object{"rpcFailure": failure}, nil
					}
					if obj(p["sandboxPolicy"])["type"] != "readOnly" || p["approvalPolicy"] != "on-request" {
						t.Errorf("later queue inherited rejected permissions: %v", p)
					}
					return object{"turn": object{"id": "accepted"}}, nil
				default:
					t.Errorf("unexpected RPC %s", method)
					return nil, nil
				}
			})
			if err := saveThread("t", settings{"sandbox": "read-only", "approvalPolicy": "on-request"}); err != nil {
				t.Fatal(err)
			}
			out, err := Run(t.Context(), control.Request{Command: "queue", ID: "t", Message: "work", Model: "bad", Sandbox: "danger-full-access", Approval: "never"})
			if err == nil || out["queued"] == true || (failure == nil) != strings.Contains(err.Error(), "unknown") {
				t.Errorf("ambiguous vs rejected: %v %v", out, err)
			}
			if _, err := Run(t.Context(), control.Request{Command: "queue", ID: "t", Message: "retry"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

const unmaterialized = "thread t is not materialized yet; thread/turns/list is unavailable before first user message"

func TestProvisionalLaunchHistory(t *testing.T) {
	for _, state := range []string{"interrupted", "unmaterialized"} {
		t.Run(state, func(t *testing.T) {
			daemon(t, func(method string, p object) (object, []object) {
				switch method {
				case "thread/start":
					return object{"thread": object{"id": "t"}}, nil
				case "turn/start":
					return object{"turn": object{"id": "u", "status": "inProgress"}}, nil
				case "thread/turns/list":
					if state == "unmaterialized" {
						return object{"rpcFailure": unmaterialized}, nil
					}
					return object{"data": []object{{"id": "u", "status": state}}}, nil
				default:
					t.Errorf("unexpected %s", method)
					return nil, nil
				}
			})
			out, err := Run(t.Context(), control.Request{Command: "start", Message: "test", Wait: 10 * time.Millisecond})
			if err != nil || out["turnId"] != "u" || out["finished"] != false {
				t.Fatalf("premature settlement: %v %v", out, err)
			}
		})
	}
}

func TestQueueRejectsProvisionalIdleHistory(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"status": object{"type": "active"}}}, nil
		case "thread/turns/list":
			return object{"data": []object{{"id": "u", "status": "interrupted"}}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "queue", ID: "t", Message: "wait"})
	if err == nil || !strings.Contains(err.Error(), "nothing was queued") || out["queued"] == true {
		t.Fatalf("submitted to active thread: %v %v", out, err)
	}
}

func TestUnmaterializedRetry(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"status": object{"type": "idle"}}}, nil
		case "thread/turns/list":
			return object{"rpcFailure": unmaterialized}, nil
		case "turn/start":
			return object{"turn": object{"id": "first"}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "status", ID: "t"})
	if err != nil || out["activeTurnId"] != nil || obj(out["threadStatus"])["type"] != "idle" {
		t.Errorf("status: %v %v", out, err)
	}
	out, err = Run(t.Context(), control.Request{Command: "queue", ID: "t", Message: "first"})
	if err != nil || out["turnId"] != "first" || out["queued"] != true {
		t.Errorf("retry: %v %v", out, err)
	}
}

func TestQueueSwitchWorkspaceRestrictions(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"cwd": "/project", "status": object{"type": "idle"}}}, nil
		case "thread/turns/list":
			return object{}, nil
		case "config/read":
			if p["cwd"] != "/project" {
				t.Errorf("wrong workspace: %v", p)
			}
			return object{"config": object{"sandbox_workspace_write": object{"exclude_slash_tmp": true, "network_access": true}}}, nil
		case "turn/start":
			want := object{"type": "workspaceWrite", "writableRoots": []any{"/project/extra"}, "networkAccess": false, "excludeSlashTmp": true, "excludeTmpdirEnvVar": true}
			if !reflect.DeepEqual(p["sandboxPolicy"], want) {
				t.Errorf("workspace policy lost restrictions: %v", p)
			}
			return object{"turn": object{"id": "next"}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	if err := saveThread("t", settings{"sandbox": "read-only", "config": object{"sandbox_workspace_write": object{"exclude_tmpdir_env_var": true, "network_access": false}, "sandbox_workspace_write.writable_roots": []string{"/project/extra"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), control.Request{Command: "queue", ID: "t", Message: "next", Sandbox: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
}

func TestLiveRetainsOtherThreads(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		if method == "thread/loaded/list" {
			return object{"data": []string{"a", "gone", "unreadable", "b"}}, nil
		}
		switch p["threadId"] {
		case "gone":
			return object{"rpcFailure": "thread not found: gone"}, nil
		case "unreadable":
			return object{"rpcFailure": "cannot read thread"}, nil
		}
		return object{"thread": object{"status": object{"type": "idle"}}}, nil
	})
	rows, err := Live(t.Context(), "")
	if len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" || err == nil || !strings.Contains(err.Error(), "cannot read thread") {
		t.Fatalf("lost roster or error: %v %v", rows, err)
	}
}

func TestStartRetainsHandoffOnWaitError(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/start":
			return object{"thread": object{"id": "t"}}, nil
		case "turn/start":
			return object{"turn": object{"id": "u", "status": "inProgress"}, "disconnectAfterReply": true}, nil
		default:
			return object{"rpcFailure": nil}, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "start", Message: "test", Wait: time.Second})
	if err == nil || out["threadId"] != "t" || out["turnId"] != "u" {
		t.Fatalf("lost handoff: %v %v", out, err)
	}
}

func TestRejectedQueueResumesWithSavedPins(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"status": object{"type": "notLoaded"}}}, nil
		case "thread/resume":
			if p["sandbox"] != "read-only" || p["approvalPolicy"] != "on-request" || p["approvalsReviewer"] != "user" {
				t.Errorf("unaccepted override reached live session: %v", p)
			}
			return object{"sandbox": object{"type": "readOnly"}}, nil
		case "thread/turns/list":
			return object{}, nil
		case "turn/start":
			if obj(p["sandboxPolicy"])["type"] != "dangerFullAccess" || p["approvalPolicy"] != "never" {
				t.Errorf("missing turn override %v", p)
			}
			return object{"rpcFailure": "invalid effort"}, nil
		default:
			t.Errorf("unexpected RPC %s", method)
			return nil, nil
		}
	})
	if err := saveThread("t", settings{"sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user"}); err != nil {
		t.Fatal(err)
	}
	_, err := Run(t.Context(), control.Request{Command: "queue", Message: "next", ID: "t", Sandbox: "danger-full-access", Approval: "never", Reviewer: "auto_review", Effort: "invalid"})
	if err == nil || !strings.Contains(err.Error(), "invalid effort") {
		t.Fatalf("expected rejected turn: %v", err)
	}
}

func TestQueueRestoresOverridesAndPinsExactPolicy(t *testing.T) {
	policy := object{"type": "workspaceWrite", "networkAccess": true, "writableRoots": []any{"/prior", "/work/extra"}}
	var mismatch bool
	var starts int
	var mu sync.Mutex
	dir := daemon(t, func(method string, p object) (object, []object) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "config/read":
			return object{"config": object{"developer_instructions": "base", "sandbox_workspace_write": object{"writable_roots": []string{"/prior"}}}}, nil
		case "thread/start":
			return object{"thread": object{"id": "t"}, "sandbox": policy}, nil
		case "thread/read":
			return object{"thread": object{"status": object{"type": "notLoaded"}}}, nil
		case "thread/resume":
			if mismatch {
				return object{"sandbox": object{"type": "dangerFullAccess"}}, nil
			}
			cfg := obj(p["config"])
			if p["developerInstructions"] != "base\n\nextra" || cfg["model_auto_compact_token_limit"] != float64(1234) || cfg["model_verbosity"] != "low" || cfg["shell_environment_policy.set.FOO"] != "v" || !reflect.DeepEqual(cfg["sandbox_workspace_write.writable_roots"], policy["writableRoots"]) {
				t.Errorf("lost settings on reload: %v", p)
			}
			return object{"sandbox": object{"type": "workspaceWrite"}}, nil
		case "thread/turns/list":
			return object{"data": []any{}}, nil
		case "turn/start":
			starts++
			if !reflect.DeepEqual(p["sandboxPolicy"], policy) || p["approvalPolicy"] != "on-request" || p["approvalsReviewer"] != "user" {
				t.Errorf("pins not respected: %v", p)
			}
			if starts == 2 && (p["model"] != nil || p["effort"] != nil || p["serviceTier"] != nil) {
				t.Errorf("queue changed inference settings: %v", p)
			}
			return object{"turn": object{"id": "u"}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "concise.config.toml"), []byte(`model_verbosity = "low"`), 0600); err != nil {
		t.Fatal(err)
	}
	r := control.Request{Command: "start", Cwd: "/work", Message: "start", Sandbox: "workspace-write", Approval: "on-request", Reviewer: "user", Profile: "concise", CompactAt: 1234, AddDirs: []string{"extra"}, AppendSystemPrompt: "extra", Env: map[string]string{"FOO": "v"}}
	if _, err := Run(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	q := control.Request{Command: "queue", ID: "t", Message: "next", Sandbox: "workspace-write"}
	if _, err := Run(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	saved, err := loadThread("t")
	if err != nil || !reflect.DeepEqual(saved["sandboxPolicy"], policy) {
		t.Fatalf("reselecting mode stripped policy: %v, %v", saved, err)
	}
	q.Sandbox = ""
	mu.Lock()
	mismatch = true
	mu.Unlock()
	if _, err := Run(t.Context(), q); err == nil || !strings.Contains(err.Error(), "expected 'workspace-write'") {
		t.Fatalf("expected closed failure, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if starts != 2 {
		t.Fatalf("wrong-policy turn was started: %d", starts)
	}
}

func completion(id, turnID string) object {
	return object{"method": "turn/completed", "params": object{"threadId": id, "turn": object{"id": turnID, "status": "completed"}}}
}

func TestReviewMatchesOuterTurnAndKeepsFailureTail(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/start":
			cfg := obj(p["config"])
			if cfg["model_reasoning_effort"] != "high" || cfg["model_reasoning_summary"] != "concise" {
				t.Errorf("explicit inference ignored: %v", cfg)
			}
			return object{"thread": object{"id": "t"}}, nil
		case "review/start":
			return object{"turn": object{"id": "outer"}}, []object{completion("t", "inner"), completion("other", "outer"), {"id": 4, "method": "item/commandExecution/requestApproval", "params": object{"threadId": "t"}}, completion("t", "outer")}
		case "thread/turns/list":
			items := []object{{"type": "commandExecution", "exitCode": 2, "aggregatedOutput": "abcd界"}, {"type": "exitedReviewMode", "review": "finding"}}
			return object{"data": []object{{"id": "newer", "items": []object{{"type": "agentMessage", "text": "unrelated"}}}, {"id": "outer", "status": "completed", "items": items}}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "review", Wait: time.Second, Chars: 2, Effort: "high", ReasoningSummary: "concise", Config: object{"model_reasoning_effort": "low", "model_reasoning_summary": "none"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["finished"] != true || out["review"] != "finding" || out["failedCount"] != 1 || out["failedCommands"].([]object)[0]["output"] != "d界" || out["errors"].([]object)[0]["event"] != "serverRequest" {
		t.Fatalf("bad review: %v", out)
	}
}

func TestWatchWaitStartBoundsEvents(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/read":
			return object{"thread": object{"name": "test"}}, nil
		case "thread/resume":
			return object{}, nil
		case "thread/turns/list":
			return object{"data": []any{}}, []object{
				completion("other", "u"), {"method": "turn/started", "params": object{"turn": object{"id": "u"}}},
				{"method": "item/agentMessage/delta"}, {"method": "warning", "params": object{"message": "before"}},
				{"method": "item/completed", "params": object{"item": object{"type": "agentMessage", "text": "xyz"}}}, completion("t", "u"),
			}
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "watch", ID: "t", WaitStart: true, MaxEvents: 2, Chars: 2, Wait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	events := out["events"].([]object)
	if out["finished"] != true || out["droppedEvents"] != 2 || len(events) != 2 || events[0]["text"] != "yz" || events[1]["event"] != "turnCompleted" {
		t.Fatalf("bad events: %v", out)
	}
}

func TestWaitProvisionalHistory(t *testing.T) {
	for _, snapshot := range []string{"empty", "interrupted", "completed"} {
		for _, completes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/settles=%t", snapshot, completes), func(t *testing.T) {
				daemon(t, func(method string, p object) (object, []object) {
					switch method {
					case "thread/resume", "thread/read":
						return object{"thread": object{"status": object{"type": "active"}}}, nil
					case "thread/turns/list":
						var notes []object
						if completes {
							notes = []object{completion("other", "wrong"), completion("t", "current")}
						}
						if p["itemsView"] == "full" {
							return object{"data": []object{{"id": "current", "status": "completed", "items": []object{{"type": "agentMessage", "text": "actual reply"}}}}}, nil
						}
						if snapshot == "empty" {
							return object{"rpcFailure": unmaterialized}, notes
						}
						id := "current"
						if snapshot == "completed" {
							id = "previous"
						}
						return object{"data": []object{{"id": id, "status": snapshot}}}, notes
					default:
						t.Errorf("unexpected %s", method)
						return nil, nil
					}
				})
				out, err := Run(t.Context(), control.Request{Command: "wait", ID: "t", Wait: 100 * time.Millisecond})
				if err != nil || out["finished"] != completes || completes && (out["turnId"] != "current" || out["text"] != "actual reply") {
					t.Fatalf("wrong settlement: %v, %v", out, err)
				}
			})
		}
	}
}

func TestWaitBudgetIncludesRPCs(t *testing.T) {
	for _, slow := range []string{"thread/resume", "thread/turns/list", "recheck"} {
		t.Run(slow, func(t *testing.T) {
			release := make(chan struct{})
			defer close(release)
			reads := 0
			daemon(t, func(method string, p object) (object, []object) {
				if method == "thread/turns/list" {
					reads++
				}
				if method == slow || slow == "recheck" && reads >= 3 {
					<-release
				}
				if method == "thread/resume" {
					return object{"thread": object{"status": object{"type": "active"}}}, nil
				}
				return object{"data": []object{{"id": "u", "status": "inProgress"}}}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			out, err := Run(ctx, control.Request{Command: "wait", ID: "t", Wait: 80 * time.Millisecond})
			if err != nil || ctx.Err() != nil || out["finished"] != false || out["threadId"] != "t" {
				t.Fatalf("wait outlived budget or lost ID: %v, %v", out, err)
			}
		})
	}
}

func TestReviewTimeoutDoesNotClaimInterruption(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/start":
			return object{"thread": object{"id": "t"}}, nil
		case "review/start":
			return object{"turn": object{"id": "u", "status": "inProgress"}}, nil
		default:
			t.Errorf("unexpected %s", method)
			return nil, nil
		}
	})
	out, err := Run(t.Context(), control.Request{Command: "review", Wait: time.Millisecond})
	note := str(out["note"])
	if err != nil || out["finished"] != false || out["turnId"] != "u" || !strings.Contains(note, "may still be running") || !strings.Contains(note, "thread status t") {
		t.Fatalf("wrong timeout guidance: %v, %v", out, err)
	}
}

func TestWaitTimeoutRechecksStoredTurn(t *testing.T) {
	reads := 0
	daemon(t, func(method string, p object) (object, []object) {
		if method == "thread/resume" {
			return object{}, nil
		}
		reads++
		status := "inProgress"
		if reads >= 3 {
			status = "completed"
		}
		return object{"data": []object{{"id": "u", "status": status, "items": []object{{"type": "agentMessage", "text": "done"}}}}}, nil
	})
	out, err := Run(t.Context(), control.Request{Command: "wait", ID: "t", Wait: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if out["finished"] != true || out["text"] != "done" {
		t.Fatalf("missed completion: %v", out)
	}
}

func TestUnlimitedWaitReportsBlocked(t *testing.T) {
	for _, kind := range []string{"waitingOnApproval", "waitingOnUserInput", "serverRequest", "statusChange"} {
		t.Run(kind, func(t *testing.T) {
			daemon(t, func(method string, p object) (object, []object) {
				status := object{"type": "active", "activeFlags": []string{kind}}
				if method == "thread/resume" {
					return object{"thread": object{"status": status}}, nil
				}
				var notes []object
				if kind == "serverRequest" {
					notes = []object{{"id": "request", "method": "item/tool/requestUserInput", "params": object{"threadId": "t"}}}
				} else if kind == "statusChange" {
					notes = []object{{"method": "thread/status/changed", "params": object{"threadId": "t", "status": object{"type": "active", "activeFlags": []string{"waitingOnUserInput"}}}}}
				}
				return object{"data": []object{{"id": "u", "status": "inProgress"}}}, notes
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			out, err := Run(ctx, control.Request{Command: "wait", ID: "t"})
			if err != nil || out["finished"] != false || out["threadStatus"] != "blocked" || out["turnId"] != "u" {
				t.Fatalf("blocked wait: %v %v", out, err)
			}
			if kind == "serverRequest" && out["errors"].([]object)[0]["event"] != "serverRequest" {
				t.Fatalf("missing request: %v", out)
			}
		})
	}
}

func TestWaitUnlimitedCanBeCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	daemon(t, func(method string, p object) (object, []object) {
		if method == "thread/resume" {
			return object{}, nil
		}
		reads++
		if reads == 2 {
			cancel()
		}
		return object{"data": []object{{"id": "u", "status": "inProgress"}}}, nil
	})
	if _, err := Run(ctx, control.Request{Command: "wait", ID: "t"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
}

func TestLivePaginationAndSubagent(t *testing.T) {
	daemon(t, func(method string, p object) (object, []object) {
		switch method {
		case "thread/loaded/list":
			if p["cursor"] == nil {
				return object{"data": []string{"gone"}, "nextCursor": "second"}, nil
			}
			return object{"data": []string{"t"}}, nil
		case "thread/read":
			if p["threadId"] == "gone" {
				return object{"thread": object{"status": object{"type": "notLoaded"}}}, nil
			}
			return object{"thread": object{"status": object{"type": "active", "activeFlags": []string{"waitingOnUserInput"}}, "source": object{"subAgent": object{}}, "updatedAt": 123, "preview": "question"}}, nil
		default:
			t.Errorf("live used %s", method)
			return nil, nil
		}
	})
	targets, err := Live(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Status != "waiting" || targets[0].Name != "question" || !targets[0].Sub || targets[0].Updated.Unix() != 123 {
		t.Fatalf("bad targets %v", targets)
	}
}

func TestStatePreservesConcurrentAndLegacyRecords(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := saveThread("legacy", settings{"sandbox": "read-only", "approvalPolicy": "on-request", "future": json.Number("9007199254740993")}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := saveThread(fmt.Sprint(i), settings{"sandbox": "read-only"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 8 {
		s, err := loadThread(fmt.Sprint(i))
		if err != nil || s["sandbox"] != "read-only" {
			t.Fatalf("lost thread %d: %v %v", i, s, err)
		}
	}
	if err := saveThread("legacy", settings{"approvalsReviewer": "auto_review"}); err != nil {
		t.Fatal(err)
	}
	s, err := loadThread("legacy")
	if err != nil || s["future"] != json.Number("9007199254740993") || s["approvalPolicy"] != "on-request" {
		t.Fatalf("corrupt legacy record: %v %v", s, err)
	}
	path, _ := statePath()
	if stat, err := os.Stat(path); err != nil || stat.Mode().Perm()&0077 != 0 {
		t.Fatalf("unsafe state permissions: %v %v", stat, err)
	}
}
