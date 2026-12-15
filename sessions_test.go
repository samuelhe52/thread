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
	t.Setenv("CODEXCTL_SOCK", filepath.Join(root, "daemon.sock"))
	t.Setenv("C3TL_CLAUDE", filepath.Join(root, "no-claude"))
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
	t.Run("local file cannot redirect a control ID", func(t *testing.T) {
		t.Chdir(root)
		for _, ref := range []string{a, a[:8]} {
			if err := os.WriteFile(ref, []byte(`{"type":"session","id":"`+b+`"}`), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := target(t.Context(), ref, "")
			if err != nil || got.ID != a || got.Agent != "claude" {
				t.Errorf("control %s resolved to %+v: %v", ref, got, err)
			}
		}
	})
	for _, bad := range []string{b[:8], "cccccccc"} {
		t.Run("invalid wait "+bad, func(t *testing.T) {
			out, err := waitMany(t.Context(), []string{b, bad}, control.Request{Agent: "omp", Command: "wait"}, false,
				func(context.Context, control.Request) (control.Result, error) {
					t.Error("subscribed despite invalid references")
					return control.Result{"finished": true}, nil
				})
			items := out["results"].([]control.Result)
			if err == nil || out["finished"] != false || items[0]["pending"] != true || items[1]["error"] == nil {
				t.Fatalf("missing per-session resolution status: %v, %v", out, err)
			}
		})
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
