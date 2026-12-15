package history

import (
	"fmt"
	"strings"
	"time"
)

// token_count is also emitted on quota refreshes. The cumulative counter,
// not the timestamp or the last call's size, identifies repeated snapshots.
// Observe rows before --since too so a refresh cannot revive an old charge.
func (r *usageReader) codex(rows []map[string]any) {
	var model string
	var window int
	var previous, last usageTokens
	var haveTotal, haveLast bool
	for _, row := range rows {
		p := object(row["payload"])
		switch row["type"] {
		case "session_meta", "turn_context":
			if m := str(p["model"]); m != "" && m != model {
				if model != "" {
					window = 0
				}
				model = m
			}
			if n := number(p["model_context_window"]); n > 0 {
				window = n
			}
			haveLast = false
			continue
		case "event_msg":
			if p["type"] == "task_started" {
				if n := number(p["model_context_window"]); n > 0 {
					window = n
				}
			}
			if p["type"] != "token_count" {
				continue
			}
		default:
			haveLast = false
			continue
		}
		at := ParseTime(row["timestamp"])
		r.rateLimits(at, object(p["rate_limits"]))
		info := object(p["info"])
		if n := number(info["model_context_window"]); n > 0 {
			window = n
		}
		total := usageBuckets("codex", object(info["total_token_usage"]))
		call := usageBuckets("codex", object(info["last_token_usage"]))
		if total.total >= 0 || total.input >= 0 || total.output >= 0 {
			if haveTotal && (total == previous || total.total >= 0 && total.total == previous.total) {
				continue
			}
			if call.total < 0 && call.input < 0 && call.output < 0 {
				// Older records can omit the per-call counters. Difference the
				// cumulative ones, treating a counter reset as a fresh baseline.
				call = total
				if haveTotal && total.total >= previous.total {
					call.input = usageDelta(total.input, previous.input)
					call.cached = usageDelta(total.cached, previous.cached)
					call.uncached = usageDelta(total.uncached, previous.uncached)
					call.output = usageDelta(total.output, previous.output)
					call.reasoning = usageDelta(total.reasoning, previous.reasoning)
					call.total = usageDelta(total.total, previous.total)
				}
			}
			previous, haveTotal = total, true
		} else if haveLast && call == last {
			continue
		}
		if call.total <= 0 && call.input <= 0 && call.output <= 0 {
			continue
		}
		last, haveLast = call, true
		r.add(&usageCall{usageTokens: call, model: first(str(info["model"]), model), at: at, context: call.total, window: window})
	}
}

func usageDelta(current, previous int) int {
	if current < 0 || previous < 0 || current < previous {
		return -1
	}
	return current - previous
}

// Quotas are account snapshots, not additive session data. Keep the latest
// reading per harness, named limit and window, with provenance and age.
type usageLimits map[string]usageLimit

type usageLimit struct {
	Agent         string   `json:"agent"`
	ThreadID      string   `json:"threadId"`
	LimitID       string   `json:"limitId,omitempty"`
	Window        string   `json:"window"`
	WindowMinutes int      `json:"windowMinutes,omitempty"`
	UsedPercent   *float64 `json:"usedPercent,omitempty"`
	ResetsAt      string   `json:"resetsAt,omitempty"`
	Status        string   `json:"status,omitempty"`
	AsOf          string   `json:"asOf,omitempty"`
	at            time.Time
}

func (r *usageReader) rateLimits(at time.Time, limits map[string]any) {
	if len(limits) == 0 || at.Before(r.since) {
		return
	}
	id := first(str(limits["limit_id"]), str(limits["limitId"]), str(limits["limit_name"]))
	store := func(name string, data map[string]any) {
		if data == nil {
			return
		}
		key := r.entry.Agent + "\x00" + id + "\x00" + name
		if at.Before(r.limits[key].at) {
			return
		}
		l := usageLimit{Agent: r.entry.Agent, ThreadID: r.entry.ID, LimitID: id, Window: name, Status: str(data["status"]), at: at}
		if n := usageValue(data["window_minutes"], data["windowMinutes"]); n > 0 {
			l.WindowMinutes = n
		}
		if used, ok := data["used_percent"].(float64); ok {
			l.UsedPercent = &used
		} else if used, ok := data["usedPercent"].(float64); ok {
			l.UsedPercent = &used
		} else if ratio, ok := data["utilization"].(float64); ok {
			used := 100 * ratio
			l.UsedPercent = &used
		}
		reset := ParseTime(data["resets_at"])
		if reset.IsZero() {
			reset = ParseTime(data["resetsAt"])
		}
		if l.UsedPercent == nil && l.Status == "" && reset.IsZero() {
			return
		}
		l.ResetsAt, l.AsOf = renderISO(reset), renderISO(at)
		r.limits[key] = l
	}
	store("primary", object(limits["primary"]))
	store("secondary", object(limits["secondary"]))
	if kind := first(str(limits["rateLimitType"]), str(limits["rate_limit_type"])); kind != "" {
		store(kind, limits)
	}
}

func (l usageLimit) text(b *strings.Builder) {
	fmt.Fprintf(b, "\n  %s", l.Agent)
	if l.LimitID != "" && l.LimitID != l.Agent {
		fmt.Fprintf(b, " %s", l.LimitID)
	}
	fmt.Fprintf(b, " %s", l.Window)
	if l.WindowMinutes > 0 {
		fmt.Fprintf(b, " (%dm)", l.WindowMinutes)
	}
	if l.UsedPercent != nil {
		fmt.Fprintf(b, " %.2f%% used", *l.UsedPercent)
	}
	if l.Status != "" {
		fmt.Fprintf(b, " %s", l.Status)
	}
	if l.ResetsAt != "" {
		fmt.Fprintf(b, " · resets %s", l.ResetsAt)
	}
	if l.AsOf != "" {
		fmt.Fprintf(b, " · as of %s", l.AsOf)
	}
}
