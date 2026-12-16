package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func ClaudeRegistry() map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, path := range glob(Home("claude"), "sessions", "*.json") {
		b, err := os.ReadFile(path)
		var r map[string]any
		if err != nil || json.Unmarshal(b, &r) != nil {
			continue
		}
		pid := number(r["pid"])
		if pid == 0 {
			pid, _ = strconv.Atoi(strings.TrimSuffix(filepath.Base(path), ".json"))
		}
		id := str(r["sessionId"])
		if pid <= 0 || id == "" || errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		r["pid"] = pid
		out[id] = r
	}
	return out
}
func claudeLive() []control.Target {
	var out []control.Target
	for id, r := range ClaudeRegistry() {
		status := map[string]string{"busy": "running", "waiting": "waiting", "idle": "idle"}[str(r["status"])]
		ts := ParseTime(r["lastActivity"])
		if ts.IsZero() {
			ts = ParseTime(r["startedAt"])
		}
		out = append(out, control.Target{Agent: "claude", ID: id, PID: number(r["pid"]), Cwd: str(r["cwd"]), Name: str(r["name"]), Model: str(r["model"]), Status: first(status, "open"), Updated: ts})
	}
	return out
}
func meshDir() string {
	return first(os.Getenv("OMP_DAEMON_DIR"), filepath.Join(Home(""), ".omp", "run", "daemon"))
}

// CheckOMPPeers also catches an idle process that has opened the session but
// hasn't written to it yet. Only the RPC process doing the resume is ours.
func CheckOMPPeers(ctx context.Context, id string, pid int) error {
	peers, err := mesh(ctx)
	if _, absent := err.(control.RuntimeAbsent); absent {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot verify OMP session ownership in the mesh: %w", err)
	}
	for _, peer := range peers {
		if peer.ID == id && peer.PID != pid {
			return fmt.Errorf("OMP session %s is already open in another process (pid %d); nothing was queued", id, peer.PID)
		}
	}
	return nil
}

func mesh(ctx context.Context) ([]control.Target, error) {
	root := meshDir()
	peers, err := queryMesh(ctx, root)
	// OMP can leave its token behind after the daemon exits.
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Stat(filepath.Join(root, "daemon.sock")); errors.Is(statErr, os.ErrNotExist) {
			return nil, control.RuntimeAbsent{Err: statErr}
		}
	}
	return peers, err
}

func queryMesh(ctx context.Context, root string) ([]control.Target, error) {
	token, err := os.ReadFile(filepath.Join(root, "token"))
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", filepath.Join(root, "daemon.sock"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	type obj = map[string]any
	enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
	request := func(q obj) (obj, error) {
		if err := enc.Encode(q); err != nil {
			return nil, err
		}
		var msg obj
		if err := dec.Decode(&msg); err != nil {
			return nil, err
		}
		if msg["error"] != nil {
			return nil, fmt.Errorf("%v", msg["error"])
		}
		return msg, nil
	}
	hello, err := request(obj{"v": 1, "token": strings.TrimSpace(string(token)), "client": obj{"pid": os.Getpid(), "build": "thread", "exe": []string{}}})
	if err != nil {
		return nil, err
	}
	if number(hello["v"]) != 1 || number(object(hello["caps"])["agents"]) != 3 {
		return nil, errors.New("unsupported daemon or agents protocol")
	}
	room, err := request(obj{"id": "1", "op": "list", "kind": "agents"})
	if err != nil {
		return nil, err
	}
	units, ok := object(room["result"])["units"].([]any)
	if !ok {
		return nil, errors.New("invalid OMP agents list")
	}
	if len(units) == 0 {
		return nil, nil
	}
	// Join the existing roster as a reader, never advertise a peer or create a room.
	if _, err = request(obj{"id": "2", "op": "attach", "unit": object(units[0])["id"]}); err != nil {
		return nil, err
	}
	var roster obj
	if err = dec.Decode(&roster); err != nil {
		return nil, err
	}
	peers, ok := roster["peers"].([]any)
	if roster["t"] != "roster" || !ok {
		return nil, errors.New("expected an OMP roster")
	}
	var out []control.Target
	for _, v := range peers {
		p := object(v)
		id := str(p["sessionId"])
		if m := ompFile.FindStringSubmatch(str(p["sessionFile"])); id == "" && m != nil {
			id = m[1]
		}
		cwd := first(str(p["cwd"]), str(p["project"]))
		pid := number(p["pid"])
		if id != "" {
			out = append(out, control.Target{Agent: "omp", ID: id, Name: str(p["title"]), Cwd: cwd, PID: pid, Updated: ParseTime(p["lastActivity"]), Status: str(p["status"])})
		}
		for _, v := range array(p["agents"]) {
			a := object(v)
			st := str(a["status"])
			file := str(a["sessionFile"])
			if m := ompFile.FindStringSubmatch(file); m != nil && (st == "idle" || st == "running" || st == "parked") {
				out = append(out, control.Target{Agent: "omp", ID: m[1], Sub: true, Cwd: cwd, PID: pid, Updated: Mtime(file), Name: str(a["id"]), Status: st})
			}
		}
	}
	return out, nil
}

