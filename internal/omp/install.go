package omp

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/samuelhe52/thread/internal/control"
	"github.com/samuelhe52/thread/internal/history"
)

//go:embed foreground.js
var extension []byte

// Install publishes a standalone OMP extension. Bind it to the installer's
// socket namespace: a named OMP profile changes the agent's environment.
func Install(profile string) (control.Result, error) {
	profile = strings.TrimSpace(profile)
	base := os.Getenv("PI_CONFIG_DIR")
	if base == "" {
		base = ".omp"
	}
	root := filepath.Join(history.Home(""), base)
	agent := history.Home("omp")
	if profile != "" && profile != "default" {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`).MatchString(profile) || strings.HasSuffix(profile, ".") {
			return nil, errors.New("invalid OMP profile name")
		}
		agent = filepath.Join(root, "profiles", profile, "agent")
	} else if os.Getenv("THREAD_OMP_DIR") == "" && os.Getenv("PI_CODING_AGENT_DIR") == "" {
		agent = filepath.Join(root, "agent")
	}
	dir := filepath.Join(agent, "extensions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "thread.js")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("refusing to replace %s", path)
		}
		prior, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !bytes.HasPrefix(prior, []byte("// Installed by thread omp install\n")) {
			return nil, fmt.Errorf("not a thread-managed extension: %s", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	sockets, err := socketDir(true)
	if err != nil {
		return nil, err
	}
	quoted, err := json.Marshal(sockets)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".thread-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(bytes.Replace(extension, []byte(`"THREAD_SOCKET_DIR"`), quoted, 1))
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	return control.Result{"path": path, "note": "Restart interactive OMP to enable foreground control."}, nil
}
