package history

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Match Go regexp's simple-fold equivalence classes, including e.g. final
// sigma and long s. SQLite's built-in case folding differs. Replace NUL
// on both sides because FTS tokenization may stop at embedded zeros.
func searchFold(text string) string {
	return strings.Map(func(r rune) rune {
		if r == 0 {
			return unicode.ReplacementChar
		}
		if r < 128 {
			if 'a' <= r && r <= 'z' {
				return r - 32
			}
			return r
		}
		smallest := r
		for c := unicode.SimpleFold(r); c != r; c = unicode.SimpleFold(c) {
			smallest = min(smallest, c)
		}
		return smallest
	}, text)
}

var searchColumns = [...]string{"user", "assistant", "tools", "outputs", "diffs"}

// detail=column stores no positions. Intersect a bounded number of literal
// trigrams to rule out sessions, then verify the original phrase in Go.
func searchQuery(text, scope string) (query string, tools bool) {
	if scope == "" {
		scope = "user,assistant"
	}
	var columns []string
	for field := range strings.SplitSeq(scope, ",") {
		field = strings.TrimSpace(field)
		for i, name := range searchColumns {
			if field == name || scope == "all" {
				columns = append(columns, name)
				tools = tools || i >= 2
			}
		}
	}
	r := []rune(searchFold(text))
	if len(columns) == 0 || len(r) < 3 {
		return "", false
	}
	var terms []string
	for i := 0; i+3 <= len(r) && len(terms) < 12; i++ {
		term := "\"" + strings.ReplaceAll(string(r[i:i+3]), "\"", "\"\"") + "\""
		if !slices.Contains(terms, term) {
			terms = append(terms, term)
		}
	}
	return "{" + strings.Join(columns, " ") + "} : (" + strings.Join(terms, " AND ") + ")", tools
}

type searchState struct {
	stamp     string
	full, hit bool
}
type searchIndex struct {
	db     *sql.DB
	states map[string]searchState
	tools  bool
}

// Version the file whenever parser or folding changes could invalidate negatives.
const searchSchema = `
CREATE TABLE IF NOT EXISTS sessions (
    id INTEGER PRIMARY KEY, key TEXT UNIQUE NOT NULL, stamp TEXT NOT NULL, full INTEGER NOT NULL
);
CREATE VIRTUAL TABLE IF NOT EXISTS terms USING fts5(
    user, assistant, tools, outputs, diffs, tokenize='trigram case_sensitive 1',
    content='', contentless_delete=1, detail=column
);
CREATE TRIGGER IF NOT EXISTS forget AFTER DELETE ON sessions BEGIN
    DELETE FROM terms WHERE rowid=old.id;
END;`

func searchKey(e *Entry) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(e.Agent+"\x00"+e.ID)))
}

// A Codex edit can switch the active rollout without touching any segment.
// Include every segment, since an edited ancestor changes the visible prefix.
func searchStamp(e *Entry) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q", e.Path)
	if e.Agent == "codex" && len(e.Files) > 1 {
		fmt.Fprintf(h, "%q", str(CodexInfo(e.ID)["rollout_path"]))
	}
	for _, id := range slices.Sorted(maps.Keys(e.Files)) {
		path := e.Files[id]
		info, err := os.Stat(path)
		if err != nil {
			return ""
		}
		fmt.Fprintf(h, "%q%q:%d:%d;", id, path, info.Size(), info.ModTime().UnixNano())
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func openSearchIndex(text, scope string, entries []*Entry) (*searchIndex, error) {
	query, tools := searchQuery(text, scope)
	if query == "" {
		return nil, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	// Isolate alternate store roots so a search with a different environment
	// cannot prune another store's index.
	roots := strings.Join([]string{Home("claude"), Home("codex"), Home("omp"), Home("agy")}, "\x00")
	dir := filepath.Join(base, "thread", "find", fmt.Sprintf("%x", sha256.Sum256([]byte(roots))))
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "v1.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(150)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	idx := &searchIndex{db: db, tools: tools}
	if err = idx.read(query, entries); err != nil {
		db.Close()
		return nil, err
	}
	return idx, nil
}

func (idx *searchIndex) read(query string, entries []*Entry) error {
	idx.states = make(map[string]searchState)
	if _, err := idx.db.Exec(searchSchema); err != nil {
		return err
	}
	// One snapshot prevents a concurrent refresh mixing old postings with
	// new file stamps. Stale entries never produce results on their own.
	rows, err := idx.db.Query(`SELECT key,stamp,full,id IN
        (SELECT rowid FROM terms WHERE terms MATCH ?) FROM sessions`, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var s searchState
		if err := rows.Scan(&key, &s.stamp, &s.full, &s.hit); err != nil {
			return err
		}
		idx.states[key] = s
	}
	if err := rows.Err(); err != nil {
		return err
	}
	live := make(map[string]bool, len(entries))
	for _, e := range entries {
		live[searchKey(e)] = true
	}
	var stale []string
	for key := range idx.states {
		if !live[key] {
			stale = append(stale, key)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, key := range stale {
		if _, err := tx.Exec("DELETE FROM sessions WHERE key=? AND stamp=?", key, idx.states[key].stamp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type searchUpdate struct {
	key, stamp string
	fields     [len(searchColumns)]string
}

func newSearchUpdate(th *Thread, key, stamp string, full bool) *searchUpdate {
	scope := "user,assistant"
	if full {
		scope = "all"
	}
	var fields [len(searchColumns)]strings.Builder
	for f := range searchFields(th, scope) {
		b := &fields[slices.Index(searchColumns[:], f.scope)]
		b.WriteString(searchFold(f.text))
		b.WriteByte('\n')
	}
	u := &searchUpdate{key: key, stamp: stamp}
	for i := range fields {
		u.fields[i] = fields[i].String()
	}
	return u
}

func (idx *searchIndex) save(updates []*searchUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range updates {
		if _, err = tx.Exec("DELETE FROM sessions WHERE key=?", u.key); err != nil {
			return err
		}
		res, err := tx.Exec("INSERT INTO sessions(key,stamp,full) VALUES(?,?,?)", u.key, u.stamp, idx.tools)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		f := u.fields
		if _, err = tx.Exec("INSERT INTO terms(rowid,user,assistant,tools,outputs,diffs) VALUES(?,?,?,?,?,?)", id, f[0], f[1], f[2], f[3], f[4]); err != nil {
			return err
		}
	}
	return tx.Commit()
}
