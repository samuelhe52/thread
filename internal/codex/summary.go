package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/samuelhe52/thread/internal/control"
	"github.com/samuelhe52/thread/internal/history"
)

func clip(v any, chars int) any {
	s, ok := v.(string)
	if !ok || chars <= 0 || len(s) <= chars {
		return v
	}
	i := len(s)
	for ; i > 0 && chars > 0; chars-- {
		_, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
	}
	if i == 0 {
		return s
	}
	// A watch can retain this tail long after the original output is gone.
	return strings.Clone(s[i:])
}

func summarizeItem(item object, chars int, start bool) object {
	out := object{"type": item["type"]}
	switch item["type"] {
	case "agentMessage", "userMessage":
		if start {
			return out
		}
		text := item["text"]
		if text == nil {
			var parts []string
			for _, part := range list(item["content"]) {
				if m := obj(part); m != nil {
					parts = append(parts, str(m["text"]))
				}
			}
			text = strings.Join(parts, " ")
		}
		out["text"] = clip(text, chars)
	case "fileChange":
		if !start {
			out["status"] = item["status"]
		}
		paths := []string{}
		for _, change := range list(item["changes"]) {
			paths = append(paths, str(obj(change)["path"]))
		}
		out["paths"] = paths
	default:
		keys := []string{"command", "server", "tool", "query", "status", "exitCode", "durationMs", "aggregatedOutput", "error"}
		if start {
			keys = keys[:4]
		}
		for _, key := range keys {
			if v := item[key]; v != nil {
				out[key] = clip(v, chars)
			}
		}
	}
	return out
}

type turn struct {
	ID, Status string
	DurationMS *int64
	Error      any
	Items      []object
}

// The app-server returns newest first, even when it omits item bodies.
func (c *client) turns(id string, limit int, view string) ([]turn, error) {
	var page struct{ Data []turn }
	err := c.call("thread/turns/list", object{"threadId": id, "limit": limit, "itemsView": view}, &page)
	var rpc *rpcError
	if errors.As(err, &rpc) && strings.Contains(rpc.Message, "is not materialized yet; thread/turns/list is unavailable before first user message") {
		return nil, nil
	}
	return page.Data, err
}

func (c *client) activeTurn(id string) (string, error) {
	turns, err := c.turns(id, 1, "notLoaded")
	if err != nil {
		return "", err
	}
	if len(turns) != 0 && turns[0].Status == "inProgress" {
		return turns[0].ID, nil
	}
	return "", nil
}

func (s *stream) reconcile(c *client) (bool, error) {
	turns, err := c.turns(s.id, 5, "notLoaded")
	if err != nil {
		return false, err
	}
	s.drain(c)
	if s.completed != nil || s.blocked {
		return s.completed != nil, nil
	}
	for _, t := range turns {
		if s.turnID != "" && t.ID != s.turnID {
			continue
		}
		if t.Status == "inProgress" {
			s.turnID = t.ID
			return false, nil
		}
		live, err := c.readThread(s.id)
		if err != nil {
			return false, err
		}
		s.drain(c)
		if s.completed != nil {
			return true, nil
		}
		if waiting(live.Status) {
			s.blocked = true
		}
		if s.blocked || live.Status["type"] == "active" {
			return false, nil
		}
		s.turnID = t.ID
		return true, nil
	}
	return false, nil
}

// The RPC describes the current policy, not what the last turn actually ran
// with. Only decode turn contexts and skip oversized tool output lines.
func lastTurnPermissions(path string) object {
	if path == "" {
		return nil
	}
	f, err := history.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var last object
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadSlice('\n')
		if bytes.Contains(line, []byte(`"turn_context"`)) {
			if err == bufio.ErrBufferFull {
				prefix := bytes.Clone(line)
				var tail []byte
				tail, err = r.ReadBytes('\n')
				line = append(prefix, tail...)
			}
			var row struct {
				Type    string
				Payload object
			}
			if json.Unmarshal(line, &row) == nil && row.Type == "turn_context" {
				last = row.Payload
			}
		}
		for err == bufio.ErrBufferFull {
			_, err = r.ReadSlice('\n')
		}
		if err != nil {
			break
		}
	}
	if len(last) == 0 {
		return nil
	}
	return object{"turnId": last["turn_id"], "approvalPolicy": last["approval_policy"], "approvalsReviewer": last["approvals_reviewer"], "sandbox": last["sandbox_policy"]}
}

