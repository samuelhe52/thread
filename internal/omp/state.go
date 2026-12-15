package omp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

const recentLimit = 1024

type event struct {
	Event  string `json:"event"`
	Turn   string `json:"turn"`
	Text   string `json:"text,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Failed bool   `json:"failed,omitempty"`
	number int
}

type turn struct {
	id, text, failure, status string
	number, tools, failed     int
	done                      chan struct{}
	invoked                   bool
	review                    *reviewMenu
	end                       int
}

func newTurn(n int) *turn {
	return &turn{id: fmt.Sprintf("turn-%d", n), number: n, done: make(chan struct{})}
}

func (t *turn) active() bool { return t != nil && t.status == "inProgress" }

// The reader publishes a single stretch of activity as one turn. It includes
// any background wakes; a subsequent queued prompt gets a separate done
// channel so a waiter can't accidentally wait for (or report) a later turn.
type monitor struct {
	launch        control.Result // public launch options, excluding prompts, environment and raw config
	mu            sync.Mutex
	target        control.Target
	current, next *turn
	latestReply   *turn
	recent        []event
	count         int
}

func (m *monitor) begin() *turn {
	t := m.next
	m.current, m.next = t, newTurn(t.number+1)
	t.status = "inProgress"
	m.target.Status = "running"
	m.target.Updated = time.Now()
	return t
}

func (m *monitor) finish(status string) {
	t := m.current
	if !t.active() {
		return
	}
	if t.review != nil && status == "completed" && (!t.invoked || t.text == "") {
		status, t.failure = "failed", "OMP /review ended without a review"
	}
	t.status, t.end = status, m.count
	m.target.Status = "idle"
	m.target.Updated = time.Now()
	close(t.done)
}

func clip(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	n := 0
	for pos := range text {
		if n == limit {
			return text[:pos] + "…"
		}
		n++
	}
	return text
}

func (m *monitor) record(e event) {
	e.Turn, e.number = m.current.id, m.current.number
	e.Text = clip(e.Text, 4096)
	if len(m.recent) < recentLimit {
		m.recent = append(m.recent, e)
	} else {
		m.recent[m.count%recentLimit] = e
	}
	m.count++
	m.target.Updated = time.Now()
}

func (m *monitor) observe(f frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.current
	switch f.Type {
	case "session_info_update":
		if f.Title != "" {
			m.target.Name = f.Title
		}
		return
	case "config_update":
		if f.Model.ID != "" {
			m.target.Model = f.Model.selector()
		}
		m.target.Effort = f.ThinkingLevel
		return
	case "agent_start":
		if !t.active() {
			t = m.begin()
		}
		t.invoked = true
	}
	if !t.active() {
		return
	}
	e := event{Event: f.Type}
	switch f.Type {
	case "agent_start", "agent_end", "auto_compaction_start", "auto_compaction_end", "auto_retry_start", "auto_retry_end":
		// Even a terminal-looking agent_end can be followed by async work.
	case "message_update":
		if f.AssistantMessageEvent.Type != "text_delta" {
			return
		}
		e.Text = f.AssistantMessageEvent.Delta
	case "message_end":
		var msg struct {
			Role, StopReason, ErrorMessage string
			Content                        []struct{ Type, Text string }
		}
		if json.Unmarshal(f.Message, &msg) != nil || msg.Role != "assistant" {
			return
		}
		var text strings.Builder
		for _, b := range msg.Content {
			if b.Type == "text" {
				text.WriteString(b.Text)
			}
		}
		e.Text = text.String()
		if e.Text != "" {
			t.text = e.Text
			m.latestReply = t
		}
		switch msg.StopReason {
		case "aborted":
			t.failure = "aborted"
		case "error":
			t.failure = msg.ErrorMessage
			if t.failure == "" {
				t.failure = "OMP assistant request failed"
			}
			e.Failed = true
		default:
			t.failure = ""
		}
	case "extension_error":
		if t.review != nil && !t.invoked && f.ExtensionPath == "custom-command:review" {
			t.review.err = fmt.Errorf("OMP /review: %s", f.failure())
		}
		return
	case "command_output":
		if t.review == nil && f.Text != "" {
			t.text, e.Text = f.Text, f.Text
			m.latestReply = t
		}
	case "tool_execution_start":
		e.Tool, e.Text = f.ToolName, f.Intent
		if e.Text == "" {
			var args struct{ Command, Path string }
			if json.Unmarshal(f.Args, &args) == nil {
				e.Text = args.Command
				if e.Text == "" {
					e.Text = args.Path
				}
			}
		}
		t.tools++
	case "tool_execution_end":
		e.Tool, e.Failed = f.ToolName, f.IsError
		if f.IsError {
			t.failed++
		}
	case "notice":
		_ = json.Unmarshal(f.Message, &e.Text)
		e.Failed = f.Level == "error"
	case "response", "prompt_result":
		if f.ID != t.id {
			return
		}
		if f.Type == "response" {
			if t.invoked {
				return
			}
			if !f.Success {
				t.failure = f.failure()
				m.finish("failed")
			} else {
				var ack struct{ AgentInvoked *bool }
				if json.Unmarshal(f.Data, &ack) == nil && ack.AgentInvoked != nil && !*ack.AgentInvoked {
					m.finish("completed")
				}
			}
			return
		}
		if f.Status == "error" {
			t.failure = f.failure()
			e.Text, e.Failed = t.failure, true
		} else if f.Status == "aborted" {
			t.failure = "aborted"
		}
		// A pre-dispatch failure or local command may never open a run,
		// so no session_settled is owed in that case.
		if !t.invoked && f.SessionSettled && (!f.AgentInvoked || f.Status != "completed") {
			m.record(e)
			m.settle()
			return
		}
	case "session_settled":
		m.record(e)
		m.settle()
		return
	default:
		return
	}
	m.record(e)
}

func (m *monitor) settle() {
	switch m.current.failure {
	case "":
		m.finish("completed")
	case "aborted":
		m.finish("interrupted")
	default:
		m.finish("failed")
	}
}

func (m *monitor) snapshot(t *turn) control.Result {
	target := m.target
	out := control.Result{"threadId": target.ID, "name": target.Name, "cwd": target.Cwd, "model": target.Model, "effort": target.Effort, "pid": target.PID, "threadStatus": "idle", "activeTurnId": nil, "finished": true}
	if t == nil || t.status == "" {
		return out
	}
	out["turnId"], out["turnStatus"] = t.id, t.status
	if t.active() {
		out["threadStatus"], out["activeTurnId"], out["finished"] = "active", t.id, false
	}
	if t.status == "failed" {
		out["error"] = t.failure
	}
	return out
}

func (m *monitor) events(start, end, turns, limit, chars int) ([]event, int) {
	first := max(start, end-limit, m.count-len(m.recent))
	out := make([]event, 0, max(0, end-first))
	for i := first; i < end; i++ {
		e := m.recent[i%recentLimit]
		if turns > 0 && e.number <= m.current.number-turns {
			continue
		}
		e.Text = clip(e.Text, chars)
		out = append(out, e)
	}
	return out, first - start
}

func (m *monitor) query(ctx context.Context, r control.Request) (control.Result, error) {
	m.mu.Lock()
	t, cursor := m.current, m.count
	watch := r.Command == "watch"
	if watch && r.WaitStart && !t.active() {
		t = m.next
	}
	if (r.Command == "wait" || watch) && (t.active() || t == m.next) {
		m.mu.Unlock()
		var timer <-chan time.Time
		if r.Wait > 0 {
			timer = time.After(r.Wait)
		}
		select {
		case <-t.done:
		case <-timer:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	out := m.snapshot(t)
	switch r.Command {
	case "status":
		out["launch"] = m.launch
		out["recent"], _ = m.events(0, m.count, r.Turns, r.Last, r.Chars)
		if t != nil {
			out["lastTurn"] = control.Result{"id": t.id, "status": t.status}
		}
	case "watch":
		end := m.count
		if t == nil {
			end = cursor
		} else if t.status == "" {
			out["finished"] = false
		} else if !t.active() {
			end = max(cursor, t.end)
		}
		out["events"], out["droppedEvents"] = m.events(cursor, end, 0, r.MaxEvents, r.Chars)
	case "result", "wait":
		// Keep liveness and activeTurnId tied to the worker, but attribute
		// the latest reply to its actual turn even during a follow-up.
		if r.Command == "result" && m.latestReply != nil {
			t = m.latestReply
			out["turnId"], out["turnStatus"] = t.id, t.status
		}
		out["text"] = nil
		if t != nil {
			if t.text != "" {
				out["text"] = t.text
			}
			if t.review != nil {
				out["target"] = t.review.target
				if t.status == "completed" {
					out["review"] = t.text
				}
			}
			out["commands"], out["failedCount"] = t.tools, t.failed
		}
	}
	return out, nil
}
