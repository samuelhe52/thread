package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
)

// Negative prefilter only. Parse candidate transcripts before reporting hits so
// rewound branches and raw request snapshots cannot leak into results.
func candidate(path string, needles [][]byte, buf []byte) bool {
	f, err := Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	keep := 0
	for _, n := range needles {
		keep = max(keep, len(n))
	}
	if keep >= len(buf) {
		return true
	}
	prev := 0
	for {
		n, err := io.ReadFull(f, buf[prev:])
		chunk := buf[:prev+n]
		for i, c := range chunk {
			if c >= 'A' && c <= 'Z' {
				chunk[i] = c + 32
			}
		}
		for _, needle := range needles {
			if bytes.Contains(chunk, needle) {
				return true
			}
		}
		if err != nil {
			return false
		}
		prev = copy(buf, chunk[len(chunk)-keep:])
	}
}
func Find(text string, o Options) error {
	needle := strings.ToLower(text)
	var needles [][]byte
	// Non-ASCII text can appear literally or as JSON surrogate pairs.
	if strings.IndexFunc(text, func(r rune) bool { return r > 127 }) < 0 {
		raw := []byte(needle)
		needles = append(needles, raw)
		encoded, _ := json.Marshal(needle)
		if escaped := encoded[1 : len(encoded)-1]; !bytes.Equal(raw, escaped) {
			needles = append(needles, escaped)
			if strings.ContainsAny(needle, "<>&") {
				var b bytes.Buffer
				enc := json.NewEncoder(&b)
				enc.SetEscapeHTML(false)
				_ = enc.Encode(needle)
				// Strip the quotes and trailing newline added by Encode.
				if plain := b.Bytes()[1 : b.Len()-2]; !bytes.Equal(raw, plain) {
					needles = append(needles, plain)
				}
			}
		}
	}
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
	scanned := 0
	for len(entries) > 0 && len(results) < o.Limit {
		batch := entries[:min(len(entries), 32)]
		entries = entries[len(batch):]
		hits := make([]bool, len(batch))
		var wg sync.WaitGroup
		n := min(len(batch), runtime.GOMAXPROCS(0), 8)
		for i := range n {
			wg.Go(func() {
				var buf []byte
				if len(needles) > 0 {
					buf = make([]byte, 256<<10)
				}
				for j := i; j < len(batch); j += n {
					for _, path := range batch[j].Files {
						if len(needles) == 0 || candidate(path, needles, buf) {
							hits[j] = true
							break
						}
					}
				}
			})
		}
		wg.Wait()
		for i, e := range batch {
			scanned++
			if !hits[i] {
				continue
			}
			th, err := Load(e)
			if err != nil {
				continue
			}
			count, snips := FindMatches(th, text, o.Scope)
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
			if len(results) == o.Limit {
				break
			}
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
	} else if len(entries) > 0 && scanned > 0 {
		fmt.Printf("[stopped after %d threads, newest first; raise -n for more]\n", o.Limit)
	}
	return nil
}
