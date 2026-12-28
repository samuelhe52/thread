// Command thread reads local agent transcripts and controls sessions through their native runtimes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/codex"
	"github.com/samuelhe52/thread/internal/history"
	"github.com/samuelhe52/thread/internal/omp"
	"github.com/spf13/pflag"
)

const help = `Usage: thread COMMAND [options]

Read and discover (Claude, Codex, OMP, Antigravity):
  read REF           Compact transcript, latest prompt and reply prioritized
  meta REF           Session header and turn index
  changes REF        Files changed through tools; --diff for patches
  grep REF PATTERN   Search messages, tools, results and patches
  find TEXT          Search recent sessions for a literal phrase
  live               Query open sessions without starting runtimes
  list               List recent sessions, newest first
  usage [REF...]     Recorded tokens, calls, context and quota readings

Control (Claude, Codex, OMP):
  start PROMPT       Launch with --agent or --role; '-' reads stdin
  review             Native Claude, Codex or OMP code review
  steer ID MESSAGE   Redirect active work (interrupts on Claude)
  queue ID MESSAGE   Start another turn after the current one settles
  wait ID...         Await one or more sessions (--any or --all)
  watch ID           Collect live events for a bounded time
  status ID          Inspect runtime state and recent items
  result ID          Latest assistant reply, not proof of completion
  stop ID            Interrupt work
  release ID         Close an idle OMP or Claude worker and print how to resume
  models --agent A   Supported models and inference settings
  roles              Configured launch presets
  omp install        Enable foreground OMP control [--profile NAME]
  omp status         Check the installed extension [--profile NAME]
  omp uninstall      Remove the foreground extension [--profile NAME]

Use thread COMMAND --help for flags. REF accepts an ID, unique prefix, title,
transcript path, or codex://threads/ link. Control commands emit JSON.`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:])
	cancel()
	os.Exit(code)
}
func run(ctx context.Context, args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Println(help)
		return 0
	}
	cmd, args := args[0], args[1:]
	var err error
	var data any
	controlCmd := false
	switch cmd {
	case "_omp":
		err = omp.Serve(args)
	case "omp":
		controlCmd = true
		const usage = "install|status|uninstall [--profile NAME]"
		f := flags("omp", usage)
		profile := f.String("profile", "", "select a named OMP profile")
		if err = f.Parse(args); err == nil {
			switch {
			case f.NArg() == 1 && f.Arg(0) == "install":
				data, err = omp.Install(*profile)
			case f.NArg() == 1 && f.Arg(0) == "status":
				data, err = omp.ExtensionStatus(*profile)
			case f.NArg() == 1 && f.Arg(0) == "uninstall":
				data, err = omp.Uninstall(*profile)
			default:
				err = errors.New("usage: thread omp " + usage)
			}
		}
	case "read", "meta", "grep", "changes", "find", "list", "live", "usage":
		err = historyCmd(ctx, cmd, args)
	case "start", "review", "models", "roles", "steer", "queue", "wait", "watch", "status", "result", "stop", "release":
		controlCmd = true
		data, err = controlCmdRun(ctx, cmd, args)
	default:
		err = fmt.Errorf("unknown command %q; see thread --help", cmd)
	}
	if errors.Is(err, pflag.ErrHelp) {
		return 0
	}
	if controlCmd {
		if err != nil && data == nil {
			data = map[string]any{"error": err.Error()}
		}
		if encErr := json.NewEncoder(os.Stdout).Encode(data); encErr != nil {
			fmt.Fprintln(os.Stderr, encErr)
			return 1
		}
	}
	if err != nil {
		if !controlCmd {
			fmt.Fprintln(os.Stderr, "thread:", err)
		}
		return 1
	}
	return 0
}
func flags(cmd, usage string) *pflag.FlagSet {
	f := pflag.NewFlagSet(cmd, pflag.ContinueOnError)
	f.SetOutput(os.Stdout)
	f.Usage = func() { fmt.Printf("Usage: thread %s %s\n\n", cmd, usage); f.PrintDefaults() }
	return f
}
func validAgent(s string) bool {
	return s == "" || s == "codex" || s == "claude" || s == "omp" || s == "agy"
}
func sinceTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t := history.ParseTime(s); !t.IsZero() {
		return t, nil
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		return history.ParseTime(n), nil
	}
	unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[s[len(s)-1]]
	if n, err := strconv.ParseFloat(s[:len(s)-1], 64); err == nil && n >= 0 && unit > 0 && n*float64(unit) < math.MaxInt64 {
		return time.Now().Add(-time.Duration(n * float64(unit))), nil
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q; use 30m, 2h, 3d or an ISO time", s)
}
func historyCmd(ctx context.Context, cmd string, args []string) error {
	var o history.Options
	var since, by string
	usage := map[string]string{"read": "REF", "meta": "REF", "grep": "REF PATTERN", "changes": "REF", "find": "TEXT", "usage": "[REF ...]"}[cmd]
	f := flags(cmd, usage+" [options]")
	f.StringVar(&o.Agent, "agent", "", "claude, codex, omp or agy")
	f.BoolVar(&o.JSON, "json", false, "machine-readable output")
	if cmd == "read" || cmd == "list" || cmd == "find" || cmd == "usage" {
		def := ""
		if cmd == "find" {
			def = "30d"
		}
		f.StringVar(&since, "since", def, "duration (30m, 2h, 7d), ISO time or epoch seconds")
	}
	if cmd == "list" || cmd == "live" {
		f.BoolVar(&o.Here, "here", false, "current directory tree")
		f.StringVar(&o.Cwd, "cwd", "", "directory tree")
		f.BoolVar(&o.Running, "running", false, "only working sessions (list includes waiting)")
		f.BoolVar(&o.All, "all", false, "include subagents")
	}
	if cmd == "grep" || cmd == "find" {
		f.StringVar(&o.Scope, "in", "", "comma list: user,assistant,tools,outputs,diffs or all")
	}
	switch cmd {
	case "read":
		f.IntVar(&o.Budget, "budget", 12000, "character budget, 0 for unlimited")
		f.StringVar(&o.Turns, "turns", "", "turns to include: 5, 3-7, -3, 4- or comma list")
		f.IntVar(&o.Tail, "tail", 0, "last N turns")
		f.IntVar(&o.AfterTurn, "after-turn", 0, "only turns after N")
		f.StringVar(&o.Roles, "roles", "", "comma list of user,assistant,tools")
		f.BoolVar(&o.Tools, "tools", false, "show individual tool calls instead of per-turn counts")
		f.BoolVar(&o.Outputs, "outputs", false, "include individual tool calls, outputs and diffs")
		f.IntVar(&o.ItemChars, "item-chars", 2000, "per-item clip")
		f.BoolVar(&o.Full, "full", false, "whole calls, outputs and diffs, no budget")
	case "changes":
		f.IntVar(&o.Budget, "budget", 20000, "character budget, 0 for unlimited")
		f.BoolVar(&o.Diff, "diff", false, "include patches")
		f.IntVar(&o.ItemChars, "item-chars", 3000, "per-diff clip")
	case "grep":
		f.IntVar(&o.Budget, "budget", 15000, "character budget, 0 for unlimited")
		f.BoolVarP(&o.IgnoreCase, "ignore-case", "i", false, "case-insensitive")
		f.BoolVarP(&o.FixedStrings, "fixed-strings", "F", false, "match a literal instead of a Go regular expression")
		f.IntVarP(&o.Context, "context", "C", 160, "context characters each side")
		f.IntVar(&o.Max, "max", 40, "maximum matching items")
		f.IntVar(&o.PerItem, "per-item", 3, "maximum snippets per item")
	case "list":
		f.IntVarP(&o.Limit, "limit", "n", 15, "maximum sessions")
	case "live":
		f.BoolVar(&o.Waiting, "waiting", false, "only sessions waiting for human input")
	case "find":
		f.BoolVar(&o.NoCache, "no-cache", false, "search directly without reading or updating the local search index")
		f.BoolVar(&o.IncludeSelf, "include-self", false, "include the calling session")
		f.IntVarP(&o.Limit, "limit", "n", 10, "maximum sessions")
	case "usage":
		f.StringVar(&by, "by", "", "group by session, agent or model")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if !validAgent(o.Agent) {
		return fmt.Errorf("unknown agent %q", o.Agent)
	}
	if cmd != "usage" && f.NArg() != len(strings.Fields(usage)) {
		return fmt.Errorf("usage: thread %s %s [options]", cmd, usage)
	}
	if o.Running && o.Waiting || o.Here && o.Cwd != "" {
		return errors.New("conflicting selection flags")
	}
	if o.Limit < 0 || o.Budget < 0 || o.Tail < 0 || o.AfterTurn < 0 || o.ItemChars < 0 || o.Context < 0 || o.Max < 0 || o.PerItem < 0 {
		return errors.New("negative limits are not allowed")
	}
	var err error
	o.Since, err = sinceTime(since)
	if err != nil {
		return err
	}
	if o.Scope == "all" {
		o.Scope = "user,assistant,tools,outputs,diffs"
	}
	rt := history.Runtimes{Codex: codex.Live, OMP: omp.Targets}
	switch cmd {
	case "list", "live":
		return rt.List(ctx, cmd, o)
	case "find":
		if f.Arg(0) == "" || o.Limit == 0 {
			return errors.New("provide search text and a positive limit")
		}
		return history.Find(f.Arg(0), o)
	case "usage":
		if by != "" && by != "agent" && by != "model" && by != "session" {
			return errors.New("--by must be agent, model or session")
		}
		var entries []*history.Entry
		seen := map[string]bool{}
		for _, ref := range f.Args() {
			e, err := history.Resolve(ref, o.Agent)
			if err != nil {
				return err
			}
			k := e.Agent + e.ID
			if !seen[k] {
				seen[k] = true
				entries = append(entries, e)
			}
		}
		if f.NArg() == 0 {
			for _, e := range history.Index() {
				if e.Mtime.Before(o.Since) {
					break
				}
				if o.Agent == "" || o.Agent == e.Agent {
					entries = append(entries, e)
				}
			}
		}
		out, err := history.Usage(entries, o.Since, by, o.JSON)
		if err == nil {
			fmt.Println(out)
		}
		return err
	}
	e, err := history.Resolve(f.Arg(0), o.Agent)
	if err != nil {
		return err
	}
	th, err := history.Load(e)
	if err != nil {
		return err
	}
	if cmd == "read" || cmd == "meta" {
		rt.Refresh(ctx, th)
	}
	o.Pattern = f.Arg(1)
	out, err := history.Render(cmd, th, o)
	if err == nil {
		fmt.Println(out)
	}
	return err
}
