package history

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	claudeExitCode      = regexp.MustCompile(`^\s*(?:Error: )?Exit code (\d+)`)
	claudeCommandStream = regexp.MustCompile(`</?local-command-std(?:out|err)>`)
	claudeImageSource   = regexp.MustCompile(`\[Image: source: ([^\]]+)\]`)
	claudeTaskSummary   = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	claudeTaskStatus    = regexp.MustCompile(`(?s)<status>(.*?)</status>`)
)

func claudeTyped(row map[string]any) bool {
	if str(row["type"]) != "user" || row["isMeta"] == true {
		return false
	}
	content := object(row["message"])["content"]
	if blocks, ok := content.([]any); ok {
		return !slices.ContainsFunc(blocks, func(v any) bool { return str(object(v)["type"]) == "tool_result" })
	}
	return str(content) != "" || len(object(content)) > 0
}

func claudeTool(block map[string]any) *Item {
	name := first(str(block["name"]), "?")
	in := object(block["input"])
	if in == nil {
		in = map[string]any{}
	}
	item := &Item{Kind: "tool", ID: str(block["id"]), Name: name, Input: toolJSON(in), Pending: true}
	path := first(str(in["file_path"]), str(in["notebook_path"]))
	switch name {
	case "Bash":
		item.Line = "$ " + str(in["command"])
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		if path == "" {
			break
		}
		op := "edit"
		switch name {
		case "Edit":
			item.Diff = editDiff(str(in["old_string"]), str(in["new_string"]))
		case "MultiEdit":
			var diffs []string
			for _, v := range array(in["edits"]) {
				e := object(v)
				diffs = append(diffs, editDiff(str(e["old_string"]), str(e["new_string"])))
			}
			item.Diff = strings.Join(diffs, "\n")
		case "Write":
			op = "write"
			body := str(in["content"])
			item.Diff = fmt.Sprintf("(whole file, %d lines)\n", strings.Count(body, "\n")+1) + writeDiff(body)
		}
		item.Files = []Change{{Path: path, Op: op}}
		item.Line = strings.ToLower(name) + " " + path
	case "Read":
		item.Line = "read " + path
		if n := number(in["offset"]); n != 0 {
			item.Line += ":" + strconv.Itoa(n)
		}
	case "Grep", "Glob":
		item.Line = strings.TrimRight(strings.ToLower(name)+" "+str(in["pattern"])+" "+str(in["path"]), " \t\r\n")
	case "WebFetch":
		item.Line = "fetch " + str(in["url"])
	case "WebSearch":
		item.Line = "search " + str(in["query"])
	case "Agent", "Task":
		item.Line = "agent " + str(in["subagent_type"]) + ": " + str(in["description"])
	case "Skill":
		item.Line = strings.TrimRight("skill "+str(in["skill"])+" "+str(in["args"]), " \t\r\n")
	}
	if item.Line == "" {
		if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
			server, tool, _ := strings.Cut(rest, "__")
			name = "mcp " + server + "." + tool
		}
		item.Line = strings.TrimRight(name+" "+toolArgument(in, ""), " \t\r\n")
	}
	return item
}

// Claude wraps tool results in user messages. Even an unmatched result is
// synthetic and must not split the conversation into another user turn.
func claudeResults(pending map[string]*Item, content any) bool {
	found := false
	for _, v := range array(content) {
		b := object(v)
		if str(b["type"]) != "tool_result" {
			continue
		}
		found = true
		id := str(b["tool_use_id"])
		if item := pending[id]; item != nil {
			delete(pending, id)
			item.Pending = false
			item.Output = textOf(b["content"])
			item.HasFailed, item.Failed = true, b["is_error"] == true
			if match := claudeExitCode.FindStringSubmatch(item.Output); match != nil {
				code, _ := strconv.Atoi(match[1])
				item.Exit, item.HasExit = &code, true
				item.Failed = item.Failed || code != 0
			}
		}
	}
	return found
}

func claudeUser(th *Thread, ts time.Time, row map[string]any, content any) {
	text := cleanUserText(textOf(content))
	images := imageCount(content)
	switch {
	case text == "" && images == 0:
		return
	case row["isCompactSummary"] == true || strings.HasPrefix(text, "This session is being continued from a previous conversation"):
		th.addItem(ts, &Item{Kind: "note", Text: "[context compacted; summary: " + Clip1(text, 600) + "]", Full: text})
		return
	case strings.HasPrefix(text, "<local-command-caveat>"):
		return
	case strings.HasPrefix(text, "<local-command-stdout>"), strings.HasPrefix(text, "<local-command-stderr>"):
		if body := strings.TrimSpace(claudeCommandStream.ReplaceAllString(text, "")); body != "" {
			th.addNote(ts, "[command output] "+Clip1(body, 300))
		}
		return
	}
	for _, match := range claudeImageSource.FindAllStringSubmatch(text, -1) {
		th.addAttachment(strings.TrimSpace(match[1]))
		if len(match[0]) == len(text) && len(th.Turns) != 0 {
			return // Path of a pasted image already counted with the preceding message.
		}
	}
	switch {
	case strings.HasPrefix(text, "<task-notification>"):
		if m := claudeTaskSummary.FindStringSubmatch(text); m != nil {
			text = m[1]
		} else if m := claudeTaskStatus.FindStringSubmatch(text); m != nil {
			text = m[1]
		}
		th.newTurn(ts, "notification", "")
		th.addNote(ts, "[background task notification] "+Clip1(text, 300))
	case strings.HasPrefix(text, "[Request interrupted"):
		th.addNote(ts, "[interrupted by the user]")
		th.lastTurn().Status = "interrupted"
		th.lastTurn().End = ts
	case strings.HasPrefix(text, "/"):
		th.addPrompt(ts, "command", text, images)
	default:
		th.addPrompt(ts, "user", text, images)
	}
}