var agyCount = regexp.MustCompile(`Saved conversations:\s*(\d+)`)
var agyRow = regexp.MustCompile(`(?m)^[ \t]*(` + UUID + `)[ \t]+[\d.]+[ \t]*\w+[ \t]+(\d{4}-\d\d-\d\d \d\d:\d\d)[ \t]+(active|idle)(?:[ \t]+(.*))?$`)

func agyLive(ctx context.Context) ([]control.Target, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "agy", "conversations", "list", "--limit", "0").Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(string(b))
	if s == "No saved conversations found." {
		return nil, nil
	}
	count := agyCount.FindStringSubmatch(s)
	matches := agyRow.FindAllStringSubmatch(s, -1)
	if count == nil || number(count[1]) != len(matches) {
		return nil, errors.New("unrecognized agy conversations list output")
	}
	var out []control.Target
	for _, m := range matches {
		if m[3] != "active" {
			continue
		}
		id := m[1]
		r := AgySummary(id)
		status := "open"
		if number(r["killed"]) == 0 {
			switch {
			case number(r["not_fully_idle"]) != 0 || r["status"] == "CASCADE_RUN_STATUS_RUNNING" || r["status"] == "CASCADE_RUN_STATUS_BUSY":
				status = "running"
			case r["status"] == "CASCADE_RUN_STATUS_IDLE":
				status = "idle"
			}
		}
		ts := ParseTime(r["last_modified_time"])
		if ts.Unix() <= 0 {
			db := filepath.Join(Home("agy"), "conversations", id+".db")
			ts = ParseTime(m[2])
			for _, p := range []string{db, db + "-wal"} {
				if mt := Mtime(p); mt.After(ts) {
					ts = mt
				}
			}
		}
		out = append(out, control.Target{Agent: "agy", ID: id, Name: first(str(r["title"]), m[4]), Cwd: str(r["cwd"]), Status: status, Updated: ts, Sub: str(r["parent_conversation_id"]) != ""})
	}
	return out, nil
}

// Runtimes supplements the passive registries with read-only snapshots from the controllers.
type Runtimes struct {
	Codex func(context.Context, string) ([]control.Target, error)
	OMP   func(context.Context) ([]control.Target, error)
}
type snapshot struct {
	rows      map[string]control.Target
	err       error
	workerErr error
}

// An absent mesh must not hide errors from independent OMP workers.
func (s snapshot) diagnostic(explicit bool) error {
	return errors.Join(control.DiscoveryError(s.err, explicit), s.workerErr)
}

