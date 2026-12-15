package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/samuelhe52/thread/internal/control"
	"github.com/spf13/pflag"
)

type presets struct {
	Default string                    `toml:"default_role"`
	Roles   map[string]map[string]any `toml:"roles"`
}

func readRoles() (presets, string, error) {
	root := os.Getenv("XDG_CONFIG_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return presets{}, "", err
		}
		root = filepath.Join(home, ".config")
	}
	path := filepath.Join(root, "thread", "roles.toml")
	p := presets{Roles: map[string]map[string]any{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p, path, nil
	}
	if err != nil {
		return p, path, err
	}
	if err = toml.NewDecoder(strings.NewReader(string(b))).DisallowUnknownFields().Decode(&p); err != nil {
		return p, path, fmt.Errorf("%s: %w", path, err)
	}
	if p.Default != "" && p.Roles[p.Default] == nil {
		return p, path, fmt.Errorf("unknown default_role %q", p.Default)
	}
	for name, role := range p.Roles {
		a, _ := role["agent"].(string)
		if a == "" || !validAgent(a) || a == "agy" {
			return p, path, fmt.Errorf("role %s requires agent = claude, codex or omp", name)
		}
	}
	return p, path, nil
}
func tokenCount(s string) (int, error) {
	multiplier := 1
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, "k") {
		multiplier = 1000
		s = strings.TrimSuffix(s, "k")
	} else if strings.HasSuffix(s, "m") {
		multiplier = 1000000
		s = strings.TrimSuffix(s, "m")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 2147483647/multiplier {
		return 0, fmt.Errorf("invalid --compact-at; use a positive token count like 150000 or 150k")
	}
	return n * multiplier, nil
}

type launchOptions struct {
	compact     string
	config, env []string
}

func (l *launchOptions) bind(f *pflag.FlagSet, r *control.Request) {
	f.StringVar(&r.Role, "role", "", "named launch preset from thread roles")
	f.StringVar(&r.Model, "model", "", "model ID (see models)")
	f.StringVar(&r.Effort, "effort", "", "reasoning effort")
	f.StringVar(&r.Tier, "tier", "", "default or priority (Fast)")
	f.StringVar(&r.Sandbox, "sandbox", "", "Codex: read-only, workspace-write, danger-full-access (default)")
	f.StringVar(&r.Approval, "ask-for-approval", "", "Codex: on-request or never (default)")
	f.StringVar(&r.Reviewer, "approvals-reviewer", "", "Codex: user or auto_review (default)")
	if r.Command == "queue" {
		return
	}
	f.StringVar(&r.Cwd, "cwd", ".", "working directory")
	f.StringVar(&r.Name, "name", "", "session name")
	f.StringVar(&l.compact, "compact-at", "", "automatic compaction threshold in tokens, e.g. 150k")
	f.StringArrayVarP(&l.config, "config", "c", nil, "native KEY=VALUE; JSON value or string; repeatable")
	f.StringArrayVar(&l.env, "env", nil, "KEY=VALUE environment override; repeatable")
	f.StringArrayVar(&r.AddDirs, "add-dir", nil, "additional working directory; repeatable")
	f.StringVar(&r.AppendSystemPrompt, "append-system-prompt", "", "additional system instructions")
	f.StringVar(&r.Profile, "profile", "", "Codex or OMP configuration profile")
	f.StringVar(&r.ReasoningSummary, "summary", "", "Codex reasoning summary mode")
	f.StringVar(&r.PermissionMode, "permission-mode", "", "Claude permission mode (default bypassPermissions)")
	f.StringVar(&r.Definition, "definition", "", "Claude agent definition name")
	f.StringSliceVar(&r.AllowedTools, "allowed-tools", nil, "Claude allowed tools, comma separated")
	f.StringSliceVar(&r.DisallowedTools, "disallowed-tools", nil, "Claude disallowed tools, comma separated")
	f.StringSliceVar(&r.Tools, "tools", nil, "Claude or OMP tool selection, comma separated")
	f.StringVar(&r.Approval, "approval-mode", "", "OMP: yolo, write, always-ask or always-ask-cached")
}

// Role keys use the CLI spelling with underscores. Only launch options may be
// persisted: never bake a prompt, review target, timeout or destructive action into a role.
var launchFlags = map[string]string{
	"model": "*", "effort": "*", "tier": "*", "compact-at": "*", "config": "*", "env": "*", "add-dir": "*", "append-system-prompt": "*",
	"sandbox": "codex", "ask-for-approval": "codex", "approvals-reviewer": "codex", "summary": "codex", "profile": "codex omp",
	"permission-mode": "claude", "definition": "claude", "allowed-tools": "claude", "disallowed-tools": "claude", "tools": "claude omp", "approval-mode": "omp", "level": "claude",
}

