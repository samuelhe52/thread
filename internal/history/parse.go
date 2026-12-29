package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const runningWindow = 15 * time.Minute

// Load reconstructs the active transcript. Status is a transcript estimate;
// callers with access to a live runtime can refine it afterwards.
func Load(e *Entry) (*Thread, error) {
	th, err := loadTranscript(e)
	if err == nil {
		if e.Agent == "agy" {
			agyEndTimes(th)
		}
		th.findMentions()
	}
	return th, err
}

// Searching doesn't need the transcript-wide UUID scan for related sessions.
func loadTranscript(e *Entry) (*Thread, error) {
	th := &Thread{Entry: e, Agent: e.Agent, ID: e.ID, Segments: 1, Status: "unknown"}
	var err error
	switch e.Agent {
	case "claude":
		err = parseClaude(th)
	case "codex":
		err = parseCodex(th)
	case "omp":
		err = parseOMP(th)
	case "agy":
		err = parseAgy(th)
	default:
		return nil, fmt.Errorf("unknown agent %q", e.Agent)
	}
	if err != nil {
		return nil, err
	}
	th.Updated = th.Created
	for n, turn := range th.Turns {
		if turn.LastActivity.IsZero() {
			turn.LastActivity = turn.TS
		}
		if turn.LastActivity.After(th.Updated) {
			th.Updated = turn.LastActivity
		}
		if n < len(th.Turns)-1 && turn.Status == "open" {
			// A later prompt superseded this turn without an end marker.
			turn.Status = "no reply"
			if turn.Origin == "command" || turn.Origin == "notification" || turnHasKind(turn, "assistant") {
				turn.Status = "completed"
			}
		}
	}
	if th.Updated.IsZero() {
		th.Updated = e.Mtime
	}
	return th, nil
}

func turnHasKind(t *Turn, kind string) bool {
	return slices.ContainsFunc(t.Items, func(i *Item) bool { return i.Kind == kind })
}

func (th *Thread) rowTime(v any) time.Time {
	ts := ParseTime(v)
	if th.Created.IsZero() {
		th.Created = ts
	}
	return ts
}

func (th *Thread) newTurn(ts time.Time, origin, id string) *Turn {
	t := &Turn{Index: len(th.Turns) + 1, TS: ts, Origin: origin, ID: id, Status: "open"}
	th.Turns = append(th.Turns, t)
	return t
}

func (th *Thread) lastTurn() *Turn {
	if len(th.Turns) == 0 {
		return nil
	}
	return th.Turns[len(th.Turns)-1]
}

func (th *Thread) addItem(ts time.Time, item *Item) {
	t := th.lastTurn()
	if t == nil {
		t = th.newTurn(ts, "start", "")
	}
	item.TS = ts
	t.Items = append(t.Items, item)
	if ts.After(t.LastActivity) {
		t.LastActivity = ts
	}
}

func (th *Thread) addNote(ts time.Time, text string) {
	th.addItem(ts, &Item{Kind: "note", Text: text})
}

func (th *Thread) addAttachment(what string) {
	th.Attachments = append(th.Attachments, Attachment{Turn: len(th.Turns), What: what})
}

func (th *Thread) addRelation(id, relation string) {
	if id != "" && !slices.ContainsFunc(th.Related, func(r Relation) bool { return r.ID == id }) {
		th.Related = append(th.Related, Relation{ID: id, Relation: relation})
	}
}

var mentionedID = regexp.MustCompile(UUID)

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f'
}

