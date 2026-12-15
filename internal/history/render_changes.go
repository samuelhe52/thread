package history

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type fileUse struct {
	turn int
	op   string
	item *Item
}

type changedFile struct {
	path string
	uses []fileUse
}

// Group in first-appearance order, retaining every operation for --diff and JSON.
func changedFiles(th *Thread) []changedFile {
	var files []changedFile
	byPath := make(map[string]int)
	for _, t := range th.Turns {
		for _, item := range t.Items {
			for _, change := range item.Files {
				idx, ok := byPath[change.Path]
				if !ok {
					idx = len(files)
					byPath[change.Path] = idx
					files = append(files, changedFile{path: change.Path})
				}
				files[idx].uses = append(files[idx].uses, fileUse{t.Index, change.Op, item})
			}
		}
	}
	return files
}

func (f changedFile) turns() []int {
	var turns []int
	for _, use := range f.uses {
		if len(turns) == 0 || turns[len(turns)-1] != use.turn {
			turns = append(turns, use.turn)
		}
	}
	return turns
}

// renderSpan compresses a sorted, unique list of turn indices.
func renderSpan(nums []int) string {
	var out strings.Builder
	for len(nums) > 0 {
		j := 1
		for j < len(nums) && nums[j] == nums[j-1]+1 {
			j++
		}
		if out.Len() > 0 {
			out.WriteByte(',')
		}
		out.WriteString(strconv.Itoa(nums[0]))
		if j > 1 {
			out.WriteByte('-')
			out.WriteString(strconv.Itoa(nums[j-1]))
		}
		nums = nums[j:]
	}
	return out.String()
}

// Labels break ties by first appearance, both for operations and tool summaries.
type renderCounts struct {
	labels []string
	count  map[string]int
}

func (c *renderCounts) add(name string) {
	if c.count == nil {
		c.count = make(map[string]int)
	}
	if c.count[name] == 0 {
		c.labels = append(c.labels, name)
	}
	c.count[name]++
}

func (c renderCounts) format(top int) string {
	labels := c.labels
	if top > 0 {
		slices.SortStableFunc(labels, func(a, b string) int { return c.count[b] - c.count[a] })
		labels = labels[:min(len(labels), top)]
	}
	var out strings.Builder
	for n, name := range labels {
		if n != 0 {
			out.WriteString(", ")
		}
		out.WriteString(name)
		if count := c.count[name]; count > 1 {
			fmt.Fprintf(&out, "×%d", count)
		}
	}
	if len(labels) < len(c.labels) {
		out.WriteString(", …")
	}
	return out.String()
}

func (f changedFile) opCounts() string {
	var ops renderCounts
	for _, use := range f.uses {
		ops.add(use.op)
	}
	return ops.format(0)
}

func (f changedFile) letters() string {
	var letters string
	for _, use := range f.uses {
		letter := "?"
		switch use.op {
		case "edit":
			letter = "M"
		case "write":
			letter = "W"
		case "add":
			letter = "A"
		case "delete":
			letter = "D"
		case "move":
			letter = "R"
		}
		if !strings.Contains(letters, letter) {
			letters += letter
		}
	}
	return letters
}

func renderChanges(th *Thread, opts Options) (string, error) {
	files := changedFiles(th)
	if opts.JSON {
		rows := make([]map[string]any, len(files))
		for n, f := range files {
			changes := make([]map[string]any, len(f.uses))
			for j, use := range f.uses {
				change := map[string]any{"turn": use.turn, "op": use.op, "ts": renderNullable(renderISO(use.item.TS))}
				if opts.Diff {
					change["diff"] = renderNullable(use.item.Diff)
				}
				changes[j] = change
			}
			rows[n] = map[string]any{"path": f.path, "changes": changes}
		}
		return renderJSON(map[string]any{"agent": th.Agent, "id": th.ID, "cwd": renderNullable(th.Cwd), "files": rows})
	}
	var out strings.Builder
	fmt.Fprintf(&out, "files changed by %s thread %s%s (cwd %s)", th.Agent, th.ID, renderTitle(th, 60), first(ShortPath(th.Cwd), "?"))
	if len(files) == 0 {
		out.WriteString("\n  none recorded")
	}
	for _, f := range files {
		turns := f.turns()
		label := "turn"
		if len(turns) > 1 {
			label = "turns"
		}
		fmt.Fprintf(&out, "\n  %-3s %s  %s (%s %s)", f.letters(), Rel(f.path, th.Cwd), f.opCounts(), label, renderSpan(turns))
	}
	if opts.Diff {
		used := utf8.RuneCountInString(out.String()) - len(files)
	diffs:
		for _, f := range files {
			for _, use := range f.uses {
				if use.item.Diff == "" {
					continue
				}
				header := fmt.Sprintf("\n### %s · turn %d · %s\n", Rel(f.path, th.Cwd), use.turn, use.op)
				diff := renderClipMid(use.item.Diff, opts.ItemChars)
				used += utf8.RuneCountInString(header) + utf8.RuneCountInString(diff)
				if opts.Budget > 0 && used > opts.Budget {
					fmt.Fprintf(&out, "\n\n[diffs cut at %d chars; raise --budget or use --json]", opts.Budget)
					break diffs
				}
				out.WriteByte('\n')
				out.WriteString(header)
				out.WriteString(diff)
			}
		}
	}
	out.WriteString("\n---\nonly edits made through file tools are tracked; files written by shell commands are not")
	return out.String(), nil
}
