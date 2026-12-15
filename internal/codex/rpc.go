// Package codex controls threads through the shared Codex app-server daemon.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type object = map[string]any

func str(v any) string { s, _ := v.(string); return s }
func obj(v any) object { o, _ := v.(object); return o }
func list(v any) []any { a, _ := v.([]any); return a }

func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[1:]), nil
}

func codexHome() (string, error) {
	return expandHome(first(os.Getenv("CODEX_HOME"), "~/.codex"))
}

func socketPath() (string, error) {
	if path := os.Getenv("CODEXCTL_SOCK"); path != "" {
		return expandHome(path)
	}
	home, err := codexHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "app-server-control", "app-server-control.sock"), nil
}

type rpcError struct{ Message string }

func (e *rpcError) Error() string { return e.Message }

type message struct {
	ID     any
	Method string
	Params object
	Result json.RawMessage
	Error  *rpcError
}

// Requests are synchronous, but notifications and server requests can arrive
// before the response. Only the reader touches the receive side of the socket:
// timing out a watch must not poison the connection for the final status RPC.
type client struct {
	ctx       context.Context
	cancel    context.CancelFunc
	stopClose func() bool
	conn      *websocket.Conn
	timeout   time.Duration
	seq       int
	incoming  chan message
	readErr   error // published by closing incoming
	pending   []message
	collect   bool
}

func connect(ctx context.Context, timeout time.Duration, experimental bool) (*client, error) {
	path, err := socketPath()
	if err != nil {
		return nil, err
	}
	d := websocket.Dialer{
		HandshakeTimeout: timeout,
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}
	conn, _, err := d.DialContext(ctx, "ws://localhost/", nil)
	if err != nil {
		return nil, fmt.Errorf("cannot reach Codex daemon at %s (%w); start it with `codex app-server daemon start`", path, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	c := &client{ctx: ctx, cancel: cancel, conn: conn, timeout: timeout, incoming: make(chan message, 8)}
	c.stopClose = context.AfterFunc(ctx, func() { conn.Close() })
	go c.readLoop()
	params := object{"clientInfo": object{"name": "thread", "version": "1"}}
	if experimental {
		params["capabilities"] = object{"experimentalApi": true}
	}
	if err = c.call("initialize", params, nil); err == nil {
		err = c.send(object{"method": "initialized"})
	}
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *client) close() {
	if c.stopClose() {
		c.conn.Close()
	}
	c.cancel()
}

func (c *client) readLoop() {
	defer close(c.incoming)
	for {
		var m message
		if err := c.conn.ReadJSON(&m); err != nil {
			c.readErr = err
			return
		}
		select {
		case c.incoming <- m:
		case <-c.ctx.Done():
			return
		}
	}
}

func (c *client) send(v object) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.conn.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.conn.WriteJSON(v)
}

var errTimeout = errors.New("Codex daemon timed out")

func (c *client) receive(deadline <-chan time.Time) (message, error) {
	select {
	case <-c.ctx.Done():
		return message{}, c.ctx.Err()
	case <-deadline:
		return message{}, errTimeout
	case m, ok := <-c.incoming:
		if !ok {
			if err := c.ctx.Err(); err != nil {
				return message{}, err
			}
			return message{}, fmt.Errorf("Codex daemon disconnected: %w", c.readErr)
		}
		return m, nil
	}
}

func (c *client) call(method string, params object, out any) error {
	c.seq++
	if err := c.send(object{"jsonrpc": "2.0", "id": c.seq, "method": method, "params": params}); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	for {
		m, err := c.receive(timer.C)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if m.Method != "" {
			if c.collect && relevant(m) {
				c.pending = append(c.pending, m)
			}
			continue
		}
		if m.ID != float64(c.seq) {
			continue
		}
		if m.Error != nil {
			return fmt.Errorf("%s: %w", method, m.Error)
		}
		if out != nil {
			if err := json.Unmarshal(m.Result, out); err != nil {
				return fmt.Errorf("%s: %w", method, err)
			}
		}
		return nil
	}
}