func (th *Thread) findMentions() {
	// Most transcripts never mention a UUID. Only consult the index if needed,
	// and only keep IDs in memory that actually appeared in this transcript.
	var ids []string
	var known map[string]bool
	for _, turn := range th.Turns {
		for _, item := range turn.Items {
			for _, text := range [...]string{item.Text, item.Input} {
				if len(text) < 36 {
					continue
				}
				for _, m := range mentionedID.FindAllStringIndex(text, -1) {
					if m[0] > 0 && isHexDigit(text[m[0]-1]) || m[1] < len(text) && isHexDigit(text[m[1]]) {
						continue
					}
					id := text[m[0]:m[1]]
					if _, seen := known[id]; id != th.ID && !seen {
						if known == nil {
							known = make(map[string]bool)
						}
						known[id] = false
						ids = append(ids, id)
					}
				}
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	for _, e := range Index() {
		if _, ok := known[e.ID]; ok {
			known[e.ID] = true
		}
	}
	for _, id := range ids {
		if known[id] {
			th.addRelation(id, "mentioned")
		}
	}
}

// activeRows keeps the path to the latest message and parallel tool siblings.
// Only side branches containing a typed user message are rewinds. Missing links
// or cycles in the live chain make pruning unsafe, so retain file order then.
func activeRows(rows []map[string]any, idKey, parentKey, altKey string, typed func(map[string]any) bool) []map[string]any {
	parent := func(r map[string]any) string {
		p := str(r[parentKey])
		if p == "" && altKey != "" {
			p = str(r[altKey])
		}
		return p
	}
	byID := make(map[string]map[string]any, len(rows))
	var last map[string]any
	for _, r := range rows {
		if id := str(r[idKey]); id != "" {
			byID[id] = r
			switch str(r["type"]) {
			case "user", "assistant", "message":
				last = r
			case "custom_message":
				if typed(r) {
					last = r
				}
			}
		}
	}
	if last == nil {
		return rows
	}
	on := make(map[string]bool, len(byID))
	for r := last; ; {
		id := str(r[idKey])
		if on[id] {
			return rows
		}
		on[id] = true
		p := parent(r)
		if p == "" {
			break
		}
		r = byID[p]
		if r == nil {
			return rows
		}
	}
	if len(on) == len(byID) {
		return rows
	}
	children := make(map[string][]string)
	var roots []string
	for id, r := range byID {
		if !on[id] {
			p := parent(r)
			if on[p] {
				roots = append(roots, id)
			} else if p != "" {
				children[p] = append(children[p], id)
			}
		}
	}
	var sub []string
	drop := make(map[string]bool)
	for _, id := range roots {
		sub = append(sub[:0], id)
		abandoned := false
		for i := 0; i < len(sub); i++ {
			abandoned = abandoned || typed(byID[sub[i]])
			sub = append(sub, children[sub[i]]...)
		}
		if abandoned {
			for _, id := range sub {
				drop[id] = true
			}
		}
	}
	if len(drop) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r map[string]any) bool { return drop[str(r[idKey])] })
}

func textOf(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case map[string]any:
		return str(c["text"])
	case []any:
		var parts []string
		for _, v := range c {
			b := object(v)
			text := str(v)
			switch str(b["type"]) {
			case "text", "input_text", "output_text", "Text":
				text = str(b["text"])
			case "tool_result":
				text = textOf(b["content"])
			}
			if text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

var (
	userReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>\s*`)
	userCommand  = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	userArgs     = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
)

func cleanUserText(s string) string {
	if strings.Contains(s, "<system-reminder>") {
		s = userReminder.ReplaceAllString(s, "")
	}
	if name := userCommand.FindStringSubmatch(s); name != nil {
		args := userArgs.FindStringSubmatch(s)
		s = strings.TrimSpace(name[1])
		if args != nil {
			s += " " + strings.TrimSpace(args[1])
		}
	}
	return strings.TrimSpace(s)
}

func imageCount(content any) int {
	n := 0
	for _, v := range array(content) {
		if str(object(v)["type"]) == "image" {
			n++
		}
	}
	return n
}

func (th *Thread) addPrompt(ts time.Time, origin, text string, images int) {
	th.newTurn(ts, origin, "")
	for range images {
		th.addAttachment("pasted image")
	}
	th.addItem(ts, &Item{Kind: "user", Text: text, Images: images, HasImages: true})
}

func toolPath(cwd, path string) string {
	if cwd == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(cwd, path)
}

// Maps decoded by encoding/json have no field order. Use the first eligible
// key in lexical order for a stable tool description.
func toolArgument(args map[string]any, skip string) string {
	var key, value string
	for k, v := range args {
		if k != "content" && k != skip && (key == "" || k < key) && strings.TrimSpace(str(v)) != "" {
			key, value = k, str(v)
		}
	}
	return value
}

func toolJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// All inputs originate in JSON transcripts.
	if err := enc.Encode(v); err != nil {
		return ""
	}
	// Tool inputs are searchable as text. Keep the legacy spaces after JSON
	// separators without changing punctuation inside quoted strings.
	raw := buf.Bytes()[:buf.Len()-1]
	var out strings.Builder
	quoted, escaped, start := false, false, 0
	for i, c := range raw {
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ':' || c == ','):
			if start == 0 {
				out.Grow(len(raw) + 16)
			}
			out.Write(raw[start : i+1])
			out.WriteByte(' ')
			start = i + 1
		}
	}
	out.Write(raw[start:])
	return out.String()
}

func appendDiff(b *strings.Builder, prefix byte, body string) {
	for line := range strings.Lines(body) {
		if b.Len() != 0 {
			b.WriteByte('\n')
		}
		b.WriteByte(prefix)
		b.WriteString(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
	}
}

func editDiff(old, replacement string) string {
	var b strings.Builder
	appendDiff(&b, '-', old)
	appendDiff(&b, '+', replacement)
	if b.Len() == 0 {
		return "(empty edit)"
	}
	return b.String()
}

func writeDiff(body string) string {
	var b strings.Builder
	appendDiff(&b, '+', body)
	return b.String()
}
