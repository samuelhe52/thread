package history

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Render returns a single transcript command's output without the CLI's final newline.
func Render(command string, th *Thread, opts Options) (string, error) {
	switch command {
	case "read":
		turns, err := selectTurns(th, opts)
		if err != nil {
			return "", err
		}
		if opts.JSON {
			return renderThreadJSON(th, turns, false, opts.Outputs || opts.Full)
		}
		return renderRead(th, turns, opts), nil
	case "meta":
		if opts.JSON {
			return renderThreadJSON(th, nil, true, false)
		}
		return renderMeta(th), nil
	case "changes":
		return renderChanges(th, opts)
	case "grep":
		return renderGrep(th, opts)
	default:
		return "", fmt.Errorf("unknown history command %q", command)
	}
}

func renderJSON(v any) (string, error) {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

func renderISO(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func renderNullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func renderArray[T any](a []T) []T {
	if a == nil {
		return []T{}
	}
	return a
}

func renderTime(t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	return t.Local().Format("01-02 15:04")
}

// turnEnd hides an end time while the turn is unfinished: a stop hook can still
// be running, or a live runtime may have reopened the turn.
func turnEnd(t *Turn) time.Time {
	switch t.Status {
	case "open", "waiting", "unfinished":
		return time.Time{}
	}
	if t.End.Before(t.TS) {
		return time.Time{}
	}
	return t.End
}

func renderTurnTime(t *Turn) string {
	start, end := renderTime(t.TS), turnEnd(t)
	if end.IsZero() {
		return start
	}
	finish := renderTime(end)
	if t.TS.IsZero() {
		return start + " → " + finish
	}
	if t.TS.Local().Format(time.DateOnly) == end.Local().Format(time.DateOnly) {
		finish = end.Local().Format("15:04")
	}
	return start + " → " + finish + " · " + renderDuration(end.Sub(t.TS))
}

func renderDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", d/time.Second)
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", d/time.Minute, d%time.Minute/time.Second)
	}
	return fmt.Sprintf("%dh %dm", d/time.Hour, d%time.Hour/time.Minute)
}

func renderTurnJSON(t *Turn) map[string]any {
	end := turnEnd(t)
	d := map[string]any{"index": t.Index, "ts": renderNullable(renderISO(t.TS)), "end_ts": renderNullable(renderISO(end)), "duration_ms": nil, "status": t.Status}
	if !end.IsZero() && !t.TS.IsZero() {
		d["duration_ms"] = end.Sub(t.TS).Milliseconds()
	}
	return d
}

func renderTitle(th *Thread, n int) string {
	if th.Title == "" {
		return ""
	}
	return ` — "` + Clip1(th.Title, n) + `"`
}

func renderPlural(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s", n, word)
}

