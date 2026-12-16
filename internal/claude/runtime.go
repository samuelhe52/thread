// Package claude controls Claude Code's native background sessions.
package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

type session struct {
	ID                                            string `json:"sessionId"`
	Short                                         string `json:"id"`
	Name, Cwd, Kind, Model, Effort, Status, State string
	PID                                           int
	WaitingFor                                    any
	job                                           struct {
		Needs        any
		InFlight     map[string]any
		RespawnFlags []string
	}
}

func home() string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir != "" && dir != "~" && !strings.HasPrefix(dir, "~/") {
		return dir
	}
	base, _ := os.UserHomeDir()
	if dir == "" {
		return filepath.Join(base, ".claude")
	}
	return filepath.Join(base, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), "/"))
}

func runCLI(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	bin := cmp.Or(os.Getenv("C3TL_CLAUDE"), "claude")
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("claude %s: %w", args[0], ctx.Err())
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil, control.RuntimeAbsent{Err: fmt.Errorf("claude CLI not found (%s); install Claude Code or set C3TL_CLAUDE", bin)}
	}
	return nil, fmt.Errorf("claude %s: %s", args[0], cmp.Or(strings.TrimSpace(stderr.String()), strings.TrimSpace(string(out)), err.Error()))
}

func agents(ctx context.Context) ([]session, error) {
	out, err := runCLI(ctx, "", "agents", "--json", "--all")
	if err != nil {
		return nil, err
	}
	var rows []session
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("could not parse `claude agents --json` output: %.200q: %w", out, err)
	}
	return rows, nil
}

func (s *session) readJob() {
	if s.Short == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(home(), "jobs", s.Short, "state.json"))
	if err != nil {
		return
	}
	// Job state is optional, and can be between writes during a poll.
	_ = json.Unmarshal(data, &s.job)
	for i, arg := range s.job.RespawnFlags {
		if i+1 == len(s.job.RespawnFlags) {
			break
		}
		value := s.job.RespawnFlags[i+1]
		switch arg {
		case "--model":
			s.Model = cmp.Or(s.Model, value)
		case "--effort":
			s.Effort = cmp.Or(s.Effort, value)
		case "--settings":
			// Do not return environment secrets in status or queue output.
			var settings map[string]any
			if json.Unmarshal([]byte(value), &settings) == nil && settings["env"] != nil {
				settings["env"] = "[redacted]"
				data, _ := json.Marshal(settings)
				s.job.RespawnFlags[i+1] = string(data)
			}
		}
	}
}

func (s *session) ref() string { return cmp.Or(s.Short, s.ID) }

// A background job can still be working or blocked between processes.
func (s *session) pendingJob() bool {
	return s.Kind == "background" && (s.State == "working" || s.State == "blocked")
}

func (s *session) activity() string {
	switch {
	case s.PID == 0:
		return "notLoaded"
	case s.Status == "waiting" || s.State == "blocked":
		return "blocked"
	case s.Status == "busy":
		return "active"
	}
	// queued can remain nonzero on an idle session. Only running tasks count.
	if tasks, _ := s.job.InFlight["tasks"].(float64); tasks > 0 {
		return "waitingOnTasks"
	}
	return "idle"
}

func working(state string) bool { return state == "active" || state == "waitingOnTasks" }

func (s *session) blocker() control.Result {
	need := s.job.Needs
	if need == nil || need == "" {
		need = s.WaitingFor
	}
	if need == nil || need == "" {
		need = "a person"
	}
	return control.Result{"event": "serverRequest", "needs": need, "note": fmt.Sprintf("the session is waiting on a person; open it with `claude attach %s`", s.ref())}
}

// Targets enumerates sessions known by Claude Code, including those without a transcript yet.
func Targets(ctx context.Context) ([]control.Target, error) {
	rows, err := agents(ctx)
	if err != nil {
		return nil, err
	}
	targets := make([]control.Target, 0, len(rows))
	for i := range rows {
		s := &rows[i]
		if s.ID == "" {
			continue
		}
		s.readJob()
		targets = append(targets, control.Target{Agent: "claude", ID: s.ID, ShortID: s.Short, Name: s.Name, Cwd: s.Cwd, Model: s.Model, Effort: s.Effort, Status: s.activity()})
	}
	return targets, nil
}

func lookup(ctx context.Context, id string) (session, error) {
	rows, err := agents(ctx)
	if err != nil {
		return session{}, err
	}
	for _, s := range rows {
		if s.ID == id {
			s.readJob()
			return s, nil
		}
	}
	return session{ID: id, Kind: "transcript"}, nil
}

func seconds(key string, fallback time.Duration) time.Duration {
	if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil && v >= 0 {
		return time.Duration(v * float64(time.Second))
	}
	return fallback
}

func poll() time.Duration  { return seconds("C3TL_POLL", 2*time.Second) }
func grace() time.Duration { return seconds("C3TL_GRACE", 10*time.Second) }

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var backgroundID = regexp.MustCompile(`backgrounded\s*·\s*([0-9a-f]+)`)

func launch(ctx context.Context, cwd string, args []string) (session, error) {
	out, err := runCLI(ctx, cwd, args...)
	if err != nil {
		return session{}, err
	}
	match := backgroundID.FindSubmatch(out)
	if match == nil {
		return session{}, fmt.Errorf("could not find the session id in `claude --bg` output: %.300q", bytes.TrimSpace(out))
	}
	short := string(match[1])
	for range 20 {
		rows, err := agents(ctx)
		if err != nil {
			return session{}, err
		}
		for _, s := range rows {
			if s.Short == short && s.ID != "" {
				s.readJob()
				return s, nil
			}
		}
		if err := pause(ctx, 500*time.Millisecond); err != nil {
			return session{}, err
		}
	}
	return session{}, fmt.Errorf("session %s started but `claude agents` does not list it", short)
}

func (s *session) stop(ctx context.Context) error {
	if _, err := runCLI(ctx, "", "stop", s.ref()); err != nil {
		return err
	}
	for range 20 {
		current, err := lookup(ctx, s.ID)
		if err != nil {
			return err
		}
		if current.PID == 0 && !current.pendingJob() {
			return nil
		}
		if err := pause(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
	return fmt.Errorf("session %s still running after `claude stop`", s.ref())
}
