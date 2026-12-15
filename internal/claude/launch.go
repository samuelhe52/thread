package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

const handoff = "nothing will notify you when this session settles; run `next` to wait for it"

var efforts = []string{"low", "medium", "high", "xhigh", "max"}

func models() control.Result {
	var aliases []control.Result
	for _, name := range []string{"fable", "opus", "sonnet", "haiku"} {
		aliases = append(aliases, control.Result{"id": name, "efforts": efforts})
	}
	return control.Result{"models": aliases, "efforts": efforts,
		"serviceTiers": control.Result{"priority": "Fast mode (fastMode setting)", "default": "standard speed"},
		"note":         "aliases resolve to the latest model of each family; full model ids are also accepted. Fast mode applies only to models that support it"}
}

func settings(r control.Request) (control.Result, error) {
	out := control.Result{}
	// Process parents before children regardless of Go's map iteration order.
	for _, key := range slices.Sorted(maps.Keys(r.Config)) {
		node := out
		parts := strings.Split(key, ".")
		for _, part := range parts[:len(parts)-1] {
			if part == "" {
				return nil, fmt.Errorf("-c %s: empty key component", key)
			}
			child, exists := node[part]
			if !exists {
				node[part] = control.Result{}
			} else if object(child) == nil {
				return nil, fmt.Errorf("-c %s: %s is already set to a non-object value", key, part)
			}
			node = object(node[part])
		}
		leaf := parts[len(parts)-1]
		if leaf == "" {
			return nil, fmt.Errorf("-c %s: empty key component", key)
		}
		value := r.Config[key]
		if m := object(value); m != nil {
			value = cloneObject(m)
		}
		node[leaf] = value
	}
	if r.Tier != "" {
		out["fastMode"] = r.Tier == "priority"
	}
	// Persist env in the job's native settings, including across daemon respawns.
	if len(r.Env) != 0 {
		if _, ok := out["env"]; !ok {
			out["env"] = control.Result{}
		}
		env := object(out["env"])
		if env == nil {
			return nil, fmt.Errorf("--env conflicts with a non-object env setting")
		}
		for k, v := range r.Env {
			env[k] = v
		}
	}
	return out, nil
}

// Dotted overrides may extend JSON objects without mutating the caller's config.
func cloneObject(m control.Result) control.Result {
	out := maps.Clone(m)
	for k, v := range out {
		if nested := object(v); nested != nil {
			out[k] = cloneObject(nested)
		}
	}
	return out
}

func launchArgs(r control.Request) ([]string, error) {
	if r.Effort != "" && !slices.Contains(efforts, r.Effort) {
		return nil, fmt.Errorf("invalid Claude effort %q; choose %s", r.Effort, strings.Join(efforts, ", "))
	}
	if r.Level != "" && !slices.Contains(efforts, r.Level) {
		return nil, fmt.Errorf("invalid review level %q; choose %s", r.Level, strings.Join(efforts, ", "))
	}
	if r.Tier != "" && r.Tier != "default" && r.Tier != "priority" {
		return nil, fmt.Errorf("invalid Claude tier %q; choose default or priority", r.Tier)
	}
	switch r.PermissionMode {
	case "", "acceptEdits", "auto", "bypassPermissions", "manual", "dontAsk", "plan":
	default:
		return nil, fmt.Errorf("invalid Claude permission mode %q", r.PermissionMode)
	}
	args := []string{"--bg"}
	for _, flag := range [][2]string{{"--permission-mode", r.PermissionMode}, {"--model", r.Model}, {"--effort", r.Effort}, {"--agent", r.Definition}, {"--append-system-prompt", r.AppendSystemPrompt}, {"--name", r.Name}} {
		if flag[1] != "" {
			args = append(args, flag[0], flag[1])
		}
	}
	if r.CompactAt != 0 {
		if r.CompactAt < 100000 {
			return nil, fmt.Errorf("Claude auto-compaction requires at least 100000 tokens")
		}
		args = append(args, "--autocompact", strconv.Itoa(r.CompactAt))
	}
	for _, list := range []struct {
		flag   string
		values []string
	}{{"--add-dir", r.AddDirs}, {"--allowedTools", r.AllowedTools}, {"--disallowedTools", r.DisallowedTools}, {"--tools", r.Tools}} {
		if len(list.values) != 0 {
			args = append(args, list.flag)
			args = append(args, list.values...)
		}
	}
	config, err := settings(r)
	if err != nil {
		return nil, err
	}
	if len(config) != 0 {
		data, err := json.Marshal(config)
		if err != nil {
			return nil, fmt.Errorf("Claude settings: %w", err)
		}
		args = append(args, "--settings", string(data))
	}
	return append(args, "--", r.Message), nil
}

// A resumed session may write into another project directory. Compare turn IDs, not offsets.
func newTurn(ctx context.Context, tr *transcript, previous []turn, deadline time.Time) (string, error) {
	limit := time.Now().Add(30 * time.Second)
	if !deadline.IsZero() && deadline.Before(limit) {
		limit = deadline
	}
	known := make(map[string]bool, len(previous))
	for _, t := range previous {
		known[t.id] = true
	}
	for {
		first := len(tr.turns)
		if err := tr.read(); err != nil {
			return "", err
		}
		for _, t := range tr.turns[first:] {
			if t.id != "" && !known[t.id] {
				return t.id, nil
			}
		}
		if time.Until(limit) <= 0 {
			return "", nil
		}
		if err := pause(ctx, min(poll(), time.Second, time.Until(limit))); err != nil {
			return "", err
		}
	}
}

func start(ctx context.Context, r control.Request) (control.Result, error) {
	var target control.Result
	if r.Command == "review" {
		r.Message, target = reviewPrompt(r)
		r.Name = cmp.Or(r.Name, "thread-review")
		r.Tier = cmp.Or(r.Tier, "default")
	}
	if strings.TrimSpace(r.Message) == "" {
		return nil, fmt.Errorf("empty message")
	}
	if info, err := os.Stat(r.Cwd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("--cwd %s is not a directory", r.Cwd)
	}
	args, err := launchArgs(r)
	if err != nil {
		return nil, err
	}
	began := time.Now()
	s, err := launch(ctx, r.Cwd, args)
	if err != nil {
		return nil, err
	}
	tr := &transcript{id: s.ID}
	var deadline time.Time
	if r.Wait > 0 || r.Command == "review" {
		deadline = time.Now().Add(r.Wait)
	}
	id, err := newTurn(ctx, tr, nil, deadline)
	if err != nil {
		return nil, err
	}
	out := control.Result{"threadId": s.ID, "shortId": s.Short, "name": nullable(cmp.Or(s.Name, r.Name)), "cwd": cmp.Or(s.Cwd, r.Cwd),
		"turnId": nullable(id), "model": nullable(cmp.Or(r.Model, s.Model, tr.model)), "effort": nullable(cmp.Or(r.Effort, s.Effort)),
		"permissionMode": r.PermissionMode, "attach": "claude attach " + s.ref(), "resume": "claude --resume " + s.ID}
	if r.Command == "review" {
		out["target"] = target
		return waitReview(ctx, r, s, tr, began, deadline, out)
	}
	if r.Wait == 0 {
		out["note"] = handoff
		return out, nil
	}
	result, err := waitFor(ctx, r, s, tr, deadline, 0)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, result)
	if out["model"] == nil {
		out["model"] = nullable(tr.model)
	}
	return out, nil
}
