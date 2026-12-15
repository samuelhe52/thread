package codex

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

// Run performs one command on the existing daemon. Launch and review create a
// thread; all other thread operations take an already resolved full id.
func Run(ctx context.Context, r control.Request) (control.Result, error) {
	if r.Command != "wait" || r.Wait == 0 {
		return run(ctx, r)
	}
	// A bounded observation includes connection setup, history and the final
	// summary. Only our own deadline is an ordinary timeout, not cancellation.
	expired := errors.New("wait budget expired")
	ctx, cancel := context.WithTimeoutCause(ctx, r.Wait, expired)
	defer cancel()
	out, err := run(ctx, r)
	if err != nil && context.Cause(ctx) == expired {
		if out == nil {
			out = object{"threadId": r.ID}
		}
		out["finished"] = false
		out["note"] = fmt.Sprintf("wait timed out after %s; run `thread wait %s` again", r.Wait, r.ID)
		return out, nil
	}
	return out, err
}

func run(ctx context.Context, r control.Request) (control.Result, error) {
	if err := validate(r); err != nil {
		return nil, err
	}
	var deadline time.Time
	if r.Command == "queue" {
		deadline = time.Now().Add(r.Previous)
		lock, err := control.LockQueue(ctx, "codex", r.ID, deadline)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
	}
	var saved settings
	switch r.Command {
	case "queue", "status", "wait", "watch":
		var err error
		saved, err = loadThread(r.ID)
		if err != nil {
			return nil, err
		}
	case "release":
		return nil, errors.New("nothing to release: the shared Codex server hosts this thread")
	case "start", "review", "steer", "stop", "result", "models":
	default:
		return nil, fmt.Errorf("unknown Codex command %q", r.Command)
	}
	c, err := connect(ctx, time.Minute, r.Command == "stop" && r.KillProcesses)
	if err != nil {
		return nil, err
	}
	defer c.close()
	switch r.Command {
	case "start", "review":
		return c.launch(r)
	case "queue":
		return c.queue(r, saved, deadline)
	case "steer":
		return c.steer(r)
	case "status":
		return c.status(r, saved)
	case "result":
		return c.result(r.ID)
	case "watch":
		c.collect = true
		return c.watch(r, saved)
	case "wait":
		c.collect = true
		return c.wait(r, saved)
	case "stop":
		return c.stop(r)
	default:
		return c.models()
	}
}

func reviewTarget(r control.Request) object {
	switch {
	case r.Base != "":
		return object{"type": "baseBranch", "branch": r.Base}
	case r.Commit != "":
		return object{"type": "commit", "sha": r.Commit}
	case r.Instructions != "":
		return object{"type": "custom", "instructions": r.Instructions}
	default:
		return object{"type": "uncommittedChanges"}
	}
}

func inference(params object, r control.Request) {
	if r.Model != "" {
		params["model"] = r.Model
	}
	if r.Tier != "" {
		params["serviceTier"] = r.Tier
	}
}

func textInput(text string) []object { return []object{{"type": "text", "text": text}} }

func (c *client) startTurn(r control.Request, s settings, out object) (object, error) {
	var method string
	params := object{"threadId": r.ID}
	if r.Command == "review" {
		method = "review/start"
		params["target"] = reviewTarget(r)
		out["target"] = params["target"]
	} else {
		method = "turn/start"
		params["input"] = textInput(r.Message)
		inference(params, r)
		if r.Effort != "" {
			params["effort"] = r.Effort
		}
		if r.ReasoningSummary != "" {
			params["summary"] = r.ReasoningSummary
		}
		for _, k := range []string{"approvalPolicy", "approvalsReviewer", "sandboxPolicy"} {
			params[k] = s[k]
		}
	}
	c.collect = r.Command == "review" || (r.Command == "start" && r.Wait > 0)
	var reply struct{ Turn turn }
	if err := c.call(method, params, &reply); err != nil {
		var rejection *rpcError
		if errors.As(err, &rejection) {
			return out, fmt.Errorf("submission rejected: %w", err)
		}
		return out, fmt.Errorf("submission outcome unknown; check `thread status %s` before retrying: %w", r.ID, err)
	}
	if reply.Turn.ID == "" {
		return out, fmt.Errorf("%s: submission outcome unknown (missing turn ID); check `thread status %s` before retrying", method, r.ID)
	}
	if r.Role != "" {
		out["role"] = r.Role
	}
	out["turnId"] = reply.Turn.ID
	if !c.collect {
		return out, nil
	}
	return c.waitTurn(r, out, reply.Turn.ID, reply.Turn.Status != "" && reply.Turn.Status != "inProgress")
}

