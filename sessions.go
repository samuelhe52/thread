package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/samuelhe52/thread/internal/claude"
	"github.com/samuelhe52/thread/internal/codex"
	"github.com/samuelhe52/thread/internal/control"
	"github.com/samuelhe52/thread/internal/history"
	"github.com/samuelhe52/thread/internal/omp"
)

type backend struct {
	run     func(context.Context, control.Request) (control.Result, error)
	targets func(context.Context) ([]control.Target, error)
}

var backends = map[string]backend{"claude": {claude.Run, claude.Targets}, "codex": {codex.Run, codex.Targets}, "omp": {omp.Run, omp.Targets}}

// A transcript path is evidence for reading, not authority to control the ID in
// its contents. For control, use only known store IDs or runtime identities.
func target(ctx context.Context, ref, agent string) (control.Target, error) {
	key, id := history.Reference(ref)
	if key == "" {
		return control.Target{}, errors.New("empty session reference")
	}
	found := map[string]control.Target{}
	if id {
		e, err := history.ResolveID(key, agent)
		if err == nil {
			if e.Agent == "agy" {
				return control.Target{}, errors.New("agy is read-only")
			}
			t := control.Target{Agent: e.Agent, ID: e.ID}
			if key == e.ID {
				return t, nil
			}
			// An indexed prefix may also match a new worker that has not
			// written its first transcript yet. Count each identity once.
			found[t.Agent+t.ID] = t
		} else if !errors.Is(err, history.ErrNotFound) {
			return control.Target{}, err
		}
	}
	// A freshly launched worker may not have written its transcript yet. Names
	// must match exactly: substring title search is only safe for history reads.
	var failures []error
	for _, a := range []string{"claude", "omp", "codex"} {
		if agent != "" && agent != a {
			continue
		}
		rows, err := backends[a].targets(ctx)
		if err := control.DiscoveryError(err, agent != ""); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", a, err))
		}
		for _, t := range rows {
			if t.ID != "" && (id && strings.HasPrefix(strings.ToLower(t.ID), key) || strings.EqualFold(t.ShortID, key) || !id && strings.EqualFold(t.Name, key)) {
				t.Agent = a
				found[a+t.ID] = t
			}
		}
	}
	if len(found) == 1 {
		for _, t := range found {
			return t, nil
		}
	}
	if len(found) > 1 {
		return control.Target{}, fmt.Errorf("%q matches %d sessions; pass the full id", ref, len(found))
	}
	return control.Target{}, errors.Join(fmt.Errorf("no controllable session matches %q", ref), errors.Join(failures...))
}
func invoke(ctx context.Context, r control.Request) (control.Result, error) {
	b, ok := backends[r.Agent]
	if !ok {
		return nil, fmt.Errorf("unsupported harness %q", r.Agent)
	}
	d, err := b.run(ctx, r)
	if d == nil {
		d = control.Result{}
	}
	d["agent"] = r.Agent
	if r.ID != "" {
		d["threadId"] = r.ID
	}
	if err != nil {
		d["error"] = err.Error()
		return d, err
	}
	if r.Role != "" {
		d["role"] = r.Role
	}
	if r.CompactAt != 0 {
		d["requestedCompactAt"] = r.CompactAt
	}
	if id, _ := d["threadId"].(string); id != "" && (r.Command == "steer" || r.Command == "queue" || r.Command == "start" && d["finished"] != true) {
		d["next"] = "thread wait " + id
	}
	return d, nil
}
func controlCmdRun(ctx context.Context, cmd string, args []string) (any, error) {
	r := control.Request{Command: cmd, Turns: 2, Chars: 1500, Last: 8, MaxEvents: 40}
	var launch launchOptions
	var anyDone, all, dry bool
	var seconds float64
	previous := 3600.0
	usage := map[string]string{"start": "PROMPT", "review": "", "models": "--agent AGENT", "roles": "", "queue": "ID MESSAGE", "steer": "ID MESSAGE", "wait": "ID [ID ...]", "watch": "ID", "status": "ID", "result": "ID", "release": "ID", "stop": "ID"}
	f := flags(cmd, usage[cmd]+" [options]")
	if cmd != "roles" {
		f.StringVar(&r.Agent, "agent", "", "claude, codex or omp")
	}
	f.Bool("json", false, "JSON output (default)")
	switch cmd {
	case "start", "review":
		launch.bind(f, &r)
		f.BoolVar(&dry, "dry-run", false, "print resolved options without launching")
		if cmd == "review" {
			seconds = 3600
			f.StringVar(&r.Base, "base", "", "review against a branch")
			f.StringVar(&r.Commit, "commit", "", "review one commit")
			f.StringVar(&r.Instructions, "instructions", "", "custom review target")
			f.StringVar(&r.Level, "level", "", "Claude review depth")
		}
		f.Float64Var(&seconds, "wait", seconds, "wait up to this many seconds")
	case "status":
		f.IntVar(&r.Last, "last", 8, "latest items to return")
		f.IntVar(&r.Turns, "turns", 2, "recent turns to inspect")
		f.IntVar(&r.Chars, "chars", 1500, "text field clip")
	case "watch":
		f.Float64Var(&seconds, "seconds", 60, "watch duration")
		f.IntVar(&r.MaxEvents, "max-events", 40, "maximum retained events")
		f.IntVar(&r.Chars, "chars", 800, "text field clip")
		f.BoolVar(&r.WaitStart, "wait-start", false, "listen even if initially idle")
	case "wait":
		f.BoolVar(&anyDone, "any", false, "return on first settlement or blocker")
		f.BoolVar(&all, "all", false, "wait for all sessions (default), returning early on blockers")
		f.Float64Var(&seconds, "seconds", 0, "deadline in seconds (default unlimited)")
	case "queue":
		launch.bind(f, &r)
		f.Float64Var(&previous, "max-wait-previous", 3600, "deadline for prior work in seconds")
	case "stop":
		f.BoolVar(&r.KillProcesses, "kill-processes", false, "also terminate managed processes")
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if r.Agent == "agy" {
		return nil, errors.New("agy is read-only")
	}
	if !validAgent(r.Agent) {
		return nil, fmt.Errorf("unknown agent %q", r.Agent)
	}
	if anyDone && all {
		return nil, errors.New("choose --any or --all")
	}
	for _, n := range []float64{seconds, previous} {
		if math.IsNaN(n) || n < 0 || n >= float64(math.MaxInt64)/float64(time.Second) {
			return nil, errors.New("invalid wait duration")
		}
	}
	r.Wait = time.Duration(seconds * float64(time.Second))
	r.Previous = time.Duration(previous * float64(time.Second))
	if r.Last < 1 || r.Turns < 1 || r.Chars < 1 || r.MaxEvents < 1 {
		return nil, errors.New("counts must be positive")
	}
	if cmd == "wait" && f.NArg() > 0 {
		return waitMany(ctx, f.Args(), r, anyDone, invoke)
	}
	n := len(strings.Fields(usage[cmd]))
	if cmd == "models" {
		n = 0
	}
	if cmd == "wait" || f.NArg() != n && !(dry && cmd == "start" && f.NArg() == 0) {
		return nil, fmt.Errorf("usage: thread %s %s [options]", cmd, usage[cmd])
	}
	switch cmd {
	case "roles":
		p, path, err := readRoles()
		if err != nil {
			return nil, err
		}
		for _, preset := range p.Roles {
			if env, ok := preset["env"].(map[string]any); ok {
				for key := range env {
					env[key] = "[redacted]"
				}
			}
		}
		return control.Result{"path": path, "defaultRole": p.Default, "roles": p.Roles}, nil
	case "models":
		if r.Agent == "" {
			return nil, errors.New("models requires --agent")
		}
	case "review":
		if r.Wait <= 0 {
			return nil, errors.New("review requires a positive wait")
		}
		if f.Changed("base") && f.Changed("commit") || f.Changed("instructions") && (f.Changed("base") || f.Changed("commit")) {
			return nil, errors.New("choose one review target: --base, --commit or --instructions")
		}
	case "start":
	default:
		t, err := target(ctx, f.Arg(0), r.Agent)
		if err != nil {
			return nil, err
		}
		r.Agent = t.Agent
		r.ID = t.ID
	}
	if cmd == "start" || cmd == "review" || cmd == "queue" {
		if err := launch.resolve(f, &r); err != nil {
			return nil, err
		}
		if cmd == "review" && r.Agent == "omp" {
			for flag, value := range map[string]string{"base": r.Base, "commit": r.Commit, "instructions": r.Instructions} {
				if f.Changed(flag) && strings.TrimSpace(value) == "" {
					return nil, fmt.Errorf("--%s cannot be empty", flag)
				}
			}
		}
		if dry {
			return resolved(r), nil
		}
	}
	if cmd == "start" || cmd == "steer" || cmd == "queue" {
		r.Message = f.Arg(f.NArg() - 1)
		if r.Message == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return nil, err
			}
			r.Message = string(b)
		}
		if strings.TrimSpace(r.Message) == "" {
			return nil, errors.New("empty message; nothing was sent")
		}
	}
	return invoke(ctx, r)
}

