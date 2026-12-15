package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/samuelhe52/thread/internal/control"
)

var policyType = map[string]string{
	"danger-full-access": "dangerFullAccess", "workspace-write": "workspaceWrite", "read-only": "readOnly",
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func optional(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func validate(r control.Request) error {
	switch r.Command {
	case "start", "queue", "steer":
		if strings.TrimSpace(r.Message) == "" {
			return errors.New("empty message")
		}
	case "review":
		if (r.Base != "" && r.Commit != "") || (r.Instructions != "" && (r.Commit != "" || r.Base != "")) {
			return errors.New("choose only one of --base, --commit and --instructions")
		}
	}
	if r.Sandbox != "" && policyType[r.Sandbox] == "" {
		return fmt.Errorf("invalid Codex sandbox %q", r.Sandbox)
	}
	switch r.Approval {
	case "", "never", "on-request", "untrusted":
	default:
		return fmt.Errorf("invalid Codex approval policy %q", r.Approval)
	}
	switch r.Reviewer {
	case "", "auto_review", "user", "guardian_subagent":
	default:
		return fmt.Errorf("invalid Codex approvals reviewer %q", r.Reviewer)
	}
	switch r.ReasoningSummary {
	case "", "auto", "concise", "detailed", "none":
	default:
		return fmt.Errorf("invalid reasoning summary %q", r.ReasoningSummary)
	}
	if r.CompactAt < 0 {
		return errors.New("--compact-at must be positive")
	}
	if r.Sandbox == "read-only" && len(r.AddDirs) > 0 {
		return errors.New("--add-dir cannot grant write access with --sandbox read-only")
	}
	return nil
}

// A config profile is a file layered over the user's config, not a named
// permission profile. The shared daemon accepts overrides but no profile flag.
var profileName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func loadProfile(name string) (object, error) {
	if !profileName.MatchString(name) {
		return nil, fmt.Errorf("invalid Codex profile name %q", name)
	}
	home, err := codexHome()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, name+".config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	profile := object{}
	if err := toml.Unmarshal(data, &profile); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return profile, nil
}

// Turn dotted overrides into an update of an existing profile table when
// possible. Otherwise preserve the dotted key for the app-server to resolve.
func setOverride(config object, key string, value any) {
	for {
		k, rest, ok := strings.Cut(key, ".")
		if !ok || obj(config[k]) == nil {
			config[key] = value
			return
		}
		config, key = obj(config[k]), rest
	}
}

func (c *client) launchSettings(r control.Request) (settings, error) {
	s := settings{}
	s.pin(r)
	config := object{}
	if r.Profile != "" {
		var err error
		config, err = loadProfile(r.Profile)
		if err != nil {
			return nil, err
		}
	}
	for k, v := range r.Config {
		setOverride(config, k, v)
	}
	// review/start has no turn-level inference options.
	if r.Command == "review" {
		if r.Effort != "" {
			config["model_reasoning_effort"] = r.Effort
		}
		if r.ReasoningSummary != "" {
			config["model_reasoning_summary"] = r.ReasoningSummary
		}
	}
	if r.CompactAt > 0 {
		config["model_auto_compact_token_limit"] = r.CompactAt
	}
	for k, v := range r.Env {
		if k == "" || strings.ContainsAny(k, ".=\x00") || strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("invalid shell environment key or value for %q", k)
		}
		setOverride(config, "shell_environment_policy.set."+k, v)
	}
	// These flags append rather than replacing existing instructions or roots.
	var base struct{ Config object }
	if r.AppendSystemPrompt != "" || len(r.AddDirs) != 0 {
		if err := c.call("config/read", object{"cwd": r.Cwd}, &base); err != nil {
			return nil, err
		}
	}
	if r.AppendSystemPrompt != "" {
		prior, ok := config["developer_instructions"]
		if !ok {
			prior = base.Config["developer_instructions"]
		}
		prefix := str(prior)
		if prefix != "" {
			prefix += "\n\n"
		}
		s["developerInstructions"] = prefix + r.AppendSystemPrompt
	}
	if len(r.AddDirs) != 0 {
		const key = "sandbox_workspace_write.writable_roots"
		roots := config[key]
		if roots == nil {
			roots = obj(config["sandbox_workspace_write"])["writable_roots"]
		}
		if roots == nil {
			roots = obj(base.Config["sandbox_workspace_write"])["writable_roots"]
		}
		paths := make([]string, 0, len(list(roots))+len(r.AddDirs))
		for _, root := range list(roots) {
			paths = append(paths, str(root))
		}
		for _, dir := range r.AddDirs {
			path, err := expandHome(dir)
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(r.Cwd, path)
			}
			path = filepath.Clean(path)
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
		setOverride(config, key, paths)
	}
	if len(config) > 0 {
		s["config"] = config
	}
	return s, nil
}

// A mode switch has no saved policy to replay. Apply the session's launch
// overrides over the daemon's project config, including explicit false values.
func (c *client) workspacePolicy(cwd string, config object) (object, error) {
	var base struct{ Config object }
	if err := c.call("config/read", object{"cwd": cwd}, &base); err != nil {
		return nil, err
	}
	const section = "sandbox_workspace_write"
	policy := object{"type": "workspaceWrite"}
	for key, field := range map[string]string{
		"writable_roots": "writableRoots", "network_access": "networkAccess",
		"exclude_slash_tmp": "excludeSlashTmp", "exclude_tmpdir_env_var": "excludeTmpdirEnvVar",
	} {
		v := obj(base.Config[section])[key]
		if value, ok := obj(config[section])[key]; ok {
			v = value
		}
		if value, ok := config[section+"."+key]; ok {
			v = value
		}
		if v != nil {
			policy[field] = v
		}
	}
	return policy, nil
}

// thread/start and thread/resume take a mode; turn/start requires the exact
// policy object, including writable roots and network settings.
func (s settings) pin(r control.Request) {
	mode := first(r.Sandbox, str(s["sandbox"]), "danger-full-access")
	if mode != str(s["sandbox"]) || s["sandboxPolicy"] == nil {
		s["sandboxPolicy"] = object{"type": policyType[mode]}
	}
	s["sandbox"] = mode
	s["approvalPolicy"] = first(r.Approval, str(s["approvalPolicy"]), "never")
	s["approvalsReviewer"] = first(r.Reviewer, str(s["approvalsReviewer"]), "auto_review")
}

func (s settings) checkPolicy(policy object) error {
	mode := str(s["sandbox"])
	if policyType[mode] == "" || str(policy["type"]) != policyType[mode] {
		return fmt.Errorf("got sandbox %q, expected '%s'; no turn started", str(policy["type"]), mode)
	}
	return nil
}

func (s settings) threadParams() object {
	params := object{}
	for _, k := range []string{"config", "developerInstructions", "sandbox", "approvalPolicy", "approvalsReviewer"} {
		if s[k] != nil {
			params[k] = s[k]
		}
	}
	if params["sandbox"] != nil && params["approvalsReviewer"] == nil {
		params["approvalsReviewer"] = "auto_review"
	}
	return params
}

func (s settings) permissions() settings {
	return settings{"sandbox": s["sandbox"], "sandboxPolicy": s["sandboxPolicy"], "approvalPolicy": s["approvalPolicy"], "approvalsReviewer": s["approvalsReviewer"]}
}

type threadReply struct {
	Thread                                                      thread
	Model, ReasoningEffort, ServiceTier, ApprovalsReviewer, Cwd string
	ApprovalPolicy                                              any
	Sandbox                                                     object
}

func (c *client) resume(id string, s settings) (threadReply, error) {
	params := s.threadParams()
	params["threadId"], params["excludeTurns"] = id, true
	var reply threadReply
	if err := c.call("thread/resume", params, &reply); err != nil {
		return reply, err
	}
	if s["sandbox"] != nil {
		if err := s.checkPolicy(reply.Sandbox); err != nil {
			return reply, fmt.Errorf("thread/resume: %w", err)
		}
	}
	return reply, nil
}
