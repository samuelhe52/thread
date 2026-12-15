package history

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const UUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var (
	uuidRE      = regexp.MustCompile(`^` + UUID + `$`)
	pastedID    = regexp.MustCompile(`(?:^|[^0-9a-f])(` + UUID + `)(?:[^0-9a-f]|$)`)
	prefixRE    = regexp.MustCompile(`^[0-9a-f][0-9a-f-]{5,35}$`)
	codexFile   = regexp.MustCompile(`^rollout-.*?(` + UUID + `)(?:_(` + UUID + `))?\.jsonl(?:\.zst)?$`)
	ompFile     = regexp.MustCompile(`_(` + UUID + `)\.jsonl$`)
	ErrNotFound = errors.New("session not found")
)

func (e *Entry) add(seg, path string) {
	var mt time.Time
	var size int64
	if st, err := os.Stat(path); err == nil {
		mt, size = st.ModTime(), st.Size()
	}
	if e.Files == nil {
		e.Files = make(map[string]string)
	}
	if prev := e.Files[seg]; prev != "" && !mt.After(Mtime(prev)) {
		return
	}
	e.Files[seg] = path
	if e.Path == "" || mt.After(e.Mtime) {
		e.Mtime = mt
		e.Size = size
		e.Path = path
	}
}
func glob(parts ...string) []string { paths, _ := filepath.Glob(filepath.Join(parts...)); return paths }
func agyEntry(folder string) *Entry {
	logs := filepath.Join(folder, ".system_generated", "logs")
	for _, stem := range []string{"transcript_full", "transcript"} {
		e := &Entry{Agent: "agy", ID: filepath.Base(folder)}
		p := filepath.Join(logs, stem+".jsonl")
		if s, err := os.Stat(p); err == nil && s.Mode().IsRegular() {
			e.add(filepath.Base(p), p)
			return e
		}
		for _, chunk := range glob(logs, "chunks", stem, "*.jsonl") {
			e.add(filepath.Base(chunk), chunk)
		}
		if len(e.Files) > 0 {
			return e
		}
	}
	return nil
}

// RememberOMPTranscript links only sessions launched through thread, not every
// transcript in an isolated store. The file can appear after launch.
func RememberOMPTranscript(id, path string) error {
	if !uuidRE.MatchString(id) || !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return errors.New("invalid OMP session ID or transcript path")
	}
	dir := filepath.Join(Home("omp"), "thread-profiles")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	link := filepath.Join(dir, id+".jsonl")
	if err := os.Symlink(path, link); err != nil {
		if existing, _ := os.Readlink(link); existing != path {
			return err
		}
	}
	return nil
}

// Follow relocated directories without repeatedly walking mirrors or loops.
// Resolve only roots and links, not each individual rollout.
func codexRollouts(visit func(path string, match []string)) {
	seen := make(map[string]bool)
	var walk func(string)
	walk = func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.IsDir() {
				walk(filepath.Join(dir, e.Name()))
				continue
			}
			if e.Type()&os.ModeSymlink != 0 {
				target, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				st, err := os.Stat(target)
				if err != nil {
					continue
				}
				if st.IsDir() {
					walk(target)
					continue
				}
			}
			if m := codexFile.FindStringSubmatch(e.Name()); m != nil {
				visit(filepath.Join(dir, e.Name()), m)
			}
		}
	}
	for _, base := range []string{"sessions", "archived_sessions"} {
		if dir, err := filepath.EvalSymlinks(filepath.Join(Home("codex"), base)); err == nil {
			walk(dir)
		}
	}
}