// waitMany owns only subscriptions. Returning early must never stop a worker.
func waitMany(ctx context.Context, refs []string, r control.Request, anyDone bool, run func(context.Context, control.Request) (control.Result, error)) (control.Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		i    int
		data control.Result
		err  error
	}
	results := make([]control.Result, len(refs))
	done := make(chan outcome, len(refs))
	seen := map[string]bool{}
	var failures []error
	var pending []int
	for i, ref := range refs {
		t, err := target(ctx, ref, r.Agent)
		if err == nil && seen[t.ID] {
			err = fmt.Errorf("duplicate session %s", t.ID)
		}
		if err != nil {
			results[i] = control.Result{"ref": ref, "error": err.Error()}
			failures = append(failures, err)
			continue
		}
		seen[t.ID] = true
		results[i] = control.Result{"agent": t.Agent, "threadId": t.ID, "pending": true}
		pending = append(pending, i)
	}
	if len(refs) == 1 {
		if len(failures) > 0 {
			return results[0], failures[0]
		}
		r.Agent = results[0]["agent"].(string)
		r.ID = results[0]["threadId"].(string)
		return run(ctx, r)
	}
	if err := errors.Join(failures...); err != nil {
		return control.Result{"results": results, "finished": false, "error": err.Error()}, err
	}
	for _, i := range pending {
		q := r
		q.Agent = results[i]["agent"].(string)
		q.ID = results[i]["threadId"].(string)
		go func() { d, err := run(ctx, q); done <- outcome{i, d, err} }()
	}
	finished := 0
	blocked := false
	for range pending {
		select {
		case <-ctx.Done():
			return control.Result{"results": results, "error": ctx.Err().Error()}, ctx.Err()
		case o := <-done:
			results[o.i] = o.data
			if o.err != nil {
				failures = append(failures, o.err)
			}
			if o.data["finished"] == true {
				finished++
			}
			blocked = o.data["threadStatus"] == "blocked" || o.data["serverRequest"] != nil
			if !blocked && o.err == nil && !(anyDone && finished > 0) {
				continue
			}
		}
		break
	}
	d := control.Result{"results": results, "finished": finished == len(refs) || anyDone && finished > 0}
	if blocked {
		d["blocked"] = true
	}
	if err := errors.Join(failures...); err != nil {
		d["error"] = err.Error()
		return d, err
	}
	return d, nil
}
