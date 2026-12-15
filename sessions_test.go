package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func TestMultiWait(t *testing.T) {
	// Populate isolated stores. The runner below controls completion order, not
	// resolution: each request must be routed to the harness owning that ID.
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	t.Setenv("THREAD_OMP_DIR", root)
	t.Setenv("CODEX_HOME", root)
	const a = "aaaaaaaa-1111-4111-8222-333333333333"
	const b = "bbbbbbbb-1111-4111-8222-333333333333"
	for _, p := range []string{"projects/test/" + a + ".jsonl", "sessions/test/run_" + b + ".jsonl"} {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name         string
		any, blocked bool
	}{{"first completion", true, false}, {"all complete", false, false}, {"blocker interrupts all", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			left := make(chan struct{})
			started := make(chan struct{})
			result, err := waitMany(ctx, []string{a[:8], b}, control.Request{Command: "wait"}, tc.any, func(ctx context.Context, r control.Request) (control.Result, error) {
				if r.ID == a && r.Agent == "claude" {
					defer close(left)
					close(started)
					if tc.any || tc.blocked {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return control.Result{"finished": true, "text": "one"}, nil
				}
				if r.ID != b || r.Agent != "omp" {
					t.Errorf("unexpected target %s:%s", r.Agent, r.ID)
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-started:
				}
				if tc.blocked {
					return control.Result{"threadStatus": "blocked", "finished": false}, nil
				}
				return control.Result{"finished": true, "text": "two"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			items := result["results"].([]control.Result)
			if tc.any || tc.blocked {
				if items[0]["pending"] != true {
					t.Fatalf("lost pending session: %v", result)
				}
			} else if items[0]["text"] != "one" {
				t.Fatalf("lost completion: %v", result)
			}
			if tc.blocked {
				if result["blocked"] != true || result["finished"] != false {
					t.Fatal(result)
				}
			} else if result["finished"] != true || items[1]["text"] != "two" {
				t.Fatal(result)
			}
			select {
			case <-left:
			case <-ctx.Done():
				t.Fatal("losing subscription not cancelled")
			}
		})
	}
}
