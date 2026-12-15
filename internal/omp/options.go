package omp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samuelhe52/thread/internal/control"
)

// OMP's --config takes a YAML file, not key=value. JSON is valid YAML and
// preserves types, including per-agent records and arrays of tool names.
func overlay(r control.Request) (map[string]any, error) {
	root := make(map[string]any)
	put := func(key string, value any) error {
		m := root
		for {
			part, rest, more := strings.Cut(key, ".")
			if part == "" || part == "__proto__" || part == "constructor" || part == "prototype" {
				return fmt.Errorf("invalid OMP setting %q", key)
			}
			old, exists := m[part]
			if !more {
				if exists {
					return fmt.Errorf("conflicting OMP setting %q", key)
				}
				m[part] = value
				return nil
			}
			if !exists {
				old = make(map[string]any)
				m[part] = old
			}
			var ok bool
			m, ok = old.(map[string]any)
			if !ok {
				return fmt.Errorf("conflicting OMP setting %q", key)
			}
			key = rest
		}
	}
	// A new worker must never attach to the user's most recent conversation.
	root["autoResume"] = false
	if r.CompactAt > 0 {
		root["compaction"] = map[string]any{
			"enabled": true, "thresholdTokens": r.CompactAt, "modelThresholdsEnabled": false,
		}
	}
	// --service-tier only affects the OpenAI family. Mirror tiers supported
	// by the other families so a model selector need not name its provider.
	switch r.Tier {
	case "priority", "none":
		root["tier"] = map[string]any{"google": r.Tier, "anthropic": r.Tier}
	case "flex":
		root["tier"] = map[string]any{"google": r.Tier}
	case "", "auto", "default", "scale", "ultrafast":
	default:
		return nil, fmt.Errorf("invalid OMP service tier %q", r.Tier)
	}
	if r.Tier != "" {
		if err := put("tier.openai", r.Tier); err != nil {
			return nil, err
		}
	}
	// Descendants first: a later conflicting parent record must not mutate
	// a record supplied by the caller (or depend on Go map iteration order).
	for _, k := range slices.Backward(slices.Sorted(maps.Keys(r.Config))) {
		v := r.Config[k]
		if k == "autoResume" && v == false {
			continue
		}
		if err := put(k, v); err != nil {
			return nil, fmt.Errorf("-c %s: %w", k, err)
		}
	}
	return root, nil
}

func launchCommand(r control.Request, dir string) (*exec.Cmd, error) {
	settings, err := overlay(r)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(config, data, 0600); err != nil {
		return nil, err
	}
	args := []string{"--mode", "rpc", "--config", config}
	if r.Command != "review" {
		args = append(args, "--no-ui")
	}
	if r.Command == "models" {
		args = append(args, "--no-session")
	}
	for _, flag := range [][2]string{
		{"--profile", r.Profile}, {"--model", r.Model}, {"--thinking", r.Effort},
		{"--service-tier", r.Tier}, {"--approval-mode", r.Approval},
	} {
		if flag[1] != "" {
			args = append(args, flag[0], flag[1])
		}
	}
	if r.AppendSystemPrompt != "" {
		// Keep arbitrary prompt bytes out of argv; OMP also treats one-line
		// literal strings matching a filename as a request to read that file.
		path := filepath.Join(dir, "append.txt")
		if err := os.WriteFile(path, []byte(r.AppendSystemPrompt), 0600); err != nil {
			return nil, err
		}
		args = append(args, "--append-system-prompt", path)
	}
	for _, extra := range r.AddDirs {
		args = append(args, "--add-dir", extra)
	}
	if len(r.Tools) == 1 && r.Tools[0] == "none" {
		args = append(args, "--no-tools")
	} else if len(r.Tools) != 0 {
		args = append(args, "--tools", strings.Join(r.Tools, ","))
	}
	bin := os.Getenv("THREAD_OMP_BIN")
	if bin == "" {
		bin = "omp"
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = r.Cwd
	cmd.Env = cmd.Environ()
	if home := os.Getenv("THREAD_OMP_DIR"); home != "" {
		cmd.Env = append(cmd.Env, "PI_CODING_AGENT_DIR="+home)
	}
	for k, v := range r.Env {
		if k == "" || strings.Contains(k, "=") {
			return nil, errors.New("invalid OMP environment variable name")
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}
