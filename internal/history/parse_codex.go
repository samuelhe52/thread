package history

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// CodexRows returns the active segment and the prefixes of its ancestors that
// survived edits, in conversation order. Usage and transcript reads must agree.
func CodexRows(e *Entry) ([]map[string]any, int, error) {
	return codexSegmentRows(e, str(CodexInfo(e.ID)["rollout_path"]))
}

func codexSegmentRows(e *Entry, rollout string) ([]map[string]any, int, error) {
	// The database tracks the active rollout even when a different segment was
	// touched more recently. The index may hold its compressed equivalent.
	var current string
	want := strings.TrimSuffix(filepath.Base(rollout), ".zst")
	for id, path := range e.Files {
		if rollout != "" && strings.TrimSuffix(filepath.Base(path), ".zst") == want {
			current = id
			break
		}
		if path == e.Path {
			current = id
		}
	}
	if current == "" {
		var newest time.Time
		for id, path := range e.Files {
			if mtime := Mtime(path); current == "" || mtime.After(newest) {
				current, newest = id, mtime
			}
		}
	}
	if current == "" {
		return nil, 0, fmt.Errorf("no rollout files for %s", e.ID)
	}
	seen := make(map[string]bool)
	var chain [][]map[string]any
	var limit any
	for current != "" && !seen[current] {
		path, ok := e.Files[current]
		if !ok {
			note := "earlier history is in segment " + current + ", which is not on disk"
			chain = append(chain, []map[string]any{{"type": "_note", "text": note}})
			break
		}
		seen[current] = true
		var rows []map[string]any
		var base map[string]any
		end := number(limit)
		err := EachRow(path, func(r map[string]any) {
			if limit != nil && number(r["ordinal"]) >= end {
				return
			}
			if base == nil && str(r["type"]) == "session_meta" {
				base = object(r["payload"])
			}
			rows = append(rows, r)
		})
		if err != nil {
			return nil, 0, err
		}
		chain = append(chain, rows)
		parent := object(base["history_base"])
		current, limit = str(parent["thread_id"]), parent["end_ordinal_exclusive"]
	}
	if len(chain) == 1 {
		return chain[0], len(seen), nil
	}
	slices.Reverse(chain)
	return slices.Concat(chain...), len(seen), nil
}

func parseCodex(th *Thread) error {
	db := CodexInfo(th.ID)
	rows, segments, err := codexSegmentRows(th.Entry, str(db["rollout_path"]))
	if err != nil {
		return err
	}
	th.Segments = segments
	parseCodexRows(th, rows)
	th.Title = first(str(db["name"]), str(db["title"]), th.Title)
	if utf8.RuneCountInString(th.Title) > 120 {
		th.Title = Clip1(th.Title, 120)
	}
	th.Cwd = first(str(db["cwd"]), th.Cwd)
	th.Branch = first(str(db["git_branch"]), th.Branch)
	th.Model = first(str(db["model"]), th.Model)
	th.Effort = first(str(db["reasoning_effort"]), th.Effort)
	nickname, role := str(db["agent_nickname"]), str(db["agent_role"])
	if nickname != "" || role != "" {
		th.Notes = append(th.Notes, "subagent thread ("+nickname+" "+role+")")
	}
	th.addRelation(str(db["attached_thread_parent_id"]), "parent")
	for _, edge := range CodexEdges(th.ID) {
		th.addRelation(edge.ID, edge.Relation)
	}
	if number(db["archived"]) != 0 || db["archived"] == true {
		th.Notes = append(th.Notes, "archived in Codex")
	}
	last := th.lastTurn()
	mtime := th.Entry.Mtime
	switch {
	case last == nil:
		th.Status, th.StatusDetail = "idle", "no turns"
	case last.Status != "open":
		th.Status, th.StatusDetail = "idle", "last turn "+last.Status
	case time.Since(mtime) < runningWindow:
		th.Status, th.StatusDetail = "running?", "unfinished turn (rollout updated "+Ago(mtime)+")"
	default:
		last.Status = "unfinished"
		th.Status = "stalled?"
		th.StatusDetail = "last turn never completed and the rollout has been quiet since " + FmtTime(mtime, false) + "; the daemon may have stopped"
	}
	return nil
}

