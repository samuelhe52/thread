package history

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	ompEditHeader   = regexp.MustCompile(`(?m)^@@:open[ \t]+([^\r\n]+)`)
	ompLegacyHeader = regexp.MustCompile(`(?m)^\[([^\]#\r\n]+)(?:#[^\]\r\n]*)?\]`)
)

func ompSkillPrompt(r map[string]any) string {
	if r["type"] != "custom_message" || r["customType"] != "skill-prompt" || r["attribution"] != "user" {
		return ""
	}
	// The expanded content includes the skill instructions, not just what the user typed.
	return str(object(r["details"])["prompt"])
}

func ompTyped(r map[string]any) bool {
	if r["type"] == "message" {
		return object(r["message"])["role"] == "user"
	}
	return ompSkillPrompt(r) != ""
}

func ompTool(block map[string]any, cwd string) *Item {
	name := first(str(block["name"]), "?")
	args := object(block["arguments"])
	if args == nil {
		args = map[string]any{}
	}
	path := str(args["path"])
	intent := first(str(args["i"]), str(block["intent"]))
	item := &Item{Kind: "tool", ID: str(block["id"]), Name: name, Input: toolJSON(args), Pending: true}
	switch name {
	case "bash":
		item.Line = "$ " + str(args["command"])
	case "edit":
		item.Diff = str(args["input"])
		matches := ompEditHeader.FindAllStringSubmatch(item.Diff, -1)
		if len(matches) == 0 {
			matches = ompLegacyHeader.FindAllStringSubmatch(item.Diff, -1)
		}
		var paths []string
		for _, match := range matches {
			if !slices.Contains(paths, match[1]) {
				paths = append(paths, match[1])
			}
		}
		if path != "" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
		for _, p := range paths {
			change := Change{Path: toolPath(cwd, p), Op: "edit"}
			if !slices.Contains(item.Files, change) {
				item.Files = append(item.Files, change)
			}
		}
		item.Line = "edit " + strings.Join(paths, ", ")
	case "read", "write", "ast_edit":
		item.Line = name + " " + path
		if name != "read" && path != "" {
			op := "edit"
			if name == "write" {
				op = "write"
			}
			p, _, _ := strings.Cut(path, ":")
			item.Files = []Change{{Path: toolPath(cwd, p), Op: op}}
		}
		if name == "write" {
			item.Diff = writeDiff(str(args["content"]))
		}
	case "grep", "glob":
		item.Line = strings.TrimRight(name+" "+str(args["pattern"])+" "+path, " \t\r\n")
	case "task":
		item.Line = "task " + Clip1(str(args["context"]), 80)
	default:
		if path == "" {
			path = toolArgument(args, "i")
		}
		item.Line = strings.TrimRight(name+" "+path, " \t\r\n")
	}
	if intent != "" && !strings.Contains(item.Line, intent) {
		item.Line += "  — " + intent
	}
	return item
}

func parseOMP(th *Thread) error {
	rows, err := Rows(th.Entry.Path)
	if err != nil {
		return err
	}
	rows = activeRows(rows, "id", "parentId", "", ompTyped)
	pending := make(map[string]*Item)
	var lifecycle string
	for _, r := range rows {
		ts := th.rowTime(r["timestamp"])
		switch str(r["type"]) {
		case "session":
			th.Cwd = first(str(r["cwd"]), th.Cwd)
		case "title", "title_change":
			th.Title = first(str(r["title"]), th.Title)
		case "model_change":
			th.Model = first(str(r["model"]), th.Model)
		case "thinking_level_change":
			th.Effort = first(str(r["thinkingLevel"]), th.Effort)
		case "custom":
			kind := str(r["customType"])
			switch kind {
			case "session_activation", "session_exit":
				lifecycle = kind
			default:
				if strings.Contains(kind, "attachment") {
					data := r["data"]
					if data == nil {
						data = r["content"]
					}
					th.addAttachment(kind + ": " + Clip1(toolJSON(data), 120))
				}
			}
		case "custom_message":
			if prompt := ompSkillPrompt(r); prompt != "" {
				th.addPrompt(ts, "user", prompt, 0)
			}
		case "reset_boundary":
			th.addNote(ts, "[context reset]")
			th.Compactions++
		case "message":
			ompMessage(th, ts, object(r["message"]), pending)
		}
	}
	ompStatus(th, lifecycle)
	return nil
}

func ompMessage(th *Thread, ts time.Time, msg map[string]any, pending map[string]*Item) {
	content := msg["content"]
	switch str(msg["role"]) {
	case "user":
		text, images := cleanUserText(textOf(content)), imageCount(content)
		if text != "" || images > 0 {
			th.addPrompt(ts, "user", text, images)
		}
	case "assistant":
		th.Model = first(str(msg["model"]), th.Model)
		for _, v := range array(content) {
			block := object(v)
			switch str(block["type"]) {
			case "text":
				if text := strings.TrimSpace(str(block["text"])); text != "" {
					th.addItem(ts, &Item{Kind: "assistant", Text: text})
				}
			case "toolCall":
				item := ompTool(block, th.Cwd)
				pending[item.ID] = item
				th.addItem(ts, item)
			}
		}
		stop := str(msg["stopReason"])
		if last := th.lastTurn(); last != nil {
			last.End = time.Time{}
		}
		if last := th.lastTurn(); last != nil && stop != "" && stop != "toolUse" {
			last.End = ParseTime(msg["completedAt"])
			if last.End.IsZero() {
				last.End = ts
			}
			if stop == "stop" || stop == "end_turn" {
				stop = "completed"
			}
			last.Status = stop
		}
	case "toolResult":
		id := str(msg["toolCallId"])
		if item := pending[id]; item != nil {
			delete(pending, id)
			item.Pending = false
			item.Output = textOf(content)
			item.HasFailed, item.Failed = true, msg["isError"] == true
		}
	}
}

func ompStatus(th *Thread, lifecycle string) {
	last := th.lastTurn()
	age := time.Since(th.Entry.Mtime)
	switch {
	case lifecycle == "session_exit":
		th.Status, th.StatusDetail = "closed", "session exited"
		if last != nil && last.Status == "open" {
			last.Status = "interrupted"
		}
	case last != nil && last.Status == "open":
		if age < runningWindow {
			th.Status, th.StatusDetail = "running?", "unfinished turn (updated "+Ago(th.Entry.Mtime)+")"
		} else {
			last.Status = "unfinished"
			th.Status, th.StatusDetail = "stalled?", "last turn never finished and no session exit was recorded"
		}
	default:
		th.Status, th.StatusDetail = "idle", "last turn completed"
		if age >= 24*time.Hour {
			th.Status = "idle?"
		}
		if lifecycle == "session_activation" {
			th.StatusDetail = "no session exit recorded; the session may still be open"
		}
	}
}