func (c *client) status(r control.Request, saved settings) (object, error) {
	th, err := c.readThread(r.ID)
	if err != nil {
		return nil, err
	}
	turns, err := c.turns(r.ID, r.Turns, "full")
	if err != nil {
		return nil, err
	}
	recent := []object{}
	for _, t := range turns {
		for _, item := range slices.Backward(t.Items) {
			if len(recent) == r.Last {
				break
			}
			entry := summarizeItem(item, r.Chars, false)
			entry["turn"] = t.ID
			recent = append(recent, entry)
		}
		if len(recent) == r.Last {
			break
		}
	}
	slices.Reverse(recent)
	var last object
	var active string
	if len(turns) != 0 {
		t := turns[0]
		last = object{"id": t.ID, "status": t.Status, "error": t.Error, "durationMs": t.DurationMS}
		if t.Status == "inProgress" {
			active = t.ID
		}
	}
	return object{"threadId": r.ID, "name": optional(th.Name), "threadStatus": th.Status,
		"model": optional(th.Model), "effort": optional(th.ReasoningEffort), "cwd": optional(th.Cwd),
		"pinnedSandbox": saved["sandbox"], "pinnedApprovalPolicy": saved["approvalPolicy"], "pinnedApprovalsReviewer": saved["approvalsReviewer"],
		"requestedCompactAt":  obj(saved["config"])["model_auto_compact_token_limit"],
		"lastTurnPermissions": lastTurnPermissions(th.Path), "activeTurnId": optional(active), "lastTurn": last, "recent": recent,
		"note": "items of an in-progress turn may not appear until it ends; use `watch` for live events"}, nil
}

func (c *client) result(id string) (object, error) {
	turns, err := c.turns(id, 5, "full")
	if err != nil {
		return nil, err
	}
	for _, t := range turns {
		for _, i := range slices.Backward(t.Items) {
			if i["type"] == "agentMessage" {
				return object{"threadId": id, "turnId": t.ID, "turnStatus": t.Status, "text": i["text"]}, nil
			}
		}
	}
	return object{"threadId": id, "turnId": nil, "text": nil}, nil
}

func summarizeTurn(t turn, chars int) object {
	var text, review any
	var commands, failed int
	failures := []object{}
	files := map[string]bool{}
	for _, item := range slices.Backward(t.Items) {
		switch item["type"] {
		case "agentMessage":
			if text == nil {
				text = item["text"]
			}
		case "exitedReviewMode":
			if review == nil {
				review = item["review"]
			}
		case "commandExecution":
			commands++
			if code, ok := item["exitCode"].(float64); ok && code != 0 {
				failed++
				if len(failures) < 5 {
					failures = append(failures, object{"command": clip(item["command"], 300), "exitCode": code, "output": clip(item["aggregatedOutput"], chars)})
				}
			}
		case "fileChange":
			for _, change := range list(item["changes"]) {
				if path := str(obj(change)["path"]); path != "" {
					files[path] = true
				}
			}
		}
	}
	slices.Reverse(failures)
	if text == nil {
		text = review
	}
	paths := make([]string, 0, len(files))
	paths = slices.AppendSeq(paths, maps.Keys(files))
	slices.Sort(paths)
	out := object{"turnId": t.ID, "turnStatus": t.Status, "text": text, "commands": commands,
		"failedCount": failed, "failedCommands": failures, "filesChanged": paths}
	if t.Error != nil {
		out["error"] = t.Error
	}
	return out
}
