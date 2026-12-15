package history

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// parseTurns bounds every range by the transcript size, even for a very large
// explicit upper endpoint. The result is indexed by the one-based turn number.
func parseTurns(spec string, n int) ([]bool, error) {
	want := make([]bool, n+1)
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		left, right, dash := strings.Cut(part, "-")
		lo, hi := 1, n
		var err error
		if left != "" {
			lo, err = strconv.Atoi(left)
		}
		if err == nil && right != "" {
			hi, err = strconv.Atoi(right)
		}
		if err != nil || left == "" && right == "" || strings.ContainsAny(left+right, "+-") {
			return nil, fmt.Errorf("cannot parse --turns '%s'; use 5, 3-7, -3 or 4-", spec)
		}
		switch {
		case !dash:
			hi = lo
		case left == "":
			lo, hi = n-hi+1, n
		}
		for i := max(1, lo); i <= min(n, hi); i++ {
			want[i] = true
		}
	}
	return want, nil
}

type selectedTurn struct {
	*Turn
	items   []*Item
	partial bool
}

func selectTurns(th *Thread, opts Options) ([]selectedTurn, error) {
	turns := th.Turns
	if opts.Turns != "" {
		want, err := parseTurns(opts.Turns, len(turns))
		if err != nil {
			return nil, err
		}
		turns = nil
		for _, t := range th.Turns {
			if want[t.Index] {
				turns = append(turns, t)
			}
		}
	}
	if opts.Tail > 0 && opts.Tail < len(turns) {
		turns = turns[len(turns)-opts.Tail:]
	}
	var roles map[string]bool
	if opts.Roles != "" {
		roles = map[string]bool{"note": true}
		for role := range strings.SplitSeq(opts.Roles, ",") {
			role = strings.TrimSpace(role)
			if role == "tools" {
				role = "tool"
			}
			roles[role] = true
		}
	}
	selected := make([]selectedTurn, 0, len(turns))
	for _, t := range turns {
		if t.Index <= opts.AfterTurn {
			continue
		}
		view := selectedTurn{Turn: t, items: t.Items}
		if !opts.Since.IsZero() || roles != nil {
			view.items = nil
			var recent bool
			for _, i := range t.Items {
				ts := i.TS
				if ts.IsZero() {
					ts = t.TS
				}
				if !opts.Since.IsZero() && !ts.After(opts.Since) {
					view.partial = true
					continue
				}
				recent = true
				if roles == nil || roles[i.Kind] {
					view.items = append(view.items, i)
				}
			}
			if !opts.Since.IsZero() && !recent {
				continue
			}
		}
		selected = append(selected, view)
	}
	return selected, nil
}

func renderTurnHeading(t selectedTurn) string {
	line := fmt.Sprintf("\n## turn %d · %s", t.Index, renderTime(t.TS))
	switch t.Origin {
	case "notification":
		line += " · background notification"
	case "command":
		line += " · slash command"
	}
	switch t.Status {
	case "open":
		line += " · in progress"
	case "completed":
	default:
		line += " · " + t.Status
	}
	if t.partial {
		line += " (continued)"
	}
	return line
}

func renderUser(i *Item) string {
	tag := "USER"
	if i.Queued {
		tag += " (queued while busy)"
	} else if i.Steer {
		tag += " (sent mid-turn)"
	}
	tag += ":"
	if i.Images > 0 {
		tag += " [+" + renderPlural(i.Images, "image") + "]"
	}
	return tag + " " + i.Text
}

func renderPrefix(s string, n int) string {
	for pos := range s {
		if n == 0 {
			return s[:pos]
		}
		n--
	}
	return s
}

func renderClipMid(s string, n int) string {
	if n < 0 || len(s) <= n {
		return s
	}
	length := utf8.RuneCountInString(s)
	if length <= n {
		return s
	}
	head, end := n*2/3, len(s)
	for range n - head {
		_, size := utf8.DecodeLastRuneInString(s[:end])
		end -= size
	}
	return renderPrefix(s, head) + fmt.Sprintf("\n…[%d chars cut]…\n", length-n) + s[end:]
}

func renderIndented(out *strings.Builder, text, indent string) {
	for text != "" {
		line, rest, _ := strings.Cut(text, "\n")
		out.WriteByte('\n')
		out.WriteString(indent)
		out.WriteString(strings.TrimSuffix(line, "\r"))
		text = rest
	}
}

func renderTools(items []*Item, outputs bool, itemChars int) string {
	width := 160
	if outputs {
		width = 400
	}
	var out strings.Builder
	for n, item := range items {
		if n > 0 {
			out.WriteByte('\n')
		}
		out.WriteString("  · ")
		if item.Failed {
			out.WriteString("✗ ")
		}
		line := strings.TrimSpace(first(item.Line, item.Name))
		out.WriteString(Clip1(strings.ReplaceAll(line, "\n", " ⏎ "), width))
		if item.Failed && item.Exit != nil && *item.Exit != 0 {
			fmt.Fprintf(&out, " (exit %d)", *item.Exit)
		}
		if item.Pending {
			out.WriteString(" (no result)")
		}
		if outputs {
			renderIndented(&out, renderClipMid(item.Diff, itemChars), "      ")
			renderIndented(&out, renderClipMid(strings.TrimRightFunc(item.Output, unicode.IsSpace), itemChars), "      │ ")
		}
	}
	return out.String()
}