func (c *client) launch(r control.Request) (object, error) {
	s, err := c.launchSettings(r)
	if err != nil {
		return nil, err
	}
	params := s.threadParams()
	params["cwd"] = r.Cwd
	inference(params, r)
	var reply threadReply
	if err := c.call("thread/start", params, &reply); err != nil {
		return nil, err
	}
	r.ID = reply.Thread.ID
	if r.ID == "" {
		return nil, errors.New("thread/start: missing thread id")
	}
	created := object{"threadId": r.ID}
	if reply.Sandbox != nil {
		if err := s.checkPolicy(reply.Sandbox); err != nil {
			return created, fmt.Errorf("thread/start: %w", err)
		}
		s["sandboxPolicy"] = reply.Sandbox
	}
	if err := saveThread(r.ID, s); err != nil {
		return created, err
	}
	if r.Name != "" {
		if err := c.call("thread/name/set", object{"threadId": r.ID, "name": r.Name}, nil); err != nil {
			return created, err
		}
	}
	out := object{"threadId": r.ID, "model": optional(first(reply.Model, r.Model)), "effort": optional(first(r.Effort, reply.ReasoningEffort)),
		"serviceTier": optional(first(reply.ServiceTier, r.Tier)), "sandbox": reply.Sandbox, "approvalPolicy": reply.ApprovalPolicy,
		"approvalsReviewer": optional(reply.ApprovalsReviewer), "cwd": first(reply.Cwd, r.Cwd)}
	return c.startTurn(r, s, out)
}