func parseCodexRows(th *Thread, rows []map[string]any) {
	// New rollouts also store response_item rows. Reading both streams would
	// duplicate messages, tools and outputs.
	structured := slices.ContainsFunc(rows, func(r map[string]any) bool {
		return str(r["type"]) == "event_msg" && str(object(r["payload"])["type"]) == "item_completed"
	})
	byTurn := make(map[string]*Turn)
	pending := make(map[string]*Item)
	for _, r := range rows {
		kind, p := str(r["type"]), object(r["payload"])
		ts := th.rowTime(r["timestamp"])
		switch kind {
		case "_note":
			th.Notes = append(th.Notes, str(r["text"]))
		case "session_meta":
			th.Cwd = first(th.Cwd, str(p["cwd"]))
			th.Branch = first(th.Branch, str(object(p["git"])["branch"]))
		case "turn_context":
			th.Cwd = first(str(p["cwd"]), th.Cwd)
			th.Model = first(str(p["model"]), th.Model)
			th.Effort = first(str(p["effort"]), str(p["reasoning_effort"]), th.Effort)
		case "event_msg":
			id, event := str(p["turn_id"]), str(p["type"])
			switch event {
			case "task_started":
				byTurn[id] = th.newTurn(ts, "user", id)
			case "task_complete", "turn_aborted":
				turn := byTurn[id]
				if turn == nil {
					turn = th.lastTurn()
				}
				if turn != nil {
					turn.Status = "completed"
					// completed_at is the same moment truncated to a whole second.
					turn.End = ts
					if event == "turn_aborted" {
						turn.Status = "aborted (" + first(str(p["reason"]), "interrupted") + ")"
					}
				}
			case "thread_settings_applied":
				s := object(p["thread_settings"])
				th.Model = first(str(s["model"]), th.Model)
				th.Effort = first(str(s["reasoning_effort"]), str(s["effort"]), th.Effort)
				th.Cwd = first(str(s["cwd"]), th.Cwd)
			case "item_completed":
				codexItem(th, ts, object(p["item"]))
			}
		case "response_item":
			if !structured {
				codexResponse(th, ts, p, pending)
			}
		}
	}
}

func codexCommand(v any) string {
	cmd, ok := v.([]any)
	if !ok {
		return str(v)
	}
	if len(cmd) >= 3 && (str(cmd[1]) == "-lc" || str(cmd[1]) == "-c") {
		return str(cmd[2])
	}
	var b strings.Builder
	for n, arg := range cmd {
		if n != 0 {
			b.WriteByte(' ')
		}
		fmt.Fprint(&b, arg)
	}
	return b.String()
}

func codexItem(th *Thread, ts time.Time, it map[string]any) {
	kind := str(it["type"])
	failed := str(it["status"]) == "failed"
	switch kind {
	case "UserMessage":
		var parts []string
		images := 0
		for _, v := range array(it["content"]) {
			block := object(v)
			typ := str(block["type"])
			if typ == "text" || typ == "Text" {
				parts = append(parts, str(block["text"]))
			} else if strings.Contains(strings.ToLower(typ), "image") {
				images++
				th.addAttachment(first(str(block["path"]), str(block["url"]), str(block["image_url"]), "pasted image"))
			}
		}
		if text := strings.TrimSpace(strings.Join(parts, "\n")); text != "" || images > 0 {
			last := th.lastTurn()
			th.addItem(ts, &Item{Kind: "user", Text: text, Images: images, HasImages: true, Steer: last != nil && turnHasKind(last, "user")})
		}
	case "AgentMessage":
		if text := strings.TrimSpace(textOf(it["content"])); text != "" {
			th.addItem(ts, &Item{Kind: "assistant", Text: text, Final: str(it["phase"]) == "final_answer", HasFinal: true})
		}
	case "CommandExecution":
		cmd := codexCommand(it["command"])
		item := &Item{Kind: "tool", Name: "shell", Line: "$ " + cmd, Input: cmd, Output: str(it["aggregated_output"]), HasExit: true, HasFailed: true, Failed: failed}
		if it["exit_code"] != nil {
			code := number(it["exit_code"])
			item.Exit, item.Failed = &code, failed || code != 0
		}
		th.addItem(ts, item)
	case "FileChange":
		th.addItem(ts, codexPatch(it, th.Cwd))
	case "McpToolCall":
		name := "mcp " + str(it["server"]) + "." + str(it["tool"])
		args := it["arguments"]
		out := str(it["result"])
		if res := object(it["result"]); res != nil {
			out = textOf(res["content"])
		}
		th.addItem(ts, &Item{Kind: "tool", Name: name, Line: strings.TrimRight(name+" "+toolArgument(object(args), ""), " \t\r\n"), Input: toolJSON(args), Output: out, HasFailed: true, Failed: failed})
	case "Extension":
		name, query := first(str(it["kind"]), "extension"), str(it["query"])
		if query == "" {
			query = toolArgument(object(it["action"]), "")
		}
		th.addItem(ts, &Item{Kind: "tool", Name: name, Line: strings.TrimRight(name+" "+query, " \t\r\n"), Input: toolJSON(it)})
	case "ImageView":
		path := strings.TrimPrefix(str(it["path"]), "file://")
		th.addAttachment(path)
		th.addItem(ts, &Item{Kind: "tool", Name: "view_image", Line: "view image " + path, Input: path})
	case "SubAgentActivity":
		id := str(it["agent_thread_id"])
		th.addRelation(id, "subagent")
		th.addItem(ts, &Item{Kind: "tool", Name: "subagent", Line: "subagent " + id + " (" + str(it["kind"]) + ")", Input: toolJSON(it)})
	case "ExitedReviewMode":
		th.addItem(ts, &Item{Kind: "assistant", Text: codexReview(object(it["review_output"]), th.Cwd), Final: true, HasFinal: true})
	case "EnteredReviewMode":
		th.addNote(ts, "[review mode: "+first(str(it["user_facing_hint"]), str(object(it["target"])["type"]))+"]")
	case "ContextCompaction":
		th.Compactions++
		th.addNote(ts, "[context compacted]")
	case "Reasoning":
		return
	default:
		name, input := first(kind, "item"), toolJSON(it)
		if len(input) > 2000 {
			n := 0
			for i := range input {
				if n == 2000 {
					input = strings.Clone(input[:i])
					break
				}
				n++
			}
		}
		th.addItem(ts, &Item{Kind: "tool", Name: name, Line: name, Input: input})
	}
}

