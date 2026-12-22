package history

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	agyUserRequest  = regexp.MustCompile(`(?s)<USER_REQUEST>\n?(.*?)\n?</USER_REQUEST>`)
	agyOutputHeader = regexp.MustCompile(`^(?:Step Id: \d+\n)?Created At: [^\n]*\n(?:Completed At: [^\n]*\n)?`)
	agyExitCode     = regexp.MustCompile(`^Command exited with code (-?\d+)\.`)
)

func agyPrompt(content string) string {
	matches := agyUserRequest.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return content
	}
	var b strings.Builder
	for i, m := range matches {
		if i != 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(m[1])
	}
	return b.String()
}

func agyTool(call map[string]any, cwd string, compact bool) *Item {
	name := first(str(call["name"]), "?")
	args := object(call["args"])
	if args == nil {
		args = map[string]any{}
	}
	if compact {
		// Each argument is separately encoded. A truncated one is still
		// useful as plain text, so decode only complete values.
		for key, v := range args {
			var decoded any
			if s, ok := v.(string); ok && json.Unmarshal([]byte(s), &decoded) == nil {
				args[key] = decoded
			}
		}
	}
	path := first(str(args["Path"]), str(args["TargetFile"]))
	item := &Item{Kind: "tool", Name: name, Input: toolJSON(args), Pending: true}
	if name == "run_command" {
		item.Line = "$ " + str(args["CommandLine"])
		return item
	}
	detail := first(path, str(args["query"]), str(args["toolSummary"]))
	if detail == "" {
		detail = toolArgument(args, "")
	}
	item.Line = strings.TrimRight(name+" "+detail, " \t\r\n")
	if path == "" {
		return item
	}
	switch name {
	case "write_file", "write_to_file":
		item.Files = []Change{{Path: toolPath(cwd, path), Op: "write"}}
		item.Diff = editDiff("", first(str(args["Content"]), str(args["CodeContent"])))
	case "edit_file", "replace_file_content", "multi_replace_file_content":
		item.Files = []Change{{Path: toolPath(cwd, path), Op: "edit"}}
		edits := array(args["Edits"])
		if len(edits) == 0 {
			edits = array(args["ReplacementChunks"])
		}
		if len(edits) == 0 {
			edits = []any{args}
		}
		var diffs []string
		for _, v := range edits {
			if e := object(v); e != nil {
				old, ok := e["Target"]
				if !ok {
					old = e["TargetContent"]
				}
				newText, ok := e["Replacement"]
				if !ok {
					newText = e["ReplacementContent"]
				}
				diffs = append(diffs, editDiff(str(old), str(newText)))
			}
		}
		item.Diff = strings.Join(diffs, "\n")
	}
	return item
}

func agyStepIndex(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), float64(int(x)) == x
	case json.Number:
		i, err := x.Int64()
		return int(i), err == nil
	}
	return 0, false
}

// Steps arrive in completion order and can be rewritten. Without a full set
// of numeric indices there is no reliable way to reorder them.
func agyOrderedSteps(rows []map[string]any) []map[string]any {
	ordered, prev := true, 0
	for i, r := range rows {
		idx, ok := agyStepIndex(r["step_index"])
		if !ok {
			return rows
		}
		if i > 0 && idx <= prev {
			ordered = false
		}
		prev = idx
	}
	if ordered {
		return rows
	}
	steps := make(map[int]map[string]any, len(rows))
	for _, r := range rows {
		idx, _ := agyStepIndex(r["step_index"])
		steps[idx] = r
	}
	rows = rows[:0]
	for _, idx := range slices.Sorted(maps.Keys(steps)) {
		rows = append(rows, steps[idx])
	}
	return rows
}

