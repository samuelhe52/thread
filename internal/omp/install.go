package omp

import (
	"bytes"
	"crypto/sha256"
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

// Only changes to the embedded extension require a new version.
var extensionVersion = fmt.Sprintf("%.8x", sha256.Sum256(extension))
var versionLine = regexp.MustCompile(`(?m)^const extensionVersion = "([0-9a-f]{16})";$`)

// Bind the copy to the installer's socket namespace. A named OMP profile
// changes the agent's environment.
func renderedExtension() []byte {
	quoted, _ := json.Marshal(socketDirPath())
	source := bytes.Replace(extension, []byte("THREAD_EXTENSION_VERSION"), []byte(extensionVersion), 1)
	return bytes.Replace(source, []byte(`"THREAD_SOCKET_DIR"`), quoted, 1)
}

func extensionPath(profile string) (string, error) {
	base := os.Getenv("PI_CONFIG_DIR")
	if base == "" {
		base = ".omp"
	}
	root := filepath.Join(history.Home(""), base)
	agent := history.Home("omp")
	if profile != "" && profile != "default" {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`).MatchString(profile) || strings.HasSuffix(profile, ".") {
			return "", errors.New("invalid OMP profile name")
		}
		agent = filepath.Join(root, "profiles", profile, "agent")
	} else if os.Getenv("THREAD_OMP_DIR") == "" && os.Getenv("PI_CODING_AGENT_DIR") == "" {
		agent = filepath.Join(root, "agent")
	}
	return filepath.Join(agent, "extensions", "thread.js"), nil
}

// Read only regular, thread-managed files. A missing copy is a normal state
// even if neither the profile nor the socket directory has been created.
func installedExtension(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular OMP extension file: %s", path)
	}
	prior, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(prior, []byte("// Installed by thread omp install\n")) {
		return nil, fmt.Errorf("not a thread-managed extension: %s", path)
	}
	return prior, nil
}

func ExtensionStatus(profile string) (control.Result, error) {
	profile = strings.TrimSpace(profile)
	path, err := extensionPath(profile)
	if err != nil {
		return nil, err
	}
	prior, err := installedExtension(path)
	if err != nil {
		return nil, err
	}
	out := control.Result{"path": path, "expectedVersion": extensionVersion}
	if prior == nil {
		out["extensionStatus"] = "missing"
		return out, nil
	}
	if match := versionLine.FindSubmatch(prior); match != nil {
		out["extensionVersion"] = string(match[1])
	}
	// The version alone can't detect edits or a different socket namespace.
	if bytes.Equal(prior, renderedExtension()) {
		out["extensionStatus"] = "current"
	} else {
		cmd := "thread omp install"
		if profile != "" && profile != "default" {
			cmd += " --profile " + profile
		}
		out["extensionStatus"] = "stale"
		out["note"] = "Installed extension differs from this build. Run " + cmd + " and restart OMP."
	}
	return out, nil
}

// Reinstalling does not reload a running TUI. Pre-versioning copies already
// report the foreground transport, so they also get an upgrade notice.
func checkLoadedExtension(out control.Result) {
	out["expectedVersion"] = extensionVersion
	if out["extensionVersion"] == extensionVersion {
		out["extensionStatus"] = "current"
	} else {
		out["extensionStatus"] = "stale"
		out["note"] = "Running extension differs from this build. Check thread omp status for this profile, reinstall if stale, then restart OMP."
	}
}

func Install(profile string) (control.Result, error) {
	path, err := extensionPath(strings.TrimSpace(profile))
	if err != nil {
		return nil, err
	}
	if _, err := installedExtension(path); err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if _, err := socketDir(true); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".thread-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(renderedExtension())
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	return control.Result{"path": path, "extensionVersion": extensionVersion, "note": "Restart interactive OMP to enable foreground control."}, nil
}

// Uninstall removes only the selected profile's managed copy. Running
// terminals and RPC workers still own their sockets.
func Uninstall(profile string) (control.Result, error) {
	path, err := extensionPath(strings.TrimSpace(profile))
	if err != nil {
		return nil, err
	}
	prior, err := installedExtension(path)
	if err != nil {
		return nil, err
	}
	removed := false
	if prior != nil {
		err = os.Remove(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		removed = err == nil
	}
	return control.Result{"path": path, "removed": removed, "note": "Restart any running OMP terminals for this profile to disable foreground control."}, nil
}