func codexPatch(it map[string]any, cwd string) *Item {
	changes := object(it["changes"])
	paths := make([]string, 0, len(changes))
	for path := range changes {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	item := &Item{Kind: "tool", Name: "patch", Input: strings.Join(paths, " "), Output: str(it["stdout"]) + str(it["stderr"]), Failed: str(it["status"]) == "failed", HasFailed: true}
	var diff strings.Builder
	for i, path := range paths {
		change := object(changes[path])
		op := str(change["type"])
		if str(change["move_path"]) != "" {
			op = "move"
		} else if op != "add" && op != "delete" {
			op = "edit"
		}
		item.Files = append(item.Files, Change{Path: path, Op: op})
		paths[i] = Rel(path, cwd)
		if i > 0 {
			diff.WriteByte('\n')
		}
		diff.WriteString(first(str(change["unified_diff"]), str(change["content"])))
	}
	item.Diff = diff.String()
	item.Line = "patch " + strings.Join(paths, ", ")
	return item
}

func codexReview(output map[string]any, cwd string) string {
	findings := array(output["findings"])
	var b strings.Builder
	fmt.Fprintf(&b, "Review findings (%d):", len(findings))
	for _, v := range findings {
		f := object(v)
		loc := object(f["code_location"])
		lines := object(loc["line_range"])
		fmt.Fprintf(&b, "\n- %s (%s", str(f["title"]), Rel(str(loc["absolute_file_path"]), cwd))
		if start := number(lines["start"]); start != 0 {
			fmt.Fprintf(&b, ":%d", start)
			if end := number(lines["end"]); end != 0 && end != start {
				fmt.Fprintf(&b, "-%d", end)
			}
		}
		b.WriteString(")\n  ")
		b.WriteString(strings.TrimSpace(str(f["body"])))
	}
	if explanation := str(output["overall_explanation"]); explanation != "" {
		b.WriteByte('\n')
		b.WriteString(explanation)
	}
	return b.String()
}

// Older rollouts expose response items, not item_completed events.
func codexResponse(th *Thread, ts time.Time, p map[string]any, pending map[string]*Item) {
	kind, id := str(p["type"]), str(p["call_id"])
	switch kind {
	case "message":
		role := str(p["role"])
		if role != "user" && role != "assistant" {
			return
		}
		text := strings.TrimSpace(textOf(p["content"]))
		if text == "" {
			return
		}
		if role == "user" {
			for _, prefix := range [...]string{"<environment_context>", "<user_instructions>", "# AGENTS.md", "<permissions"} {
				if strings.HasPrefix(text, prefix) {
					return
				}
			}
			if last := th.lastTurn(); last == nil || len(last.Items) != 0 {
				th.newTurn(ts, "user", "")
			}
		}
		th.addItem(ts, &Item{Kind: role, Text: text})
	case "function_call", "custom_tool_call", "local_shell_call":
		name := first(str(p["name"]), kind)
		var arg string
		for _, key := range [...]string{"arguments", "input", "action"} {
			v := p[key]
			if arg = str(v); arg != "" {
				break
			}
			if len(object(v)) > 0 || len(array(v)) > 0 {
				arg = toolJSON(v)
				break
			}
		}
		item := &Item{Kind: "tool", ID: id, Name: name, Line: name + " " + arg, Input: arg, Pending: true}
		pending[id] = item
		th.addItem(ts, item)
	case "function_call_output", "custom_tool_call_output":
		if item := pending[id]; item != nil {
			item.Pending = false
			item.Output = textOf(p["output"])
			delete(pending, id)
		}
	}
}
