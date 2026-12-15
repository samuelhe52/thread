package claude

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

// Run executes a command on a fully resolved Claude session ID.
func Run(ctx context.Context, r control.Request) (control.Result, error) {
	switch r.Command {
	case "models":
		return models(), nil
	case "start", "review":
		return start(ctx, r)
	case "queue", "steer":
		if strings.TrimSpace(r.Message) == "" {
			return nil, fmt.Errorf("empty message")
		}
	}
	var queueDeadline time.Time
	if r.Command == "queue" {
		queueDeadline = time.Now().Add(r.Previous)
	}
	if r.Command == "queue" || r.Command == "release" {
		lock, err := control.LockQueue(ctx, "claude", r.ID, queueDeadline)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
	}
	s, err := lookup(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	tr := &transcript{id: s.ID}
	if r.Command != "release" {
		if err := tr.read(); err != nil {
			return nil, err
		}
		if s.Kind == "transcript" && tr.path == "" {
			return nil, fmt.Errorf("no Claude session matches %q", r.ID)
		}
	}
	var deadline time.Time
	if r.Wait > 0 {
		deadline = time.Now().Add(r.Wait)
	}
	var out control.Result
	switch r.Command {
	case "status":
		tr.settle(s.activity())
		out = status(r, s, tr)
	case "result":
		tr.settle(s.activity())
		out, err = result(tr)
	case "wait":
		out, err = waitFor(ctx, r, s, tr, deadline, max(0, len(tr.turns)-1))
	case "watch":
		out, err = watch(ctx, r, s, tr, deadline)
	case "queue", "steer":
		out, err = resume(ctx, r, s, tr, queueDeadline)
	case "stop", "release":
		out, err = stop(ctx, r, s, tr)
	default:
		return nil, fmt.Errorf("unsupported Claude operation %q", r.Command)
	}
	if err != nil {
		return nil, err
	}
	out["threadId"] = s.ID
	if model := cmp.Or(s.Model, tr.model); model != "" {
		out["model"] = model
	}
	if s.Effort != "" {
		out["effort"] = s.Effort
	}
	return out, nil
}

func status(r control.Request, s session, tr *transcript) control.Result {
	state := s.activity()
	out := control.Result{"threadId": s.ID, "shortId": nullable(s.Short), "name": nullable(s.Name), "cwd": nullable(cmp.Or(s.Cwd, tr.cwd)), "threadStatus": state,
		"launchFlags": s.job.RespawnFlags, "activeTurnId": nullable(tr.activeID()), "lastTurn": nil}
	if t := tr.current(); t != nil {
		out["lastTurn"] = control.Result{"id": nullable(t.id), "origin": nullable(t.origin), "status": t.status, "durationMs": t.duration}
	}
	recent := []control.Result{}
	limit := cmp.Or(r.Last, 8)
	for ti := len(tr.turns) - 1; ti >= max(0, len(tr.turns)-max(1, r.Turns)) && len(recent) < limit; ti-- {
		t := &tr.turns[ti]
		for i := len(t.items) - 1; i >= 0 && len(recent) < limit; i-- {
			item := maps.Clone(t.items[i])
			clipFields(item, r.Chars)
			item["turn"] = nullable(t.id)
			recent = append(recent, item)
		}
	}
	slices.Reverse(recent)
	out["recent"] = recent
	if state == "blocked" {
		out["blocked"] = s.blocker()
	}
	if state == "waitingOnTasks" {
		out["inFlight"] = s.job.InFlight
	}
	return out
}

func result(tr *transcript) (control.Result, error) {
	out := control.Result{"threadId": tr.id, "turnId": nil, "text": nil}
	for i := len(tr.turns) - 1; i >= 0 && out["text"] == nil; i-- {
		t := &tr.turns[i]
		for j := len(t.items) - 1; j >= 0; j-- {
			if item := t.items[j]; item["type"] == "agentMessage" {
				out["turnId"], out["turnStatus"], out["text"] = nullable(t.id), t.status, item["text"]
				break
			}
		}
	}
	review, err := reviewOutput(tr.path, time.Time{}, true)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, review)
	return out, nil
}

