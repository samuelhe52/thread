package history

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestSearchTrigrams(t *testing.T) {
	e := &Entry{Agent: "claude", ID: "synthetic"}
	key := searchKey(e)
	th := &Thread{Turns: []*Turn{{Index: 1, Items: []*Item{
		{Kind: "user", Text: "aBc--bcd 你好世界 a\"b OR *\n👋界字 Kſς \x00after"},
		{Kind: "assistant", Text: "assistant only"},
		{Kind: "note", Text: "short", Full: "long note"},
		{Kind: "tool", Input: "command line", Output: "result text", Diff: "diff text"},
	}}}}
	entries := []*Entry{e}
	idx, err := openSearchIndex("abc", "all", entries)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.db.Close()
	if err := idx.save([]*searchUpdate{newSearchUpdate(th, key, "v1", true)}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text, scope string
		hit         bool
	}{
		{"abc", "user", true}, {"abc", "assistant", false}, {"你好世", "user", true},
		{"KΣΣ", "", false}, {"ksσ", "", true}, {"👋界字", "", true}, {"after", "", true},
		{"a\"b OR *\n", "", true}, {"long note", "assistant", true},
		{"command", "tools", true}, {"result", "user, outputs", true}, {"result", "", false},
		{"diff", "diffs", true}, {"diff", "all", true}, {"abcd", "user", true},
	} {
		q, _ := searchQuery(tc.text, tc.scope)
		if err := idx.read(q, entries); err != nil {
			t.Fatal(err)
		}
		if idx.states[key].hit != tc.hit {
			t.Errorf("%q in %q got %v", tc.text, tc.scope, idx.states[key].hit)
		}
	}
	if n, _ := FindMatches(th, "abcd", "user"); n != 0 {
		t.Fatal("nonadjacent trigrams are not a match")
	}
	if err := idx.read(`"ABC"`, nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := idx.db.QueryRow("SELECT count(*) FROM terms").Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphan postings: %d %v", count, err)
	}
}

func TestSearchSkipsOnlyFreshNegatives(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"`+body+`"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	e := &Entry{Agent: "claude", ID: "fixture", Path: path, Files: map[string]string{"a": path}}
	idx := &searchIndex{states: map[string]searchState{searchKey(e): {stamp: searchStamp(e)}}}
	rx := regexp.MustCompile("new")
	if result := searchEntry(e, idx, rx, "user"); result.ID != "" || result.update != nil {
		t.Fatal("negative loaded a transcript")
	}
	write("new prompt")
	result := searchEntry(e, idx, rx, "user")
	if result.count != 1 || result.update == nil {
		t.Fatal("stale negative suppressed a new hit")
	}
}
