package omp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func TestMain(m *testing.M) {
	// start re-execs this binary. Acknowledge a launch and then disappear
	// before the client subscribes, with no real supervisor or model.
	if len(os.Args) == 2 && os.Args[1] == "_omp" {
		var req control.Request
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			panic(err)
		}
		if err := json.NewEncoder(os.Stdin).Encode(response{Result: control.Result{"threadId": "test-worker", "turnId": "turn-1"}}); err != nil {
			panic(err)
		}
		return
	}
	m.Run()
}

func TestStartRetainsHandoffOnWaitError(t *testing.T) {
	t.Setenv("THREAD_OMP_DIR", t.TempDir())
	out, err := Run(t.Context(), control.Request{Command: "start", Message: "test", Wait: time.Second})
	if err == nil || out["threadId"] != "test-worker" || out["turnId"] != "turn-1" {
		t.Fatalf("lost handoff: %v %v", out, err)
	}
}

func TestWaitIncludesBackgroundWake(t *testing.T) {
	m := monitor{next: newTurn(1)}
	m.begin()
	m.observe(frame{Type: "agent_start"})
	m.observe(frame{Type: "message_end", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"yielding"}]}`)})
	m.observe(frame{Type: "agent_end"})
	m.observe(frame{Type: "prompt_result", ID: "turn-1", AgentInvoked: true, Status: "completed", SessionSettled: false})
	out, err := m.query(t.Context(), control.Request{Command: "wait", Wait: time.Millisecond})
	if err != nil || out["finished"] != false || out["threadStatus"] != "active" {
		t.Fatalf("returned at yield: %v, %v", out, err)
	}
	m.observe(frame{Type: "agent_start"})
	m.observe(frame{Type: "message_end", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"private"},{"type":"text","text":"final"}]}`)})
	m.observe(frame{Type: "agent_end"})
	m.observe(frame{Type: "session_settled"})
	out, err = m.query(t.Context(), control.Request{Command: "wait", Wait: time.Second})
	if err != nil || out["finished"] != true || out["text"] != "final" || out["turnId"] != "turn-1" {
		t.Fatalf("settled result: %v, %v", out, err)
	}
}

func TestReviewNeedsAssistantOutput(t *testing.T) {
	m := monitor{next: newTurn(1)}
	turn := m.begin()
	turn.review = &reviewMenu{}
	m.observe(frame{Type: "agent_start"})
	m.observe(frame{Type: "command_output", Text: "local command"})
	m.observe(frame{Type: "session_settled"})
	out, err := m.query(t.Context(), control.Request{Command: "wait"})
	if err != nil || out["turnStatus"] != "failed" || out["error"] == nil || out["review"] != nil {
		t.Fatalf("reported a review without an assistant reply: %v, %v", out, err)
	}
}

