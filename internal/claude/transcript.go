package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samuelhe52/thread/internal/control"
)

type turn struct {
	id, origin, status string
	duration           any
	items              []control.Result
}

type transcript struct {
	id, path, cwd, model string
	offset               int64
	turns                []turn
	tools                map[string]control.Result
	emit                 func(control.Result)
}

func transcriptPath(id string) string {
	if id == "" || filepath.Base(id) != id {
		return ""
	}
	projects := filepath.Join(home(), "projects")
	dirs, _ := os.ReadDir(projects)
	var newest time.Time
	var path string
	for _, dir := range dirs {
		candidate := filepath.Join(projects, dir.Name(), id+".jsonl")
		if info, err := os.Stat(candidate); err == nil && info.ModTime().After(newest) {
			path, newest = candidate, info.ModTime()
		}
	}
	return path
}

// Leave an incomplete last line for the next poll. Tool outputs can exceed Scanner's line limit.
func readRecords(path string, offset *int64, complete bool, feed func(control.Result)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if *offset != 0 {
		if _, err := f.Seek(*offset, io.SeekStart); err != nil {
			return err
		}
	}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			if !complete || len(line) == 0 {
				return nil
			}
		} else if err != nil {
			return err
		}
		*offset += int64(len(line))
		var row control.Result
		if json.Unmarshal(line, &row) == nil {
			feed(row)
		}
	}
}

func (tr *transcript) read() error {
	if tr.path == "" {
		tr.path = transcriptPath(tr.id)
	}
	if tr.path == "" {
		return nil
	}
	err := readRecords(tr.path, &tr.offset, false, tr.feed)
	if errors.Is(err, os.ErrNotExist) {
		tr.path = ""
		return nil
	}
	return err
}

func (tr *transcript) current() *turn {
	if len(tr.turns) == 0 {
		return nil
	}
	return &tr.turns[len(tr.turns)-1]
}

func (tr *transcript) activeID() string {
	if t := tr.current(); t != nil && t.status == "inProgress" {
		return t.id
	}
	return ""
}

func (tr *transcript) settle(state string) {
	if t := tr.current(); t != nil && t.status == "inProgress" && state != "active" && state != "blocked" {
		t.status = "interrupted"
	}
}

func str(v any) string            { s, _ := v.(string); return s }
func object(v any) control.Result { m, _ := v.(control.Result); return m }
func array(v any) []any           { a, _ := v.([]any); return a }
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func textOf(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	var parts []string
	for _, part := range array(v) {
		if text, ok := part.(string); ok {
			parts = append(parts, text)
		} else if b := object(part); b["type"] == "text" {
			parts = append(parts, str(b["text"]))
		}
	}
	return strings.Join(parts, "\n")
}

func toolItem(block control.Result) control.Result {
	name, input := str(block["name"]), object(block["input"])
	item := control.Result{"status": "inProgress"}
	switch name {
	case "Bash":
		item["type"], item["command"] = "commandExecution", input["command"]
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		paths := []string{}
		for _, key := range []string{"file_path", "notebook_path"} {
			if path := str(input[key]); path != "" {
				paths = append(paths, path)
			}
		}
		item["type"], item["paths"] = "fileChange", paths
	default:
		if strings.HasPrefix(name, "mcp__") {
			server, tool, _ := strings.Cut(name[5:], "__")
			item["type"], item["server"], item["tool"] = "mcpToolCall", server, tool
		} else {
			item["type"], item["tool"] = "toolCall", name
			for _, key := range []string{"description", "pattern", "query", "url", "file_path", "subagent_type"} {
				if input[key] != nil && input[key] != "" {
					item[key] = input[key]
				}
			}
		}
	}
	return item
}

func (tr *transcript) event(kind string, item control.Result) {
	if tr.emit == nil {
		return
	}
	event := maps.Clone(item)
	event["event"] = kind
	if kind == "started" {
		delete(event, "status")
	}
	tr.emit(event)
}

func (tr *transcript) add(item control.Result) {
	if tr.current() == nil {
		tr.turns = append(tr.turns, turn{origin: "unknown", status: "inProgress"})
	}
	t := tr.current()
	t.items = append(t.items, item)
	switch item["type"] {
	case "error":
		if tr.emit != nil {
			tr.emit(control.Result{"event": "error", "message": item["text"]})
		}
	case "userMessage", "agentMessage":
		tr.event("completed", item)
	default:
		tr.event("started", item)
	}
}

var exitCode = regexp.MustCompile(`^\s*(?:Error: )?Exit code (\d+)`)

func (tr *transcript) result(block control.Result) {
	id := str(block["tool_use_id"])
	item := tr.tools[id]
	if item == nil {
		return
	}
	delete(tr.tools, id)
	failed := block["is_error"] == true
	item["status"] = "completed"
	if failed {
		item["status"] = "failed"
	}
	if item["type"] == "commandExecution" {
		out := textOf(block["content"])
		code := 0
		if m := exitCode.FindStringSubmatch(out); m != nil {
			code, _ = strconv.Atoi(m[1])
		} else if failed {
			code = 1
		}
		item["exitCode"], item["aggregatedOutput"] = code, out
	} else if failed {
		item["error"] = textOf(block["content"])
	}
	tr.event("completed", item)
}

