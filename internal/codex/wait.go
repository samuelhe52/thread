package codex

import (
	"fmt"
	"maps"
	"time"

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
	// At launch the newest stored turn may be missing, provisionally
	// interrupted or even the previous reply. Only bind to a known live ID.
	if len(turns) > 0 && turns[0].Status == "inProgress" {
		return c.waitTurn(r, out, turns[0].ID, false)
	}
	if reply.Thread.Status["type"] != "active" {
		live, err := c.readThread(r.ID)
		if err != nil {
			return out, err
		}
		if waiting(live.Status) {
			return blocked(out), nil
		}
		if live.Status["type"] != "active" {
			if len(turns) > 0 {
				return c.waitTurn(r, out, turns[0].ID, true)
			}
			s := stream{id: r.ID, stopOnBlock: true}
			s.drain(c)
			if s.blocked {
				if len(s.errors) > 0 {
					out["errors"] = s.errors
				}
				return blocked(out), nil
			}
			out["finished"], out["note"] = true, "thread has no turns"
			return out, nil
		}
	}
	return c.waitTurn(r, out, "", false)
}

func blocked(out object) object {
	out["finished"] = false
	out["threadStatus"] = "blocked"
	out["note"] = "Codex is waiting for approval or input. Respond in a Codex client, then wait again."
	return out
}

func (c *client) waitTurn(r control.Request, out object, turnID string, done bool) (object, error) {
	review := r.Command == "review"
	out["turnId"] = optional(turnID)
	s := stream{id: r.ID, turnID: turnID, chars: r.Chars, stopOnBlock: !review}
	s.drain(c)
	done = done || s.completed != nil
	// A newly launched turn is already subscribed. Its initial history can
	// be missing or say interrupted before the first message reaches disk.
	// Only a separate wait needs to reconcile an existing turn with history.
	if !done && r.Command == "wait" && !s.blocked {
		var err error
		done, err = s.reconcile(c)
		if err != nil {
			return out, err
		}
		if !done && r.Wait > 0 && !s.blocked {
			// Reserve a small part of the same budget for a missed event.
			// If still active afterwards, listen through the actual deadline.
			deadline, _ := c.ctx.Deadline()
			left := time.Until(deadline)
			if beforeCheck := left - min(left/10, 250*time.Millisecond); beforeCheck > 0 {
				if err := s.listen(c, beforeCheck); err != nil {
					return out, err
				}
				if s.completed == nil && !s.blocked {
					done, err = s.reconcile(c)
					if err != nil {
						return out, err
					}
				}
			}
		}
	}
	if !done && s.completed == nil && !s.blocked {
		duration := r.Wait
		if r.Command == "wait" {
			duration = 0
		} // Run owns the absolute deadline.
		if err := s.listen(c, duration); err != nil {
			return out, err
		}
	}
	if s.completed != nil {
		s.turnID = str(s.completed["id"])
	}
	turnID = s.turnID
	out["turnId"] = optional(turnID)
	out["finished"] = done || s.completed != nil
	if len(s.errors) != 0 {
		out["errors"] = s.errors
	}
	if !done && s.completed == nil {
		if s.blocked {
			return blocked(out), nil
		}
		if review {
			out["note"] = fmt.Sprintf("review timed out after %s and may still be running; check `thread status %s` before starting another review", r.Wait, r.ID)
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
