package omp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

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

func TestRejectedPromptWithoutRun(t *testing.T) {
	m := monitor{next: newTurn(1)}
	ticket := m.begin()
	m.observe(frame{Type: "prompt_result", ID: ticket.id, Status: "error", SessionSettled: true, Error: json.RawMessage(`{"message":"cost cap"}`)})
	out, err := m.query(t.Context(), control.Request{Command: "wait", Wait: time.Millisecond})
	if err != nil || out["turnStatus"] != "failed" || out["error"] != "cost cap" || out["finished"] != true {
		t.Fatalf("failed prompt: %v, %v", out, err)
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