func TestLatestResultAcrossFollowup(t *testing.T) {
	m := monitor{next: newTurn(1)}
	m.begin()
	m.observe(frame{Type: "message_end", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"prior"}]}`)})
	m.observe(frame{Type: "session_settled"})
	m.begin()
	m.observe(frame{Type: "message_end", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"toolCall"}]}`)})
	result, _ := m.query(t.Context(), control.Request{Command: "result"})
	wait, _ := m.query(t.Context(), control.Request{Command: "wait", Wait: time.Millisecond})
	if result["text"] != "prior" || result["turnId"] != "turn-1" || result["turnStatus"] != "completed" || result["activeTurnId"] != "turn-2" || result["finished"] != false || wait["text"] != nil || wait["turnId"] != "turn-2" {
		t.Fatalf("result=%v wait=%v", result, wait)
	}
	m.observe(frame{Type: "message_end", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"current"}]}`)})
	result, _ = m.query(t.Context(), control.Request{Command: "result"})
	if result["text"] != "current" || result["turnId"] != "turn-2" {
		t.Fatal(result)
	}
}

func TestRejectedPromptWithoutRun(t *testing.T) {
	m := monitor{next: newTurn(1)}
	ticket := m.begin()
	m.observe(frame{Type: "prompt_result", ID: ticket.id, Status: "error", SessionSettled: true, Error: json.RawMessage(`{"message":"cost cap"}`)})
	out, err := m.query(t.Context(), control.Request{Command: "wait", Wait: time.Millisecond})
	if err != nil || out["turnStatus"] != "failed" || out["error"] != "cost cap" || out["finished"] != true {
		t.Fatalf("failed prompt: %v, %v", out, err)
	}
}

func TestDisconnectedPromptRemainsPending(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		t.Run(fmt.Sprint(accepted), func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			w := worker{monitor: monitor{next: newTurn(1)}, mutate: make(chan struct{}, 1), rpc: &rpc{in: writer, pending: make(map[string]chan frame)}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			go func() { _, err := w.command(ctx, control.Request{Command: "queue", Message: "first"}); ended <- err }()
			var sent frame
			if err := json.NewDecoder(reader).Decode(&sent); err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			status, _ := w.query(t.Context(), control.Request{Command: "status"})
			if status["activeTurnId"] != sent.ID || status["finished"] != false {
				t.Fatalf("lost pending prompt: %v", status)
			}
			if _, err := w.command(t.Context(), control.Request{Command: "queue", Message: "duplicate"}); err == nil {
				t.Fatal("duplicate accepted")
			}
			if accepted {
				w.observe(frame{Type: "agent_start"})
				w.observe(frame{Type: "session_settled"})
			} else {
				w.observe(frame{Type: "response", ID: sent.ID, Error: json.RawMessage(`"rejected"`)})
			}
			status, _ = w.query(t.Context(), control.Request{Command: "status"})
			if status["turnId"] != sent.ID || status["finished"] != true || (status["turnStatus"] == "failed") == accepted {
				t.Fatalf("wrong final turn: %v", status)
			}
		})
	}
}

func TestCancelledQueueDoesNotSubmit(t *testing.T) {
	w := worker{monitor: monitor{next: newTurn(1)}, mutate: make(chan struct{}, 1)}
	w.begin()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := w.command(ctx, control.Request{Command: "queue", Message: "must not submit", Previous: time.Hour})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled queue: %v", err)
	}
}

func TestNativeOverlay(t *testing.T) {
	o, err := overlay(control.Request{CompactAt: 48000, Tier: "priority", Config: map[string]any{
		"task.agentModelOverrides.task": "provider/model:high", "task.maxConcurrency": 3,
		"providers.cacheWarming": "off", "tier.subagent": "none",
	}})
	if err != nil {
		t.Fatal(err)
	}
	task := o["task"].(map[string]any)
	if task["maxConcurrency"] != 3 || task["agentModelOverrides"].(map[string]any)["task"] != "provider/model:high" {
		t.Fatalf("task settings: %#v", task)
	}
	compact := o["compaction"].(map[string]any)
	if compact["thresholdTokens"] != 48000 || compact["modelThresholdsEnabled"] != false || compact["enabled"] != true {
		t.Fatalf("model defaults could override compact-at: %#v", compact)
	}
	if o["providers"].(map[string]any)["cacheWarming"] != "off" || o["tier"].(map[string]any)["subagent"] != "none" {
		t.Fatalf("missing provider settings: %#v", o)
	}
	for _, cfg := range []map[string]any{{"task": map[string]any{}, "task.maxConcurrency": 4}, {"autoResume": true}} {
		if _, err := overlay(control.Request{Config: cfg}); err == nil {
			t.Fatalf("unsafe settings accepted: %#v", cfg)
		}
	}
}

func TestChunkedRPCFrame(t *testing.T) {
	payload := []byte(`{"type":"response","id":"models","data":{"name":"模型"}}`)
	var stream strings.Builder
	for i, b := range [][]byte{payload[:len(payload)-6], payload[len(payload)-6:]} {
		if err := json.NewEncoder(&stream).Encode(map[string]any{"type": "rpc_chunk", "chunkId": "rpc-1", "count": 2, "index": i, "byteLength": len(payload), "data": b}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := readFrame(bufio.NewScanner(strings.NewReader(stream.String())))
	if err != nil || f.ID != "models" || string(f.Data) != `{"name":"模型"}` {
		t.Fatalf("reassembly: %s, %v", f.Data, err)
	}
	bad := strings.Replace(stream.String(), `"index":1`, `"index":0`, 1)
	if _, err := readFrame(bufio.NewScanner(strings.NewReader(bad))); err == nil {
		t.Fatal("accepted out-of-order chunks")
	}
}

func TestWatchRingOverflowAndUTF8(t *testing.T) {
	m := monitor{next: newTurn(1)}
	m.begin()
	for i := range recentLimit + 3 {
		m.record(event{Event: "message_update", Text: fmt.Sprintf("进度 %d", i)})
	}
	events, dropped := m.events(0, m.count, 0, recentLimit+4, 2)
	if len(events) != recentLimit || dropped != 3 || events[0].Text != "进度…" {
		t.Fatalf("retained=%d, dropped=%d, first=%v", len(events), dropped, events[0])
	}
}
