package omp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/samuelhe52/thread/internal/control"
)

// Only the initial prompt in a review worker owns a menu. Headless /review
// treats its arguments as focus for "recent changes" and skips target selection.
type reviewMenu struct {
	target control.Result
	mode   string
	detail reviewDialog
	err    error
}

type reviewDialog struct {
	method, title, value string
}

func (p *rpc) prepareReview(ctx context.Context, r control.Request) (*reviewMenu, error) {
	// OMP reports both bundled commands and user overrides as "custom".
	type command struct{ Name, Source, Description string }
	var list struct{ Commands []command }
	if err := p.call(ctx, "get_available_commands", nil, &list); err != nil {
		return nil, fmt.Errorf("cannot check OMP /review: %w", err)
	}
	if !slices.Contains(list.Commands, command{"review", "custom", "Launch interactive code review"}) {
		return nil, errors.New("OMP does not advertise its native /review command")
	}

	menu := &reviewMenu{}
	switch {
	case r.Base != "":
		menu.target = control.Result{"type": "baseBranch", "branch": r.Base}
		menu.mode = "1. Review against a base branch (PR Style)"
		menu.detail = reviewDialog{"select", "Select base branch to compare against", r.Base}
	case r.Commit != "":
		// OMP reads the first word of the reply as a commit ID. Resolve it
		// in the worker's checkout, even for refs outside the recent menu.
		cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--end-of-options", r.Commit+"^{commit}")
		cmd.Dir, cmd.Env = p.cmd.Dir, p.cmd.Env
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("cannot resolve OMP review commit %q: %w", r.Commit, err)
		}
		sha := strings.TrimSpace(string(out))
		menu.target = control.Result{"type": "commit", "sha": sha}
		menu.mode = "3. Review a specific commit"
		menu.detail = reviewDialog{"select", "Select commit to review", sha}
	case r.Instructions != "":
		menu.target = control.Result{"type": "custom", "instructions": r.Instructions}
		menu.mode = "5. Custom review instructions"
		menu.detail = reviewDialog{"editor", "Enter custom review instructions", r.Instructions}
	default:
		menu.target = control.Result{"type": "uncommittedChanges"}
		menu.mode = "2. Review uncommitted changes"
	}
	return menu, nil
}

// An empty answer cancels the dialog. Never answer an approval, even if its
// title and options match, or replay an answer on a later prompt.
func (m *monitor) reviewInput(f frame) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.current
	if !t.active() || t.invoked || t.review == nil || f.Approval {
		return ""
	}
	menu := t.review
	if menu.err != nil {
		return ""
	}
	if f.Method == "notify" && menu.mode == "" && (f.NotifyType == "warning" || f.NotifyType == "error") {
		var message string
		if json.Unmarshal(f.Message, &message) == nil {
			menu.err = fmt.Errorf("OMP /review: %s", message)
		}
		return ""
	}
	if menu.mode != "" {
		if f.Method != "select" || f.Title != "Review Mode" {
			return ""
		}
		mode := menu.mode
		if !slices.Contains(f.Options, mode) {
			menu.err = fmt.Errorf("OMP /review did not offer %q", mode)
			return ""
		}
		menu.mode = ""
		return mode
	}
	d := menu.detail
	if d.title == "" || f.Method != d.method || f.Title != d.title {
		return ""
	}
	if menu.target["type"] == "baseBranch" && !slices.Contains(f.Options, d.value) {
		menu.err = fmt.Errorf("OMP /review did not offer base branch %q", d.value)
		return ""
	}
	menu.detail = reviewDialog{}
	return d.value
}
