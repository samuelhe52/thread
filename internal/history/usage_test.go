package history

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func usageFixture(t *testing.T, agent, id, data string) *Entry {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return &Entry{Agent: agent, ID: id, Path: path, Files: map[string]string{id: path}}
}

func usageJSON(t *testing.T, entries []*Entry, since time.Time, by string) usageReport {
	t.Helper()
	out, err := Usage(entries, since, by, true)
	if err != nil {
		t.Fatal(err)
	}
	var report usageReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestUsageClaudeStreamingAndModelChanges(t *testing.T) {
	e := usageFixture(t, "claude", "stream", `
{"type":"assistant","timestamp":100,"message":{"model":"opus","id":"m","usage":{"input_tokens":5,"cache_read_input_tokens":20,"cache_creation_input_tokens":7,"output_tokens":1}}}
{"type":"assistant","timestamp":101,"message":{"model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}
{"type":"assistant","timestamp":102,"message":{"model":"opus","id":"m","usage":{"output_tokens":10}}}
{"type":"assistant","timestamp":103,"message":{"model":"sonnet","id":"n","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":3,"ephemeral_5m_input_tokens":4}}}}
{"type":"assistant","timestamp":104,"message":{"model":"opus","id":"q"}}
`)
	r := usageJSON(t, []*Entry{e}, time.Time{}, "model")
	want := map[string]int{"input": 40, "uncached": 6, "cached": 20, "cacheWrite": 14, "output": 12, "total": 52}
	if !maps.Equal(r.Total.Tokens, want) || r.Total.Calls != 3 || r.Total.Reports["total"] != 2 {
		t.Fatalf("totals: %+v", r.Total)
	}
	if len(r.Groups) != 2 || r.Groups[0].Key != "opus" || r.Groups[0].Calls != 2 || r.Groups[0].Sessions != 1 || r.Groups[1].Tokens["total"] != 10 {
		t.Fatalf("groups: %+v", r.Groups)
	}
	if r.Total.Context.Max != 42 || r.Total.Context.Last != 10 || r.Total.Context.Window != 0 {
		t.Fatalf("context: %+v", r.Total.Context)
	}
}

func TestUsageIncompleteCacheCounters(t *testing.T) {
	e := usageFixture(t, "claude", "partial", `
{"type":"assistant","message":{"usage":{"input_tokens":5,"output_tokens":2}}}
{"type":"assistant","message":{"usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":4}}}}
{"type":"assistant","message":{"usage":{"input_tokens":5,"output_tokens":2,"cache_creation_input_tokens":0,"total_tokens":70}}}
{"type":"assistant","message":{"usage":{"input_tokens":5,"output_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}
`)
	omp := usageFixture(t, "omp", "partial", `{"type":"message","message":{"role":"assistant","usage":{"input":5,"output":2,"cacheRead":0}}}`)
	s := usageJSON(t, []*Entry{e, omp}, time.Time{}, "").Total
	if s.Reports["input"] != 1 || s.Tokens["input"] != 5 || s.Reports["total"] != 2 || s.Tokens["total"] != 77 || s.Tokens["uncached"] != 25 || s.Tokens["output"] != 10 {
		t.Fatalf("incomplete cache records counted as complete: %+v", s)
	}
}

func TestUsageCodexQuotaRefreshAndCumulativeDelta(t *testing.T) {
	// Feed active rows directly, avoiding any access to a runtime or state DB.
	e := usageFixture(t, "codex", "refresh", `
{"type":"turn_context","payload":{"model":"gpt"}}
{"type":"event_msg","timestamp":10,"payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"input_tokens":100,"cached_input_tokens":80,"output_tokens":20,"reasoning_output_tokens":3},"last_token_usage":{"input_tokens":100,"cached_input_tokens":80,"output_tokens":20,"reasoning_output_tokens":3},"model_context_window":400}}}
{"type":"event_msg","timestamp":20,"payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120},"last_token_usage":{"input_tokens":100,"cached_input_tokens":80,"output_tokens":20,"reasoning_output_tokens":3}},"rate_limits":{"primary":{"used_percent":80}}}}
{"type":"event_msg","timestamp":21,"payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":240,"input_tokens":200,"cached_input_tokens":160,"output_tokens":40,"reasoning_output_tokens":6},"last_token_usage":{"input_tokens":100,"cached_input_tokens":80,"output_tokens":20,"reasoning_output_tokens":3}}}}
{"type":"event_msg","timestamp":22,"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":208,"cached_input_tokens":164,"output_tokens":42,"reasoning_output_tokens":7,"total_tokens":250}}}}
{"type":"event_msg","timestamp":23,"payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":0,"window_minutes":300,"resets_at":600},"secondary":{"used_percent":90.5}}}}
`)
	rows, err := Rows(e.Path)
	if err != nil {
		t.Fatal(err)
	}
	total := newUsageSummary("")
	since := time.Unix(20, 0)
	r := usageReader{entry: e, since: since, limits: make(usageLimits), add: func(c *usageCall) {
		if !c.at.Before(since) {
			total.add(e, c)
		}
	}}
	r.codex(rows)
	want := map[string]int{"input": 108, "cached": 84, "uncached": 24, "output": 22, "reasoning": 4, "total": 130}
	if total.Calls != 2 || total.Models["gpt"] != 2 || !maps.Equal(total.Tokens, want) {
		t.Fatalf("counts: %+v", total)
	}
	if total.Context.Window != 400 || total.Context.Last != 10 || total.Context.Max != 120 {
		t.Fatalf("context: %+v", total.Context)
	}
	windows := map[string]usageLimit{}
	for _, l := range r.limits {
		windows[l.Window] = l
	}
	p, s := windows["primary"], windows["secondary"]
	if p.UsedPercent == nil || *p.UsedPercent != 0 || p.ResetsAt != "1970-01-01T00:10:00Z" || s.UsedPercent == nil || *s.UsedPercent != 90.5 {
		t.Fatalf("limits: %+v", windows)
	}
}

func TestUsageCrossAgentReportedAndMissing(t *testing.T) {
	omp := usageFixture(t, "omp", "omp", `
{"type":"message","timestamp":10,"message":{"role":"assistant","model":"earlier","usage":{"totalTokens":500}}}
{"type":"message","timestamp":40,"message":{"role":"toolResult","usage":{"totalTokens":700}}}
{"type":"message","timestamp":30,"message":{"role":"assistant","model":"m","usage":{"input":2,"cacheRead":40,"cacheWrite":3,"output":10,"reasoningTokens":7,"contextTokens":50,"totalTokens":55}}}
`)
	firstChunk := usageFixture(t, "agy", "a", `
{"type":"PLANNER_RESPONSE","step_index":1,"model":"superseded","created_at":20,"usage":{"total_tokens":999}}
{"type":"PLANNER_RESPONSE","step_index":2,"model":"m","created_at":21}
`)
	secondChunk := usageFixture(t, "agy", "b", `
{"type":"PLANNER_RESPONSE","step_index":1,"model":"gemini","created_at":20,"usageMetadata":{"promptTokenCount":8,"cachedContentTokenCount":7,"candidatesTokenCount":2,"thoughtsTokenCount":1}}
{"type":"GENERIC","step_index":3,"source":"MODEL","created_at":25,"usage":{"total_tokens":999}}
`)
	firstChunk.Files["b"] = secondChunk.Path
	entries := []*Entry{omp, firstChunk}
	r := usageJSON(t, entries, time.Unix(20, 0), "agent")
	want := map[string]int{"input": 53, "cached": 47, "uncached": 3, "cacheWrite": 3, "output": 13, "reasoning": 8, "total": 66}
	if r.Total.Calls != 3 || r.Total.Sessions != 2 || r.Total.Models["m"] != 2 || !maps.Equal(r.Total.Tokens, want) || r.Total.Context.Last != 50 {
		t.Fatalf("totals: %+v", r.Total)
	}
	if len(r.Groups) != 2 || r.Groups[0].Key != "agy" || r.Groups[0].Reports["total"] != 1 || r.Groups[1].Key != "omp" {
		t.Fatalf("groups: %+v", r.Groups)
	}
	missing := usageFixture(t, "agy", "missing", `{"type":"PLANNER_RESPONSE","model":"gemini"}`)
	out, err := Usage([]*Entry{missing}, time.Time{}, "session", false)
	if err != nil || !strings.Contains(out, "tokens: not reported") || !strings.Contains(out, "agy missing") || !strings.Contains(out, "gemini ×1") {
		t.Fatalf("missing usage: %s, %v", out, err)
	}
}