func summarizedTool(i *Item) bool {
	return i.Kind == "tool" && !i.Failed && !i.Pending
}

func renderToolSummary(items []*Item) string {
	var names renderCounts
	var calls int
	for _, item := range items {
		if !summarizedTool(item) {
			continue
		}
		calls++
		name := "shell"
		if !strings.HasPrefix(item.Line, "$ ") {
			prefix, _, _ := strings.Cut(item.Line, " ")
			name = strings.ToLower(first(item.Name, prefix, "tool"))
		}
		names.add(name)
	}
	return "  · " + renderPlural(calls, "tool call") + ": " + Clip1(names.format(6), 160)
}

func buildReadBody(turns []selectedTurn, opts Options) *readBody {
	body := &readBody{}
	for n, t := range turns {
		if n == len(turns)-1 {
			body.protect = len(body.blocks)
		}
		body.add(t.Index, "head", renderTurnHeading(t), nil)
		lastPrompt, lastReply := -1, -1
		summarized := false
		for j := 0; j < len(t.items); j++ {
			i := t.items[j]
			switch i.Kind {
			case "tool":
				if !summarizedTool(i) {
					call := t.items[j : j+1]
					body.add(t.Index, "flagged", renderTools(call, opts.Outputs, opts.ItemChars), call)
					continue
				}
				if !opts.Tools {
					if !summarized {
						body.add(t.Index, "tools", renderToolSummary(t.items), nil)
						summarized = true
					}
					continue
				}
				start := j
				for j+1 < len(t.items) && summarizedTool(t.items[j+1]) {
					j++
				}
				group := t.items[start : j+1]
				body.add(t.Index, "tools", renderTools(group, opts.Outputs, opts.ItemChars), group)
			case "user":
				lastPrompt = len(body.blocks)
				body.add(t.Index, "user", renderUser(i), nil)
			case "assistant":
				lastReply = len(body.blocks)
				body.add(t.Index, "assistant", i.Text, nil)
			default:
				body.add(t.Index, "note", i.Text, nil)
			}
		}
		if n == len(turns)-1 && lastPrompt >= 0 {
			body.blocks[lastPrompt].last = true
		}
		if lastReply >= 0 {
			body.blocks[lastReply].last = true
		}
	}
	return body
}

func renderRead(th *Thread, turns []selectedTurn, opts Options) string {
	if opts.Full {
		opts.Outputs, opts.ItemChars, opts.Budget = true, -1, 0
	}
	opts.Tools = opts.Tools || opts.Outputs
	budget := opts.Budget
	listLimit := 15
	if budget > 0 {
		listLimit = 3
	}
	head := renderHeader(th, listLimit)
	var newest time.Time
	for _, t := range th.Turns {
		if t.End.After(newest) {
			newest = t.End
		}
	}
	if newest.IsZero() {
		newest = th.Updated
	}
	hint := fmt.Sprintf("more: thread read %[1]s --turns N [--tools | --outputs] · thread grep %[1]s PATTERN · thread changes %[1]s --diff\nnew activity later: thread read %[1]s --since %[2]s", th.ID, first(renderISO(newest), "None"))
	body := buildReadBody(turns, opts)
	if len(turns) == 0 {
		message := "(no messages)"
		if opts.Turns != "" || !opts.Since.IsZero() || opts.AfterTurn > 0 || opts.Tail != 0 {
			message = "(no turns match)"
		}
		body.add(0, "note", message, nil)
	}
	const trimNotice = 180
	if budget > 0 {
		// Include the separators and CLI newline. Don't reserve space for a
		// trimming notice when the complete transcript already fits.
		avail := budget - utf8.RuneCountInString(hint) - 8
		headSize := utf8.RuneCountInString(head)
		if body.size+headSize > avail && headSize > budget/4+32 {
			head = renderClipMid(head, budget/4)
			headSize = utf8.RuneCountInString(head)
		}
		avail -= headSize
		if body.size > avail {
			avail -= trimNotice
		}
		if opts.Outputs {
			chars := opts.ItemChars
			for body.size > avail && chars > 120 {
				chars = max(120, chars*2/5)
				for n := range body.blocks {
					if b := &body.blocks[n]; len(b.tools) != 0 {
						body.replace(b, renderTools(b.tools, true, chars))
					}
				}
			}
			if chars != opts.ItemChars {
				body.mark(fmt.Sprintf("tool output clipped to %d chars each", chars))
			}
		}
		if len(turns) > 0 && body.size > avail {
			if opts.Tools {
				body.summarizeTools(turns, avail)
			}
			body.fit(avail)
		}
	}
	var out strings.Builder
	out.WriteString(head)
	out.WriteString("\n\n")
	body.writeTo(&out)
	out.WriteString("\n\n---\n")
	if len(body.trimmed) > 0 {
		shown := body.trimmed
		if len(shown) > 3 {
			shown = shown[len(shown)-3:]
		}
		notice := fmt.Sprintf("[trimmed to fit %d chars: %s]", budget, strings.Join(shown, "; "))
		out.WriteString(Clip1(notice, trimNotice-1))
		out.WriteByte('\n')
	}
	out.WriteString(hint)
	if budget > 0 && out.Len() >= budget {
		// Tiny explicit budgets may not even fit the header and footer.
		return renderPrefix(out.String(), budget-1)
	}
	return out.String()
}

func (body *readBody) mark(label string) {
	if !slices.Contains(body.trimmed, label) {
		body.trimmed = append(body.trimmed, label)
	}
}
