package omp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samuelhe52/thread/internal/control"
)

func isolatedInstall(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, k := range []string{"PI_CODING_AGENT_DIR", "PI_CONFIG_DIR", "THREAD_OMP_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	out, err := Install("")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := socketDir(false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return out["path"].(string)
}

func TestExtensionInstall(t *testing.T) {
	path := isolatedInstall(t)
	if _, err := Install(""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("existing extension"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install("default"); err == nil {
		t.Fatal("overwrote an unrelated extension")
	}
	if _, err := ExtensionStatus(""); err == nil {
		t.Fatal("treated an unrelated extension as upgradable")
	}
	if _, err := Install("../other"); err == nil {
		t.Fatal("accepted an invalid profile")
	}
	out, err := Install("work")
	if err != nil || out["path"] != filepath.Join(os.Getenv("HOME"), ".omp/profiles/work/agent/extensions/thread.js") {
		t.Fatalf("profile: %v %v", out, err)
	}
}

func TestExtensionUninstall(t *testing.T) {
	path := isolatedInstall(t)
	work, err := Install("work")
	if err != nil {
		t.Fatal(err)
	}
	for _, removed := range []bool{true, false} {
		out, err := Uninstall("work")
		if err != nil || out["path"] != work["path"] || out["removed"] != removed {
			t.Fatalf("uninstall: %v %v", out, err)
		}
	}
	if got, err := ExtensionStatus("work"); err != nil || got["extensionStatus"] != "missing" {
		t.Fatalf("work: %v %v", got, err)
	}
	if got, err := ExtensionStatus("default"); err != nil || got["extensionStatus"] != "current" {
		t.Fatalf("default: %v %v", got, err)
	}
	if _, err := socketDir(false); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall("../other"); err == nil {
		t.Fatal("accepted an invalid profile")
	}
	link := work["path"].(string)
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall("work"); err == nil {
		t.Fatal("accepted a symlink")
	}
	if target, err := os.Readlink(link); err != nil || target != path {
		t.Fatalf("changed symlink: %q %v", target, err)
	}
	if err := os.WriteFile(path, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(""); err == nil {
		t.Fatal("accepted an unrelated file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "unrelated" {
		t.Fatalf("changed unrelated file: %q %v", data, err)
	}
}

func TestExtensionUpgrade(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CONFIG_DIR", "")
	dir := socketDirPath()
	t.Cleanup(func() { os.RemoveAll(dir) })
	check := func(want string) control.Result {
		t.Helper()
		out, err := ExtensionStatus("work")
		if err != nil || out["extensionStatus"] != want || out["expectedVersion"] != extensionVersion {
			t.Fatalf("want %s: %v %v", want, out, err)
		}
		return out
	}
	path := check("missing")["path"].(string)
	for _, p := range []string{dir, filepath.Dir(path)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("status created %s", p)
		}
	}
	install := func() {
		t.Helper()
		out, err := Install("work")
		if err != nil || out["extensionVersion"] != extensionVersion || check("current")["extensionVersion"] != extensionVersion {
			t.Fatalf("install: %v %v", out, err)
		}
	}
	install()
	for _, source := range []string{
		"// Installed by thread omp install\n// legacy, no version\n",
		strings.Replace(string(renderedExtension()), extensionVersion, "0000000000000000", 1),
		string(renderedExtension()) + "// local edit\n",
	} {
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		out := check("stale")
		if !strings.Contains(out["note"].(string), "thread omp install --profile work") {
			t.Fatal(out)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != source {
			t.Fatal("status changed the installed copy")
		}
		install()
	}
	// The same profile can have a different socket namespace.
	t.Setenv("THREAD_OMP_DIR", t.TempDir())
	check("stale")
}

func TestLoadedExtensionUpgrade(t *testing.T) {
	for _, out := range []control.Result{{}, {"extensionVersion": "old"}} {
		checkLoadedExtension(out)
		if out["extensionStatus"] != "stale" || !strings.Contains(out["note"].(string), "restart OMP") {
			t.Fatal(out)
		}
	}
}

// Drive OMP's public event callbacks in a separate runtime. Commands cross the
// actual installed Unix socket, including disconnects and pending waiters.
const hostScript = `
import {createInterface} from 'node:readline';
import thread from './thread.js';
const handlers = {}, sent = [];
let id, approval = false;
const ctx = {mode:'tui',agent:{kind:'main'},cwd:process.cwd(),isIdle:()=>true,hasPendingMessages:()=>false,
    getAsyncJobSnapshot:()=>null,getPendingToolApprovals:()=>approval?[{}]:[],getPendingPlanReview:()=>null,
    sessionManager:{getSessionId:()=>id, getBranch:()=>[]}, ui:{notify:m=>console.error(m)},
    abort(){ emit('message_end',{message:{role:'assistant',content:[],stopReason:'aborted'}});emit('agent_end') }};
function emit(type, event={}) { handlers[type]({type,...event},ctx) }
thread({on:(k,v)=>handlers[k]=v,getSessionName:()=>"terminal",getThinkingLevel:()=>"high",
    async sendUserMessage(text,opts){
        sent.push([text,opts.deliverAs]);
        if(text==='reject')throw Error('not admitted');
        if(!opts.deliverAs){ emit('agent_start'); await new Promise(()=>{}); }
    }});
for await (const line of createInterface({input:process.stdin})) {
    const e=JSON.parse(line);
    if(e.id)id=e.id;
    if(e.mode)ctx.mode=e.mode;
    if(e.approval!==undefined)approval=e.approval;
    emit(e.type,e);
    await new Promise(resolve=>setImmediate(resolve));
    console.log(JSON.stringify(sent));
}`

func TestForegroundLifecycle(t *testing.T) {
	runtime, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("Bun not installed")
	}
	file := isolatedInstall(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, runtime, "-e", hostScript)
	cmd.Dir, cmd.Stderr = filepath.Dir(file), os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { input.Close(); cancel(); cmd.Wait() }()
	scan := bufio.NewScanner(out)
	emit := func(line string) string {
		t.Helper()
		if _, err := io.WriteString(input, line+"\n"); err != nil || !scan.Scan() {
			t.Fatalf("host: %v %v", err, scan.Err())
		}
		return scan.Text()
	}
	const id = "aaaa0000-1111-4222-8333-444444444444"
	emit(`{"type":"session_start","mode":"rpc","id":"` + id + `"}`)
	if rows, err := Targets(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("exposed RPC: %v %v", rows, err)
	}
	emit(`{"type":"session_start","mode":"tui"}`)
	call := func(action string) control.Result {
		t.Helper()
		r, err := Run(ctx, control.Request{ID: id, Command: action, Wait: 10 * time.Millisecond, Message: action, Last: 8, Turns: 2, Chars: 80})
		if err != nil {
			t.Fatal(action, err)
		}
		return r
	}
	if got := call("status"); got["extensionStatus"] != "current" || got["extensionVersion"] != extensionVersion {
		t.Fatal(got)
	}
	if _, err := Run(ctx, control.Request{ID: id, Command: "release"}); err == nil || !strings.Contains(err.Error(), "already own") {
		t.Fatalf("foreground release: %v", err)
	}
	for _, req := range []control.Request{{Command: "stop", KillProcesses: true}, {Command: "queue", Model: "custom"}, {Command: "steer", Message: "idle"}, {Command: "queue", Message: "reject"}} {
		req.ID = id
		if _, err := Run(ctx, req); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
	if got := call("queue"); got["queued"] != true {
		t.Fatal(got)
	}
	if got := call("steer"); got["steered"] != true {
		t.Fatal(got)
	}
	emit(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`)
	emit(`{"type":"agent_end","willContinue":true,"awaitingAsyncWork":true}`)
	if got := call("wait"); got["finished"] != false || got["text"] != "first" {
		t.Fatal(got)
	}
	if _, err := Run(ctx, control.Request{ID: id, Command: "queue", Message: "late", Previous: time.Millisecond}); err == nil {
		t.Fatal("submitted during background work")
	}
	emit(`{"type":"agent_start"}`)
	emit(`{"type":"tool_execution_start","toolName":"ask","toolCallId":"question"}`)
	if got := call("wait"); got["threadStatus"] != "blocked" || got["finished"] != false {
		t.Fatal(got)
	}
	emit(`{"type":"tool_execution_end","toolName":"ask","toolCallId":"question"}`)
	emit(`{"type":"tool_approval_requested","approval":true}`)
	if rows, err := Targets(ctx); err != nil || len(rows) != 1 || rows[0].Status != "blocked" {
		t.Fatalf("approval: %v %v", rows, err)
	}
	emit(`{"type":"tool_approval_resolved","approval":false}`)
	emit(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`)
	sent := emit(`{"type":"agent_end"}`)
	if strings.Contains(sent, "late") || !strings.Contains(sent, `["steer","steer"]`) {
		t.Fatal(sent)
	}
	if got := call("result"); got["text"] != "done" || got["finished"] != true {
		t.Fatal(got)
	}
	emit(`{"type":"agent_start"}`) // user input, not launched by thread
	if got := call("stop"); got["interrupted"] != true {
		t.Fatal(got)
	}
	if got := call("wait"); got["turnStatus"] != "interrupted" {
		t.Fatal(got)
	}
	emit(`{"type":"agent_start"}`)
	dir, _ := socketDir(false)
	conn, err := connect(ctx, dir, id)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(control.Request{ID: id, Command: "queue", Message: "wrong", Previous: time.Hour}); err != nil {
		t.Fatal(err)
	}
	const other = "bbbb0000-1111-4222-8333-444444444444"
	emit(fmt.Sprintf(`{"type":"session_switch","id":%q}`, other))
	if rows, err := Targets(ctx); err != nil || len(rows) != 1 || rows[0].ID != other {
		t.Fatalf("after switch: %v %v", rows, err)
	}
	if sent := emit(`{"type":"session_shutdown"}`); strings.Contains(sent, "wrong") {
		t.Fatal(sent)
	}
	if rows, err := Targets(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("after exit: %v %v", rows, err)
	}
}
