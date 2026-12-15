package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"syscall"
)

// Keep codexctl's file and field names. Preserve unknown keys and numeric
// precision, including in records not managed by this version of thread.
type state map[string]json.RawMessage

type settings map[string]any

func statePath() (string, error) {
	base, err := expandHome(first(os.Getenv("XDG_STATE_HOME"), "~/.local/state"))
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "codexctl", "threads.json"), nil
}

func readState(path string) (state, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state{}, nil
	}
	if err != nil {
		return nil, err
	}
	var all state
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if all == nil {
		return nil, fmt.Errorf("%s: expected an object", path)
	}
	return all, nil
}

func (all state) thread(id string) (settings, error) {
	raw, ok := all[id]
	if !ok {
		return settings{}, nil
	}
	var s settings
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&s); err != nil {
		return nil, fmt.Errorf("saved Codex settings for %s: %w", id, err)
	}
	if s == nil {
		return nil, fmt.Errorf("invalid saved Codex settings for %s", id)
	}
	// A corrupt permission must not turn into an untracked thread's more
	// permissive defaults. Missing reviewer is valid in older codexctl files.
	for _, key := range []string{"sandbox", "approvalPolicy", "approvalsReviewer"} {
		if v, ok := s[key]; ok && str(v) == "" {
			return nil, fmt.Errorf("invalid saved Codex %s for %s", key, id)
		}
	}
	return s, nil
}

func loadThread(id string) (settings, error) {
	path, err := statePath()
	if err != nil {
		return nil, err
	}
	all, err := readState(path)
	if err != nil {
		return nil, err
	}
	return all.thread(id)
}

func saveThread(id string, fields settings) error {
	path, err := statePath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Lock a stable sibling; the state inode changes on each atomic rename.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	all, err := readState(path)
	if err != nil {
		return err
	}
	s, err := all.thread(id)
	if err != nil {
		return err
	}
	maps.Copy(s, fields)
	all[id], err = json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".threads-*") // mode 0600; overrides may contain secrets
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(all)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
