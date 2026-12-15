package claude

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func expired(deadline time.Time) bool { return !deadline.IsZero() && time.Until(deadline) <= 0 }

func sleepUntil(ctx context.Context, d time.Duration, deadline time.Time) error {
	if !deadline.IsZero() {
		d = min(d, time.Until(deadline))
	}
	return pause(ctx, d)
}

// Poll without letting a slow CLI invocation outlive the caller's wait budget.
func refresh(ctx context.Context, s *session, deadline time.Time) error {
	pollCtx := ctx
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		pollCtx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	current, err := lookup(pollCtx, s.ID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if expired(deadline) {
			return nil
		}
		return err
	}
	*s = current
	return nil
}

// After launch, agents can report idle before showing busy. Do not mark a just-opened
// turn interrupted during this window, even if the requested wait is shorter.
func settle(ctx context.Context, s *session, tr *transcript, deadline time.Time, waitStart bool) (bool, error) {
	graceUntil := time.Now().Add(grace())
	initial := len(tr.turns)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := tr.read(); err != nil {
			return false, err
		}
		state := s.activity()
		if working(state) || len(tr.turns) > initial {
			waitStart = false
		}
		if state == "blocked" {
			return false, nil
		}
		if !working(state) && !waitStart {
			// The process can go idle just before the final records reach disk.
			if state == "idle" && tr.activeID() != "" {
				if err := sleepUntil(ctx, min(poll(), 500*time.Millisecond), deadline); err != nil {
					return false, err
				}
				if err := tr.read(); err != nil {
					return false, err
				}
			}
			if state != "idle" || tr.activeID() == "" || time.Now().After(graceUntil) {
				tr.settle(state)
				return true, nil
			}
		}
		if expired(deadline) {
			return false, nil
		}
		d := poll()
		if waitStart {
			d = min(d, time.Second)
		}
		if err := sleepUntil(ctx, d, deadline); err != nil {
			return false, err
		}
		if err := refresh(ctx, s, deadline); err != nil {
			return false, err
		}
	}
}

func waitFor(ctx context.Context, r control.Request, s session, tr *transcript, deadline time.Time, first int) (control.Result, error) {
	// Launching may have spent several seconds discovering the first turn.
	if r.Command == "start" && !expired(deadline) {
		if err := refresh(ctx, &s, deadline); err != nil {
			return nil, err
		}
	}
	waitStart := r.Command == "start" && tr.current() == nil && s.activity() == "idle"
	done, err := settle(ctx, &s, tr, deadline, waitStart)
	if err != nil {
		return nil, err
	}
	state := s.activity()
	if !done && state != "blocked" {
		out := control.Result{"threadId": s.ID, "finished": false, "threadStatus": state, "turnId": nil,
			"note": fmt.Sprintf("session still working after %s; it keeps running. Run `thread wait %s` again, or `watch` for live events", r.Wait, s.ID)}
		if t := tr.current(); t != nil {
			out["turnId"] = nullable(t.id)
		}
		return out, nil
	}
	out := summarize(tr.turns[first:], r.Chars)
	out["threadId"], out["threadStatus"], out["finished"] = s.ID, state, done
	if state == "blocked" {
		out["errors"] = append(array(out["errors"]), s.blocker())
	} else if len(tr.turns) == 0 {
		out["note"] = "thread has no turns"
	}
	return out, nil
}

func watch(ctx context.Context, r control.Request, s session, tr *transcript, deadline time.Time) (control.Result, error) {
	state := s.activity()
	out := control.Result{"threadId": s.ID, "name": nullable(s.Name), "threadStatus": state, "activeTurnId": nil}
	if !working(state) && state != "blocked" && !r.WaitStart {
		out["finished"], out["events"], out["note"] = true, []control.Result{}, "no active turn; see `status` or `result`"
		return out, nil
	}
	// Bound memory independently of the watch duration and event rate.
	limit := max(1, r.MaxEvents)
	events := []control.Result{}
	dropped := 0
	tr.emit = func(event control.Result) {
		if event["event"] != "serverRequest" {
			clipFields(event, r.Chars)
		}
		if len(events) < limit {
			events = append(events, event)
			return
		}
		events[dropped%limit] = event
		dropped++
	}
	done, err := settle(ctx, &s, tr, deadline, r.WaitStart)
	if err != nil {
		return nil, err
	}
	state = s.activity()
	if state == "blocked" {
		tr.emit(s.blocker())
	}
	if start := dropped % limit; start != 0 {
		slices.Reverse(events[:start])
		slices.Reverse(events[start:])
		slices.Reverse(events)
	}
	out["threadStatus"], out["finished"], out["activeTurnId"] = state, done, nullable(tr.activeID())
	out["events"], out["droppedEvents"] = events, dropped
	return out, nil
}
