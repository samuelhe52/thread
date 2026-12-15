package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func reviewPrompt(r control.Request) (string, control.Result) {
	prompt := "/code-review"
	if r.Level != "" {
		prompt += " " + r.Level
	}
	switch {
	case r.Base != "":
		return prompt + " " + r.Base, control.Result{"type": "baseBranch", "branch": r.Base}
	case r.Commit != "":
		return prompt + " " + r.Commit + "^!", control.Result{"type": "commit", "sha": r.Commit}
	case r.Instructions != "":
		return prompt + " " + r.Instructions, control.Result{"type": "custom", "instructions": r.Instructions}
	default:
		return prompt, control.Result{"type": "uncommittedChanges"}
	}
}

// The skill runs as a forked agent. Its text and ReportFindings belong to the
// newest matching skill log, not to the parent or any other agent in the tree.
func reviewOutput(path string, since time.Time, includePartial bool) (control.Result, error) {
	if path == "" {
		return nil, nil
	}
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	const marker = ".forked-skill.json"
	var best string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), marker) {
			continue
		}
		base := filepath.Join(dir, strings.TrimSuffix(entry.Name(), marker))
		info, err := os.Stat(base + ".jsonl")
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		data, err := os.ReadFile(base + marker)
		var meta struct{ SkillName string }
		if err != nil || json.Unmarshal(data, &meta) != nil || meta.SkillName != "code-review" {
			continue
		}
		best, since = base, info.ModTime()
	}
	if best == "" {
		return nil, nil
	}
	var meta struct{ Finished bool }
	if data, err := os.ReadFile(best + ".meta.json"); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	if !meta.Finished && !includePartial {
		return nil, nil
	}
	out := control.Result{"reviewFinished": meta.Finished}
	var offset int64
	err = readRecords(best+".jsonl", &offset, meta.Finished, func(row control.Result) {
		if row["type"] != "assistant" {
			return
		}
		for _, part := range array(object(row["message"])["content"]) {
			block := object(part)
			if block["type"] == "text" && strings.TrimSpace(str(block["text"])) != "" {
				out["review"] = block["text"]
			} else if block["type"] == "tool_use" && block["name"] == "ReportFindings" {
				if findings := object(block["input"])["findings"]; findings != nil {
					out["findings"] = findings
				}
			}
		}
	})
	return out, err
}

func waitReview(ctx context.Context, r control.Request, s session, tr *transcript, began, deadline time.Time, out control.Result) (control.Result, error) {
	graceUntil := time.Now().Add(grace())
	for {
		if err := tr.read(); err != nil {
			return out, err
		}
		review, err := reviewOutput(tr.path, began, false)
		if err != nil {
			return out, err
		}
		if err := refresh(ctx, &s, deadline); err != nil {
			return out, err
		}
		state := s.activity()
		out["finished"], out["threadStatus"] = false, state
		switch {
		case state == "blocked":
			out["errors"] = []control.Result{s.blocker()}
			return out, nil
		case review != nil:
			// Don't let the parent begin acting on the review notification.
			if s.PID != 0 {
				if err := s.stop(ctx); err != nil {
					return out, err
				}
				out["threadStatus"] = "notLoaded"
			}
			maps.Copy(out, review)
			out["finished"] = true
			return out, nil
		case state == "notLoaded" || (state == "idle" && time.Now().After(graceUntil)):
			out["note"] = "the session ended without code-review output; see `thread status` for what it did"
			out["text"] = summarize(tr.turns[max(0, len(tr.turns)-1):], r.Chars)["text"]
			return out, nil
		case expired(deadline):
			out["note"] = fmt.Sprintf("review still running after %s; run `thread wait %s`, then `thread result %s`", r.Wait, s.ID, s.ID)
			return out, nil
		}
		if err := sleepUntil(ctx, poll(), deadline); err != nil {
			return out, err
		}
	}
}
