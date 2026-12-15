package omp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/samuelhe52/thread/internal/control"
	"github.com/samuelhe52/thread/internal/history"
)

// Only save launch options we can safely replay. In particular, never serialize
// the Request: the environment, config and prompt may contain credentials.
type resumeSettings struct {
	ID, Profile, Approval, Tier, CacheWarming string
	Tools, AddDirs                          []string
	CompactAt                               int
	Blocked                                 bool
}

func settingsPath(id string) (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "thread", "omp", fmt.Sprintf("%x.json", sha256.Sum256([]byte(id)))), nil
}

var plainArg = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func shellArg(s string) string {
	if plainArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (w *worker) resumeCommand() string {
	cmd := "omp"
	if profile, _ := w.launch["profile"].(string); profile != "" {
		cmd += " --profile " + shellArg(profile)
	}
	return cmd + " --resume " + shellArg(w.target.ID)
}

func rememberLaunch(r control.Request, state sessionState) error {
	if state.SessionFile != "" && (r.Profile != "" || r.Env["PI_CODING_AGENT_DIR"] != "" || r.Env["HOME"] != "") {
		if err := history.RememberOMPTranscript(state.SessionID, state.SessionFile); err != nil {
			return fmt.Errorf("index OMP transcript: %w", err)
		}
	}
	if r.Profile == "" && r.Approval == "" && r.Tier == "" && r.CompactAt == 0 && len(r.Tools) == 0 &&
		len(r.AddDirs) == 0 && len(r.Config) == 0 && len(r.Env) == 0 && r.AppendSystemPrompt == "" {
		return nil
	}
	s := resumeSettings{ID: state.SessionID, Profile: r.Profile, Approval: r.Approval, Tier: r.Tier,
		Tools: r.Tools, AddDirs: r.AddDirs, CompactAt: r.CompactAt}
	if warming, _ := r.Config["providers.cacheWarming"].(string); len(r.Config) == 1 {
		switch warming {
		case "off", "idle", "streaming":
			s.CacheWarming = warming
		}
	}
	if len(r.Env) != 0 || r.AppendSystemPrompt != "" || len(r.Config) != 0 && s.CacheWarming == "" {
		s = resumeSettings{ID: state.SessionID, Blocked: true}
	}
	path, err := settingsPath(state.SessionID)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".launch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func loadSettings(id string) (resumeSettings, error) {
	var s resumeSettings
	path, err := settingsPath(id)
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil // ordinary native sessions use the current OMP defaults
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil || s.ID != id {
		return s, errors.New("invalid saved OMP launch settings; refusing to resume with defaults")
	}
	if s.Blocked {
		return s, errors.New("cannot safely resume this OMP session: the original environment, configuration or system prompt cannot be restored; use start")
	}
	return s, nil
}

// Only the indexed transcript is eligible. The title slot is optional and
// parentSession alone denotes lineage, not necessarily a task subagent.
func recordedCwd(e *history.Entry) (string, error) {
	if !filepath.IsAbs(e.Path) || filepath.Base(filepath.Dir(filepath.Dir(e.Path))) != "sessions" ||
		!strings.HasSuffix(e.Path, "_"+e.ID+".jsonl") {
		return "", errors.New("expected an indexed main OMP session file")
	}
	info, err := os.Lstat(e.Path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular OMP session file")
	}
	f, err := os.Open(e.Path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	type header struct{ Type, ID, Cwd, ForkTrigger, TaskPromptCacheKey string }
	var h header
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	if err = d.Decode(&h); err == nil && h.Type == "title" {
		h = header{}
		err = d.Decode(&h)
	}
	if err != nil || h.Type != "session" || h.ID != e.ID {
		return "", fmt.Errorf("invalid OMP session header: expected session %s", e.ID)
	}
	if h.ForkTrigger == "task" || h.TaskPromptCacheKey != "" {
		return "", errors.New("cannot resume an OMP subagent; queue the main session instead")
	}
	if !filepath.IsAbs(h.Cwd) {
		return "", errors.New("OMP session has no absolute working directory")
	}
	if dir, err := os.Stat(h.Cwd); err != nil || !dir.IsDir() {
		return "", fmt.Errorf("invalid recorded OMP working directory %q", h.Cwd)
	}
	return h.Cwd, nil
}

func resumeLaunch(r control.Request) (control.Request, *history.Entry, error) {
	var launch control.Request
	if err := validateQueue(r); err != nil {
		return launch, nil, err
	}
	e, err := history.ResolveID(r.ID, "omp")
	if err != nil {
		return launch, nil, err
	}
	if e.ID != r.ID {
		return launch, nil, errors.New("OMP resume requires a full indexed session ID")
	}
	cwd, err := recordedCwd(e)
	if err != nil {
		return launch, nil, err
	}
	s, err := loadSettings(e.ID)
	if err != nil {
		return launch, nil, err
	}
	// Queue model/effort settings apply to the restored session, not the
	// temporary fresh session that hosts the lease probe.
	launch = control.Request{Command: "queue", Cwd: cwd, Profile: s.Profile, Approval: s.Approval,
		Tools: s.Tools, AddDirs: s.AddDirs, Tier: s.Tier, CompactAt: s.CompactAt}
	if s.CacheWarming != "" {
		launch.Config = map[string]any{"providers.cacheWarming": s.CacheWarming}
	}
	return launch, e, nil
}

func (w *worker) switchSession(ctx context.Context, r *control.Request) error {
	var fresh sessionState
	if err := w.rpc.call(ctx, "get_state", nil, &fresh); err != nil {
		return err
	}
	// The lease namespace is the profile's sessions directory, not the
	// explicit path passed to switch_session. Never probe the wrong profile.
	if filepath.Dir(filepath.Dir(fresh.SessionFile)) != filepath.Dir(filepath.Dir(w.saved.Path)) {
		return errors.New("OMP session belongs to a different profile or session store; cannot verify ownership")
	}
	if fresh.IsSettled == nil || !*fresh.IsSettled || fresh.SessionID == r.ID {
		return errors.New("expected a fresh, idle OMP RPC session before resume")
	}
	if err := history.CheckOMPPeers(ctx, r.ID, w.rpc.cmd.Process.Pid); err != nil {
		return err
	}
	var lease struct{ Held, Unknown []string }
	if err := w.rpc.call(ctx, "get_session_lease", control.Result{"sessionIds": []string{r.ID}}, &lease); err != nil {
		return fmt.Errorf("cannot verify OMP session lease: %w", err)
	}
	if lease.Held == nil || lease.Unknown == nil || len(lease.Unknown) != 0 {
		return errors.New("OMP session ownership is unknown; nothing was queued")
	}
	if len(lease.Held) != 0 {
		return fmt.Errorf("OMP session %s is already owned by another process; nothing was queued", r.ID)
	}
	// OMP can materialize a new session at a missing or empty explicit path.
	if !history.Mtime(w.saved.Path).Equal(w.saved.Mtime) {
		return errors.New("OMP transcript changed during startup; nothing was queued")
	}
	args := control.Result{"sessionPath": w.saved.Path}
	if provider, modelID, ok := strings.Cut(r.Model, "/"); ok {
		// An explicit pair can replace a saved model that is no longer available.
		args["provider"], args["modelId"] = provider, modelID
		r.Model = ""
	}
	var result struct{ Cancelled *bool }
	if err := w.rpc.call(ctx, "switch_session", args, &result); err != nil {
		return err
	}
	if result.Cancelled == nil || *result.Cancelled {
		return errors.New("OMP session switch cancelled or not confirmed; nothing was queued")
	}
	return nil
}

// A native activation write can move a contended session to a sibling. A
// successful switch (or a held lease, which also counts us) isn't proof of ID.
func (w *worker) state(ctx context.Context) (sessionState, error) {
	var s sessionState
	if err := w.rpc.call(ctx, "get_state", nil, &s); err != nil {
		return s, err
	}
	if e := w.saved; e != nil && (s.SessionID != e.ID || s.SessionFile != e.Path) {
		return s, fmt.Errorf("OMP session identity changed: expected %s at %q, got %s at %q", e.ID, e.Path, s.SessionID, s.SessionFile)
	}
	return s, nil
}

func (w *worker) idleState(ctx context.Context) (sessionState, error) {
	s, err := w.state(ctx)
	if err != nil {
		return s, err
	}
	if s.IsSettled == nil {
		return s, errors.New("OMP RPC lacks native session settlement; update omp")
	}
	if !*s.IsSettled {
		return s, errors.New("OMP session is already busy; nothing was queued")
	}
	return s, nil
}
