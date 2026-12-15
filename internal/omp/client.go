// Package omp controls one native OMP RPC subprocess per managed session.
package omp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

type response struct {
	Result control.Result  `json:"result,omitempty"`
	Target *control.Target `json:"target,omitempty"`
	Error  string          `json:"error,omitempty"`
}

func receive(conn net.Conn, cancel context.CancelFunc) (control.Request, error) {
	var req control.Request
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	err := json.NewDecoder(conn).Decode(&req)
	if err == nil {
		conn.SetReadDeadline(time.Time{})
		// One request per connection. EOF cancels a pending queue/wait even
		// when a multi-session client exits without sending another command.
		go func() { var b [1]byte; conn.Read(b[:]); cancel() }()
	}
	return req, err
}

func reply(conn net.Conn, v response, err error) error {
	if err != nil {
		v.Error = err.Error()
	}
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return json.NewEncoder(conn).Encode(v)
}

func exchange(ctx context.Context, conn net.Conn, req control.Request) (response, error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var v response
	err := json.NewEncoder(conn).Encode(req)
	if err == nil {
		err = json.NewDecoder(conn).Decode(&v)
	}
	if ctx.Err() != nil {
		return v, ctx.Err()
	}
	if err != nil {
		return v, fmt.Errorf("OMP worker connection: %w", err)
	}
	if v.Error != "" {
		return v, errors.New(v.Error)
	}
	return v, nil
}

// Keep the path short even on Darwin, where TMPDIR may itself exceed the
// sockaddr_un limit. Never follow a pre-created symlink in the shared /tmp.
func socketDir(create bool) (string, error) {
	key := os.Getenv("HOME") + "\x00" + os.Getenv("THREAD_OMP_DIR") + "\x00" + os.Getenv("PI_CODING_AGENT_DIR")
	hash := sha256.Sum256([]byte(key))
	dir := fmt.Sprintf("/tmp/thread-omp-%d-%x", os.Geteuid(), hash[:6])
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0700 || int(fi.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", fmt.Errorf("unsafe OMP socket directory %s: expected private, user-owned directory", dir)
	}
	return dir, nil
}

func address(dir, id string) (string, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\x00") {
		return "", errors.New("invalid OMP session identifier")
	}
	return filepath.Join(dir, id+".sock"), nil
}

func listen(id string) (*net.UnixListener, error) {
	dir, err := socketDir(true)
	if err != nil {
		return nil, err
	}
	path, err := address(dir, id)
	if err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func unavailable(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func request(ctx context.Context, dir string, r control.Request) (response, error) {
	path, err := address(dir, r.ID)
	if err != nil {
		return response{}, err
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return response{}, err
	}
	return exchange(ctx, conn, r)
}

// Targets discovers managed workers without starting omp or reading any
// transcript. Sockets orphaned by a hard kill are not live sessions.
func Targets(ctx context.Context) ([]control.Target, error) {
	dir, err := socketDir(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var targets []control.Target
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".sock")
		if !ok || e.Type()&os.ModeSocket == 0 {
			continue
		}
		v, err := request(ctx, dir, control.Request{Command: "target", ID: id})
		if unavailable(err) {
			continue
		}
		if err != nil {
			return targets, err
		}
		if v.Target == nil || v.Target.ID != id {
			return targets, fmt.Errorf("invalid OMP worker response for %s", id)
		}
		targets = append(targets, *v.Target)
	}
	return targets, nil
}

func start(ctx context.Context, r control.Request) (control.Result, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// A socket pair gives the launcher a private, cancellable handshake
	// before the native session ID (and therefore socket path) is known.
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	parent := os.NewFile(uintptr(fds[0]), "launcher")
	child := os.NewFile(uintptr(fds[1]), "worker")
	conn, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		child.Close()
		return nil, err
	}
	cmd := exec.Command(exe, "_omp")
	cmd.Stdin = child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	child.Close()
	if err != nil {
		conn.Close()
		return nil, err
	}
	defer cmd.Process.Release()
	boot, cancel := context.WithTimeout(ctx, 95*time.Second)
	defer cancel()
	v, err := exchange(boot, conn, r)
	if err != nil {
		return v.Result, err
	}
	if r.Wait > 0 {
		id, ok := v.Result["threadId"].(string)
		if !ok || id == "" {
			return nil, errors.New("OMP did not report a session id")
		}
		result, err := Run(ctx, control.Request{Command: "wait", ID: id, Wait: r.Wait})
		if err != nil {
			return v.Result, err
		}
		return result, nil
	}
	return v.Result, nil
}

// Run sends a command to a managed OMP worker or launches a fresh one.
func Run(ctx context.Context, r control.Request) (control.Result, error) {
	switch r.Command {
	case "models":
		return models(ctx, r)
	case "start":
		return start(ctx, r)
	}
	dir, err := socketDir(false)
	var v response
	if err == nil {
		// Give the supervisor time to return a native timeout result first.
		if r.Command != "wait" && r.Command != "watch" || r.Wait > 0 {
			budget := 15 * time.Second
			switch r.Command {
			case "wait", "watch":
				budget += r.Wait
			case "queue":
				budget += r.Previous + 4*45*time.Second
			case "archive", "stop", "steer":
				budget += 45 * time.Second
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, budget)
			defer cancel()
		}
		v, err = request(ctx, dir, r)
	}
	if unavailable(err) {
		note := fmt.Sprintf("no thread-managed OMP worker for %s; use thread read %s for saved history", r.ID, r.ID)
		if r.Command == "status" {
			return control.Result{"threadId": r.ID, "threadStatus": "disconnected", "note": note}, nil
		}
		return nil, errors.New(note)
	}
	return v.Result, err
}
