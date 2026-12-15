package history

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

type findResult struct {
	ID, Agent, Title, Cwd string
	Updated               time.Time
	count                 int
	snips                 []Snippet
	update                *searchUpdate
}

func searchEntry(e *Entry, idx *searchIndex, rx *regexp.Regexp, scope string) (result findResult) {
	var key, stamp string
	if idx != nil {
		key, stamp = searchKey(e), searchStamp(e)
		state := idx.states[key]
		if stamp != "" && state.stamp == stamp && (state.full || !idx.tools) {
			if !state.hit {
				return result
			}
			stamp = "" // exact verification only
		}
	}
	th, err := loadTranscript(e)
	if err != nil {
		return result
	}
	if stamp != "" && searchStamp(e) == stamp {
		result.update = newSearchUpdate(th, key, stamp, idx.tools)
	}
	result.count, result.snips = findMatches(th, rx, scope)
	result.ID, result.Agent, result.Title, result.Cwd, result.Updated = th.ID, th.Agent, th.Title, th.Cwd, th.Updated
	return result
}

func Find(text string, o Options) error {
	rx := regexp.MustCompile("(?i)" + regexp.QuoteMeta(text))
	entries := make([]*Entry, 0)
	for _, e := range Index() {
		if e.Mtime.Before(o.Since) {
			break
		}
		if o.Agent != "" && e.Agent != o.Agent || !o.IncludeSelf && e.ID == os.Getenv("CLAUDE_CODE_SESSION_ID") {
			continue
		}
		entries = append(entries, e)
	}
	results := make([]map[string]any, 0)

	var idx *searchIndex
	if !o.NoCache {
		var err error
		idx, err = openSearchIndex(text, o.Scope, Index())
		if err != nil {
			fmt.Fprintf(os.Stderr, "thread: search index unavailable, scanning directly (%v)\n", err)
		}
		if idx != nil {
			defer idx.db.Close()
		}
	}
	// Keep writes outside the parse loop and release each batch promptly.
	var updates []*searchUpdate
	pendingBytes := 0
	// Bound concurrent decoders and speculative work near the result limit.
	for len(entries) > 0 && len(results) < o.Limit {
		n := min(len(entries), runtime.GOMAXPROCS(0), 4, o.Limit-len(results))
		// Avoid multiplying peak memory on large or compressed rollouts.
		for i, e := range entries[:n] {
			if len(e.Files) > 1 || strings.HasSuffix(e.Path, ".zst") || e.Size > 8<<20 {
				n = max(1, i)
				break
			}
		}
		batch := entries[:n]
		entries = entries[n:]
		found := make([]findResult, n)
		var wg sync.WaitGroup
		for i, e := range batch {
			wg.Go(func() { found[i] = searchEntry(e, idx, rx, o.Scope) })
		}
		wg.Wait()
		for _, th := range found {
			if th.update != nil {
				updates = append(updates, th.update)
				for _, s := range th.update.fields {
					pendingBytes += len(s)
				}
			}
			count, snips := th.count, th.snips
			if count == 0 {
				continue
			}
			results = append(results, map[string]any{"id": th.ID, "agent": th.Agent, "title": th.Title, "cwd": th.Cwd, "lastActivity": isoValue(th.Updated), "matches": count, "snippets": snips})
			if !o.JSON {
				fmt.Printf("%s  %-6s %-30s %s  [%s]\n", th.ID, th.Agent, FmtTime(th.Updated, true), Clip1(th.Title, 60), first(ShortPath(th.Cwd), "?"))
				for _, s := range snips[:min(len(snips), 2)] {
					fmt.Printf("    turn %d · %s: %s\n", s.Turn, s.Where, Clip1(s.Text, 220))
				}
				if count > 2 {
					fmt.Printf("    +%d more matches\n", count-2)
				}
			}
		}
		if len(updates) > 0 && (len(updates) >= 32 || pendingBytes >= 4<<20 || len(entries) == 0 || len(results) == o.Limit) {
			if err := idx.save(updates); err != nil {
				fmt.Fprintf(os.Stderr, "thread: cannot update search index, scanning directly (%v)\n", err)
				idx = nil
			}
			updates = nil
			pendingBytes = 0
		}
	}
	if o.JSON {
		return json.NewEncoder(os.Stdout).Encode(results)
	}
	if len(results) == 0 {
		fmt.Printf("no thread mentions %q in %s", text, first(o.Scope, "user,assistant"))
		if !strings.Contains(o.Scope, "outputs") {
			fmt.Print(" (add --in all to search tool calls and outputs too)")
		}
		fmt.Println()
	} else if len(entries) > 0 {
		fmt.Printf("[stopped after %d threads, newest first; raise -n for more]\n", o.Limit)
	}
	return nil
}
