package control

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// LockQueue protects the entire read-idle-submit sequence across CLI processes.
// Claude stops the old process to resume; Codex may steer an already busy turn.
// Release uses a zero deadline to refuse rather than wait behind a queue.
// Close the file after acknowledgement. Unlinking it would split waiting clients
// between two inodes. Never hold a global state lock while waiting for a turn.
func LockQueue(ctx context.Context, agent, id string, deadline time.Time) (*os.File, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		base = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(base, "thread", "queues")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s-%x.lock", agent, sha256.Sum256([]byte(id)))
	lock, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		if deadline.IsZero() {
			err = fmt.Errorf("session %s is busy; wait for the other operation to finish first", id)
			break
		}
		left := time.Until(deadline)
		if left <= 0 {
			err = fmt.Errorf("another queue owns %s; nothing was queued", id)
			break
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(min(left, 50*time.Millisecond)):
		}
	}
	lock.Close()
	return nil, err
}