// Index is an immutable, newest-first snapshot for the duration of one invocation.
var Index = sync.OnceValue(func() []*Entry {
	var out []*Entry
	// Resuming in another workspace can leave two mirrors of the same session.
	// A duplicate ID within a store isn't a prefix ambiguity.
	mirrors := make(map[[2]string]*Entry)
	add := func(agent, id, p string) {
		key := [2]string{agent, id}
		e := mirrors[key]
		if e == nil {
			e = &Entry{Agent: agent, ID: id}
			mirrors[key] = e
			out = append(out, e)
		}
		e.add(id, p)
	}
	for _, p := range glob(Home("claude"), "projects", "*", "*.jsonl") {
		if id := strings.TrimSuffix(filepath.Base(p), ".jsonl"); uuidRE.MatchString(id) {
			add("claude", id, p)
		}
	}
	codex := map[string]*Entry{}
	codexRollouts(func(p string, m []string) {
		e := codex[m[1]]
		if e == nil {
			e = &Entry{Agent: "codex", ID: m[1]}
			codex[m[1]] = e
			out = append(out, e)
		}
		e.add(first(m[2], m[1]), p)
	})
	for _, p := range glob(Home("omp"), "sessions", "*", "*.jsonl") {
		if m := ompFile.FindStringSubmatch(filepath.Base(p)); m != nil {
			add("omp", m[1], p)
		}
	}
	for _, link := range glob(Home("omp"), "thread-profiles", "*.jsonl") {
		id := strings.TrimSuffix(filepath.Base(link), ".jsonl")
		path, err := os.Readlink(link)
		if err == nil && uuidRE.MatchString(id) && !Mtime(path).IsZero() {
			add("omp", id, path)
		}
	}
	for _, folder := range glob(Home("agy"), "brain", "*") {
		if uuidRE.MatchString(filepath.Base(folder)) {
			if e := agyEntry(folder); e != nil {
				out = append(out, e)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *Entry) int { return b.Mtime.Compare(a.Mtime) })
	return out
})

func entryForPath(path string) (*Entry, error) {
	path, _ = filepath.Abs(path)
	name := filepath.Base(path)
	for _, e := range Index() {
		for _, p := range e.Files {
			if p == path {
				return e, nil
			}
		}
	}
	if m := codexFile.FindStringSubmatch(name); m != nil {
		for _, e := range Index() {
			if e.Agent == "codex" && e.ID == m[1] {
				return e, nil
			}
		}
		e := &Entry{Agent: "codex", ID: m[1]}
		e.add(first(m[2], m[1]), path)
		return e, nil
	}
	if folder, _, ok := strings.Cut(path, "/.system_generated/logs/"); ok {
		if e := agyEntry(folder); e != nil {
			return e, nil
		}
	}
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e := &Entry{Agent: "claude"}
	err = scanRows(io.LimitReader(f, 64<<10), func(r map[string]any) {
		switch r["type"] {
		case "session_meta":
			e.Agent = "codex"
			e.ID = str(object(r["payload"])["id"])
		case "session", "title":
			e.Agent = "omp"
			e.ID = first(e.ID, str(r["id"]))
		default:
			if e.Agent == "claude" {
				e.ID = first(e.ID, str(r["sessionId"]))
			}
		}
	})
	if err != nil {
		return nil, err
	}
	e.ID = first(e.ID, name)
	e.add(e.ID, path)
	return e, nil
}

func Reference(ref string) (key string, isID bool) {
	key = strings.ToLower(strings.TrimPrefix(strings.Trim(strings.TrimSpace(ref), "<>\"'`"), "codex://threads/"))
	if m := pastedID.FindStringSubmatch(key); m != nil {
		return m[1], true
	}
	return key, prefixRE.MatchString(key)
}
func Resolve(ref, agent string) (*Entry, error) {
	p := expand(strings.Trim(strings.TrimSpace(ref), "<>\"'`"))
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		e, err := entryForPath(p)
		if err != nil {
			return nil, err
		}
		if agent != "" && e.Agent != agent {
			return nil, fmt.Errorf("%s belongs to %s, not %s", e.ID, e.Agent, agent)
		}
		return e, nil
	}
	return resolveIndexed(ref, agent, false)
}

// ResolveID consults only the store index, never a file in the caller's
// workspace or a title that happens to contain the supplied ID.
func ResolveID(ref, agent string) (*Entry, error) {
	return resolveIndexed(ref, agent, true)
}

func resolveIndexed(ref, agent string, onlyID bool) (*Entry, error) {
	key, id := Reference(ref)
	if onlyID && !id {
		return nil, fmt.Errorf("%q is not a session id", ref)
	}
	if len(key) < 3 {
		return nil, fmt.Errorf("%q is not a session id", ref)
	}
	var exact, partial []*Entry
	var other string
	for _, e := range Index() {
		if id {
			if !strings.HasPrefix(e.ID, key) {
				continue
			}
			if agent != "" && agent != e.Agent {
				other = e.Agent
				continue
			}
			exact = append(exact, e)
			continue
		}
		if time.Since(e.Mtime) > 90*24*time.Hour {
			break
		}
		if agent != "" && agent != e.Agent {
			continue
		}
		i := Peek(e)
		if i.Sub {
			continue
		}
		title := strings.ToLower(strings.TrimSpace(first(i.Title, Clip1(i.Prompt, 80))))
		if title == key {
			exact = append(exact, e)
		} else if strings.Contains(title, key) {
			partial = append(partial, e)
		}
	}
	if len(exact) == 0 {
		exact = partial
	}
	switch len(exact) {
	case 1:
		return exact[0], nil
	case 0:
		if other != "" && (!onlyID || len(key) == 36) {
			return nil, fmt.Errorf("%s belongs to %s, not %s", key, other, agent)
		}
		if id && len(key) == 36 {
			return nil, fmt.Errorf("%w: no Claude, Codex, OMP or AGY session has id %s", ErrNotFound, key)
		}
		if id {
			return nil, fmt.Errorf("%w: no session id starts with %q", ErrNotFound, key)
		}
		return nil, fmt.Errorf("%w: %q matches no session id or title (last 90 days)", ErrNotFound, ref)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%q matches %d threads; pass more of the id:", ref, len(exact))
	for _, e := range exact[:min(12, len(exact))] {
		fmt.Fprintf(&b, "\n  %s  %-6s %s  %s", e.ID, e.Agent, FmtTime(e.Mtime, true), Clip1(Peek(e).Title, 60))
	}
	return nil, errors.New(b.String())
}