func renderUnique(values []string) []string {
	if len(values) < 2 {
		return renderArray(values)
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, s := range values {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func renderMore(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" · +%d more", n)
}

func renderRelated(related []Relation, limit int) string {
	shown := related[:min(len(related), limit)]
	entries := make(map[string]*Entry, len(shown))
	for _, r := range shown {
		entries[r.ID] = nil
	}
	for _, e := range Index() {
		if _, ok := entries[e.ID]; ok {
			entries[e.ID] = e
		}
	}
	parts := make([]string, len(shown))
	for n, r := range shown {
		if e := entries[r.ID]; e != nil {
			desc := e.Agent + ", " + r.Relation
			if title := Peek(e).Title; title != "" {
				desc += ": " + Clip1(title, 40)
			}
			parts[n] = r.ID + " (" + desc + ")"
		} else {
			parts[n] = r.ID + " (" + r.Relation + ", not on disk)"
		}
	}
	return "related threads: " + strings.Join(parts, " · ") + renderMore(len(related)-len(shown))
}

func renderHeader(th *Thread, listLimit int) string {
	var users, tools, failed int
	for _, turn := range th.Turns {
		for _, i := range turn.Items {
			switch i.Kind {
			case "user":
				users++
			case "tool":
				tools++
				if i.Failed {
					failed++
				}
			}
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# %s thread %s%s\ncwd: %s", th.Agent, th.ID, renderTitle(th, 100), first(ShortPath(th.Cwd), "?"))
	if th.Branch != "" {
		fmt.Fprintf(&out, " · branch: %s", th.Branch)
	}
	if th.Model != "" {
		fmt.Fprintf(&out, " · model: %s", th.Model)
		if th.Effort != "" {
			fmt.Fprintf(&out, " (%s)", th.Effort)
		}
	}
	fmt.Fprintf(&out, "\nstarted %s · last activity %s · status: %s", FmtTime(th.Created, false), FmtTime(th.Updated, true), th.Status)
	if th.StatusDetail != "" {
		fmt.Fprintf(&out, " — %s", th.StatusDetail)
	}
	fmt.Fprintf(&out, "\n%s · %s · %s", renderPlural(len(th.Turns), "turn"), renderPlural(users, "user message"), renderPlural(tools, "tool call"))
	if failed > 0 {
		fmt.Fprintf(&out, " (%d failed)", failed)
	}
	if th.Compactions > 0 {
		fmt.Fprintf(&out, " · %s", renderPlural(th.Compactions, "compaction"))
	}
	if th.Segments > 1 {
		fmt.Fprintf(&out, " · %d rollout segments", th.Segments)
	}
	if files := changedFiles(th); len(files) > 0 {
		fmt.Fprintf(&out, "\nfiles changed (%d): ", len(files))
		for n, f := range files[:min(len(files), listLimit)] {
			if n > 0 {
				out.WriteString(" · ")
			}
			fmt.Fprintf(&out, "%s (%s)", Rel(f.path, th.Cwd), f.opCounts())
		}
		out.WriteString(renderMore(len(files) - listLimit))
	}
	if len(th.Related) != 0 {
		out.WriteByte('\n')
		out.WriteString(renderRelated(th.Related, min(8, listLimit)))
	}
	if n := len(th.Attachments); n != 0 {
		fmt.Fprintf(&out, "\nimages and attachments (%d): ", n)
		shown := th.Attachments[:min(n, 6, listLimit)]
		for idx, a := range shown {
			if idx != 0 {
				out.WriteString(" · ")
			}
			what := a.What
			if strings.HasPrefix(what, "/") {
				what = Rel(what, th.Cwd)
			}
			fmt.Fprintf(&out, "turn %d: %s", a.Turn, what)
		}
		out.WriteString(renderMore(n - len(shown)))
	}
	if len(th.PRs) > 0 {
		fmt.Fprintf(&out, "\nPRs: %s", strings.Join(renderUnique(th.PRs), " · "))
	}
	for _, note := range th.Notes {
		fmt.Fprintf(&out, "\nnote: %s", note)
	}
	fmt.Fprintf(&out, "\nfile: %s", ShortPath(th.Entry.Path))
	return out.String()
}

func renderMeta(th *Thread) string {
	var out strings.Builder
	out.WriteString(renderHeader(th, 40))
	out.WriteString("\n\nturns:")
	for _, t := range th.Turns {
		var prompt *Item
		var tools int
		for _, item := range t.Items {
			if item.Kind == "user" && prompt == nil {
				prompt = item
			}
			if item.Kind == "tool" {
				tools++
			}
		}
		if prompt == nil && len(t.Items) > 0 {
			prompt = t.Items[0]
		}
		var text, status string
		if prompt != nil {
			text = Clip1(prompt.Text, 110)
		}
		if t.Status != "completed" {
			status = " [" + t.Status + "]"
		}
		fmt.Fprintf(&out, "\n  %3d %s%s %3d tools  %s", t.Index, renderTime(t.TS), status, tools, text)
	}
	fmt.Fprintf(&out, "\n---\nread: thread read %s [--turns N]", th.ID)
	return out.String()
}

func renderItemJSON(i *Item, full bool) map[string]any {
	d := map[string]any{"kind": i.Kind, "ts": renderNullable(renderISO(i.TS))}
	if i.Kind == "tool" {
		d["name"], d["line"] = i.Name, i.Line
	} else {
		d["text"] = i.Text
	}
	if i.HasFailed || i.Failed {
		d["failed"] = i.Failed
	}
	if i.HasExit || i.Exit != nil {
		d["exit"] = i.Exit
	}
	if i.HasFinal || i.Final {
		d["final"] = i.Final
	}
	if i.HasImages || i.Images != 0 {
		d["images"] = i.Images
	}
	if i.Queued {
		d["queued"] = true
	}
	if i.Steer {
		d["steer"] = true
	}
	if len(i.Files) > 0 {
		d["files"] = i.Files
	}
	if full {
		if i.Input != "" {
			d["input"] = i.Input
		}
		if i.Output != "" {
			d["output"] = i.Output
		}
		if i.Diff != "" {
			d["diff"] = i.Diff
		}
	}
	return d
}

func renderThreadJSON(th *Thread, selected []selectedTurn, meta, full bool) (string, error) {
	var turns []map[string]any
	if meta {
		turns = make([]map[string]any, len(th.Turns))
		for n, t := range th.Turns {
			var prompt any
			for _, i := range t.Items {
				if i.Kind == "user" {
					prompt = Clip1(i.Text, 200)
					break
				}
			}
			turns[n] = renderTurnJSON(t)
			turns[n]["prompt"] = prompt
		}
	} else {
		turns = make([]map[string]any, len(selected))
		for n, t := range selected {
			items := make([]map[string]any, len(t.items))
			for j, item := range t.items {
				items[j] = renderItemJSON(item, full)
			}
			turns[n] = renderTurnJSON(t.Turn)
			turns[n]["origin"], turns[n]["items"] = t.Origin, items
		}
	}
	files := changedFiles(th)
	summary := make([]map[string]any, len(files))
	for n, f := range files {
		ops := make([]string, len(f.uses))
		for j, use := range f.uses {
			ops[j] = use.op
		}
		summary[n] = map[string]any{"path": f.path, "ops": ops, "turns": f.turns()}
	}
	return renderJSON(map[string]any{
		"agent": th.Agent, "id": th.ID, "title": renderNullable(th.Title), "cwd": renderNullable(th.Cwd),
		"branch": renderNullable(th.Branch), "model": renderNullable(th.Model), "effort": renderNullable(th.Effort),
		"created": renderNullable(renderISO(th.Created)), "lastActivity": renderNullable(renderISO(th.Updated)),
		"status": th.Status, "statusDetail": th.StatusDetail, "turnCount": len(th.Turns),
		"compactions": th.Compactions, "segments": th.Segments, "files": summary, "related": renderArray(th.Related),
		"attachments": renderArray(th.Attachments), "prs": renderUnique(th.PRs), "notes": renderArray(th.Notes),
		"paths": renderArray(slices.Sorted(maps.Values(th.Entry.Files))), "turns": turns,
	})
}
