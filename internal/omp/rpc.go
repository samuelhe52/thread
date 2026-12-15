package omp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

// Decode only the fields exposed by the controller. In particular, provider
// model descriptors can contain credentials in headers, and get_state also
// returns the full system prompt, schemas, and queued user messages.
type model struct {
	Provider      string `json:"provider"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"contextWindow"`
	MaxTokens     int    `json:"maxTokens"`
	Reasoning     bool   `json:"reasoning"`
	Thinking      *struct {
		Efforts []string `json:"efforts"`
	} `json:"thinking,omitempty"`
}

func (m model) selector() string {
	if m.Provider == "" {
		return m.ID
	}
	return m.Provider + "/" + m.ID
}

type sessionState struct {
	SessionID, SessionName, SessionFile, ThinkingLevel string
	Model                                              model
	IsSettled                                          *bool
}

type frame struct {
	Type, ID, Status, ToolName, Intent, Title, Text, Level, ThinkingLevel string
	Source, Method, NotifyType, ExtensionPath                             string
	Options                                                               []string
	Approval                                                              bool
	Data, Error, Message, Args                                            json.RawMessage
	Success, AgentInvoked, SessionSettled, IsError                        bool
	SupportedProtocolVersions                                             []int
	Model                                                                 model
	AssistantMessageEvent                                                 struct{ Type, Delta string }
}

func (f frame) failure() string {
	var text string
	if json.Unmarshal(f.Error, &text) == nil && text != "" {
		return text
	}
	var detail struct{ Message string }
	if json.Unmarshal(f.Error, &detail) == nil && detail.Message != "" {
		return detail.Message
	}
	return "OMP request failed"
}

// Protocol 2 splits frames larger than 1 MiB into consecutive base64 chunks.
// get_available_models and tool results can both cross this boundary.
func readFrame(s *bufio.Scanner) (frame, error) {
	var payload []byte
	var id string
	var count, size int
	for i := 0; s.Scan(); i++ {
		line := s.Bytes()
		var f frame
		if err := json.Unmarshal(line, &f); err != nil {
			return f, fmt.Errorf("invalid OMP RPC frame: %w", err)
		}
		if f.Type != "rpc_chunk" {
			if i != 0 {
				return f, errors.New("interrupted OMP chunk sequence")
			}
			return f, nil
		}
		var chunk struct {
			ChunkID                  string
			Index, Count, ByteLength int
			Data                     []byte
		}
		if err := json.Unmarshal(line, &chunk); err != nil {
			return f, err
		}
		if i == 0 {
			id, count, size = chunk.ChunkID, chunk.Count, chunk.ByteLength
			if id == "" || count < 2 || count > 256 || size < 1 || size > 64<<20 {
				return f, errors.New("invalid OMP chunk metadata")
			}
			payload = make([]byte, 0, size)
		}
		if chunk.Index != i || chunk.ChunkID != id || chunk.Count != count || chunk.ByteLength != size || len(payload)+len(chunk.Data) > size {
			return f, errors.New("invalid OMP chunk sequence")
		}
		payload = append(payload, chunk.Data...)
		if i+1 == count {
			if len(payload) != size {
				return f, errors.New("incomplete OMP chunk payload")
			}
			var logical frame
			if err := json.Unmarshal(payload, &logical); err != nil {
				return frame{}, err
			}
			return logical, nil
		}
	}
	if err := s.Err(); err != nil {
		return frame{}, err
	}
	return frame{}, io.EOF
}

// Keep just the tail for startup errors, never an unbounded worker log.
type stderrTail []byte

func (t *stderrTail) Write(b []byte) (int, error) {
	const limit = 4096
	n := len(b)
	if n >= limit {
		*t = append((*t)[:0], b[n-limit:]...)
	} else {
		if excess := len(*t) + n - limit; excess > 0 {
			*t = (*t)[excess:]
		}
		*t = append(*t, b...)
	}
	return n, nil
}

type rpc struct {
	cmd     *exec.Cmd
	in      *os.File
	out     io.ReadCloser
	dir     string
	done    chan struct{}
	err     error // published by closing done
	ready   chan frame
	mu      sync.Mutex
	pending map[string]chan frame
	seq     uint64
}