func parseAgy(th *Thread) error {
	info := Peek(th.Entry)
	th.Title, th.Cwd = info.Title, info.Cwd
	if th.Title == "" {
		th.Title = Clip1(info.Prompt, 80)
	}
	th.addRelation(str(AgySummary(th.ID)["parent_conversation_id"]), "parent")
	var rows []map[string]any
	compact := false
	for _, name := range slices.Sorted(maps.Keys(th.Entry.Files)) {
		path := th.Entry.Files[name]
		compact = filepath.Base(path) == "transcript.jsonl" || filepath.Base(filepath.Dir(path)) == "transcript"
		if err := EachRow(path, func(r map[string]any) { rows = append(rows, r) }); err != nil {
			return err
		}
	}
	if compact {
		th.Notes = append(th.Notes, "Only the compact AGY transcript is available; arguments and output may be truncated.")
	}
	parseAgySteps(th, agyOrderedSteps(rows), compact)
	th.Status, th.StatusDetail = "unknown", "no turns"
	if last := th.lastTurn(); last != nil {
		th.StatusDetail = "last turn " + last.Status
	}
	return nil
}

func parseAgySteps(th *Thread, rows []map[string]any, compact bool) {
	pending := make(map[int]*Item)
	for pos, r := range rows {
		idx, ok := agyStepIndex(r["step_index"])
		if !ok {
			idx = pos
		}
		status := str(r["status"])
		ts := th.rowTime(r["created_at"])
		text, media := str(r["content"]), array(r["media"])
		switch str(r["type"]) {
		case "USER_INPUT":
			prompt := agyPrompt(text)
			if str(r["source"]) == "USER_IMPLICIT" {
				th.addNote(ts, prompt)
			} else {
				th.newTurn(ts, "user", "")
				th.addItem(ts, &Item{Kind: "user", Text: prompt, Images: len(media), HasImages: true})
			}
		case "PLANNER_RESPONSE":
			th.Model = first(str(r["model"]), th.Model)
			calls := array(r["tool_calls"])
			// A background result can continue the turn after a final reply.
			if last := th.lastTurn(); last != nil {
				last.agyEnd = agyStep{}
				if status != "" && status != "RUNNING" && (status != "DONE" || len(calls) == 0) {
					last.agyEnd = agyStep{index: idx, kind: agyPlannerStep, created: ts}
				}
			}
			if text != "" {
				th.addItem(ts, &Item{Kind: "assistant", Text: text, Final: len(calls) == 0, HasFinal: true})
			}
			for i, v := range calls {
				item := agyTool(object(v), th.Cwd, compact)
				pending[idx+i+1] = item
				th.addItem(ts, item)
			}
			switch status {
			case "ERROR", "INVALID", "CANCELED", "INTERRUPTED":
				th.addNote(ts, first(str(r["error"]), status))
				if status == "ERROR" || status == "INVALID" {
					th.lastTurn().Status = "error"
				} else {
					th.lastTurn().Status = "interrupted"
				}
			case "DONE":
				if len(calls) == 0 && th.lastTurn() != nil {
					th.lastTurn().Status = "completed"
				}
			}
		case "ERROR_MESSAGE":
			th.addNote(ts, first(str(r["error"]), text, "AGY error"))
			th.lastTurn().Status = "error"
			th.lastTurn().agyEnd = agyStep{index: idx, kind: agyErrorStep, created: ts}
		case "CHECKPOINT":
			th.Compactions++
			th.addNote(ts, "[context compacted]")
		default:
			if item := pending[idx]; item != nil && str(r["source"]) == "MODEL" {
				delete(pending, idx)
				agyResult(item, text, status, str(r["error"]))
			}
		}
		for _, v := range media {
			a := object(v)
			th.addAttachment(Clip1(first(str(a["uri"]), str(a["mime_type"]), "attachment"), 160))
		}
	}
	// Only confirmed successes count as file changes in AGY.
	for _, item := range pending {
		item.Files, item.Diff = nil, ""
	}
}

func agyResult(item *Item, text, status, errText string) {
	if m := agyOutputHeader.FindStringIndex(text); m != nil {
		text = text[m[1]:]
	}
	item.Output = first(text, errText)
	item.Pending = status == "PENDING" || status == "RUNNING" || status == "WAITING"
	item.HasFailed = true
	item.Failed = status == "ERROR" || status == "INVALID" || status == "CANCELED" || status == "INTERRUPTED"
	if item.Name == "run_command" {
		if m := agyExitCode.FindStringSubmatch(text); m != nil {
			code, _ := strconv.Atoi(m[1])
			item.HasExit, item.Exit = true, &code
			item.Failed = item.Failed || code != 0
		}
	}
	if item.Failed || item.Pending {
		item.Files, item.Diff = nil, ""
	}
}
