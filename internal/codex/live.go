package codex

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

type thread struct {
	ID, Name, Preview, Cwd, Model, ReasoningEffort, Path, ParentThreadID string
	UpdatedAt                                                            int64
	Source                                                               any
	Status                                                               object
}

func (c *client) readThread(id string) (thread, error) {
	var reply struct{ Thread thread }
	err := c.call("thread/read", object{"threadId": id, "includeTurns": false}, &reply)
	return reply.Thread, err
}

func waiting(status object) bool {
	for _, flag := range list(status["activeFlags"]) {
		if flag == "waitingOnApproval" || flag == "waitingOnUserInput" {
			return true
		}
	}
	return false
}

// Targets only includes loaded sessions. Persisted threads are resolved by the history index.
func Targets(ctx context.Context) ([]control.Target, error) { return Live(ctx, "") }

// Live reads the shared daemon's roster without subscribing to or waking threads.
func Live(ctx context.Context, target string) ([]control.Target, error) {
	c, err := connect(ctx, time.Second, false)
	if err != nil {
		return nil, err
	}
	defer c.close()
	params := object{}
	var targets []control.Target
	var failures []error
	for {
		var page struct {
			Data       []string
			NextCursor string
		}
		if err := c.call("thread/loaded/list", params, &page); err != nil {
			return targets, errors.Join(append(failures, err)...)
		}
		for _, id := range page.Data {
			if target != "" && id != target {
				continue
			}
			th, err := c.readThread(id)
			if err != nil {
				var rpc *rpcError
				if !errors.As(err, &rpc) {
					return targets, errors.Join(append(failures, err)...)
				}
				// A single archived or unreadable entry must not hide peers.
				failures = append(failures, fmt.Errorf("%s: %w", id, err))
				continue
			}
			status := str(th.Status["type"])
			switch status {
			case "":
				failures = append(failures, fmt.Errorf("thread/read: missing status for %s", id))
				continue
			case "notLoaded":
				continue
			case "active":
				status = "running"
				if waiting(th.Status) {
					status = "waiting"
				}
			}
			_, sub := obj(th.Source)["subAgent"]
			t := control.Target{Agent: "codex", ID: id, Name: first(th.Name, th.Preview), Cwd: th.Cwd,
				Model: th.Model, Effort: th.ReasoningEffort, Status: status, Sub: sub || th.ParentThreadID != ""}
			if th.UpdatedAt != 0 {
				t.Updated = time.Unix(th.UpdatedAt, 0).UTC()
			}
			targets = append(targets, t)
			if target != "" {
				return targets, nil
			}
		}
		if page.NextCursor == "" {
			return targets, errors.Join(failures...)
		}
		params["cursor"] = page.NextCursor
	}
}