func flatten(dst map[string]any, prefix string, table map[string]any) {
	for k, v := range table {
		if sub, ok := v.(map[string]any); ok {
			flatten(dst, prefix+k+".", sub)
		} else {
			dst[prefix+k] = v
		}
	}
}
func applyRole(f *pflag.FlagSet, r *control.Request, p presets) error {
	name := r.Role
	if name == "" {
		switch r.Command {
		case "start":
			name = p.Default
		case "review":
			if p.Roles["review"] != nil {
				name = "review"
			}
		}
		if r.Agent != "" && p.Roles[name] != nil && p.Roles[name]["agent"] != r.Agent {
			return nil
		}
	}
	if name == "" {
		return nil
	}
	role, ok := p.Roles[name]
	if !ok {
		return fmt.Errorf("unknown role %q; see thread roles", name)
	}
	agent := role["agent"].(string)
	if r.Agent != "" && r.Agent != agent {
		return fmt.Errorf("role %q is for %s, not %s", name, agent, r.Agent)
	}
	r.Agent = agent
	r.Role = name
	for key, v := range role {
		if key == "description" || key == "agent" {
			continue
		}
		flag := strings.ReplaceAll(key, "_", "-")
		if _, ok := launchFlags[flag]; !ok {
			return fmt.Errorf("unknown setting %s in role %s", key, name)
		}
		if f.Lookup(flag) == nil {
			if r.Command == "queue" {
				continue
			}
			return fmt.Errorf("role %s: --%s is not available for %s", name, flag, r.Command)
		}
		switch flag {
		case "config", "env":
			tab, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("role %s: %s must be a table", name, key)
			}
			if flag == "config" {
				flatten(r.Config, "", tab)
			} else {
				for k, v := range tab {
					s, ok := v.(string)
					if !ok {
						return fmt.Errorf("role %s: env values must be strings", name)
					}
					r.Env[k] = s
				}
			}
			continue
		}
		if f.Changed(flag) {
			continue
		}
		if items, ok := v.([]any); ok {
			for _, item := range items {
				if err := f.Set(flag, fmt.Sprint(item)); err != nil {
					return err
				}
			}
		} else if err := f.Set(flag, fmt.Sprint(v)); err != nil {
			return err
		}
	}
	return nil
}
func (l *launchOptions) resolve(f *pflag.FlagSet, r *control.Request) error {
	r.Config = map[string]any{}
	r.Env = map[string]string{}
	if r.Command != "queue" || r.Role != "" {
		p, _, err := readRoles()
		if err != nil {
			return err
		}
		if err = applyRole(f, r, p); err != nil {
			return err
		}
	}
	if r.Agent == "" {
		return errors.New("choose --agent or a configured --role")
	}
	for name, agents := range launchFlags {
		if f.Lookup(name) == nil || !f.Changed(name) {
			continue
		}
		if agents != "*" && !strings.Contains(agents, r.Agent) {
			return fmt.Errorf("%s does not support --%s", r.Agent, name)
		}
		if r.Command == "queue" && (r.Agent == "claude" || r.Agent == "omp" && name == "tier") {
			return fmt.Errorf("%s cannot change --%s on queue", r.Agent, name)
		}
	}
	if r.Tier != "" && r.Tier != "priority" && r.Tier != "default" {
		return errors.New("--tier must be priority or default")
	}
	for _, s := range l.config {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("--config requires KEY=VALUE")
		}
		var value any
		if json.Unmarshal([]byte(v), &value) != nil {
			value = v
		}
		r.Config[k] = value
	}
	for _, s := range l.env {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("--env requires KEY=VALUE")
		}
		r.Env[k] = v
	}
	if r.Command == "queue" {
		return nil
	}
	if f.Changed("compact-at") {
		n, err := tokenCount(l.compact)
		if err != nil {
			return err
		}
		r.CompactAt = n
		if r.Agent == "claude" && (n < 100000 || n > 1000000) {
			return errors.New("Claude --compact-at must be between 100k and 1M")
		}
	}
	var err error
	r.Cwd, err = filepath.Abs(r.Cwd)
	if err != nil {
		return err
	}
	if stat, err := os.Stat(r.Cwd); err != nil || !stat.IsDir() {
		return fmt.Errorf("invalid working directory %s", r.Cwd)
	}
	for i, path := range r.AddDirs {
		if !filepath.IsAbs(path) {
			r.AddDirs[i] = filepath.Join(r.Cwd, path)
		}
	}
	switch r.Agent {
	case "codex":
		if r.Sandbox == "" {
			r.Sandbox = "danger-full-access"
		}
		if r.Approval == "" {
			r.Approval = "never"
		}
		if r.Reviewer == "" {
			r.Reviewer = "auto_review"
		}
	case "claude":
		if r.PermissionMode == "" {
			r.PermissionMode = "bypassPermissions"
		}
		if r.Command == "review" && r.Tier == "" {
			r.Tier = "default"
		}
	}
	return nil
}
func resolved(r control.Request) control.Result {
	data := control.Result{"agent": r.Agent, "cwd": r.Cwd, "dryRun": true, "command": r.Command}
	for k, v := range map[string]string{"name": r.Name, "role": r.Role, "model": r.Model, "effort": r.Effort, "tier": r.Tier, "sandbox": r.Sandbox, "approvalPolicy": r.Approval, "approvalsReviewer": r.Reviewer, "profile": r.Profile, "permissionMode": r.PermissionMode, "definition": r.Definition, "summary": r.ReasoningSummary, "level": r.Level, "appendSystemPrompt": r.AppendSystemPrompt, "base": r.Base, "commit": r.Commit, "instructions": r.Instructions} {
		if v != "" {
			data[k] = v
		}
	}
	if r.CompactAt > 0 {
		data["compactAt"] = r.CompactAt
	}
	if len(r.Config) > 0 {
		data["config"] = r.Config
	}
	if len(r.Env) > 0 {
		data["env"] = maps.Clone(r.Env)
		for k := range r.Env {
			data["env"].(map[string]string)[k] = "[redacted]"
		}
	}
	for k, v := range map[string][]string{"tools": r.Tools, "allowedTools": r.AllowedTools, "disallowedTools": r.DisallowedTools, "addDirs": r.AddDirs} {
		if len(v) > 0 {
			data[k] = v
		}
	}
	return data
}
