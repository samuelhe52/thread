package history

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReadFilteredContinuation(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	later := start.Add(time.Minute)
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{
		{Index: 1, TS: start, Items: []*Item{{Kind: "user", Text: "before"}}},
		{Index: 2, TS: start, LastActivity: later, Items: []*Item{
			{Kind: "user", Text: "at boundary"},
			{Kind: "note", Text: "always visible", TS: later},
			{Kind: "assistant", Text: "filtered", TS: later},
			{Kind: "tool", Line: "inspect", Pending: true, TS: later},
		}},
		{Index: 3, TS: later, Items: []*Item{{Kind: "user", Text: "outside range"}}},
	}}
	opts := Options{Turns: "1-2", Tail: 1, Roles: "tools", Since: start}
	out, err := Render("read", th, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## turn 2", "(continued)", "always visible", "inspect (no result)", "--since 2026-01-01T00:01:00Z"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"## turn 1", "## turn 3", "at boundary", "filtered"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("unexpected %q:\n%s", unwanted, out)
		}
	}
}

func TestSearchDistinguishesFieldsFromOccurrences(t *testing.T) {
	th := &Thread{Turns: []*Turn{{Index: 1, Items: []*Item{
		{Kind: "note", Text: "summary", Full: "ab界[AB界[cd"},
		{Kind: "tool", Line: "check", Input: "界[", Diff: "界[", Output: "界["},
	}}}}
	total, found := FindMatches(th, "界[", "")
	if total != 1 || len(found) != 1 || found[0].Where != "note" {
		t.Fatalf("default find: %d, %+v", total, found)
	}
	total, found = FindMatches(th, "界[", "all")
	if total != 3 || len(found) != 3 || found[2].Where != "output of `check`" {
		t.Fatalf("all fields: %d, %+v", total, found)
	}
	out, err := Render("grep", th, Options{Pattern: "界[", Context: 1, PerItem: 1, Max: 1, JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Matches int
		Hits    []struct{ Snippets []string }
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Matches != 4 || len(result.Hits) != 1 || len(result.Hits[0].Snippets) != 1 || result.Hits[0].Snippets[0] != "…b»界[«A…" {
		t.Fatalf("unexpected grep result: %s", out)
	}
}

func TestGrepUnsupportedExpressions(t *testing.T) {
	th := &Thread{Turns: []*Turn{{Index: 1, Items: []*Item{{Kind: "user", Text: "pytest.ini hello hello"}}}}}
	for _, p := range []string{`pytest(?=\.)`, `(\w+) \1`, `(?<=pytest)\.`, `(?P<word>\w+) (?P=word)`} {
		if _, err := Render("grep", th, Options{Pattern: p, JSON: true}); err == nil || !strings.Contains(err.Error(), "regular expression") {
			t.Errorf("unsupported pattern %q silently accepted: %v", p, err)
		}
	}
}

func TestReadCountsOnlySuccessfulCallsPerTurn(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{
		{Index: 1, Items: []*Item{
			{Kind: "tool", Line: "$ setup"},
			{Kind: "tool", Line: "$ test", Failed: true},
			{Kind: "assistant", Text: "Retrying."},
			{Kind: "tool", Line: "$ retry"},
			{Kind: "tool", Line: "read log"},
		}},
		{Index: 2, Items: []*Item{
			{Kind: "tool", Line: "$ build"},
			{Kind: "tool", Line: "$ deploy", Pending: true},
		}},
	}}
	out, err := Render("read", th, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 tool calls: shell×2, read", "✗ $ test", "Retrying.", "1 tool call: shell", "$ deploy (no result)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "  · ") != 4 || strings.Contains(out, "[trimmed") {
		t.Fatalf("expected two summaries and two individual calls:\n%s", out)
	}
}

func TestReadTrimsOlderDialogueBeforeExplicitCalls(t *testing.T) {
	older := strings.Repeat("early decision ", 100)
	items := []*Item{{Kind: "user", Text: "check the build"}}
	for n := range 60 {
		if n == 30 {
			items = append(items, &Item{Kind: "assistant", Text: "changing approach"},
				&Item{Kind: "tool", Line: "$ make test", Failed: true})
		}
		items = append(items, &Item{Kind: "tool", Line: "$ inspect " + strings.Repeat("x", 120)})
	}
	items = append(items, &Item{Kind: "assistant", Text: "build fixed"})
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{
		{Index: 1, Items: []*Item{{Kind: "assistant", Text: older}}},
		{Index: 2, Items: items},
	}}
	out, err := Render("read", th, Options{Budget: 9500, Tools: true})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(out)+1 > 9500 || strings.Contains(out, older) || strings.Count(out, "$ inspect") != 60 {
		t.Fatalf("expected all calls and a shorter earlier reply:\n%s", out)
	}
	for _, want := range []string{"changing approach", "✗ $ make test", "build fixed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	full, err := Render("read", th, Options{Tools: true})
	if err != nil {
		t.Fatal(err)
	}
	exact, err := Render("read", th, Options{Tools: true, Budget: utf8.RuneCountInString(full) + 1})
	if err != nil || exact != full || strings.Count(exact, "$ inspect") != 60 {
		t.Fatalf("calls collapsed despite fitting: %v\n%s", err, exact)
	}
}

func TestReadExplicitCallsSurviveOversizedExchange(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{
		{Index: 1, Items: []*Item{
			{Kind: "tool", Line: "$ test", Failed: true, Output: "first error " + strings.Repeat("界", 5000) + " last error"},
			{Kind: "tool", Line: "$ retry", Pending: true},
		}},
		{Index: 2, Items: []*Item{
			{Kind: "user", Text: "explain the error"},
			{Kind: "assistant", Text: "start " + strings.Repeat("文", 5000) + " end"},
		}},
	}}
	out, err := Render("read", th, Options{Budget: 2500, Outputs: true, ItemChars: 2000})
	if err != nil || !utf8.ValidString(out) || utf8.RuneCountInString(out)+1 > 2500 {
		t.Fatalf("unexpected output: %v\n%s", err, out)
	}
	for _, want := range []string{"## turn 1", "✗ $ test", "first error", "last error", "$ retry (no result)", "explain the error", "start 文", "文 end", "--since"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}

func TestReadMultilineResultKeepsCallAndFooter(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{{Index: 1, Items: []*Item{
		{Kind: "tool", Line: "$ check", Output: strings.Repeat("a\n", 1000) + "finished"},
	}}}}
	out, err := Render("read", th, Options{Budget: 1000, Outputs: true, ItemChars: 2000})
	if err != nil || utf8.RuneCountInString(out)+1 > 1000 || !strings.Contains(out, "$ check") || !strings.Contains(out, "finished") || !strings.Contains(out, "--since") {
		t.Fatalf("unexpected output: %v\n%s", err, out)
	}
}