func (tr *transcript) user(row control.Result, content any) {
	results := false
	for _, part := range array(content) {
		if b := object(part); b["type"] == "tool_result" {
			results = true
			tr.result(b)
		}
	}
	if results {
		return
	}
	id := str(row["promptId"])
	if id == "" {
		id = str(row["uuid"])
	}
	start := tr.current() == nil || tr.current().id != id
	if start {
		tr.turns = append(tr.turns, turn{id: id, status: "inProgress"})
	}
	t := tr.current()
	visible := row["isMeta"] != true
	var text string
	if visible {
		text = textOf(content)
		if t.origin == "" {
			trimmed := strings.TrimSpace(text)
			switch {
			case strings.HasPrefix(trimmed, "<task-notification>"):
				t.origin = "taskNotification"
			case strings.HasPrefix(trimmed, "/"):
				t.origin = "command"
			default:
				t.origin = "user"
			}
		}
	}
	if start && tr.emit != nil {
		tr.emit(control.Result{"event": "turnStarted", "turnId": nullable(id), "origin": nullable(t.origin)})
	}
	if visible {
		tr.add(control.Result{"type": "userMessage", "text": text})
	}
}

func (tr *transcript) feed(row control.Result) {
	if row["isSidechain"] == true {
		return
	}
	if tr.cwd == "" {
		tr.cwd = str(row["cwd"])
	}
	msg := object(row["message"])
	content := msg["content"]
	switch row["type"] {
	case "user":
		tr.user(row, content)
	case "assistant":
		if problem := row["error"]; row["isApiErrorMessage"] == true || (problem != nil && problem != false && problem != "") {
			text := textOf(content)
			if text == "" {
				text = str(problem)
				if text == "" {
					detail, _ := json.Marshal(problem)
					text = string(detail)
				}
			}
			tr.add(control.Result{"type": "error", "text": text})
			return
		}
		if model := str(msg["model"]); model != "" && model != "<synthetic>" {
			tr.model = model
		}
		for _, part := range array(content) {
			b := object(part)
			switch b["type"] {
			case "text":
				if strings.TrimSpace(str(b["text"])) != "" {
					tr.add(control.Result{"type": "agentMessage", "text": b["text"]})
				}
			case "tool_use":
				item := toolItem(b)
				if tr.tools == nil {
					tr.tools = make(map[string]control.Result)
				}
				tr.tools[str(b["id"])] = item
				tr.add(item)
			}
		}
	case "system":
		t := tr.current()
		if t != nil && t.status == "inProgress" && (row["subtype"] == "turn_duration" || row["subtype"] == "local_command") {
			t.status, t.duration = "completed", row["durationMs"]
			if tr.emit != nil {
				tr.emit(control.Result{"event": "turnCompleted", "turnId": nullable(t.id), "status": t.status})
			}
		}
	}
}

// Clip from the front, counting Unicode code points rather than bytes.
func clip(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	i := len(text)
	for i > 0 && limit > 0 {
		_, size := utf8.DecodeLastRuneInString(text[:i])
		i -= size
		limit--
	}
	return text[i:]
}

func clipFields(item control.Result, chars int) {
	for k, value := range item {
		switch k {
		case "event", "type", "status", "turnId", "origin":
			continue
		}
		if text, ok := value.(string); ok {
			item[k] = clip(text, chars)
		}
	}
}

func summarize(turns []turn, chars int) control.Result {
	out := control.Result{"turnId": nil, "turnStatus": nil, "text": nil}
	var ids, failures []any
	var failed []control.Result
	var commands int
	files := map[string]struct{}{}
	for _, t := range turns {
		out["turnId"], out["turnStatus"] = nullable(t.id), t.status
		if len(turns) > 1 {
			ids = append(ids, nullable(t.id))
		}
		for _, item := range t.items {
			switch item["type"] {
			case "agentMessage":
				out["text"] = item["text"]
			case "commandExecution":
				commands++
				if code, _ := item["exitCode"].(int); code != 0 {
					failed = append(failed, item)
				}
			case "fileChange":
				if item["status"] != "failed" {
					for _, path := range item["paths"].([]string) {
						files[path] = struct{}{}
					}
				}
			case "error":
				failures = append(failures, item["text"])
			}
		}
	}
	if len(ids) > 0 {
		out["turnIds"] = ids
	}
	if len(failures) > 0 {
		out["errors"] = failures
	}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	recent := make([]control.Result, 0, min(5, len(failed)))
	for _, item := range failed[max(0, len(failed)-5):] {
		recent = append(recent, control.Result{"command": clip(str(item["command"]), 300), "exitCode": item["exitCode"], "output": clip(str(item["aggregatedOutput"]), chars)})
	}
	out["commands"], out["failedCount"], out["failedCommands"], out["filesChanged"] = commands, len(failed), recent, paths
	return out
}
