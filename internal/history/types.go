// Package history reads local session stores without mutating them.
package history

import "time"

type Entry struct {
	Agent, ID, Path string
	Files           map[string]string
	Mtime           time.Time
	Size            int64
}
type Thread struct {
	Entry                                                              *Entry
	Agent, ID, Title, Cwd, Branch, Model, Effort, Status, StatusDetail string
	Created, Updated                                                   time.Time
	Turns                                                              []*Turn
	Related                                                            []Relation
	Attachments                                                        []Attachment
	Compactions, Segments                                              int
	PRs, Notes                                                         []string
}
type Relation struct {
	ID       string `json:"id"`
	Relation string `json:"relation"`
}
type Attachment struct {
	Turn int    `json:"turn"`
	What string `json:"what"`
}
type Turn struct {
	Index              int
	ID, Origin, Status string
	TS                 time.Time
	// End is when the agent finished, or zero if the transcript doesn't say.
	// LastActivity is the newest item and says nothing about completion.
	End, LastActivity time.Time
	agyEnd            agyStep
	Items             []*Item
}
type Item struct {
	Kind, Text, Name, Line, Input, Output, Diff, ID, Full string
	Pending                                               bool
	TS                                                    time.Time
	Files                                                 []Change
	Failed, Final, Queued, Steer                          bool
	HasFailed, HasImages, HasExit, HasFinal               bool
	Images                                                int
	Exit                                                  *int
}
type Change struct {
	Path string `json:"path"`
	Op   string `json:"op"`
}
type Options struct {
	NoCache, FixedStrings                                                                  bool
	Agent, Cwd, Scope, Pattern, Turns, Roles                                               string
	Since                                                                                  time.Time
	JSON, Here, Running, Waiting, All, IncludeSelf, Tools, Outputs, Full, Diff, IgnoreCase bool
	Tail, AfterTurn, ItemChars, Budget, Context, Max, PerItem, Limit                       int
}