func (rt Runtimes) live(ctx context.Context, agent, target string) snapshot {
	var rows []control.Target
	var err, workerErr error
	switch agent {
	case "claude":
		rows = claudeLive()
	case "agy":
		rows, err = agyLive(ctx)
	case "codex":
		rows, err = rt.Codex(ctx, target)
	case "omp":
		rows, err = mesh(ctx)
		var workers []control.Target
		workers, workerErr = rt.OMP(ctx)
		rows = append(rows, workers...)
	}
	out := snapshot{rows: map[string]control.Target{}, err: err, workerErr: workerErr}
	for _, r := range rows {
		r.Agent = agent
		if r.Status == "active" {
			r.Status = "running"
		}
		if r.Status == "blocked" {
			r.Status = "waiting"
		}
		out.rows[r.ID] = r
	}
	return out
}
func (rt Runtimes) Refresh(ctx context.Context, th *Thread) {
	if th.Agent == "claude" {
		return
	}
	s := rt.live(ctx, th.Agent, th.ID)
	row, ok := s.rows[th.ID]
	if !ok {
		if th.Agent == "agy" && s.err == nil {
			th.Status = "closed"
		}
		return
	}
	th.Status = row.Status
	th.StatusDetail = map[string]string{"codex": "Codex app server", "omp": fmt.Sprintf("OMP (pid %d)", row.PID), "agy": "Antigravity CLI"}[th.Agent]
	if len(th.Turns) == 0 {
		return
	}
	t := th.Turns[len(th.Turns)-1]
	if t.Status == "open" || t.Status == "unfinished" {
		switch th.Status {
		case "running":
			t.Status = "open"
		case "waiting":
			t.Status = "waiting"
		case "idle":
			t.Status = "unfinished"
		}
	}
}
func quickStatus(e *Entry) string {
	if e.Agent == "agy" {
		return "unknown"
	}
	if e.Agent == "claude" {
		return "closed"
	}
	var rows []map[string]any
	if strings.HasSuffix(e.Path, ".zst") {
		if time.Since(e.Mtime) > 48*time.Hour {
			return "idle"
		}
		err := EachRow(e.Path, func(r map[string]any) {
			if str(object(r["payload"])["type"]) != "" {
				if len(rows) >= 60 {
					rows = rows[1:]
				}
				rows = append(rows, r)
			}
		})
		if err != nil {
			return "?"
		}
	} else {
		_, rows = HeadTail(e.Path)
	}
	running := "running?"
	if time.Since(e.Mtime) > runningWindow {
		running = "stalled?"
	}
	for _, r := range slices.Backward(rows) {
		if e.Agent == "codex" {
			switch object(r["payload"])["type"] {
			case "task_complete", "turn_aborted":
				return "idle"
			case "task_started":
				return running
			}
		} else {
			if r["customType"] == "session_exit" {
				return "closed"
			}
			if r["type"] == "message" {
				m := object(r["message"])
				if m["role"] == "assistant" && m["stopReason"] != nil && m["stopReason"] != "toolUse" {
					return "idle"
				}
				return running
			}
		}
	}
	return "idle"
}
func canonical(p string) string {
	p, _ = filepath.Abs(expand(p))
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}
func within(parent, child string) bool {
	if parent == "" {
		return true
	}
	if child == "" {
		return false
	}
	rel, err := filepath.Rel(parent, canonical(child))
	return err == nil && filepath.IsLocal(rel)
}
func isoValue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}
func (rt Runtimes) List(ctx context.Context, cmd string, o Options) error {
	live := cmd == "live" || o.Running
	var rows []control.Target
	if o.Here {
		o.Cwd, _ = os.Getwd()
	}
	if o.Cwd != "" {
		o.Cwd = canonical(o.Cwd)
	}
	if live {
		for _, agent := range []string{"claude", "codex", "omp", "agy"} {
			if o.Agent != "" && agent != o.Agent {
				continue
			}
			s := rt.live(ctx, agent, "")
			if err := s.diagnostic(o.Agent != ""); err != nil {
				fmt.Fprintf(os.Stderr, "thread: %s live discovery unavailable: %v\n", agent, err)
			}
			for _, r := range s.rows {
				if r.Sub && !o.All || r.Updated.Before(o.Since) || !within(o.Cwd, r.Cwd) {
					continue
				}
				if o.Running && r.Status != "running" && !(cmd == "list" && r.Status == "waiting") || o.Waiting && r.Status != "waiting" {
					continue
				}
				rows = append(rows, r)
			}
		}
		slices.SortFunc(rows, func(a, b control.Target) int { return b.Updated.Compare(a.Updated) })
		if cmd == "list" && len(rows) > o.Limit {
			rows = rows[:o.Limit]
		}
	} else {
		cache := map[string]snapshot{}
		for _, e := range Index() {
			if len(rows) >= o.Limit || e.Mtime.Before(o.Since) {
				break
			}
			if o.Agent != "" && o.Agent != e.Agent {
				continue
			}
			i := Peek(e)
			if i.Sub && !o.All || !within(o.Cwd, i.Cwd) {
				continue
			}
			s, ok := cache[e.Agent]
			if !ok {
				s = rt.live(ctx, e.Agent, "")
				cache[e.Agent] = s
			}
			st := s.rows[e.ID].Status
			if st == "" {
				if e.Agent == "agy" && s.err == nil {
					st = "closed"
				} else {
					st = quickStatus(e)
				}
			}
			rows = append(rows, control.Target{Agent: e.Agent, ID: e.ID, Sub: i.Sub, Cwd: i.Cwd, Model: i.Model, Effort: i.Effort, Updated: e.Mtime, Status: st, Name: first(i.Title, Clip1(i.Prompt, 80))})
		}
	}
	data := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		self := r.Agent == "claude" && r.ID == os.Getenv("CLAUDE_CODE_SESSION_ID")
		if o.JSON {
			var pid any
			if r.PID != 0 {
				pid = r.PID
			}
			data = append(data, map[string]any{"agent": r.Agent, "id": r.ID, "title": r.Name, "cwd": r.Cwd, "status": r.Status, "model": r.Model, "effort": r.Effort, "lastActivity": isoValue(r.Updated), "self": self, "pid": pid, "sub": r.Sub})
			continue
		}
		mid := fmt.Sprintf("%-30s", FmtTime(r.Updated, true))
		if cmd == "live" {
			mid = "      -"
			if r.PID != 0 {
				mid = fmt.Sprintf("%7d", r.PID)
			}
		}
		mark := ""
		if self {
			mark = "  ← this session"
		}
		fmt.Printf("%s  %-6s %s  %-9s %s  [%s]%s\n", r.ID, r.Agent, mid, r.Status, Clip1(r.Name, 70), first(ShortPath(r.Cwd), "?"), mark)
	}
	if o.JSON {
		return json.NewEncoder(os.Stdout).Encode(data)
	}
	if len(rows) == 0 {
		if cmd == "live" {
			fmt.Println("no matching live threads found")
		} else {
			fmt.Println("no threads match")
		}
	}
	return nil
}
