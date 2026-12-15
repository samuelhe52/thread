package history

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
)

// -1 distinguishes an unreported bucket from a measured zero. Input includes
// cache hits and writes; output includes reasoning, never add it twice.
type usageTokens struct {
	input, uncached, cached, write, output, reasoning, total int
}

type usageCall struct {
	usageTokens
	model           string
	at              time.Time
	context, window int
}

type usageReader struct {
	entry  *Entry
	since  time.Time
	add    func(*usageCall)
	limits usageLimits
}

func usageValue(values ...any) int {
	for _, value := range values {
		switch n := value.(type) {
		case float64:
			if n >= 0 && float64(int(n)) == n {
				return int(n)
			}
		case int:
			if n >= 0 {
				return n
			}
		case string:
			if i, err := strconv.Atoi(n); err == nil && i >= 0 {
				return i
			}
		}
	}
	return -1
}

func usageObject(values ...any) map[string]any {
	for _, value := range values {
		if m := object(value); m != nil {
			return m
		}
	}
	return nil
}

func (t *usageTokens) finish() {
	if t.input < 0 && t.uncached >= 0 && t.cached >= 0 && t.write >= 0 {
		t.input = t.uncached + t.cached + t.write
	}
	if t.total < 0 && t.input >= 0 && t.output >= 0 {
		t.total = t.input + t.output
	}
}

func usageBuckets(agent string, u map[string]any) usageTokens {
	t := usageTokens{input: -1, uncached: -1, cached: -1, write: -1, output: -1, reasoning: -1, total: -1}
	switch agent {
	case "omp":
		t.uncached = usageValue(u["input"])
		t.cached = usageValue(u["cacheRead"])
		t.write = usageValue(u["cacheWrite"])
		t.output = usageValue(u["output"])
		t.reasoning = usageValue(u["reasoningTokens"])
		t.total = usageValue(u["totalTokens"])
	case "claude":
		t.uncached = usageValue(u["input_tokens"])
		t.cached = usageValue(u["cache_read_input_tokens"])
		t.write = usageValue(u["cache_creation_input_tokens"])
		if ttl := object(u["cache_creation"]); t.write < 0 && ttl != nil {
			short, long := usageValue(ttl["ephemeral_5m_input_tokens"]), usageValue(ttl["ephemeral_1h_input_tokens"])
			if short >= 0 && long >= 0 {
				t.write = short + long
			}
		}
		t.output = usageValue(u["output_tokens"])
		t.reasoning = usageValue(u["reasoning_output_tokens"], u["reasoning_tokens"], u["thinking_tokens"], object(u["output_tokens_details"])["reasoning_tokens"])
		t.total = usageValue(u["total_tokens"])
	case "codex":
		t.input = usageValue(u["input_tokens"])
		t.cached = usageValue(u["cached_input_tokens"], object(u["input_tokens_details"])["cached_tokens"])
		t.output = usageValue(u["output_tokens"])
		t.reasoning = usageValue(u["reasoning_output_tokens"], object(u["output_tokens_details"])["reasoning_tokens"])
		t.total = usageValue(u["total_tokens"])
	case "agy":
		// Gemini's prompt includes cache reads; ACP's input excludes them.
		t.input = usageValue(u["promptTokenCount"], u["prompt_token_count"])
		t.cached = usageValue(u["cachedContentTokenCount"], u["cached_content_token_count"], u["cachedReadTokens"], u["cached_read_tokens"], u["cached_input_tokens"], u["cache_read_input_tokens"])
		t.write = usageValue(u["cachedWriteTokens"], u["cached_write_tokens"], u["cache_creation_input_tokens"])
		t.reasoning = usageValue(u["thoughtsTokenCount"], u["thoughts_token_count"], u["thoughtTokens"], u["thought_tokens"], u["thinking_tokens"], u["reasoning_tokens"])
		t.total = usageValue(u["totalTokenCount"], u["total_token_count"], u["totalTokens"], u["total_tokens"])
		t.output = usageValue(u["outputTokens"], u["output_tokens"])
		if n := usageValue(u["candidatesTokenCount"], u["candidates_token_count"]); n >= 0 {
			t.output = n + max(0, t.reasoning)
		}
		if t.input < 0 {
			if u["cached_input_tokens"] != nil {
				t.input = usageValue(u["input_tokens"])
			} else {
				t.uncached = usageValue(u["inputTokens"], u["input_tokens"])
			}
		}
	}
	if t.cached >= 0 && t.input >= t.cached {
		t.uncached = t.input - t.cached
	}
	if agent != "claude" {
		t.finish()
	} // Claude's buckets can arrive in separate blocks.
	return t
}