func openRPC(ctx context.Context, r control.Request, m *monitor) (*rpc, error) {
	dir, err := os.MkdirTemp("", "thread-omp-")
	if err != nil {
		return nil, err
	}
	cmd, err := launchCommand(r, dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	var stderr stderrTail
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		os.RemoveAll(dir)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	p := &rpc{cmd: cmd, in: in.(*os.File), out: out, dir: dir, done: make(chan struct{}), ready: make(chan frame, 1), pending: make(map[string]chan frame)}
	pinned := r.Command == "queue"
	go func() {
		err := p.read(m, pinned)
		if !errors.Is(err, io.EOF) {
			p.kill()
		}
		if exit := cmd.Wait(); exit != nil && errors.Is(err, io.EOF) {
			err = exit
		}
		p.err = fmt.Errorf("OMP RPC disconnected: %w", err)
		if detail := strings.TrimSpace(string(stderr)); detail != "" && !errors.Is(err, io.EOF) {
			p.err = fmt.Errorf("%w: %s", p.err, detail)
		}
		close(p.done)
	}()
	select {
	case info := <-p.ready:
		if slices.Contains(info.SupportedProtocolVersions, 2) {
			err = p.call(ctx, "negotiate_protocol", control.Result{"protocolVersion": 2}, nil)
		}
	case <-p.done:
		err = p.err
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *rpc) read(m *monitor, pinned bool) error {
	s := bufio.NewScanner(p.out)
	s.Buffer(nil, 1<<20+1)
	for {
		f, err := readFrame(s)
		if err != nil {
			return err
		}
		// A delayed write can lose ownership after the admission check.
		// OMP emits this unfiltered notice when it moves to a sibling.
		if pinned && f.Type == "notice" && f.Source == "session-persistence" && f.Level == "warning" {
			return errors.New("OMP moved to another session; submission outcome unknown, inspect history before retrying")
		}
		switch f.Type {
		case "ready":
			select {
			case p.ready <- f:
			default:
				return errors.New("duplicate OMP ready frame")
			}
		case "response":
			p.mu.Lock()
			ch := p.pending[f.ID]
			delete(p.pending, f.ID)
			p.mu.Unlock()
			// Deliver prompt acknowledgements to the monitor even if the
			// waiting client is cancelled at the same time as this response.
			if m != nil && strings.HasPrefix(f.ID, "turn-") {
				m.observe(f)
			}
			if ch != nil {
				ch <- f
			}
		case "extension_ui_request":
			if f.ID == "" {
				continue
			}
			var value string
			if m != nil {
				value = m.reviewInput(f)
			}
			// Notifications and widget updates can arrive even during
			// disposal, after stdin has closed. Only dialogs need replies.
			switch f.Method {
			case "select", "editor", "input", "confirm", "ask", "form":
				reply := control.Result{"type": "extension_ui_response", "id": f.ID}
				if value == "" {
					reply["cancelled"] = true
				} else {
					reply["value"] = value
				}
				if err := p.send(reply); err != nil {
					return err
				}
			}
		default:
			if m != nil {
				m.observe(f)
			}
		}
	}
}

func (p *rpc) send(command control.Result) error {
	if err := p.in.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	return json.NewEncoder(p.in).Encode(command)
}

var errUnconfirmed = errors.New("OMP submission outcome unknown; inspect status before retrying")

func (p *rpc) call(ctx context.Context, command string, args control.Result, dest any) error {
	if args == nil {
		args = control.Result{}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ch := make(chan frame, 1)
	p.mu.Lock()
	id, _ := args["id"].(string)
	if id == "" {
		p.seq++
		id = "rpc-" + strconv.FormatUint(p.seq, 10)
	}
	p.pending[id] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.pending, id); p.mu.Unlock() }()
	args["id"], args["type"] = id, command
	if err := p.send(args); err != nil {
		return err
	}
	// After a successful write, losing the caller is not native rejection.
	unconfirmed := func(err error) error {
		if command == "prompt" {
			return errors.Join(errUnconfirmed, err)
		}
		return err
	}
	select {
	case f := <-ch:
		if !f.Success {
			return fmt.Errorf("omp %s: %s", command, f.failure())
		}
		if dest != nil && len(f.Data) > 0 {
			if err := json.Unmarshal(f.Data, dest); err != nil {
				return unconfirmed(err)
			}
		}
		return nil
	case <-ctx.Done():
		return unconfirmed(ctx.Err())
	case <-p.done:
		return p.err
	case <-time.After(45 * time.Second):
		return unconfirmed(fmt.Errorf("timed out waiting for OMP %s response", command))
	}
}

func (p *rpc) kill() {
	// OMP leads its own process group, separate from the caller and supervisor.
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
}

func (p *rpc) close() error {
	defer os.RemoveAll(p.dir)
	// EOF asks OMP to dispose, flush its session and release the native lease.
	p.in.Close()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.kill()
		p.out.Close()
		<-p.done
	}
	if errors.Is(p.err, io.EOF) {
		return nil
	}
	return p.err
}

func models(ctx context.Context, r control.Request) (control.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	p, err := openRPC(ctx, r, nil)
	if err != nil {
		return nil, err
	}
	defer p.close()
	var reply struct{ Models []model }
	if err := p.call(ctx, "get_available_models", nil, &reply); err != nil {
		return nil, err
	}
	return control.Result{"models": reply.Models}, nil
}
