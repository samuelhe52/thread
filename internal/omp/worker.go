package omp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/control"
	"github.com/samuelhe52/thread/internal/history"
)

type worker struct {
	monitor
	rpc   *rpc
	saved *history.Entry
	// Serialize mutating commands, never waits, discovery or snapshots.
	mutate   chan struct{}
	shutdown func() error
}

func (w *worker) initialize(ctx context.Context, r control.Request) error {
	if err := w.rpc.call(ctx, "set_event_filter", control.Result{
		"events":         []string{"agent_start", "agent_end", "message_update", "message_end", "tool_execution_start", "tool_execution_end", "auto_compaction_start", "auto_compaction_end", "auto_retry_start", "auto_retry_end", "session_info_update", "config_update"},
		"messageUpdates": "delta",
	}, nil); err != nil {
		return err
	}
	if r.Name != "" {
		if err := w.rpc.call(ctx, "set_session_name", control.Result{"name": r.Name}, nil); err != nil {
			return err
		}
	}
	state, err := w.idleState(ctx)
	if err != nil {
		return err
	}
	if r.Profile == "" {
		var ok bool
		if r.Profile, ok = os.LookupEnv("OMP_PROFILE"); !ok {
			r.Profile = os.Getenv("PI_PROFILE")
		}
	}
	if w.saved == nil {
		if err := rememberLaunch(r, state); err != nil {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.target = control.Target{Agent: "omp", ID: state.SessionID, Cwd: r.Cwd, Name: state.SessionName, Model: state.Model.selector(), Effort: state.ThinkingLevel, PID: w.rpc.cmd.Process.Pid, Updated: time.Now(), Status: "idle"}
	if w.target.Name == "" {
		w.target.Name = r.Name
	}
	w.launch = control.Result{
		"model": w.target.Model, "effort": w.target.Effort,
		"requestedTier": r.Tier, "requestedCompactAt": r.CompactAt,
		"profile": r.Profile, "tools": r.Tools, "approvalMode": r.Approval,
	}
	return nil
}

func (w *worker) prompt(ctx context.Context, r control.Request) (control.Result, error) {
	var menu *reviewMenu
	if r.Command == "review" {
		var err error
		menu, err = w.rpc.prepareReview(ctx, r)
		if err != nil {
			return nil, err
		}
		r.Message = "/review"
	}
	w.mu.Lock()
	if w.current.active() {
		w.mu.Unlock()
		return nil, errors.New("OMP session became busy; nothing was queued")
	}
	t := w.begin()
	t.review = menu
	w.mu.Unlock()
	err := w.rpc.call(ctx, "prompt", control.Result{"id": t.id, "message": r.Message}, nil)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		if errors.Is(err, errUnconfirmed) {
			return w.snapshot(t), err
		}
		if t == w.current && !t.invoked && t.active() {
			t.failure = err.Error()
			w.finish("failed")
		}
		return nil, err
	}
	if menu != nil {
		if menu.err != nil {
			return nil, menu.err
		}
		if menu.mode != "" || menu.detail.title != "" {
			return nil, errors.New("OMP /review did not present the expected target dialogs")
		}
	}
	out := w.snapshot(t)
	if r.Command == "queue" {
		out["queued"] = true
	}
	return out, nil
}

func validateQueue(r control.Request) error {
	if r.Tier != "" || r.CompactAt != 0 || len(r.Config) != 0 || len(r.Env) != 0 || r.Profile != "" ||
		r.Approval != "" || len(r.Tools) != 0 || len(r.AddDirs) != 0 || r.AppendSystemPrompt != "" || r.Name != "" {
		return errors.New("OMP tier, compaction and settings are launch-only; use start")
	}
	switch r.Effort {
	case "", "off", "minimal", "low", "medium", "high", "xhigh", "max", "auto":
	default:
		return fmt.Errorf("invalid OMP thinking level %q", r.Effort)
	}
	return nil
}

func (w *worker) configure(ctx context.Context, r control.Request) error {
	if err := validateQueue(r); err != nil {
		return err
	}
	if r.Model != "" {
		provider, id, ok := strings.Cut(r.Model, "/")
		if !ok {
			w.mu.Lock()
			provider, _, _ = strings.Cut(w.target.Model, "/")
			w.mu.Unlock()
			id = r.Model
		}
		if err := w.rpc.call(ctx, "set_model", control.Result{"provider": provider, "modelId": id}, nil); err != nil {
			return err
		}
	}
	if r.Effort != "" {
		if err := w.rpc.call(ctx, "set_thinking_level", control.Result{"level": r.Effort}, nil); err != nil {
			return err
		}
	}
	if r.Model != "" || r.Effort != "" {
		state, err := w.idleState(ctx)
		if err != nil {
			return err
		}
		w.mu.Lock()
		w.target.Model, w.target.Effort = state.Model.selector(), state.ThinkingLevel
		w.mu.Unlock()
	}
	return nil
}

func (w *worker) command(ctx context.Context, r control.Request) (control.Result, error) {
	switch r.Command {
	case "status", "wait", "result", "watch":
		return w.query(ctx, r)
	case "queue", "steer", "stop", "release":
	default:
		return nil, fmt.Errorf("unsupported OMP command %q", r.Command)
	}
	var timeout <-chan time.Time
	if r.Command == "queue" && r.Previous > 0 {
		timeout = time.After(r.Previous)
	}
	for {
		select {
		case w.mutate <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout:
			return nil, errors.New("OMP worker busy; nothing was queued")
		}
		w.mu.Lock()
		t := w.current
		active := t.active()
		out := w.snapshot(t)
		w.mu.Unlock()
		if r.Command == "queue" && active {
			<-w.mutate
			if r.Previous > 0 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-t.done:
					continue
				case <-timeout:
				}
			}
			return nil, fmt.Errorf("OMP still active after %s; nothing was queued. Use steer or stop", r.Previous)
		}
		defer func() { <-w.mutate }()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch r.Command {
		case "queue":
			if err := w.configure(ctx, r); err != nil {
				return nil, err
			}
			return w.prompt(ctx, r)
		case "steer":
			if !active {
				return nil, errors.New("no active OMP turn to steer; use queue to start a new turn")
			}
			if err := w.rpc.call(ctx, "steer", control.Result{"message": r.Message}, nil); err != nil {
				return nil, err
			}
			out["steered"] = true
		case "release":
			// Hold mutate through shutdown: it cancels pending submissions
			// before they can acquire the worker and send another prompt.
			if !active {
				state, err := w.state(ctx)
				if err != nil {
					return nil, err
				}
				active = state.IsSettled == nil || !*state.IsSettled
			}
			if active {
				return nil, errors.New("OMP session is still active; use `wait` or `stop` first")
			}
			if err := w.shutdown(); err != nil {
				return nil, err
			}
			return control.Result{"threadId": w.target.ID, "released": true, "resume": w.resumeCommand()}, nil
		case "stop":
			if active {
				if err := w.rpc.call(ctx, "abort_and_restore_queue", nil, nil); err != nil && !r.KillProcesses {
					return nil, err
				}
			}
			w.mu.Lock()
			out = w.snapshot(t)
			w.mu.Unlock()
			out["interrupted"] = active
			if r.KillProcesses {
				if err := w.shutdown(); err != nil {
					return nil, err
				}
				out["threadStatus"], out["finished"], out["activeTurnId"] = "notLoaded", true, nil
				if active {
					out["turnStatus"] = "interrupted"
				}
				out["resume"] = w.resumeCommand()
			}
		}
		return out, nil
	}
}

