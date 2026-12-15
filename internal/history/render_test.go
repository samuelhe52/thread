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
		{Index: 2, TS: start, End: later, Items: []*Item{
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
