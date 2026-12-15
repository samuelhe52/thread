package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/samuelhe52/thread/internal/history"
)

const skillUsage = "list|install|uninstall|path [thread] [options]"

// Never search the caller's working directory for a user-wide skill. An
// untrimmed development build knows its own checkout via the compiler.
func skillSource(home string) (string, error) {
	dir := os.Getenv("THREAD_SKILLS_DIR")
	if dir == "" {
		config := os.Getenv("XDG_CONFIG_HOME")
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		b, err := os.ReadFile(filepath.Join(config, "thread", "skills-dir"))
		switch {
		case err == nil:
			dir = strings.TrimSuffix(string(b), "\n")
		case errors.Is(err, os.ErrNotExist):
			if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
				dir = filepath.Join(filepath.Dir(file), "skills")
			}
		default:
			return "", err
		}
	}
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("expected an absolute skills directory. Run ./install.sh from the thread checkout or set THREAD_SKILLS_DIR")
	}
	return filepath.Join(dir, "thread"), nil
}

func projectRoot(path string) (*os.Root, error) {
	if path == "" {
		path = "."
	}
	dir, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	for {
		// Worktrees have a .git file instead of a directory.
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return os.OpenRoot(dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if filepath.Dir(dir) == dir {
			return nil, fmt.Errorf("no Git repository containing %s", path)
		}
		dir = filepath.Dir(dir)
	}
}

type skillTarget struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Detected    bool   `json:"detected"`
	Status      string `json:"status"`
	Destination string `json:"destination,omitempty"`
	Before      string `json:"before,omitempty"`
}

// User skill directories may be shared via symlinks. Resolve project paths
// through os.Root so a checkout can't redirect edits outside its tree.
func skillDir(project *os.Root, path string, create bool) (*os.Root, error) {
	dir := filepath.Dir(path)
	if project != nil {
		rel, err := filepath.Rel(project.Name(), dir)
		if err != nil {
			return nil, err
		}
		if create {
			if err := project.MkdirAll(rel, 0755); err != nil {
				return nil, err
			}
		}
		return project.OpenRoot(rel)
	}
	if create {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(dir)
}

func (t *skillTarget) inspect(dir *os.Root, source string) error {
	t.Status, t.Destination = "not_installed", ""
	info, err := dir.Lstat("thread")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Status = "conflict"
		return nil
	}
	dest, err := dir.Readlink("thread")
	if err != nil {
		return err
	}
	t.Destination = dest
	info, err = os.Stat(filepath.Join(t.Path, "SKILL.md"))
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
		t.Status = "broken"
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		t.Status = "broken"
	case dest == source:
		t.Status = "installed"
	default:
		t.Status = "installed_different_source"
	}
	return nil
}