func (r *usageReader) read() error {
	e := r.entry
	switch e.Agent {
	case "codex":
		rows, _, err := CodexRows(e)
		if err != nil {
			return err
		}
		r.codex(rows)
		return nil
	case "omp":
		var model string
		return EachRow(e.Path, func(row map[string]any) {
			switch row["type"] {
			case "model_change":
				model = first(str(row["model"]), str(row["modelId"]))
			case "message":
				m := object(row["message"])
				if m["role"] != "assistant" {
					return
				}
				at := ParseTime(row["timestamp"])
				if at.IsZero() {
					at = ParseTime(m["timestamp"])
				}
				u := object(m["usage"])
				c := usageCall{usageTokens: usageBuckets("omp", u), model: first(str(m["model"]), model), at: at,
					window: usageValue(m["contextWindow"], u["contextWindow"]), context: usageValue(u["contextTokens"])}
				if c.context < 0 {
					c.context = c.total
				}
				r.rateLimits(at, usageObject(m["rateLimits"], u["rateLimits"], row["rateLimits"]))
				r.add(&c)
			}
		})
	case "claude":
		return r.claude()
	case "agy":
		return r.agy()
	default:
		return fmt.Errorf("unsupported agent %q", e.Agent)
	}
}

// Claude writes a message once per streamed block. Keep only the counters,
// not the potentially very large content, until all blocks have arrived.
func (r *usageReader) claude() error {
	var calls []usageCall
	positions := make(map[string]int)
	err := EachRow(r.entry.Path, func(row map[string]any) {
		if row["type"] == "rate_limit_event" {
			r.rateLimits(ParseTime(row["timestamp"]), usageObject(row["rate_limit_info"], row["rateLimitInfo"]))
			return
		}
		if row["type"] != "assistant" {
			return
		}
		m := object(row["message"])
		model := str(m["model"])
		if m == nil || model == "<synthetic>" || row["isApiErrorMessage"] == true {
			return
		}
		u := object(m["usage"])
		at := ParseTime(row["timestamp"])
		r.rateLimits(at, usageObject(row["rate_limits"], m["rate_limits"], u["rate_limits"]))
		c := usageCall{usageTokens: usageBuckets("claude", u), model: model, at: at, window: usageValue(u["context_window"], m["context_window"])}
		id := first(str(m["id"]), str(row["requestId"]), str(row["uuid"]))
		if id != "" {
			if i, ok := positions[id]; ok {
				p := &calls[i]
				p.uncached = max(p.uncached, c.uncached)
				p.cached = max(p.cached, c.cached)
				p.write = max(p.write, c.write)
				p.output = max(p.output, c.output)
				p.reasoning = max(p.reasoning, c.reasoning)
				p.window = max(p.window, c.window)
				p.model = first(p.model, model)
				if p.at.IsZero() {
					p.at = at
				}
				p.total = max(p.total, c.total)
				return
			}
			positions[id] = len(calls)
		}
		calls = append(calls, c)
	})
	if err != nil {
		return err
	}
	for i := range calls {
		c := &calls[i]
		c.finish()
		c.context = c.total
		r.add(c)
	}
	return nil
}

// AGY may replace a step later in a different log chunk. Only planner
// responses correspond to model calls, not MODEL-sourced tool results.
func (r *usageReader) agy() error {
	var calls []usageCall
	positions := make(map[int]int)
	read := func(row map[string]any) {
		idx := usageValue(row["step_index"])
		if row["type"] != "PLANNER_RESPONSE" {
			if pos, ok := positions[idx]; ok {
				calls[pos] = usageCall{}
				delete(positions, idx)
			}
			return
		}
		u := usageObject(row["usage"], row["token_usage"], row["usageMetadata"], row["usage_metadata"], row)
		at := ParseTime(row["created_at"])
		r.rateLimits(at, usageObject(row["rate_limits"], u["rate_limits"]))
		c := usageCall{usageTokens: usageBuckets("agy", u), model: first(str(row["model"]), "unknown"), at: at,
			context: usageValue(u["contextTokenCount"], u["contextTokens"], u["context_tokens"], row["context_tokens"]), window: usageValue(u["contextWindow"], u["context_window"], row["context_window"])}
		if c.context < 0 {
			c.context = c.total
		}
		if idx >= 0 {
			if pos, ok := positions[idx]; ok {
				calls[pos] = c
				return
			}
			positions[idx] = len(calls)
		}
		calls = append(calls, c)
	}
	if len(r.entry.Files) == 0 {
		if err := EachRow(r.entry.Path, read); err != nil {
			return err
		}
	} else {
		for _, k := range slices.Sorted(maps.Keys(r.entry.Files)) {
			if err := EachRow(r.entry.Files[k], read); err != nil {
				return err
			}
		}
	}
	for i := range calls {
		if calls[i].model != "" {
			r.add(&calls[i])
		}
	}
	return nil
}
