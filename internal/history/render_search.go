package history

import (
	"fmt"
	"iter"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// Snippet is one matching field in a find result.
type Snippet struct {
	Turn  int    `json:"turn"`
	Where string `json:"where"`
	Text  string `json:"text"`
}

type searchField struct {
	turn        int
	item        *Item
	scope, text string
}

func (f searchField) label() string {
	switch f.scope {
	case "user":
		return "user message"
	case "assistant":
		return f.item.Kind
	}
	label := "`" + Clip1(first(f.item.Line, f.item.Name), 70) + "`"
	switch f.scope {
	case "tools":
		return "tool call " + label
	case "outputs":
		return "output of " + label
	default:
		return "diff of " + label
	}
}

func searchFields(th *Thread, scope string) iter.Seq[searchField] {
	if scope == "all" || scope == "" {
		scope = "user,assistant,tools,outputs,diffs"
	}
	scopes := make(map[string]bool)
	for s := range strings.SplitSeq(scope, ",") {
		scopes[strings.TrimSpace(s)] = true
	}
	return func(yield func(searchField) bool) {
		for _, t := range th.Turns {
			for _, i := range t.Items {
				switch i.Kind {
				case "user", "assistant":
					if scopes[i.Kind] && !yield(searchField{t.Index, i, i.Kind, i.Text}) {
						return
					}
				case "note":
					if scopes["assistant"] && !yield(searchField{t.Index, i, "assistant", first(i.Full, i.Text)}) {
						return
					}
				case "tool":
					if scopes["tools"] && !yield(searchField{t.Index, i, "tools", first(i.Input, i.Line)}) {
						return
					}
					if scopes["outputs"] && i.Output != "" && !yield(searchField{t.Index, i, "outputs", i.Output}) {
						return
					}
					if scopes["diffs"] && i.Diff != "" && i.Diff != i.Input && !yield(searchField{t.Index, i, "diffs", i.Diff}) {
						return
					}
				}
			}
		}
	}
}

func searchSnippet(text string, match []int, context int) string {
	start, end := match[0], match[1]
	a, b := start, end
	for n := 0; n < context && a > 0; n++ {
		_, w := utf8.DecodeLastRuneInString(text[:a])
		a -= w
	}
	for n := 0; n < context && b < len(text); n++ {
		_, w := utf8.DecodeRuneInString(text[b:])
		b += w
	}
	var left, right string
	if a != 0 {
		left = "…"
	}
	if b < len(text) {
		right = "…"
	}
	s := left + text[a:start] + "»" + text[start:end] + "«" + text[end:b] + right
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ⏎ ")
}

// FindMatches counts matching fields, not occurrences. Only the first hit in each
// field contributes a snippet, and only three are returned per thread.
func FindMatches(th *Thread, text, scope string) (total int, snippets []Snippet) {
	return findMatches(th, regexp.MustCompile("(?i)"+regexp.QuoteMeta(text)), scope)
}

func findMatches(th *Thread, rx *regexp.Regexp, scope string) (total int, snippets []Snippet) {
	if scope == "" {
		scope = "user,assistant"
	}
	for field := range searchFields(th, scope) {
		if len(snippets) == 3 {
			if rx.MatchString(field.text) {
				total++
			}
			continue
		}
		if m := rx.FindStringIndex(field.text); m != nil {
			total++
			snippets = append(snippets, Snippet{field.turn, field.label(), searchSnippet(field.text, m, 120)})
		}
	}
	return total, snippets
}

type grepHit struct {
	Turn     int      `json:"turn"`
	Where    string   `json:"where"`
	Label    string   `json:"label"`
	TS       any      `json:"ts"`
	Snippets []string `json:"snippets"`
	clock    string
	count    int
}

func renderGrep(th *Thread, opts Options) (string, error) {
	flags := "(?m)"
	if opts.IgnoreCase {
		flags = "(?mi)"
	}
	pattern := opts.Pattern
	if opts.FixedStrings {
		pattern = regexp.QuoteMeta(pattern)
	}
	rx, err := regexp.Compile(flags + pattern)
	if err != nil {
		// A fragment like "items[" is also invalid in the old Python CLI,
		// which treated it literally. Do not silently reinterpret unsupported
		// expressions (lookaround, backreferences, large repetitions).
		switch err.(*syntax.Error).Code {
		case syntax.ErrMissingBracket, syntax.ErrMissingParen, syntax.ErrUnexpectedParen, syntax.ErrTrailingBackslash, syntax.ErrMissingRepeatArgument:
			rx, err = regexp.Compile(flags + regexp.QuoteMeta(pattern))
		}
		if err != nil {
			return "", fmt.Errorf("unsupported regular expression: %w; use -F for a literal search", err)
		}
	}
	var total, items int
	hits := []grepHit{}
	for f := range searchFields(th, opts.Scope) {
		matches := rx.FindAllStringIndex(f.text, -1)
		if len(matches) == 0 {
			continue
		}
		items++
		total += len(matches)
		if len(hits) >= opts.Max {
			continue
		}
		snippets := make([]string, max(0, min(opts.PerItem, len(matches))))
		for n := range snippets {
			snippets[n] = searchSnippet(f.text, matches[n], opts.Context)
		}
		hit := grepHit{Turn: f.turn, Where: f.scope, Label: f.label(), Snippets: snippets, count: len(matches)}
		if opts.JSON {
			hit.TS = renderNullable(renderISO(f.item.TS))
		} else {
			hit.clock = renderTime(f.item.TS)
		}
		hits = append(hits, hit)
	}
	if opts.JSON {
		return renderJSON(map[string]any{"agent": th.Agent, "id": th.ID, "matches": total, "hits": hits})
	}
	var out strings.Builder
	word := "matches"
	if total == 1 {
		word = "match"
	}
	fmt.Fprintf(&out, "%d %s for /%s/ in %s of %s thread %s%s", total, word, opts.Pattern, renderPlural(items, "item"), th.Agent, th.ID, renderTitle(th, 60))
	used, shown := utf8.RuneCountInString(out.String()), 0
	for _, hit := range hits {
		if opts.Budget > 0 && used > opts.Budget {
			break
		}
		out.WriteByte('\n')
		start := out.Len()
		fmt.Fprintf(&out, "\nturn %d · %s · %s", hit.Turn, hit.Label, hit.clock)
		if hit.count > 1 {
			fmt.Fprintf(&out, " (%d matches)", hit.count)
		}
		for _, s := range hit.Snippets {
			out.WriteString("\n  ")
			out.WriteString(s)
		}
		used += utf8.RuneCountInString(out.String()[start:])
		shown++
	}
	if shown < items {
		fmt.Fprintf(&out, "\n\n[%d more items match; narrow the pattern, add --in, or raise --max]", items-shown)
	}
	fmt.Fprintf(&out, "\n---\nwhole turn: thread read %s --turns N --outputs", th.ID)
	return out.String(), nil
}
