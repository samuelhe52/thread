package codex

import (
	"slices"
	"strings"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func relevant(m message) bool {
	if m.ID != nil {
		return true
	}
	switch m.Method {
	case "item/started", "item/completed", "turn/started", "turn/completed", "error", "warning", "thread/status/changed", "model/rerouted", "thread/compacted":
		return true
	}
	return false
}

func event(m message, chars int) object {
	if m.ID != nil {
		return object{"event": "serverRequest", "method": m.Method, "note": "the daemon is waiting on a client for this; thread does not answer it"}
	}
	p := m.Params
	switch m.Method {
	case "item/started", "item/completed":
		i := obj(p["item"])
		start := m.Method == "item/started"
		if start && (i["type"] == "reasoning" || i["type"] == "userMessage") {
			return nil
		}
		e := summarizeItem(i, chars, start)
		e["event"] = strings.TrimPrefix(m.Method, "item/")
		return e
	case "turn/completed":
		t := obj(p["turn"])
		return object{"event": "turnCompleted", "turnId": t["id"], "status": t["status"], "error": t["error"]}
	case "turn/started":
		return object{"event": "turnStarted", "turnId": obj(p["turn"])["id"]}
	}
	e := object{"event": m.Method}
	for k, v := range p {
		if k != "threadId" {
			e[k] = clip(v, chars)
		}
	}
	return e
}

type stream struct {
	id, turnID           string
	chars, maxEvents     int
	completed            object
	stopOnBlock, blocked bool
	errors, events       []object
	total                int
}

// Keep only the watch tail, or just errors while waiting. A review can emit
// completions for inner turns, so never finish on an unrelated turn id.
func (s *stream) accept(m message) {
	if tid := str(m.Params["threadId"]); tid != "" && tid != s.id {
		return
	}
	if s.stopOnBlock && (m.ID != nil || m.Method == "thread/status/changed" && waiting(obj(m.Params["status"]))) {
		s.blocked = true
	}
	if m.Method == "turn/completed" && m.ID == nil {
		t := obj(m.Params["turn"])
		if s.turnID == "" || t["id"] == s.turnID {
			s.completed = t
		}
	}
	if s.maxEvents == 0 {
		if m.Method == "error" || m.ID != nil {
			s.errors = append(s.errors, event(m, s.chars))
		}
		return
	}
	e := event(m, s.chars)
	if e == nil {
		return
	}
	if len(s.events) < s.maxEvents {
		s.events = append(s.events, e)
	} else {
		s.events[s.total%s.maxEvents] = e
	}
	s.total++
}

func (s *stream) drain(c *client) {
	for _, m := range c.pending {
		s.accept(m)
		if s.completed != nil {
			break
		}
	}
	c.pending = nil
}

func (s *stream) listen(c *client, duration time.Duration) error {
	s.drain(c)
	var deadline <-chan time.Time
	if duration > 0 {
		timer := time.NewTimer(duration)
		defer timer.Stop()
		deadline = timer.C
	}
	for s.completed == nil && !s.blocked {
		m, err := c.receive(deadline)
		if err == errTimeout {
			return nil
		}
		if err != nil {
			return err
		}
		if relevant(m) {
			s.accept(m)
		}
	}
	return nil
}

func (c *client) watch(r control.Request, saved settings) (object, error) {
	th, err := c.readThread(r.ID)
	if err != nil {
		return nil, err
	}
	if _, err := c.resume(r.ID, saved); err != nil {
		return nil, err
	}
	active, err := c.activeTurn(r.ID)
	if err != nil {
		return nil, err
	}
	if active == "" && !r.WaitStart {
		return object{"threadId": r.ID, "activeTurnId": nil, "finished": true, "events": []object{}, "note": "no active turn; see `status` or `result`"}, nil
	}
	s := stream{id: r.ID, turnID: active, chars: r.Chars, maxEvents: r.MaxEvents, events: []object{}}
	if err := s.listen(c, r.Wait); err != nil {
		return nil, err
	}
	if s.completed == nil {
		active, err = c.activeTurn(r.ID)
		if err != nil {
			return nil, err
		}
		s.drain(c)
	}
	done := s.completed != nil || (s.turnID != "" && active != s.turnID)
	if done {
		active = ""
	}
	if s.total > len(s.events) {
		pivot := s.total % len(s.events)
		s.events = slices.Concat(s.events[pivot:], s.events[:pivot])
	}
	return object{"threadId": r.ID, "name": optional(th.Name), "finished": done, "activeTurnId": optional(active), "events": s.events, "droppedEvents": s.total - len(s.events)}, nil
}
