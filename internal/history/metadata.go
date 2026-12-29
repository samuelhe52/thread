package history

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// The databases are optional accelerators. A missing table or incompatible
// schema must never prevent reading a transcript mirror.
func openDB(path string) *sql.DB {
	path, _ = filepath.Abs(path)
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(200)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil
	}
	return db
}
func queryRows(db *sql.DB, query string, fn func(map[string]any), args ...any) {
	if db == nil {
		return
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return
	}
	values := make([]any, len(names))
	ptrs := make([]any, len(names))
	for i := range names {
		ptrs[i] = &values[i]
	}
	for rows.Next() {
		if rows.Scan(ptrs...) != nil {
			return
		}
		r := make(map[string]any, len(names))
		for i, k := range names {
			r[k] = values[i]
		}
		fn(r)
	}
}

var codexDB = sync.OnceValue(func() *sql.DB {
	paths := glob(Home("codex"), "state_*.sqlite")
	if len(paths) == 0 {
		return nil
	}
	for _, p := range paths {
		if filepath.Base(p) == "state_5.sqlite" {
			return openDB(p)
		}
	}
	return openDB(paths[len(paths)-1])
})

func CodexInfo(id string) (row map[string]any) {
	queryRows(codexDB(), "SELECT * FROM threads WHERE id=?", func(r map[string]any) { row = r }, id)
	return
}
func CodexEdges(id string) (edges []Relation) {
	queryRows(codexDB(), `SELECT parent_thread_id AS id, 'spawned by' AS relation FROM thread_spawn_edges WHERE child_thread_id=?
 UNION ALL SELECT child_thread_id, 'spawned' FROM thread_spawn_edges WHERE parent_thread_id=?`, func(r map[string]any) { edges = append(edges, Relation{str(r["id"]), str(r["relation"])}) }, id, id)
	return
}

var summaries = sync.OnceValue(func() map[string]map[string]any {
	db := openDB(filepath.Join(Home("agy"), "conversation_summaries.db"))
	if db == nil {
		return nil
	}
	defer db.Close()
	out := map[string]map[string]any{}
	queryRows(db, `SELECT conversation_id,title,preview,workspace_uris,parent_conversation_id,last_modified_time,status,not_fully_idle,killed FROM conversation_summaries`, func(r map[string]any) {
		var uris []string
		if json.Unmarshal([]byte(str(r["workspace_uris"])), &uris) == nil {
			for _, uri := range uris {
				if path, ok := strings.CutPrefix(uri, "file://"); ok && strings.HasPrefix(path, "/") {
					r["cwd"], _ = url.PathUnescape(path)
					break
				}
			}
		}
		out[str(r["conversation_id"])] = r
	})
	return out
})

func AgySummary(id string) map[string]any { return summaries()[id] }

type Info struct {
	Title, Cwd, Model, Effort, Prompt string
	Sub                               bool
}

func Peek(e *Entry) Info {
	var info Info
	switch e.Agent {
	case "agy":
		r := AgySummary(e.ID)
		info.Title = str(r["title"])
		info.Cwd = str(r["cwd"])
		info.Sub = str(r["parent_conversation_id"]) != ""
		info.Prompt = str(r["preview"])
		if info.Title == "" && info.Prompt == "" {
			p := ""
			for _, f := range e.Files {
				if p == "" || f < p {
					p = f
				}
			}
			h, _ := HeadTail(p)
			for _, r := range h {
				if r["type"] == "USER_INPUT" && r["source"] != "USER_IMPLICIT" {
					info.Prompt = agyPrompt(str(r["content"]))
					break
				}
			}
		}
	case "codex":
		r := CodexInfo(e.ID)
		info.Title = first(str(r["name"]), str(r["title"]))
		info.Cwd = str(r["cwd"])
		info.Prompt = first(str(r["first_user_message"]), str(r["preview"]))
		info.Model = str(r["model"])
		info.Effort = str(r["reasoning_effort"])
		info.Sub = first(str(r["agent_path"]), str(r["agent_role"]), str(r["agent_nickname"])) != "" || r["thread_source"] == "subagent" || r["thread_source"] == "spawned"
		if r == nil && !strings.HasSuffix(e.Path, ".zst") {
			h, _ := HeadTail(e.Path)
			for _, row := range h {
				if row["type"] == "session_meta" {
					info.Cwd = str(object(row["payload"])["cwd"])
					break
				}
			}
		}
	default:
		h, t := HeadTail(e.Path)
		var custom, agent, ai string
		for _, rows := range [][]map[string]any{h, t} {
			for _, r := range rows {
				m := object(r["message"])
				if e.Agent == "claude" {
					switch r["type"] {
					case "custom-title":
						custom = str(r["customTitle"])
					case "agent-name":
						agent = str(r["agentName"])
					case "ai-title":
						ai = str(r["aiTitle"])
					}
					info.Cwd = first(str(r["cwd"]), info.Cwd)
				} else {
					switch r["type"] {
					case "session":
						info.Cwd = str(r["cwd"])
					case "title", "title_change":
						info.Title = first(str(r["title"]), info.Title)
					case "custom_message":
						if info.Prompt == "" {
							info.Prompt = ompSkillPrompt(r)
						}
					}
				}
				if m["role"] == "assistant" {
					info.Model = first(str(m["model"]), info.Model)
				}
				if info.Prompt == "" && m["role"] == "user" && r["isMeta"] != true {
					txt := cleanUserText(textOf(m["content"]))
					if !strings.HasPrefix(txt, "<") {
						info.Prompt = txt
					}
				}
			}
		}
		info.Title = first(custom, agent, ai, info.Title)
	}
	info.Title = Clip1(info.Title, 120)
	return info
}