func TestReadCompactHeader(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{{Index: 1}}}
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		th.Related = append(th.Related, Relation{ID: name, Relation: "mentioned"})
		th.Turns[0].Items = append(th.Turns[0].Items, &Item{
			Kind: "tool", Line: "edit", Files: []Change{{Path: name + ".go", Op: "edit"}},
		})
	}
	out, err := Render("read", th, Options{Budget: 8000})
	if err != nil || strings.Count(out, "+2 more") != 2 || strings.Contains(out, "four") {
		t.Fatalf("expected counted header previews: %v\n%s", err, out)
	}
	meta, err := Render("meta", th, Options{})
	if err != nil || !strings.Contains(meta, "four.go") || !strings.Contains(meta, "five (mentioned") {
		t.Fatalf("missing header details: %v\n%s", err, meta)
	}
}

func TestReadOversizedExchange(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{{Index: 1, Items: []*Item{
		{Kind: "user", Text: "start prompt " + strings.Repeat("界", 9000) + " end prompt"},
		{Kind: "assistant", Text: "start reply " + strings.Repeat("文", 9000) + " end reply"},
	}}}}
	out, err := Render("read", th, Options{Budget: 8000})
	if err != nil || !utf8.ValidString(out) || utf8.RuneCountInString(out)+1 > 8000 {
		t.Fatalf("invalid output: %v\n%s", err, out)
	}
	for _, want := range []string{"start prompt", "end prompt", "start reply", "end reply", "--turns N", "--since"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}

func TestReadBudgetPreservesMultibyteEnds(t *testing.T) {
	th := &Thread{Entry: &Entry{}, Turns: []*Turn{{Index: 1, Items: []*Item{
		{Kind: "user", Text: "第一步"},
		{Kind: "assistant", Text: "开始" + strings.Repeat("界", 5000) + "结束"},
	}}}}
	out, err := Render("read", th, Options{Budget: 3000})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(out) || utf8.RuneCountInString(out) > 3000 || !strings.Contains(out, "第一步") || !strings.Contains(out, "开始界") || !strings.Contains(out, "界结束") || !strings.Contains(out, "chars cut") {
		t.Fatalf("unexpected clipping: %s", out)
	}
}

func TestReadReportsClippedCallsAndFullRestoresThem(t *testing.T) {
	code := "eval first()\n  " + strings.Repeat("step(); ", 400) + "\nlast()"
	prompt := "Review " + strings.Repeat("carefully ", 300) + "then stop"
	th := &Thread{ID: "abc", Entry: &Entry{}, Turns: []*Turn{
		{Index: 1, Items: []*Item{{Kind: "tool", Line: "$ true"}}},
		{Index: 2, Items: []*Item{
			{Kind: "tool", Line: code, Output: strings.Repeat("row ", 3000) + "total"},
			{Kind: "tool", Line: "agent reviewer: check", Input: toolJSON(map[string]any{"description": "check", "prompt": prompt})},
		}},
	}}
	recover := "thread read abc --turns 2 --full"
	for _, opts := range []Options{
		{Tools: true, Budget: 12000},
		{Outputs: true, ItemChars: 2000},
		{Outputs: true, ItemChars: 2000, Budget: 2000},
	} {
		out, err := Render("read", th, opts)
		if err != nil || !strings.Contains(out, recover) || opts.Budget > 0 && utf8.RuneCountInString(out)+1 > opts.Budget {
			t.Fatalf("clipping not reported within budget: %v\n%s", err, out)
		}
	}
	out, err := Render("read", th, Options{Turns: "2", Full: true, ItemChars: 2000, Budget: 12000})
	if err != nil || strings.Contains(out, "clipped") {
		t.Fatalf("unexpected clipping: %v\n%s", err, out)
	}
	for _, want := range []string{strings.ReplaceAll(code, "\n", "\n    "), "prompt: " + prompt, "row total"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}