func parseClaude(th *Thread) error {
	rows, err := Rows(th.Entry.Path)
	if err != nil {
		return err
	}
	rows = activeRows(rows, "uuid", "parentUuid", "logicalParentUuid", claudeTyped)
	pending := make(map[string]*Item)
	var custom, agent, ai string
	for _, r := range rows {
		ts := th.rowTime(r["timestamp"])
		th.Cwd = first(str(r["cwd"]), th.Cwd)
		if branch := str(r["gitBranch"]); branch != "" && branch != "HEAD" {
			th.Branch = branch
		}
		kind := str(r["type"])
		switch kind {
		case "custom-title":
			custom = str(r["customTitle"])
		case "agent-name":
			agent = str(r["agentName"])
		case "ai-title":
			ai = str(r["aiTitle"])
		case "pr-link":
			if url := str(r["prUrl"]); url != "" && !slices.Contains(th.PRs, url) {
				th.PRs = append(th.PRs, url)
			}
		case "continued-in":
			th.addRelation(str(r["continuedInSessionId"]), "continued in")
		}
		if r["isSidechain"] == true {
			continue
		}
		msg := object(r["message"])
		content := msg["content"]
		switch kind {
		case "user":
			if !claudeResults(pending, content) && r["isMeta"] != true {
				claudeUser(th, ts, r, content)
			}
		case "attachment":
			a := object(r["attachment"])
			if str(a["type"]) == "queued_command" && (str(a["prompt"]) != "" || len(array(a["prompt"])) != 0 || len(object(a["prompt"])) != 0) {
				th.addItem(ts, &Item{Kind: "user", Text: cleanUserText(textOf(a["prompt"])), Queued: true})
			}
		case "assistant":
			if model := str(msg["model"]); model != "" && model != "<synthetic>" {
				th.Model = model
			}
			th.Effort = first(str(r["effort"]), th.Effort)
			// VS Code and desktop sessions often lack turn_duration. A reply after
			// end_turn means the turn went on, for example because of a stop hook.
			if last := th.lastTurn(); last != nil {
				last.End = time.Time{}
				if str(msg["stop_reason"]) == "end_turn" {
					last.End = ts
				}
			}
			if r["isApiErrorMessage"] == true || r["error"] != nil && r["error"] != false && r["error"] != "" {
				detail := textOf(content)
				if detail == "" {
					detail = fmt.Sprint(r["error"])
				}
				th.addNote(ts, "[API error] "+Clip1(detail, 300))
				continue
			}
			for _, v := range array(content) {
				b := object(v)
				switch str(b["type"]) {
				case "text":
					if text := strings.TrimSpace(str(b["text"])); text != "" {
						th.addItem(ts, &Item{Kind: "assistant", Text: text})
					}
				case "tool_use":
					item := claudeTool(b)
					pending[item.ID] = item
					th.addItem(ts, item)
				}
			}
		case "system":
			switch str(r["subtype"]) {
			case "compact_boundary":
				th.Compactions++
			case "turn_duration", "local_command":
				if last := th.lastTurn(); last != nil {
					if last.Status == "open" {
						last.Status = "completed"
					}
					if r["subtype"] == "turn_duration" {
						last.End = ts
					}
				}
			}
		}
	}
	th.Title = first(custom, agent, ai)
	claudeStatus(th, ClaudeRegistry()[th.ID])
	return nil
}

func claudeStatus(th *Thread, reg map[string]any) {
	last := th.lastTurn()
	if reg != nil {
		kind := first(str(reg["kind"]), "session")
		status := str(reg["status"])
		switch status {
		case "busy":
			th.Status, th.StatusDetail = "running", kind+" session is working"
		case "waiting":
			th.Status, th.StatusDetail = "waiting", kind+" session is waiting on a person"
		default:
			th.Status = "open"
			if status == "idle" {
				th.Status = "idle"
			}
			th.StatusDetail = fmt.Sprintf("%s session is open (pid %v)", kind, reg["pid"])
		}
		if last != nil && last.Status == "open" {
			switch status {
			case "idle":
				last.Status = "completed"
			case "waiting":
				last.Status = "waiting"
			case "busy":
			default:
				if !last.End.IsZero() {
					last.Status = "completed"
				}
			}
		}
		th.Title = first(th.Title, str(reg["name"]))
		return
	}
	th.Status, th.StatusDetail = "closed", "no live process"
	if last != nil {
		if last.Status == "open" && !last.End.IsZero() {
			last.Status = "completed"
		}
		if last.Status == "open" {
			if time.Since(th.Entry.Mtime) <= runningWindow {
				th.Status, th.StatusDetail = "running?", "last turn has no end marker and the file changed recently"
				return
			}
			last.Status = "interrupted"
		}
		th.StatusDetail += "; last turn " + last.Status
	}
}
