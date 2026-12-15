package history

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Missing token buckets are omitted, not zero. Reports gives the denominator
// for each sum: a provider may report reasoning on only a subset of calls.
type usageSummary struct {
	Key         string         `json:"key,omitempty"`
	Agent       string         `json:"agent,omitempty"`
	Sessions    int            `json:"sessions"`
	Calls       int            `json:"calls"`
	Models      map[string]int `json:"models"`
	Tokens      map[string]int `json:"tokens"`
	Reports     map[string]int `json:"reports"`
	Context     usageContext   `json:"context"`
	lastSession *Entry
}

type usageContext struct {
	Last   int    `json:"last,omitempty"`
	Max    int    `json:"max,omitempty"`
	Window int    `json:"window,omitempty"`
	AsOf   string `json:"asOf,omitempty"`
	at     time.Time
}

type usageReport struct {
	By         string          `json:"by,omitempty"`
	Total      *usageSummary   `json:"total"`
	Groups     []*usageSummary `json:"groups,omitempty"`
	RateLimits []usageLimit    `json:"rateLimits"`
}

func newUsageSummary(key string) *usageSummary {
	return &usageSummary{Key: key, Models: map[string]int{}, Tokens: map[string]int{}, Reports: map[string]int{}}
}

func (s *usageSummary) record(name string, n int) {
	if n >= 0 {
		s.Tokens[name] += n
		s.Reports[name]++
	}
}

func (s *usageSummary) add(e *Entry, c *usageCall) {
	if s.lastSession != e {
		s.Sessions++
		s.lastSession = e
	}
	if c == nil {
		return
	}
	s.Calls++
	s.Models[c.model]++
	s.record("input", c.input)
	s.record("uncached", c.uncached)
	s.record("cached", c.cached)
	s.record("cacheWrite", c.write)
	s.record("output", c.output)
	s.record("reasoning", c.reasoning)
	s.record("total", c.total)
	ctx := &s.Context
	ctx.Max = max(ctx.Max, c.context)
	if (c.context > 0 || c.window > 0) && !c.at.Before(ctx.at) {
		ctx.Last, ctx.Window, ctx.at = max(c.context, 0), max(c.window, 0), c.at
	}
}

// Usage counts observed model calls, not user turns or tool invocations.
// Only the selected entries' transcripts are consulted for telemetry.
func Usage(entries []*Entry, since time.Time, by string, jsonOutput bool) (string, error) {
	switch by {
	case "", "agent", "model", "session":
	default:
		return "", fmt.Errorf("--by must be agent, model or session")
	}
	report := usageReport{By: by, Total: newUsageSummary(""), RateLimits: []usageLimit{}}
	groups := make(map[string]*usageSummary)
	limits := make(usageLimits)
	seen := make(map[string]bool)
	for _, e := range entries {
		sessionKey := e.Agent + "\x00" + e.ID
		if seen[sessionKey] {
			continue
		}
		seen[sessionKey] = true
		add := func(c *usageCall) {
			if c != nil {
				if c.at.Before(since) {
					return
				}
				c.model = first(c.model, "unknown")
			}
			report.Total.add(e, c)
			var key string
			switch by {
			case "agent":
				key = e.Agent
			case "session":
				key = e.ID
			case "model":
				if c == nil {
					return
				}
				key = c.model
			default:
				return
			}
			groupKey := key
			if by == "session" {
				groupKey = sessionKey
			}
			g := groups[groupKey]
			if g == nil {
				g = newUsageSummary(key)
				if by == "session" {
					g.Agent = e.Agent
				}
				groups[groupKey] = g
			}
			g.add(e, c)
		}
		if since.IsZero() {
			add(nil)
		}
		reader := usageReader{entry: e, since: since, add: add, limits: limits}
		if err := reader.read(); err != nil {
			return "", fmt.Errorf("%s %s: %w", e.Agent, e.ID, err)
		}
	}
	report.Total.Context.AsOf = renderISO(report.Total.Context.at)
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		g := groups[key]
		g.Context.AsOf = renderISO(g.Context.at)
		report.Groups = append(report.Groups, g)
	}
	for _, key := range slices.Sorted(maps.Keys(limits)) {
		report.RateLimits = append(report.RateLimits, limits[key])
	}
	if jsonOutput {
		return renderJSON(report)
	}
	return report.text(), nil
}

func (s *usageSummary) measure(key string) string {
	n, ok := s.Tokens[key]
	if !ok {
		return "?"
	}
	if count := s.Reports[key]; count < s.Calls {
		return fmt.Sprintf("%d (%d/%d calls)", n, count, s.Calls)
	}
	return strconv.Itoa(n)
}

func (s *usageSummary) text(b *strings.Builder, label string, models bool) {
	fmt.Fprintf(b, "%s: sessions %d · model calls %d", label, s.Sessions, s.Calls)
	if models && len(s.Models) > 0 {
		for _, name := range slices.Sorted(maps.Keys(s.Models)) {
			fmt.Fprintf(b, " · %s ×%d", name, s.Models[name])
		}
	}
	if len(s.Tokens) == 0 {
		b.WriteString("\n  tokens: not reported")
	} else {
		fmt.Fprintf(b, "\n  tokens: %s total · %s input (uncached %s, cached %s, cache writes %s) · %s output (reasoning %s)", s.measure("total"), s.measure("input"), s.measure("uncached"), s.measure("cached"), s.measure("cacheWrite"), s.measure("output"), s.measure("reasoning"))
	}
	ctx := s.Context
	if ctx.Max > 0 || ctx.Window > 0 {
		b.WriteString("\n  context:")
		if ctx.Last > 0 {
			fmt.Fprintf(b, " last %d", ctx.Last)
		}
		if ctx.Window > 0 {
			fmt.Fprintf(b, " window %d", ctx.Window)
		}
		if ctx.Max > 0 {
			fmt.Fprintf(b, " peak %d", ctx.Max)
		}
	}
}

func (r usageReport) text() string {
	var b strings.Builder
	r.Total.text(&b, "Total", r.By != "model")
	for _, g := range r.Groups {
		b.WriteByte('\n')
		label := g.Key
		if g.Agent != "" {
			label = g.Agent + " " + label
		}
		g.text(&b, label, r.By != "model")
	}
	b.WriteString("\nRate limits (last reported):")
	if len(r.RateLimits) == 0 {
		b.WriteString(" unavailable")
	}
	for _, l := range r.RateLimits {
		l.text(&b)
	}
	return b.String()
}