// Serve is the private, detached half of start and resume. Its stdin is a duplex Unix
// socket inherited from the launcher. No secrets or prompts travel in argv.
func Serve(args []string) error {
	if len(args) != 0 {
		return errors.New("_omp takes no arguments")
	}
	boot, err := net.FileConn(os.Stdin)
	if err != nil {
		return err
	}
	os.Stdin.Close()
	defer boot.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	startup, end := context.WithTimeout(ctx, 90*time.Second)
	defer end()
	r, err := receive(boot, end)
	if err != nil {
		return err
	}
	w := &worker{monitor: monitor{next: newTurn(1)}, mutate: make(chan struct{}, 1)}
	launch := r
	switch r.Command {
	case "start", "review":
	case "queue":
		launch, w.saved, err = resumeLaunch(r)
		if err != nil {
			return reply(boot, response{}, err)
		}
	default:
		return reply(boot, response{}, errors.New("expected OMP start, review or queue request"))
	}
	w.rpc, err = openRPC(startup, launch, &w.monitor)
	if err != nil {
		return reply(boot, response{}, err)
	}
	var listener *net.UnixListener
	w.shutdown = sync.OnceValue(func() error {
		if listener != nil {
			listener.Close()
		}
		cancel()
		err := w.rpc.close()
		// A tool that outlived native disposal still belongs to this worker's
		// process group. Do not leave it running after shutdown.
		w.rpc.kill()
		return err
	})
	defer w.shutdown()
	if w.saved != nil {
		if err := w.switchSession(startup, &r); err != nil {
			return reply(boot, response{}, err)
		}
	}
	if err := w.initialize(startup, launch); err != nil {
		return reply(boot, response{}, err)
	}
	if w.saved != nil {
		if err := w.configure(startup, r); err != nil {
			return reply(boot, response{}, err)
		}
		if err := history.CheckOMPPeers(startup, r.ID, w.rpc.cmd.Process.Pid); err != nil {
			return reply(boot, response{}, err)
		}
	}
	listener, err = listen(w.target.ID)
	if err != nil {
		return reply(boot, response{}, err)
	}
	out, err := w.prompt(startup, r)
	if err != nil && !errors.Is(err, errUnconfirmed) {
		return reply(boot, response{Result: out}, err)
	}
	if w.saved != nil {
		// Admission can be the first write. Check even if the launcher went
		// away after sending: never serve a sibling under the original ID.
		if _, check := w.state(ctx); check != nil {
			w.rpc.kill()
			w.shutdown()
			return reply(boot, response{}, fmt.Errorf("OMP submission outcome unknown; worker stopped, inspect history before retrying: %w", check))
		}
	}
	// Once submitted, the worker belongs to the session, not the launcher.
	// It remains discoverable even if the launcher closed the bootstrap socket.
	_ = reply(boot, response{Result: out}, err)
	boot.Close()
	end()
	go func() {
		select {
		case <-ctx.Done():
		case <-w.rpc.done:
		}
		w.shutdown()
	}()
	var clients sync.WaitGroup
	for {
		conn, err := listener.Accept()
		if err != nil {
			w.shutdown()
			clients.Wait()
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		clients.Go(func() { w.handle(ctx, conn) })
	}
}

func (w *worker) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := receive(conn, cancel)
	if err != nil {
		return
	}
	if r.Command == "target" {
		w.mu.Lock()
		target := w.target
		w.mu.Unlock()
		reply(conn, response{Target: &target}, nil)
		return
	}
	out, err := w.command(ctx, r)
	if errors.Is(err, context.Canceled) {
		err = errors.New("OMP worker disconnected")
	}
	reply(conn, response{Result: out}, err)
}