func resume(ctx context.Context, r control.Request, s session, tr *transcript, deadline time.Time) (control.Result, error) {
	out := control.Result{"threadId": s.ID, "note": handoff}
	if r.Command == "steer" {
		if !working(s.activity()) {
			return nil, fmt.Errorf("no active turn to steer (session is %s); use `queue` to start a new turn", s.activity())
		}
		out["steered"], out["interruptedTurnId"] = true, nil
		if t := tr.current(); t != nil {
			out["interruptedTurnId"] = nullable(t.id)
		}
		out["note"] = "Claude Code cannot add input to a running turn. The session was interrupted and continued with this message. Commands the previous turn started may still be running. Nothing will notify you when this session settles; run `next` to wait for it"
	} else {
		done, err := settle(ctx, &s, tr, deadline, false)
		if err != nil {
			return nil, err
		}
		if s.activity() == "blocked" {
			return nil, fmt.Errorf("session is waiting on a person (%v); answer it with `claude attach %s` first", s.blocker()["needs"], s.ref())
		}
		if !done {
			return nil, fmt.Errorf("the session is still working after %s; nothing was queued. Use `steer`, `stop`, or retry", r.Previous)
		}
		out["queued"] = true
	}
	// A live process or any new launch flag causes --resume to fork a copy.
	if s.PID != 0 {
		if err := s.stop(ctx); err != nil {
			return nil, err
		}
	}
	if err := tr.read(); err != nil {
		return nil, err
	}
	current, err := launch(ctx, cmp.Or(s.Cwd, tr.cwd), []string{"--bg", "--resume", s.ID, "--", r.Message})
	if err != nil {
		return nil, err
	}
	if current.ID != s.ID {
		return nil, fmt.Errorf("claude started a copy (%s) instead of continuing %s", current.ID, s.ID)
	}
	next := &transcript{id: s.ID, path: transcriptPath(s.ID)}
	if next.path == tr.path {
		next.offset = tr.offset
	}
	id, err := newTurn(ctx, next, tr.turns, time.Time{})
	if err != nil {
		return nil, err
	}
	out["turnId"] = nullable(id)
	if r.Command == "queue" {
		out["launchFlags"] = current.job.RespawnFlags
	}
	return out, nil
}

type process struct {
	parent int
	start  string
}

func processes(ctx context.Context) (map[int]process, error) {
	data, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,lstart=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing session processes: %w", err)
	}
	rows := make(map[int]process)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(fields[0])
		parent, _ := strconv.Atoi(fields[1])
		if pid > 1 {
			rows[pid] = process{parent, strings.Join(fields[2:], " ")}
		}
	}
	return rows, nil
}

func descendants(ctx context.Context, pid int) (map[int]string, error) {
	if pid <= 1 {
		return nil, nil
	}
	rows, err := processes(ctx)
	if err != nil {
		return nil, err
	}
	children := map[int][]int{}
	for child, proc := range rows {
		children[proc.parent] = append(children[proc.parent], child)
	}
	found := map[int]string{}
	queue := []int{pid}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if child == os.Getpid() {
				continue
			}
			found[child] = rows[child].start
			queue = append(queue, child)
		}
	}
	return found, nil
}

func stop(ctx context.Context, r control.Request, s session, tr *transcript) (control.Result, error) {
	release := r.Command == "release"
	if release {
		if s.Kind != "background" {
			return nil, fmt.Errorf("%s is not a Claude background session; nothing to release", s.ID)
		}
		state := s.activity()
		if working(state) || state == "blocked" || s.pendingJob() {
			return nil, fmt.Errorf("Claude session is still working or blocked; use `wait` or `stop` first")
		}
	}
	var children map[int]string
	if release || r.KillProcesses {
		var err error
		children, err = descendants(ctx, s.PID)
		if err != nil {
			return nil, err
		}
	}
	var active string
	stopped := false
	if release {
		if _, err := runCLI(ctx, "", "rm", s.ref()); err != nil {
			return nil, err
		}
	} else if s.PID != 0 || s.pendingJob() {
		active = tr.activeID()
		if err := s.stop(ctx); err != nil {
			return nil, err
		}
		stopped = true
	}
	killed := 0
	if len(children) != 0 {
		// Claude may have reaped these processes itself. Skip reused PIDs.
		rows, err := processes(ctx)
		if err != nil {
			return nil, err
		}
		for pid, start := range children {
			if rows[pid].start == start && syscall.Kill(pid, syscall.SIGTERM) == nil {
				killed++
			}
		}
	}
	resume := "claude --resume " + s.ID
	if release {
		return control.Result{"released": true, "resume": resume, "note": "Claude may have deleted the session's worktree."}, nil
	}
	out := control.Result{"interrupted": active != "", "turnId": nullable(active), "stopped": stopped, "resume": resume}
	if r.KillProcesses {
		out["processesKilled"] = killed
	} else {
		out["note"] = "commands the session started may still be running; pass --kill-processes to end them"
	}
	return out, nil
}