func (c *client) queue(r control.Request, s settings, deadline time.Time) (object, error) {
	update := r.Sandbox != "" || r.Approval != "" || r.Reviewer != "" || s["sandbox"] == nil || s["approvalPolicy"] == nil || s["approvalsReviewer"] == nil || s["sandboxPolicy"] == nil
	th, err := c.readThread(r.ID)
	if err != nil {
		return nil, err
	}
	if th.Status["type"] == "notLoaded" {
		if _, err := c.resume(r.ID, s); err != nil {
			return nil, err
		}
	}
	// Resume restores only accepted pins. Applying new permissions to the
	// live session here would survive even a rejected turn/start.
	if first(r.Sandbox, str(s["sandbox"])) == "workspace-write" && (s["sandbox"] != "workspace-write" || s["sandboxPolicy"] == nil) {
		policy, err := c.workspacePolicy(th.Cwd, obj(s["config"]))
		if err != nil {
			return nil, err
		}
		s["sandbox"], s["sandboxPolicy"] = "workspace-write", policy
	}
	s.pin(r)
	if err := s.checkPolicy(obj(s["sandboxPolicy"])); err != nil {
		return nil, err
	}
	// turn/start can steer a busy thread. Preserve queue's semantics by waiting
	// for an idle slot without changing a running turn's settings via resume.
	for {
		active, err := c.activeTurn(r.ID)
		if err != nil {
			return nil, err
		}
		if active == "" {
			// An initial rollout can briefly omit the daemon's active turn.
			live, err := c.readThread(r.ID)
			if err != nil {
				return nil, err
			}
			if live.Status["type"] != "active" {
				break
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("a turn is still active after %s; nothing was queued. Use `steer`, `stop`, or retry", r.Previous)
		}
		select {
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		case <-time.After(min(time.Second, remaining)):
		}
	}
	out := object{"threadId": r.ID, "sandbox": s["sandbox"], "approvalPolicy": s["approvalPolicy"], "approvalsReviewer": s["approvalsReviewer"]}
	if model := first(r.Model, th.Model); model != "" {
		out["model"] = model
	}
	if effort := first(r.Effort, th.ReasoningEffort); effort != "" {
		out["effort"] = effort
	}
	if r.Tier != "" {
		out["serviceTier"] = r.Tier
	}
	out, err = c.startTurn(r, s, out)
	if err != nil {
		return out, err
	}
	out["queued"] = true
	if update {
		if err := saveThread(r.ID, s.permissions()); err != nil {
			return out, fmt.Errorf("turn accepted but failed to persist permissions; do not resubmit: %w", err)
		}
	}
	return out, nil
}

func (c *client) steer(r control.Request) (object, error) {
	active, err := c.activeTurn(r.ID)
	if err != nil {
		return nil, err
	}
	if active == "" {
		return nil, errors.New("no active turn to steer; use `queue` to start a new turn")
	}
	params := object{"threadId": r.ID, "expectedTurnId": active, "input": textInput(r.Message)}
	if err := c.call("turn/steer", params, nil); err != nil {
		// Only a daemon rejection proves that nothing was sent. A transport
		// error is ambiguous and must not invite a duplicate submission.
		var rejection *rpcError
		if errors.As(err, &rejection) {
			if now, checkErr := c.activeTurn(r.ID); checkErr == nil && now != active {
				return nil, fmt.Errorf("turn %s ended before the steer arrived and the daemon rejected it; nothing was sent. Use `queue` to start a new turn", active)
			}
		}
		return nil, err
	}
	return object{"threadId": r.ID, "steered": true, "turnId": active}, nil
}

func (c *client) stop(r control.Request) (object, error) {
	out := object{"threadId": r.ID, "interrupted": false, "turnId": nil}
	if r.KillProcesses {
		out["note"] = "Subagents' commands and detached commands may survive."
		th, err := c.readThread(r.ID)
		if err != nil {
			return nil, err
		}
		// An unloaded thread has no terminal manager. Both clean and list
		// would report "thread not found"; don't resume it just to stop it.
		if th.Status["type"] == "notLoaded" {
			out["threadStatus"], out["cleanupRequested"], out["trackedTerminalsEmpty"] = "notLoaded", false, true
			return out, nil
		}
	}
	active, err := c.activeTurn(r.ID)
	if err != nil {
		return nil, err
	}
	if active != "" {
		if err := c.call("turn/interrupt", object{"threadId": r.ID, "turnId": active}, nil); err != nil {
			return nil, err
		}
		out["interrupted"], out["turnId"] = true, active
	}
	if !r.KillProcesses {
		out["note"] = "commands the turn started may still be running; pass --kill-processes to clean up this thread's tracked commands"
		return out, nil
	}
	if err := c.call("thread/backgroundTerminals/clean", object{"threadId": r.ID}, nil); err != nil {
		if active != "" {
			return out, fmt.Errorf("turn already interrupted; Codex terminal cleanup failed: %w", err)
		}
		return out, fmt.Errorf("no turn was interrupted; Codex terminal cleanup failed: %w", err)
	}
	out["cleanupRequested"] = true
	if c.trackedTerminalsEmpty(r.ID) {
		out["trackedTerminalsEmpty"] = true
	}
	return out, nil
}

// Clean acknowledges submission. The first list can race the operation, and
// even an empty list only confirms tracking ended, not that every OS PID exited.
func (c *client) trackedTerminalsEmpty(id string) bool {
	c.timeout = 500 * time.Millisecond // final, best-effort check on this connection
	for attempt := range 2 {
		if attempt > 0 {
			select {
			case <-c.ctx.Done():
				return false
			case <-time.After(20 * time.Millisecond):
			}
		}
		var page struct{ Data []struct{} }
		if err := c.call("thread/backgroundTerminals/list", object{"threadId": id, "limit": 1}, &page); err != nil || page.Data == nil {
			return false
		}
		if len(page.Data) == 0 {
			return true
		}
	}
	return false
}

func (c *client) models() (object, error) {
	params := object{}
	models := []object{}
	for {
		var page struct {
			Data []struct {
				ID, DefaultReasoningEffort string
				IsDefault                  bool
				SupportedReasoningEfforts  []struct{ ReasoningEffort string }
				ServiceTiers               []struct{ ID, Description string }
			}
			NextCursor string
		}
		if err := c.call("model/list", params, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			efforts := make([]string, 0, len(m.SupportedReasoningEfforts))
			for _, e := range m.SupportedReasoningEfforts {
				efforts = append(efforts, e.ReasoningEffort)
			}
			tiers := object{}
			for _, tier := range m.ServiceTiers {
				tiers[tier.ID] = tier.Description
			}
			models = append(models, object{"id": m.ID, "default": m.IsDefault, "efforts": efforts,
				"defaultEffort": m.DefaultReasoningEffort, "serviceTiers": tiers})
		}
		if page.NextCursor == "" {
			break
		}
		params["cursor"] = page.NextCursor
	}
	return object{"models": models, "note": "serviceTier id `priority` is Fast mode; `default` is standard speed"}, nil
}