func (t *skillTarget) apply(project *os.Root, source, action string) error {
	dir, err := skillDir(project, t.Path, action == "install")
	if errors.Is(err, os.ErrNotExist) && action != "install" {
		t.Status = "not_installed"
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	// Recheck after preflight. Two configured targets can share a directory.
	if err := t.inspect(dir, source); err != nil {
		return err
	}
	if action == "list" {
		return nil
	}
	t.Before = t.Status
	if t.Status == "conflict" {
		return errors.New("refusing to modify a real file or directory")
	}
	if action == "uninstall" {
		if t.Status == "not_installed" {
			return nil
		}
		err = dir.Remove("thread")
	} else {
		switch t.Status {
		case "installed":
			return nil
		case "not_installed":
			err = dir.Symlink(source, "thread")
		default:
			tmp := ".thread-" + rand.Text()
			if err = dir.Symlink(source, tmp); err != nil {
				return err
			}
			defer dir.Remove(tmp)
			err = dir.Rename(tmp, "thread")
		}
	}
	if err != nil {
		return err
	}
	t.Detected = true
	return t.inspect(dir, source)
}

func skillsCmd(args []string) error {
	f := flags("skills", skillUsage)
	targets := f.StringArray("target", nil, "claude, codex, agents, omp or agy (repeatable). Changes default to detected directories")
	scope := f.String("scope", "user", "user or project (Git root)")
	path := f.String("path", "", "directory inside the project (default current directory)")
	asJSON := f.Bool("json", false, "emit JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	action := f.Arg(0)
	if f.NArg() > 2 || !slices.Contains([]string{"list", "install", "uninstall", "path"}, action) {
		return errors.New("usage: thread skills " + skillUsage)
	}
	if f.NArg() == 2 && f.Arg(1) != "thread" {
		return fmt.Errorf("unknown skill %q. The available skill is thread", f.Arg(1))
	}
	if action == "path" && (len(*targets) > 0 || f.Changed("scope") || f.Changed("path")) {
		return errors.New("usage: thread skills path [thread] [--json]")
	}
	if *scope != "user" && *scope != "project" {
		return errors.New("--scope must be user or project")
	}
	if f.Changed("path") && *scope != "project" {
		return errors.New("--path requires --scope project")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	source, err := skillSource(home)
	if err != nil {
		return err
	}
	if (action == "path" || action == "install") && !skillAvailable(source) {
		return fmt.Errorf("thread skill unavailable at %q. Run ./install.sh from the thread checkout or set THREAD_SKILLS_DIR to its skills directory", source)
	}
	if action == "path" {
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]string{"skill": "thread", "path": source})
		}
		fmt.Println(source)
		return nil
	}

	var project *os.Root
	if *scope == "project" {
		project, err = projectRoot(*path)
		if err != nil {
			return err
		}
		defer project.Close()
	}
	rows, err := skillTargets(home, project, *targets, source, action)
	if err != nil {
		return err
	}
	note := ""
	if action == "list" && !skillAvailable(source) {
		note = "Skill source unavailable. Run ./install.sh from the thread checkout or set THREAD_SKILLS_DIR."
	} else if action != "list" && len(rows) > 0 {
		note = "Restart affected agents to reload skills."
		if project != nil {
			note += " Project links are machine-specific. Check git status before committing."
		}
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"action": action, "skill": "thread", "path": source, "scope": *scope, "targets": rows, "note": note})
	}
	if action == "list" {
		fmt.Println("thread", source)
	}
	for _, t := range rows {
		status := t.Status
		if t.Before != "" && t.Before != status {
			status = t.Before + " -> " + status
		} else if action == "list" && !t.Detected {
			status = "not detected"
		}
		fmt.Printf("%-8s %-20s %s", t.ID, status, t.Path)
		if t.Destination != "" && t.Status != "installed" {
			fmt.Printf(" -> %s", t.Destination)
		}
		fmt.Println()
	}
	if note != "" {
		fmt.Println(note)
	}
	return nil
}

func skillAvailable(source string) bool {
	if source == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(source, "SKILL.md"))
	return err == nil && info.Mode().IsRegular()
}

func skillTargets(home string, project *os.Root, selected []string, source, action string) ([]skillTarget, error) {
	ids := []string{"claude", "codex", "agents", "omp", "agy"}
	for i, id := range selected {
		if id == "antigravity" {
			selected[i] = "agy"
		} else if !slices.Contains(ids, id) {
			return nil, fmt.Errorf("unknown skill target %q. Choose %s", id, strings.Join(ids, ", "))
		}
	}
	rows := []skillTarget{}
	seen := make(map[string]bool)
	for _, id := range ids {
		if len(selected) != 0 && !slices.Contains(selected, id) {
			continue
		}
		base := history.Home(id)
		if id == "agents" {
			base = filepath.Join(home, ".agents")
		}
		var info os.FileInfo
		var err error
		if project != nil {
			folder := "." + id
			if id == "omp" || id == "agy" {
				folder = ".agents"
			}
			base = filepath.Join(project.Name(), folder)
			info, err = project.Stat(folder)
		} else {
			info, err = os.Stat(base)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("cannot inspect %s: %w", base, err)
		}
		t := skillTarget{ID: id, Path: filepath.Join(base, "skills", "thread"), Detected: info != nil && info.IsDir()}
		if seen[t.Path] {
			continue // OMP and Antigravity share the project's .agents directory.
		}
		seen[t.Path] = true
		if action != "list" && len(selected) == 0 && !t.Detected {
			continue
		}
		if err := t.apply(project, source, "list"); err != nil {
			return nil, fmt.Errorf("cannot inspect %s: %w", t.Path, err)
		}
		if action != "list" && t.Status == "conflict" {
			return nil, fmt.Errorf("refusing to modify a real file or directory at %s. Only symlinks are managed. Nothing changed", t.Path)
		}
		rows = append(rows, t)
	}
	if action == "install" && len(rows) == 0 {
		return nil, errors.New("no agent directories detected. Pass --target to create one (see thread skills --help)")
	}
	if action != "list" {
		for i := range rows {
			if err := rows[i].apply(project, source, action); err != nil {
				return nil, fmt.Errorf("%s %s: %w", action, rows[i].Path, err)
			}
		}
	}
	return rows, nil
}
