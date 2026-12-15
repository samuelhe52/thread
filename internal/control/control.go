// Package control defines the session operations implemented by each harness.
package control

import "time"

type Result = map[string]any

// Request contains resolved options. Zero-valued inference options inherit the harness default.
type Request struct {
	Command, Agent, ID, Message, Cwd, Name, Role, Model, Effort, Tier string
	CompactAt                                                         int
	Config                                                            map[string]any // dotted keys, JSON-decoded values
	Env                                                               map[string]string
	AddDirs                                                           []string
	AppendSystemPrompt                                                string
	Sandbox, Approval, Reviewer, Profile, ReasoningSummary            string
	PermissionMode, Definition, Level                                 string
	AllowedTools, DisallowedTools, Tools                              []string
	Base, Commit, Instructions                                        string
	KillProcesses, WaitStart                                          bool
	Last                                                              int
	Wait, Previous                                                    time.Duration // Wait=0: handoff for start, unlimited for wait; Previous: queue timeout
	Chars, Turns, MaxEvents                                           int
}

// Target identifies a session known to the runtime, including before it has a transcript.
type Target struct {
	Agent, ID, ShortID, Name, Cwd, Model, Effort, Status string
	Updated                                              time.Time
	Sub                                                  bool
	PID                                                  int
}
