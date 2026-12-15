package codex

import (
	"fmt"
	"maps"

	"github.com/samuelhe52/thread/internal/control"
)

func (c *client) wait(r control.Request, saved settings) (object, error) {
	reply, err := c.resume(r.ID, saved)
	if err != nil {
		return nil, err
	}
	turns, err := c.turns(r.ID, 1, "notLoaded")
	if err != nil {
		return nil, err
	}
	out := object{"threadId": r.ID, "turnId": nil}
	if reply.Model != "" {
		out["model"] = reply.Model
	}
	if reply.ReasoningEffort != "" {
		out["effort"] = reply.ReasoningEffort
	}
	if waiting(reply.Thread.Status) {
		if len(turns) != 0 && turns[0].Status == "inProgress" {
			out["turnId"] = turns[0].ID
		}
		return blocked(out), nil
	}
	if len(turns) == 0 {
		s := stream{id: r.ID, stopOnBlock: true, chars: r.Chars}
		s.drain(c)
		if s.blocked {
			if len(s.errors) != 0 {
				out["errors"] = s.errors
			}
			return blocked(out), nil
		}
		out["finished"] = true
		out["note"] = "thread has no turns"
		return out, nil
	}
	return c.waitTurn(r, out, turns[0].ID, turns[0].Status != "inProgress")
}

func blocked(out object) object {
	out["finished"] = false
	out["threadStatus"] = "blocked"
	out["note"] = "Codex is waiting for approval or input. Respond in a Codex client, then wait again."
	return out
}

func (c *client) waitTurn(r control.Request, out object, turnID string, done bool) (object, error) {
	review := r.Command == "review"
	out["turnId"] = turnID
	s := stream{id: r.ID, turnID: turnID, chars: r.Chars, stopOnBlock: !review}
	s.drain(c)
	done = done || s.completed != nil
	// A turn can finish before we subscribe. Check the durable status before
	// blocking and again on timeout, without disconnecting an inline review.
	if !done && !review && !s.blocked {
		var err error
		done, err = c.ended(r.ID, turnID)
		if err != nil {
			return out, err
		}
	}
	if !done {
		if err := s.listen(c, r.Wait); err != nil {
			return out, err
		}
		done = s.completed != nil
		if !done && !review && !s.blocked {
			var err error
			done, err = c.ended(r.ID, turnID)
			if err != nil {
				return out, err
			}
		}
	}
	if s.completed == nil {
		s.drain(c)
	}
	out["finished"] = done || s.completed != nil
	if len(s.errors) != 0 {
		out["errors"] = s.errors
	}
	if !done && s.completed == nil {
		if s.blocked {
			return blocked(out), nil
		}
		if review {
			out["note"] = fmt.Sprintf("review did not finish within %s and was interrupted when the client disconnected", r.Wait)
		} else {
			out["note"] = fmt.Sprintf("turn still running after %s; it keeps running. Run `thread wait %s` again, or `watch` for live events", r.Wait, r.ID)
		}
		return out, nil
	}
	c.collect = false
	turns, err := c.turns(r.ID, 3, "full")
	if err != nil {
		return out, err
	}
	// Never substitute the newest turn: another client may have queued work.
	t := turn{ID: turnID}
	for _, candidate := range turns {
		if candidate.ID == turnID {
			t = candidate
			break
		}
	}
	if s.completed != nil {
		if status := str(s.completed["status"]); status != "" {
			t.Status = status
		}
		if e := s.completed["error"]; e != nil {
			t.Error = e
		}
		if len(t.Items) == 0 {
			for _, i := range list(s.completed["items"]) {
				t.Items = append(t.Items, obj(i))
			}
		}
	}
	maps.Copy(out, summarizeTurn(t, r.Chars))
	if review {
		out["review"] = out["text"]
		delete(out, "text")
	}
	return out, nil
}
