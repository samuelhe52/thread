import base64
import hashlib
import datetime
import json
import os
import shlex
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def setUpModule():
    global binary
    build = tempfile.TemporaryDirectory()
    unittest.addModuleCleanup(build.cleanup)
    binary = os.path.join(build.name, "thread")
    subprocess.run(["go", "build", "-o", binary, "."], check=True,
                   cwd=os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

CLAUDE_ID = "11111111-2222-4333-8444-555555555555"
CLAUDE_ID2 = "11111111-9999-4333-8444-555555555555"
CODEX_ID = "01a00000-0000-7000-8000-000000000001"
CODEX_SEG = "01a00000-0000-7000-8000-0000000000aa"
CODEX_ID2 = "01a00000-0000-7000-8000-000000000002"
OMP_ID = "01b00000-0000-7000-8000-000000000003"
AGY_ID = "01c00000-0000-7000-8000-000000000004"


def iso(offset):
    """ISO timestamp `offset` seconds after a fixed start."""
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(1796000000 + offset)) + ".000Z"


def write_jsonl(path, rows):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        for r in rows:
            f.write(json.dumps(r, ensure_ascii=False) + "\n")


def claude_rows():
    u = lambda uid, parent, content, ts, **kw: dict(
        type="user", uuid=uid, parentUuid=parent, timestamp=iso(ts), cwd="/work/proj", gitBranch="feat/x",
        sessionId=CLAUDE_ID, message={"role": "user", "content": content}, **kw)
    a = lambda uid, parent, content, ts: dict(
        type="assistant", uuid=uid, parentUuid=parent, timestamp=iso(ts), cwd="/work/proj",
        message={"role": "assistant", "model": "claude-test", "content": content})
    return [
        {"type": "ai-title", "aiTitle": "Fix the parser", "sessionId": CLAUDE_ID},
        u("u1", None, "<system-reminder>ignore me</system-reminder>Please fix the parser bug", 0),
        a("a1", "u1", [{"type": "text", "text": "Looking at the parser."}], 1),
        # Two parallel tool calls: siblings in the tree, both must survive.
        a("a2", "a1", [{"type": "tool_use", "id": "t1", "name": "Bash", "input": {"command": "make test"}}], 2),
        a("a3", "a2", [{"type": "tool_use", "id": "t2", "name": "Edit",
                        "input": {"file_path": "/work/proj/src/parse.py", "old_string": "x = 1", "new_string": "x = 2"}}], 2),
        u("r1", "a2", [{"type": "tool_result", "tool_use_id": "t1", "content": "Exit code 1\nFAILED test_parse SECRET_TOKEN"}], 3),
        u("r2", "a3", [{"type": "tool_result", "tool_use_id": "t2", "content": "ok"}], 3),
        a("a4", "r2", [{"type": "text", "text": "Fixed it; tests pass now."}], 4),
        {"type": "system", "subtype": "turn_duration", "uuid": "s1", "parentUuid": "a4", "timestamp": iso(5)},
        # Abandoned branch: the user rewound and re-asked from s1.
        u("u2", "s1", "Old question that was rewound", 10),
        a("a5", "u2", [{"type": "text", "text": "Answer to the rewound question."}], 11),
        u("u3", "s1", "New question after the rewind", 20),
        {"type": "attachment", "uuid": "q1", "parentUuid": "u3", "timestamp": iso(21),
         "attachment": {"type": "queued_command", "prompt": "also update the docs"}},
        a("a6", "q1", [{"type": "text", "text": "Answering the new question. See 01a00000-0000-7000-8000-000000000002."}], 22),
        {"type": "system", "subtype": "compact_boundary", "uuid": "c1", "parentUuid": None,
         "logicalParentUuid": "a6", "timestamp": iso(30)},
        u("u4", "c1", "This session is being continued from a previous conversation. Summary: stuff", 31),
        u("u5", "u4", [{"type": "image", "source": {}}, {"type": "text", "text": "What about this screenshot?"}], 40),
        a("a7", "u5", [{"type": "text", "text": "The screenshot shows the error dialog."}], 41),
        {"type": "custom-title", "customTitle": "Parser fix", "sessionId": CLAUDE_ID},
        {"type": "pr-link", "prUrl": "https://github.com/x/y/pull/1", "sessionId": CLAUDE_ID},
    ]


def codex_rows_seg1():
    ev = lambda o, ts, payload: {"timestamp": iso(ts), "ordinal": o, "type": "event_msg", "payload": payload}
    item = lambda o, ts, it: ev(o, ts, {"type": "item_completed", "item": it})
    return [
        {"timestamp": iso(0), "ordinal": 0, "type": "session_meta",
         "payload": {"id": CODEX_ID, "cwd": "/work/cx", "git": {"branch": "main"}, "history_base": None}},
        ev(1, 1, {"type": "task_started", "turn_id": "T1"}),
        item(2, 2, {"type": "UserMessage", "content": [{"type": "text", "text": "Implement the feature"}]}),
        item(3, 3, {"type": "AgentMessage", "content": [{"type": "Text", "text": "Done with step one."}], "phase": "final_answer"}),
        ev(4, 4, {"type": "task_complete", "turn_id": "T1"}),
        # Rows from here on were abandoned when the user edited the next message.
        ev(5, 5, {"type": "task_started", "turn_id": "T2"}),
        item(6, 6, {"type": "UserMessage", "content": [{"type": "text", "text": "Abandoned follow-up"}]}),
    ]


def codex_rows_seg2(running):
    ev = lambda o, ts, payload: {"timestamp": iso(ts), "ordinal": o, "type": "event_msg", "payload": payload}
    item = lambda o, ts, it: ev(o, ts, {"type": "item_completed", "item": it})
    rows = [
        {"timestamp": iso(10), "ordinal": 0, "type": "session_meta",
         "payload": {"id": CODEX_ID, "cwd": "/work/cx", "history_base": {"thread_id": CODEX_ID, "end_ordinal_exclusive": 5}}},
        {"timestamp": iso(10), "ordinal": 1, "type": "turn_context", "payload": {"model": "gpt-test", "effort": "high", "cwd": "/work/cx"}},
        ev(2, 11, {"type": "task_started", "turn_id": "T3"}),
        item(3, 12, {"type": "UserMessage", "content": [{"type": "text", "text": "Edited follow-up"}]}),
        item(4, 13, {"type": "CommandExecution", "command": ["/bin/zsh", "-lc", "swift test"], "exit_code": 1,
                     "aggregated_output": "error: missing semicolon in Lexer.swift", "status": "completed"}),
        item(5, 14, {"type": "FileChange", "changes": {"/work/cx/Sources/Lexer.swift": {"type": "update", "unified_diff": "@@ -1 +1 @@\n-a\n+b"}},
                     "status": "completed"}),
        item(6, 15, {"type": "SubAgentActivity", "agent_thread_id": CODEX_ID2, "kind": "spawned"}),
        item(7, 16, {"type": "ExitedReviewMode", "review_output": {"findings": [
            {"title": "[P1] Lexer drops the last token", "body": "Off by one.",
             "code_location": {"absolute_file_path": "/work/cx/Sources/Lexer.swift", "line_range": {"start": 3, "end": 5}}}]}}),
    ]
    if not running:
        rows.append(item(8, 17, {"type": "AgentMessage", "content": [{"type": "Text", "text": "All fixed."}], "phase": "final_answer"}))
        rows.append(ev(9, 18, {"type": "task_complete", "turn_id": "T3"}))
    return rows


def omp_rows():
    return [
        {"type": "title", "title": "\U000f0520 OMP: tidy the build"},
        {"type": "session", "id": OMP_ID, "timestamp": iso(0), "cwd": "/work/omp"},
        {"type": "model_change", "id": "m0", "parentId": None, "timestamp": iso(0), "model": "omp-model"},
        {"type": "custom", "customType": "session_activation", "id": "x0", "parentId": "m0", "timestamp": iso(0)},
        {"type": "message", "id": "m1", "parentId": "x0", "timestamp": iso(1),
         "message": {"role": "user", "content": [{"type": "text", "text": "Tidy the build script"}]}},
        {"type": "message", "id": "m2", "parentId": "m1", "timestamp": iso(2),
         "message": {"role": "assistant", "stopReason": "toolUse", "content": [
             {"type": "toolCall", "id": "c1", "name": "edit",
              "arguments": {"i": "Simplify build flags", "input": "[scripts/build.sh#AB12]\nPUT 3=3:\n+set -e"}}]}},
        {"type": "message", "id": "m3", "parentId": "m2", "timestamp": iso(3),
         "message": {"role": "toolResult", "toolCallId": "c1", "toolName": "edit", "isError": False,
                     "content": [{"type": "text", "text": "edited"}]}},
        {"type": "message", "id": "m4", "parentId": "m3", "timestamp": iso(4),
         "message": {"role": "assistant", "stopReason": "stop", "content": [{"type": "text", "text": "Build script tidied."}]}},
        {"type": "custom", "customType": "session_exit", "id": "x1", "parentId": "m4", "timestamp": iso(5)},
    ]


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.env = {k: os.environ.get(k) for k in ("CLAUDE_CONFIG_DIR", "CODEX_HOME", "THREAD_OMP_DIR",
                                                  "CLAUDE_CODE_SESSION_ID", "CODEXCTL_SOCK", "OMP_DAEMON_DIR",
                                                  "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "HOME", "PATH")}
        for key in ("PI_CODING_AGENT_DIR", "OMP_PROFILE", "PI_PROFILE"):
            self.env[key] = os.environ.pop(key, None)
        self.env["C3TL_CLAUDE"] = os.environ.get("C3TL_CLAUDE")
        os.environ["C3TL_CLAUDE"] = os.path.join(self.tmp, "test-claude")
        os.environ["XDG_STATE_HOME"] = os.path.join(self.tmp, "state")
        os.environ["XDG_CONFIG_HOME"] = os.path.join(self.tmp, "config")
        os.environ["XDG_CACHE_HOME"] = os.path.join(self.tmp, "cache")
        os.environ["HOME"] = self.tmp
        os.environ["PATH"] = self.tmp + os.pathsep + os.environ["PATH"]
        self.agy_listing("No saved conversations found.")
        os.environ.pop("CODEXCTL_SOCK", None)
        os.environ["OMP_DAEMON_DIR"] = os.path.join(self.tmp, "daemon")
        os.environ["CLAUDE_CONFIG_DIR"] = os.path.join(self.tmp, "claude")
        os.environ["CODEX_HOME"] = os.path.join(self.tmp, "codex")
        os.environ["THREAD_OMP_DIR"] = os.path.join(self.tmp, "omp")
        os.environ.pop("CLAUDE_CODE_SESSION_ID", None)

    def tearDown(self):
        for k, v in self.env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        shutil.rmtree(self.tmp, ignore_errors=True)

    def read_session(self, ref):
        code, out, err = self.run_cli("read", ref, "--json")
        self.assertEqual(code, 0, err)
        return json.loads(out)

    def agy_listing(self, output):
        exe = os.path.join(self.tmp, "agy")
        with open(exe, "w") as f:
            f.write("#!/bin/sh\n[ \"$*\" = 'conversations list --limit 0' ] || exit 1\n"
                    "cat <<'LIST'\n" + output + "\nLIST\n")
        os.chmod(exe, 0o755)

    def age(self, path, seconds):
        t = time.time() - seconds
        os.utime(path, (t, t))

    def claude(self, rows=None, sid=CLAUDE_ID, age=3600):
        p = os.path.join(self.tmp, "claude", "projects", "-work-proj", f"{sid}.jsonl")
        write_jsonl(p, rows if rows is not None else claude_rows())
        self.age(p, age)
        return p

    def codex(self, running=False, compress=False):
        d = os.path.join(self.tmp, "codex", "sessions", "2026", "12", "01")
        p1 = os.path.join(d, f"rollout-2026-12-01T00-00-00-{CODEX_ID}.jsonl")
        p2 = os.path.join(d, f"rollout-2026-12-01T00-00-10-{CODEX_ID}_{CODEX_SEG}.jsonl")
        write_jsonl(p1, codex_rows_seg1())
        write_jsonl(p2, codex_rows_seg2(running))
        if compress:
            for p in (p1, p2):
                try:
                    import compression.zstd as zstd
                    with open(p, "rb") as f, zstd.open(p + ".zst", "wb") as g:
                        g.write(f.read())
                except ImportError:  # Python < 3.14: use the zstd binary
                    if not shutil.which("zstd"):
                        self.skipTest("needs Python 3.14+ or the zstd binary")
                    subprocess.run(["zstd", "-q", p, "-o", p + ".zst"], check=True)
                os.remove(p)
            p1, p2 = p1 + ".zst", p2 + ".zst"
        self.age(p1, 7200)
        self.age(p2, 30 if running else 3600)
        return p2

    def omp(self):
        p = os.path.join(self.tmp, "omp", "sessions", "-work-omp", f"2026-12-01T00-00-00-000Z_{OMP_ID}.jsonl")
        write_jsonl(p, omp_rows())
        self.age(p, 600)
        return p

    def run_cli(self, *argv):
        p = subprocess.run([binary, *argv], capture_output=True, text=True, timeout=10)
        return p.returncode, p.stdout, p.stderr


class LiveTests(Base):
    def setUp(self):
        super().setUp()
        # The default under macOS TMPDIR can exceed the Unix socket path limit.
        os.environ["CODEXCTL_SOCK"] = os.path.join(self.tmp, "codex.sock")

    def with_server(self, path, serve, *args):
        def accept():
            conn, _ = listener.accept()
            with conn, conn.makefile("rwb", buffering=0) as stream:
                conn.settimeout(2)
                serve(stream)

        with socket.socket(socket.AF_UNIX) as listener, ThreadPoolExecutor(1) as pool:
            listener.settimeout(2)
            listener.bind(path)
            listener.listen()
            future = pool.submit(accept)
            code, out, err = self.run_cli(*args, "--json")
            future.result()
            self.assertEqual((code, err), (0, ""))
            return json.loads(out)

    def test_absent_runtimes_only_warn_when_selected(self):
        os.environ["PATH"] = self.tmp
        os.unlink(os.path.join(self.tmp, "agy"))
        root = Path(os.environ["OMP_DAEMON_DIR"])
        root.mkdir()
        (root / "token").write_text("synthetic")
        codex = os.environ["CODEXCTL_SOCK"]

        for stale in (False, True):
            if stale:
                for path in (codex, str(root / "daemon.sock")):
                    with socket.socket(socket.AF_UNIX) as sock:
                        sock.bind(path)
            for args in (("live",), ("list", "--running")):
                with self.subTest(stale=stale, args=args):
                    code, out, err = self.run_cli(*args, "--json")
                    self.assertEqual((code, json.loads(out), err), (0, [], ""))
                    for agent in ("omp", "codex", "agy"):
                        code, out, err = self.run_cli(*args, "--agent", agent, "--json")
                        self.assertEqual((code, json.loads(out)), (0, []))
                        self.assertIn(f"{agent} live discovery unavailable", err)

    def test_lookup_omits_absent_backends_but_control_still_fails(self):
        code, out, _ = self.run_cli("status", "missing")
        self.assertEqual(code, 1)
        self.assertEqual(json.loads(out)["error"], 'no controllable session matches "missing"')
        for agent, detail in (("claude", "CLI not found"), ("codex", "cannot reach Codex daemon")):
            code, out, _ = self.run_cli("status", "missing", "--agent", agent)
            self.assertEqual(code, 1)
            self.assertIn(detail, json.loads(out)["error"])
        self.codex()
        code, out, _ = self.run_cli("status", CODEX_ID)
        self.assertEqual(code, 1)
        self.assertIn("cannot reach Codex daemon", json.loads(out)["error"])

    def test_aggregate_discovery_reports_broken_sources(self):
        root = Path(os.environ["OMP_DAEMON_DIR"])
        root.mkdir()
        self.agy_listing("unexpected format")
        with socket.socket(socket.AF_UNIX) as server:
            server.bind(str(root / "daemon.sock"))
            code, out, err = self.run_cli("live", "--json")
            self.assertEqual((code, json.loads(out)), (0, []))
            self.assertIn("omp live discovery unavailable", err)
            self.assertIn(str(root / "token"), err)
            self.assertIn("unrecognized agy conversations list output", err)

    def test_omp_existing_room_legacy_and_current_peers(self):
        root = os.environ["OMP_DAEMON_DIR"]
        os.mkdir(root)
        with open(os.path.join(root, "token"), "w") as f:
            f.write("synthetic")
        path = self.omp()

        def serve(f):
            self.assertEqual(json.loads(f.readline())["token"], "synthetic")
            f.write(b'{"v":1,"caps":{"agents":3}}\n')
            self.assertEqual(json.loads(f.readline())["op"], "list")
            f.write(b'{"id":"1","ok":true,"result":{"units":[{"id":"room-id"}]}}\n')
            attach = json.loads(f.readline())
            self.assertEqual((attach["op"], attach["unit"]), ("attach", "room-id"))
            peers = [dict(pid=10, sessionFile=path, status="idle", project="/work"),
                     dict(pid=11, sessionId="other", status="running", cwd="/moved", project="/work")]
            f.write(b'{"id":"2","ok":true,"result":{}}\n' +
                    json.dumps(dict(t="roster", peers=peers)).encode() + b"\n")
            self.assertEqual(f.read(1), b"")

        rows = self.with_server(os.path.join(root, "daemon.sock"), serve, "live", "--agent", "omp")
        self.assertEqual({r["id"]: r["cwd"] for r in rows}, {OMP_ID: "/work", "other": "/moved"})
        for command in ("read", "meta"):
            sock = os.path.join(root, "daemon.sock")
            os.unlink(sock)
            result = self.with_server(sock, serve, command, OMP_ID)
            self.assertEqual(result["status"], "idle")

    def test_codex_pages_and_approval(self):
        path = os.environ["CODEXCTL_SOCK"]

        def serve(f):
            headers = {}
            while line := f.readline().strip():
                if b": " in line:
                    key, val = line.split(b": ", 1)
                    headers[key] = val
            digest = hashlib.sha1(headers[b"Sec-WebSocket-Key"] + b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest()
            f.write(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                    b"Sec-WebSocket-Accept: " + base64.b64encode(digest) + b"\r\n\r\n")

            def recv():
                _, size = f.read(2)
                size &= 127
                if size == 126:
                    size = int.from_bytes(f.read(2), "big")
                mask = f.read(4)
                return json.loads(bytes(b ^ mask[i % 4] for i, b in enumerate(f.read(size))))

            def reply(req, result):
                data = json.dumps(dict(id=req["id"], result=result)).encode()
                length = bytes([len(data)]) if len(data) < 126 else b"\x7e" + len(data).to_bytes(2, "big")
                f.write(b"\x81" + length + data)

            reply(recv(), {})
            self.assertEqual(recv()["method"], "initialized")
            for tid, cursor, flags in [(CODEX_ID, None, ["waitingOnApproval"]), (CODEX_ID2, "page2", [])]:
                req = recv()
                self.assertEqual(req["params"].get("cursor"), cursor)
                reply(req, dict(data=[tid], nextCursor=None if cursor else "page2"))
                req = recv()
                self.assertEqual(req["params"]["threadId"], tid)
                reply(req, dict(thread=dict(id=tid, status=dict(type="active", activeFlags=flags))))

        rows = self.with_server(path, serve, "live", "--agent", "codex")
        self.assertEqual({r["id"]: r["status"] for r in rows}, {CODEX_ID: "waiting", CODEX_ID2: "running"})
        self.codex()
        os.unlink(path)
        rows = self.with_server(path, serve, "list", "--running", "--agent", "codex")
        self.assertEqual({r["id"] for r in rows}, {CODEX_ID, CODEX_ID2})
        os.unlink(path)
        rows = self.with_server(path, serve, "list", "--agent", "codex")
        self.assertEqual(rows[0]["status"], "waiting")

    def test_registry_without_transcript_and_missing_daemons(self):
        root = os.path.join(self.tmp, "claude", "sessions")
        os.makedirs(root)
        for sid, status in [(CLAUDE_ID, "waiting"), (CLAUDE_ID2, "busy")]:
            with open(os.path.join(root, sid + ".json"), "w") as f:
                json.dump(dict(pid=os.getpid(), sessionId=sid, status=status, cwd="/work/project"), f)
        code, out, err = self.run_cli("live", "--waiting", "--json", "--cwd", "/work")
        self.assertEqual(code, 0)
        self.assertEqual([r["id"] for r in json.loads(out)], [CLAUDE_ID])
        self.assertEqual(err, "")
        self.assertEqual(self.run_cli("live", "--agent", "claude", "--cwd", "/work/pro", "--json")[1].strip(), "[]")
        self.assertIn(CLAUDE_ID2, self.run_cli("live", "--running", "--agent", "claude")[1])


class AgyTests(Base):
    def setUp(self):
        super().setUp()
        self.root = os.path.join(self.tmp, ".gemini", "antigravity-cli")
        self.logs = os.path.join(self.root, "brain", AGY_ID, ".system_generated", "logs")
        os.makedirs(self.logs)

    def summary(self):
        db = sqlite3.connect(os.path.join(self.root, "conversation_summaries.db"))
        try:
            db.execute("""CREATE TABLE conversation_summaries (conversation_id, title, preview, workspace_uris,
                       parent_conversation_id, last_modified_time, status, not_fully_idle, killed)""")
            db.execute("INSERT INTO conversation_summaries VALUES (?, ?, '', ?, '', ?, ?, 0, 0)",
                       (AGY_ID, "Build fixes", '["file:///work/my%20project"]', iso(1), "CASCADE_RUN_STATUS_RUNNING"))
            db.commit()
        finally:
            db.close()

    def test_history_and_out_of_order_tool_results(self):
        self.summary()
        path = os.path.join(self.logs, "transcript_full.jsonl")
        write_jsonl(path, [
            dict(step_index=0, type="USER_INPUT", created_at=iso(0), media=[dict(uri="shot.png")],
                 content="<USER_REQUEST>Fix build</USER_REQUEST>injected context"),
            dict(step_index=1, type="PLANNER_RESPONSE", created_at=iso(1), model="Gemini", thinking="hidden",
                 tool_calls=[dict(name="edit_file", args=dict(Path="main.py", Target="before", Replacement="after")),
                             dict(name="run_command", args=dict(CommandLine="make")),
                             dict(name="write_file", args=dict(Path="failed.py", Content="no"))]),
            dict(step_index=3, type="GENERIC", source="MODEL", status="DONE",
                 content="Created At: now\nCommand exited with code 2.\n\nCommand output:\nBUILD_FAILED"),
            dict(step_index=4, type="GENERIC", source="MODEL", status="ERROR", error="denied"),
            dict(step_index=2, type="GENERIC", source="MODEL", status="DONE", content="edited"),
            dict(step_index=5, type="PLANNER_RESPONSE", status="DONE", content="superseded"),
            dict(step_index=5, type="PLANNER_RESPONSE", status="DONE", created_at=iso(5), content="Try again"),
        ])
        write_jsonl(os.path.join(self.logs, "transcript.jsonl"), [dict(type="USER_INPUT", content="compact")])
        code, out, err = self.run_cli("read", AGY_ID[:8], "--outputs")
        self.assertEqual((code, err), (0, ""))
        for text in ("Fix build", "Try again", "shot.png", "exit 2", "BUILD_FAILED", "Gemini"):
            self.assertIn(text, out)
        for text in ("hidden", "superseded", "injected context", "compact"):
            self.assertNotIn(text, out)
        self.assertEqual(self.read_session(path)["id"], AGY_ID)
        self.assertEqual(self.read_session("Build fixes")["id"], AGY_ID)
        self.assertIn(AGY_ID, self.run_cli("list", "--cwd", "/work/my project")[1])
        changes = json.loads(self.run_cli("changes", AGY_ID, "--json", "--diff")[1])
        self.assertEqual([f["path"] for f in changes["files"]], ["/work/my project/main.py"])
        self.assertEqual(changes["files"][0]["changes"][0]["diff"], "-before\n+after")
        self.assertIn("BUILD_FAILED", self.run_cli("grep", AGY_ID, "BUILD_FAILED", "--in", "outputs")[1])
        self.assertIn(AGY_ID, self.run_cli("find", "Try again", "--agent", "agy")[1])

    def test_chunks_and_compact_without_summary(self):
        path = os.path.join(self.logs, "chunks", "transcript", "001.jsonl")
        write_jsonl(path, [dict(step_index=0, type="USER_INPUT", content="original prompt", created_at=iso(1))])
        self.age(path, 86400 * 5)
        write_jsonl(path.replace("001.jsonl", "002.jsonl"), [
            dict(step_index=1, type="PLANNER_RESPONSE", tool_calls=[
                dict(name="write_file", args={"Path": '"new.py"', "Content": '"pass"'})]),
            dict(step_index=2, type="GENERIC", source="MODEL", status="DONE", content="written"),
            dict(step_index=3, type="ERROR_MESSAGE", error="quota exceeded")])
        self.assertIn(AGY_ID, self.run_cli("find", "original prompt", "--since", "1d")[1])
        self.assertIn("+pass", self.run_cli("changes", path, "--diff")[1])
        out = self.run_cli("read", AGY_ID)[1]
        self.assertIn("quota exceeded", out)
        self.assertIn("truncated", out)

    def test_end_times_come_from_matching_database_steps(self):
        def varint(n):
            out = b""
            while n > 127:
                out, n = out + bytes([n & 127 | 128]), n >> 7
            return out + bytes([n])

        def stamp(field, offset, nanos=0):
            seconds = int(datetime.datetime.fromisoformat(iso(offset).replace("Z", "+00:00")).timestamp())
            body = b"\x08" + varint(seconds) + b"\x10" + varint(nanos)
            return varint(field << 3 | 2) + varint(len(body)) + body

        def prompt(step, ts):
            return dict(step_index=step, type="USER_INPUT", content="go", created_at=iso(ts))

        def reply(step, ts, **kw):
            return dict(step_index=step, type="PLANNER_RESPONSE", status="DONE", content="done", created_at=iso(ts), **kw)

        call = [dict(name="run_command", args=dict(CommandLine="make"))]
        write_jsonl(os.path.join(self.logs, "transcript_full.jsonl"), [
            prompt(0, 0), reply(1, 1),
            # A final reply that background work continued.
            prompt(2, 20), reply(3, 21), reply(4, 25, tool_calls=call), reply(5, 30),
            prompt(6, 40), dict(step_index=7, type="ERROR_MESSAGE", error="quota", created_at=iso(41)),
            prompt(8, 50), reply(9, 51),  # Index reused by another step type.
            prompt(10, 60), reply(11, 61),  # Index reused by another reply.
            prompt(12, 70), reply(13, 71),  # Corrupt metadata.
            prompt(14, 80), reply(15, 81), reply(16, 82, tool_calls=call),  # Still working.
        ])
        turns = lambda: json.loads(self.run_cli("meta", AGY_ID, "--json")[1])["turns"]
        self.assertEqual([t["duration_ms"] for t in turns()], [None] * 7)
        os.makedirs(os.path.join(self.root, "conversations"))
        db = sqlite3.connect(os.path.join(self.root, "conversations", AGY_ID + ".db"))
        try:
            db.execute("CREATE TABLE steps (idx integer PRIMARY KEY, step_type integer, metadata blob)")
            db.executemany("INSERT INTO steps VALUES (?, ?, ?)", [
                (1, 15, stamp(1, 1, 400000000) + b"\x18\x05" + stamp(8, 9, 500000000)),
                (3, 15, stamp(1, 21) + stamp(8, 23)),
                (5, 15, stamp(1, 30) + stamp(8, 32)),
                (7, 17, stamp(1, 41) + stamp(8, 41)),
                (9, 14, stamp(1, 51) + stamp(8, 52)),
                (11, 15, stamp(1, 65) + stamp(8, 66)),
                (13, 15, stamp(1, 71) + stamp(8, 72) + b"\x12\x7f"),
                (15, 15, stamp(1, 81) + stamp(8, 82)),
            ])
            db.commit()
        finally:
            db.close()
        self.assertEqual([t["duration_ms"] for t in turns()], [9500, 12000, 1000, None, None, None, None])

    def test_first_turn_zero_time_does_not_hide_running_session(self):
        self.summary()
        with sqlite3.connect(os.path.join(self.root, "conversation_summaries.db")) as db:
            db.execute("UPDATE conversation_summaries SET last_modified_time='0001-01-01 00:00:00+00:00'")
        db.close()
        self.agy_listing(f"Saved conversations: 1\n{AGY_ID}  1 MB  2026-11-20 14:30  active  First turn")
        rows = json.loads(self.run_cli("live", "--agent", "agy", "--json")[1])
        self.assertEqual(datetime.datetime.fromisoformat(rows[0]["lastActivity"].replace("Z", "+00:00")).timestamp(),
                         datetime.datetime.fromisoformat("2026-11-20 14:30").timestamp())
        os.makedirs(os.path.join(self.root, "conversations"))
        wal = os.path.join(self.root, "conversations", AGY_ID + ".db-wal")
        with open(wal, "wb"):
            pass
        self.agy_listing(f"Saved conversations: 1\n{AGY_ID}  1 MB  0001-01-01 00:00  active  First turn")
        rows = json.loads(self.run_cli("list", "--agent", "agy", "--running", "--since", "1h", "--json")[1])
        self.assertAlmostEqual(datetime.datetime.fromisoformat(rows[0]["lastActivity"].replace("Z", "+00:00")).timestamp(),
                               os.path.getmtime(wal), places=5)

    def test_presence_gates_saved_activity(self):
        self.summary()
        write_jsonl(os.path.join(self.logs, "transcript_full.jsonl"),
                    [dict(type="USER_INPUT", content="question", created_at=iso(0))])
        self.assertEqual(json.loads(self.run_cli("meta", AGY_ID, "--json")[1])["status"], "closed")
        self.agy_listing(f"Saved conversations: 2 (total 1.2 MB)\n"
                         f"{AGY_ID}  1.1 MB  2026-11-20 14:30  active  Build fixes\n"
                         f"{CLAUDE_ID}  100 KB  2026-11-20 14:30  active  No summary")
        live = json.loads(self.run_cli("live", "--agent", "agy", "--json")[1])
        self.assertEqual({r["id"]: r["status"] for r in live}, {AGY_ID: "running", CLAUDE_ID: "open"})
        self.assertEqual(json.loads(self.run_cli("read", AGY_ID, "--json")[1])["status"], "running")
        self.assertIn(AGY_ID, self.run_cli("list", "--running", "--agent", "agy")[1])
        self.agy_listing("Saved conversations: 1\nunexpected format")
        self.assertIn("unavailable", self.run_cli("live", "--agent", "agy")[2])
        self.assertEqual(json.loads(self.run_cli("meta", AGY_ID, "--json")[1])["status"], "unknown")


class ClaudeTests(Base):
    def test_rewind_dropped_parallel_tools_kept(self):
        self.claude()
        th = self.read_session(CLAUDE_ID)
        users = [i["text"] for t in th["turns"] for i in t["items"] if i["kind"] == "user"]
        self.assertIn("Please fix the parser bug", users)            # system reminder stripped
        self.assertNotIn("Old question that was rewound", users)     # abandoned branch
        self.assertIn("New question after the rewind", users)
        self.assertIn("also update the docs", users)                 # queued while busy
        tools = [i for t in th["turns"] for i in t["items"] if i["kind"] == "tool"]
        self.assertEqual([t["name"] for t in tools], ["Bash", "Edit"])  # both parallel calls kept
        self.assertTrue(tools[0]["failed"])
        self.assertEqual(tools[0]["exit"], 1)
        self.assertEqual(th["title"], "Parser fix")
        self.assertEqual(th["branch"], "feat/x")
        self.assertEqual(th["model"], "claude-test")
        self.assertEqual(th["compactions"], 1)
        self.assertEqual(th["prs"], ["https://github.com/x/y/pull/1"])
        self.assertEqual([f["path"] for f in th["files"]], ["/work/proj/src/parse.py"])
        self.assertEqual(th["status"], "closed")
        self.assertTrue(any("pasted image" in d["what"] for d in th["attachments"]))

    def test_live_registry_status(self):
        self.claude()
        reg = os.path.join(self.tmp, "claude", "sessions", f"{os.getpid()}.json")
        os.makedirs(os.path.dirname(reg))
        with open(reg, "w") as f:
            json.dump({"pid": os.getpid(), "sessionId": CLAUDE_ID, "status": "busy", "kind": "bg"}, f)
        th = self.read_session(CLAUDE_ID)
        self.assertEqual(th["status"], "running")

    def test_read_output(self):
        self.claude()
        code, out, _ = self.run_cli("read", CLAUDE_ID[:8])
        self.assertEqual(code, 0)
        self.assertIn('claude thread 11111111-2222-4333-8444-555555555555 — "Parser fix"', out)
        self.assertIn("USER: Please fix the parser bug", out)
        self.assertIn("· ✗ $ make test (exit 1)", out)
        self.assertIn("1 tool call: edit", out)
        self.assertNotIn("edit /work/proj/src/parse.py", out)
        self.assertIn("USER (queued while busy): also update the docs", out)
        self.assertIn("[context compacted; summary:", out)
        self.assertNotIn("SECRET_TOKEN", out)  # tool output stays out of the default view
        self.assertIn("thread grep", out)
        self.assertIn("--since", out)


class CodexTests(Base):
    def check_thread(self, th):
        users = [i["text"] for t in th["turns"] for i in t["items"] if i["kind"] == "user"]
        self.assertEqual(users, ["Implement the feature", "Edited follow-up"])
        self.assertEqual(len(th["paths"]), 2)
        self.assertEqual(th["model"], "gpt-test")
        self.assertEqual(th["effort"], "high")
        self.assertEqual(th["branch"], "main")
        self.assertIn({"id": CODEX_ID2, "relation": "subagent"}, th["related"])
        self.assertEqual([f["path"] for f in th["files"]], ["/work/cx/Sources/Lexer.swift"])
        texts = [i["text"] for t in th["turns"] for i in t["items"] if i["kind"] == "assistant"]
        self.assertTrue(any("[P1] Lexer drops the last token (Sources/Lexer.swift:3-5)" in x for x in texts))

    def test_segments_and_items(self):
        self.codex()
        th = self.read_session(CODEX_ID)
        self.check_thread(th)
        self.assertEqual(th["status"], "idle")

    def test_zstd_segments(self):
        self.codex(compress=True)
        th = self.read_session(CODEX_ID)
        self.check_thread(th)

    def test_running_turn(self):
        self.codex(running=True)
        th = self.read_session(CODEX_ID)
        self.assertEqual(th["status"], "running?")
        self.assertEqual(th["turns"][-1]["status"], "open")
        self.assertEqual(json.loads(self.run_cli("list", "--running", "--agent", "codex", "--json")[1]), [])

    def test_codex_link_and_segment_path(self):
        p = self.codex()
        self.assertEqual(self.read_session(f"codex://threads/{CODEX_ID}")["id"], CODEX_ID)
        e = self.read_session(p)
        self.assertEqual((e["agent"], e["id"]), ("codex", CODEX_ID))
        self.assertEqual(len(e["paths"]), 2)

    def test_grep_reaches_outputs_and_diffs(self):
        self.codex()
        code, out, _ = self.run_cli("grep", CODEX_ID, "semicolon")
        self.assertEqual(code, 0)
        self.assertIn("output of `$ swift test`", out)
        self.assertIn("»semicolon«", out)
        code, out, _ = self.run_cli("grep", CODEX_ID, "^\\+b", "--in", "diffs")
        self.assertIn("diff of `patch", out)

    def test_changes(self):
        self.codex()
        code, out, _ = self.run_cli("changes", CODEX_ID, "--diff")
        self.assertIn("M   Sources/Lexer.swift", out)
        self.assertIn("@@ -1 +1 @@", out)


class OmpTests(Base):
    def test_skill_prompt_rewind_before_reply(self):
        def skill(uid, parent, ts, prompt, attribution="user"):
            return dict(type="custom_message", customType="skill-prompt", attribution=attribution,
                        id=uid, parentId=parent, timestamp=iso(ts), content="Expanded instructions",
                        details={"prompt": prompt})

        start = "/skill:plan build targets"
        revised = "Check /skill:lint before packaging"
        write_jsonl(self.omp(), [
            dict(type="session", id=OMP_ID, timestamp=iso(0), cwd="/work/omp"),
            skill("start", None, 1, start),
            dict(type="message", id="reply", parentId="start", timestamp=iso(2),
                 message={"role": "assistant", "content": [{"type": "text", "text": "Ready"}]}),
            skill("old", "reply", 3, "Check /skill:lint after packaging"),
            dict(type="message", id="discard", parentId="old", timestamp=iso(4),
                 message={"role": "assistant", "content": [{"type": "text", "text": "Obsolete reply"}]}),
            skill("new", "reply", 5, revised),
            skill("auto", "new", 6, "Automatic prompt", attribution="agent"),
        ])
        th = self.read_session(start)
        self.assertEqual([(i["kind"], i["text"]) for t in th["turns"] for i in t["items"]],
                         [("user", start), ("assistant", "Ready"), ("user", revised)])
        for phrase, want in [("after packaging", []), (revised, [OMP_ID]), ("Expanded instructions", [])]:
            code, out, err = self.run_cli("find", phrase, "--in", "user", "--json")
            self.assertEqual(code, 0, err)
            self.assertEqual([r["id"] for r in json.loads(out)], want)

    def test_parse(self):
        self.omp()
        th = self.read_session(OMP_ID)
        self.assertEqual(th["status"], "closed")
        self.assertEqual(th["model"], "omp-model")
        self.assertEqual([f["path"] for f in th["files"]], ["/work/omp/scripts/build.sh"])
        tool = next(i for t in th["turns"] for i in t["items"] if i["kind"] == "tool")
        self.assertIn("Simplify build flags", tool["line"])
        self.assertEqual(th["turns"][-1]["status"], "completed")
        code, out, _ = self.run_cli("meta", OMP_ID)
        self.assertIn('"OMP: tidy the build"', out)  # icon-font glyph removed


class ResolveTests(Base):
    def test_ambiguous_prefix_lists_candidates(self):
        self.codex()
        d = os.path.join(self.tmp, "codex", "sessions", "2026", "12", "02")
        write_jsonl(os.path.join(d, f"rollout-2026-12-02T00-00-00-{CODEX_ID2}.jsonl"),
                    [{"timestamp": iso(0), "type": "session_meta", "payload": {"id": CODEX_ID2, "cwd": "/w"}}])
        code, _, err = self.run_cli("read", "01a00000")
        self.assertEqual(code, 1)
        self.assertIn("matches 2 threads", err)
        self.assertIn(CODEX_ID, err)
        self.assertIn(CODEX_ID2, err)

    def test_newest_mirror_wins_when_a_session_moves(self):
        self.claude()
        new = os.path.join(self.tmp, "claude", "projects", "moved", CLAUDE_ID + ".jsonl")
        write_jsonl(new, claude_rows() + [dict(type="custom-title", customTitle="Moved session")])
        self.assertEqual(self.read_session(CLAUDE_ID)["title"], "Moved session")
        rows = json.loads(self.run_cli("list", "--json")[1])
        self.assertEqual([row["id"] for row in rows], [CLAUDE_ID])

    def test_unknown_id(self):
        code, _, err = self.run_cli("read", "99999999-2222-4333-8444-555555555555")
        self.assertEqual(code, 1)
        self.assertIn("no Claude, Codex, OMP or AGY session has id", err)

    def test_id_inside_pasted_text_and_title(self):
        self.claude()
        self.assertEqual(self.read_session(f"see {CLAUDE_ID} please")["id"], CLAUDE_ID)
        self.assertEqual(self.read_session("Parser fix")["id"], CLAUDE_ID)


class ControlTests(Base):
    def claude_cli(self, body):
        path = os.environ["C3TL_CLAUDE"]
        with open(path, "w") as f:
            f.write(f"#!{sys.executable}\nimport json, os, subprocess, sys\n{body}\n")
        os.chmod(path, 0o700)

    def saved_omp(self, case="idle", gate=0):
        cwd = os.path.realpath(os.path.join(self.tmp, "saved project"))
        os.makedirs(cwd, exist_ok=True)
        root = "profile" if case == "managed" else "omp"
        path = os.path.join(self.tmp, root, "sessions", "-saved-project", f"saved_{OMP_ID}.jsonl")
        other = OMP_ID[:-1] + "9"
        rows = omp_rows()
        rows[1].update(version=3, cwd=cwd, id=other if case == "wrong-header" else OMP_ID)
        if case == "missing-cwd":
            rows[1]["cwd"] = os.path.join(cwd, "deleted")
        rows[2]["model"] = "saved/omp-model"
        rows[3] = dict(type="thinking_level_change", id="x0", parentId="m0", timestamp=iso(0), thinkingLevel="high")
        write_jsonl(path, rows)
        self.omp_log = os.path.join(self.tmp, "native.jsonl")
        write_jsonl(self.omp_log, [])
        if "THREAD_OMP_BIN" not in self.env:
            self.env["THREAD_OMP_BIN"] = os.environ.get("THREAD_OMP_BIN")
            bindir = os.path.join(self.tmp, "bin")
            os.mkdir(bindir)
            os.environ["PATH"] = bindir + os.pathsep + os.environ["PATH"]
            os.environ["THREAD_OMP_BIN"] = os.path.join(bindir, "omp")
        exe = os.environ["THREAD_OMP_BIN"]
        with open(exe, "w") as f:
            f.write(f'''#!{sys.executable}
import json, os, socket, sys
sid, other, path = {OMP_ID!r}, {other!r}, {path!r}
case, gate, log = {case!r}, {gate}, {self.omp_log!r}
fresh = os.path.join(os.path.dirname(path), "fresh_" + other + ".jsonl")
state = dict(sessionId=other, sessionFile=fresh, isSettled=True,
             model=dict(provider="default", id="fresh-model"), thinkingLevel="off")

def record(*event):
    with open(log, "a") as dest:
        print(json.dumps(event), file=dest)

def emit(**data):
    print(json.dumps(data), flush=True)

def lease(ids):
    result = dict(held=[], unknown=[])
    if case == "malformed":
        return dict(held=[])
    if sid in ids:
        if case in ("held", "unknown"):
            result[case].append(sid)
        elif state["sessionFile"] != fresh:
            # Even if another writer forced us onto a sibling, the requested ID is held.
            result["held"].append(sid)
    return result

def restore():
    with open(path) as src:
        _, header, model, effort = [json.loads(next(src)) for _ in range(4)]
    provider, name = model["model"].split("/")
    state.update(sessionId=header["id"], sessionFile=path, model=dict(provider=provider, id=name),
                 thinkingLevel=effort["thinkingLevel"], isSettled=case != "busy")
    if case == "fork":
        state["sessionId"] = other
    if case == "redirect":
        state["sessionFile"] = os.path.join(os.path.dirname(path), "copy_" + sid + ".jsonl")

if sys.argv[1:3] == ["session", "lease"]:
    emit(**lease(sys.argv[3:]))
    sys.exit()
if case.startswith("review") or case in ("managed", "started") and not os.path.getsize(log):
    restore()
emit(type="ready")
for line in sys.stdin:
    req = json.loads(line)
    cmd = req["type"]
    response = dict(type="response", command=cmd, id=req["id"], success=True)
    if cmd == "get_session_lease":
        response["data"] = lease(req["sessionIds"])
    elif cmd == "switch_session":
        first = not os.path.getsize(log)
        record("open", req.get("sessionPath"))
        if gate and first:
            with socket.create_connection(("127.0.0.1", gate), 5) as ready:
                ready.recv(1)
        if os.path.realpath(req.get("sessionPath", "")) != os.path.realpath(path):
            response.update(success=False, error="not the indexed transcript")
        else:
            restore()
            if "modelId" in req:
                state["model"] = dict(provider=req["provider"], id=req["modelId"])
            response["data"] = dict(cancelled=case == "cancelled")
    elif cmd == "get_state":
        if gate and case == "started" and os.path.getsize(log):
            with socket.create_connection(("127.0.0.1", gate), 5) as ready:
                ready.recv(1)
        response["data"] = state
    elif cmd == "get_available_commands":
        description = "Overridden" if case == "review-shadowed" else "Launch interactive code review"
        response["data"] = dict(commands=[dict(name="review", source="custom", description=description)])
    elif cmd == "prompt" and case.startswith("review"):
        assert "--no-ui" not in sys.argv
        def dialog(title, options=None, approval=False):
            emit(type="extension_ui_request", id="choice", method="select" if options else "editor",
                 title=title, options=options, approval=approval)
            reply = json.loads(next(sys.stdin))
            assert reply["type"] == "extension_ui_response" and reply["id"] == "choice"
            return None if reply.get("cancelled") else reply["value"]
        modes = ["3. Review a specific commit", "1. Review against a base branch (PR Style)",
                 "5. Custom review instructions", "2. Review uncommitted changes"]
        assert dialog("Review Mode", modes, approval=True) is None
        if case == "review-changed":
            assert dialog("Review Mode", ["Unknown mode"]) is None
            emit(**response)
            continue
        mode = dialog("Review Mode", modes)
        if req["message"] != "/review":
            assert mode is None
        else:
            assert case != "review-shadowed" and mode in modes
            detail = None
            if mode.startswith("1."):
                detail = dialog("Select base branch to compare against", ["main"])
            elif mode.startswith("3."):
                detail = dialog("Select commit to review", ["1234567 other"])
            elif mode.startswith("5."):
                detail = dialog("Enter custom review instructions")
            if case == "review-error":
                emit(type="extension_error", extensionPath="custom-command:review", error="diff failed")
                emit(**response)
                continue
            if case == "review-empty" or not (mode.startswith("2.") or detail):
                if case == "review-empty":
                    emit(type="extension_ui_request", id="info", method="notify",
                         notifyType="warning", message="No uncommitted changes found")
                emit(**response)
                emit(type="prompt_result", id=req["id"], agentInvoked=False, status="completed", sessionSettled=True)
                continue
            record("review", req["message"], mode, detail)
        if case != "review-wake":
            emit(**response)
            emit(type="agent_start")
            text = "Findings" if mode else "Follow-up"
            emit(type="message_end", message=dict(role="assistant", content=[dict(type="text", text=text)]))
            emit(type="agent_end")
            emit(type="session_settled")
            continue
    elif cmd == "set_model":
        state["model"] = dict(provider=req["provider"], id=req["modelId"])
    elif cmd == "set_thinking_level":
        state["thinkingLevel"] = req["level"]
    elif cmd in ("prompt", "steer", "follow_up", "abort_and_prompt", "resume"):
        record(cmd, req.get("message"), state["sessionId"], os.getcwd(), state["model"], state["thinkingLevel"])
        if case not in ("idle", "managed", "started", "moved-on-write", "review-wake"):
            # Record an unsafe submission, but never leave a detached worker on the wrong ID.
            response.update(success=False, error="unexpected submission")
            emit(**response)
            continue
        if case == "managed" and cmd == "prompt":
            with open(sys.argv[sys.argv.index("--config") + 1]) as src:
                config = json.load(src)
            record("options", *(sys.argv[sys.argv.index(k) + 1] if k in sys.argv else None
                                for k in ("--profile", "--tools", "--approval-mode")),
                   config.get("providers", dict()).get("cacheWarming"))
        if case == "moved-on-write":
            state.update(sessionId=other, sessionFile=path + ".fork")
        state["isSettled"] = False
    emit(**response)
    if cmd == "prompt":
        emit(type="agent_start")
        emit(type="agent_end", yielded=True)
        emit(type="prompt_result", id=req["id"], agentInvoked=True, status="completed", sessionSettled=False)
    elif cmd == "abort_and_restore_queue":
        emit(type="session_settled")
    elif cmd == "steer":
        emit(type="agent_start")
        emit(type="message_end", message=dict(role="assistant", content=[dict(type="text", text="Finished after wake")]))
        emit(type="agent_end", yielded=True)
        state["isSettled"] = True
        emit(type="session_settled")
if case.startswith("review"):
    emit(type="extension_ui_request", id="widget", method="setWidget")
''')
        os.chmod(exe, 0o700)
        return cwd

    def omp_events(self):
        with open(self.omp_log) as f:
            return [json.loads(line) for line in f]

    def omp_control(self, *args):
        code, out, err = self.run_cli(*args, "--agent", "omp")
        self.assertEqual(code, 0, out + err)
        return json.loads(out)

    def test_omp_extension_status(self):
        code, out, err = self.run_cli("omp", "status")
        self.assertEqual((code, err), (0, ""))
        info = json.loads(out)
        self.assertEqual(info["extensionStatus"], "missing")
        path = os.path.join(self.tmp, "omp", "extensions", "thread.js")
        self.assertEqual(info["path"], path)
        os.makedirs(os.path.dirname(path))
        with open(path, "w") as f:
            f.write("// Installed by thread omp install\n")
        code, out, err = self.run_cli("omp", "status")
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(json.loads(out)["extensionStatus"], "stale")

    def test_omp_uninstall_legacy_extension(self):
        path = os.path.join(self.tmp, "omp", "extensions", "thread.js")
        code, out, err = self.run_cli("omp", "uninstall")
        self.assertEqual((code, err), (0, ""))
        self.assertFalse(json.loads(out)["removed"])
        self.assertFalse(os.path.exists(os.path.dirname(path)))
        os.makedirs(os.path.dirname(path))
        with open(path, "w") as f:
            f.write("// Installed by thread omp install\n// legacy copy\n")
        self.assertNotEqual(self.run_cli("omp", "uninstall", "extra")[0], 0)
        code, out, err = self.run_cli("omp", "uninstall", "--profile", "default")
        self.assertEqual((code, err), (0, ""))
        info = json.loads(out)
        self.assertEqual(info["path"], path)
        self.assertTrue(info["removed"])
        self.assertIn("Restart", info["note"])
        self.assertFalse(os.path.exists(path))

    def test_omp_review_targets_and_followup(self):
        cwd = self.saved_omp("review")
        subprocess.run(["git", "init", "-q", cwd], check=True)
        git = ["git", "-C", cwd, "-c", "user.name=Test", "-c", "user.email=test@example.org"]
        subprocess.run([*git, "commit", "-qm", "initial", "--allow-empty"], check=True)
        sha = subprocess.check_output([*git, "rev-parse", "HEAD"], text=True).strip()
        custom = "#42 is context only\nCheck parsing"
        for args, target, mode, detail in [
            ([], {"type": "uncommittedChanges"}, "2. Review uncommitted changes", None),
            (["--base", "main"], {"type": "baseBranch", "branch": "main"},
             "1. Review against a base branch (PR Style)", "main"),
            (["--commit", "HEAD"], {"type": "commit", "sha": sha}, "3. Review a specific commit", sha),
            (["--instructions", custom], {"type": "custom", "instructions": custom},
             "5. Custom review instructions", custom),
        ]:
            with self.subTest(args=args):
                write_jsonl(self.omp_log, [])
                try:
                    out = self.omp_control("review", "--cwd", cwd, "--wait", "2", *args)
                    self.assertEqual((out["target"], out["review"], out["finished"]), (target, "Findings", True))
                    self.assertEqual(self.omp_events(), [["review", "/review", mode, detail]])
                    self.assertEqual(self.omp_control("result", OMP_ID)["review"], "Findings")
                    self.omp_control("queue", OMP_ID, "next")
                    followup = self.omp_control("wait", OMP_ID, "--seconds", "2")
                    self.assertEqual(followup["text"], "Follow-up")
                    self.assertNotIn("review", followup)
                    self.assertNotIn("target", followup)
                finally:
                    self.omp_control("release", OMP_ID)

    def test_omp_review_timeout_and_wake(self):
        cwd = self.saved_omp("review-wake")
        try:
            out = self.omp_control("review", "--cwd", cwd, "--wait", "0.02")
            self.assertFalse(out["finished"])
            self.assertNotIn("review", out)
            self.assertEqual(out["next"], "thread wait " + OMP_ID)
            self.omp_control("steer", OMP_ID, "finish")
            done = self.omp_control("wait", OMP_ID, "--seconds", "2")
            self.assertEqual((done["turnId"], done["review"]), (out["turnId"], "Finished after wake"))
        finally:
            self.omp_control("release", OMP_ID)

    def test_omp_review_rejects_unavailable_targets(self):
        for case, args, reason in [
            ("review-shadowed", [], "native /review"),
            ("review-empty", [], "No uncommitted changes"),
            ("review-error", [], "diff failed"),
            ("review-changed", [], "did not offer"),
            ("review", ["--base", "absent"], "base branch"),
            ("review", ["--instructions", " "], "empty"),
            ("review", ["--level", "high"], "--level"),
        ]:
            with self.subTest(case=case, args=args):
                cwd = self.saved_omp(case)
                code, out, _ = self.run_cli("review", "--agent", "omp", "--cwd", cwd, "--wait", "1", *args)
                self.assertEqual(code, 1, out)
                self.assertIn(reason, json.loads(out)["error"])
                self.assertEqual(self.omp_events(), [])
        dry = self.omp_control("review", "--dry-run", "--base", "main")
        self.assertEqual((dry["command"], dry["base"]), ("review", "main"))

    def test_omp_queue_resumes_idle_prefix_and_waits_for_settlement(self):
        cwd = self.saved_omp()
        try:
            queued = self.omp_control("queue", OMP_ID[:8], "continue here")
            self.assertEqual((queued["threadId"], queued["cwd"], queued["queued"]), (OMP_ID, cwd, True))
            self.assertEqual((queued["model"], queued["effort"]), ("saved/omp-model", "high"))
            self.assertEqual(queued["next"], "thread wait " + OMP_ID)
            self.assertEqual([e for e in self.omp_events() if e[0] == "prompt"],
                             [["prompt", "continue here", OMP_ID, cwd, dict(provider="saved", id="omp-model"), "high"]])
            # The first yield has an outstanding wake. The detached worker must still accept steering.
            pending = self.omp_control("wait", OMP_ID, "--seconds", "0.02")
            self.assertFalse(pending["finished"])
            code, out, _ = self.run_cli("release", OMP_ID, "--agent", "omp")
            self.assertNotEqual(code, 0, out)
            self.assertRegex(json.loads(out)["error"], "wait.*stop")
            self.assertTrue(self.omp_control("steer", OMP_ID, "finish")["steered"])
            done = self.omp_control("wait", OMP_ID, "--seconds", "2")
            self.assertTrue(done["finished"])
            self.assertEqual((done["turnId"], done["turnStatus"], done["text"]),
                             (queued["turnId"], "completed", "Finished after wake"))
        finally:
            released = self.omp_control("release", OMP_ID)
        self.assertTrue(released["released"])
        self.assertEqual(released["resume"], "omp --resume " + OMP_ID)
        self.assertEqual(self.omp_control("status", OMP_ID)["threadStatus"], "disconnected")
        self.assertIn("Build script tidied.", json.dumps(self.read_session(OMP_ID)))

    def test_omp_release_excludes_queue_during_settlement_check(self):
        with socket.socket() as gate, ThreadPoolExecutor(1) as pool:
            gate.bind(("127.0.0.1", 0))
            gate.settimeout(5)
            gate.listen()
            cwd = self.saved_omp("started", gate.getsockname()[1])
            try:
                self.omp_control("start", "original", "--cwd", cwd)
                self.omp_control("steer", OMP_ID, "finish")
                self.omp_control("wait", OMP_ID, "--seconds", "2")
                release = pool.submit(self.omp_control, "release", OMP_ID)
                # Keep native get_state pending while a second CLI tries to submit.
                with gate.accept()[0]:
                    code, out, _ = self.run_cli("queue", OMP_ID, "racing", "--max-wait-previous", "0.05")
                self.assertNotEqual(code, 0, out)
                self.assertIn("nothing was queued", json.loads(out)["error"])
                self.assertTrue(release.result()["released"])
                self.assertEqual([e[1] for e in self.omp_events() if e[0] == "prompt"], ["original"])
            finally:
                self.run_cli("stop", OMP_ID, "--kill-processes", "--agent", "omp")

    def test_omp_queue_restores_released_launch_restrictions(self):
        cwd = self.saved_omp("managed")
        try:
            self.omp_control("start", "original", "--cwd", cwd, "--profile", "work", "--tools", "read",
                             "--approval-mode", "always-ask", "--compact-at", "150k", "--tier", "default",
                             "-c", "providers.cacheWarming=off")
            self.omp_control("steer", OMP_ID, "finish")
            self.omp_control("wait", OMP_ID, "--seconds", "2")
            released = self.omp_control("release", OMP_ID)
            self.assertEqual(shlex.split(released["resume"]), ["omp", "--profile", "work", "--resume", OMP_ID])
            self.omp_control("queue", OMP_ID, "continue")
            launch = self.omp_control("status", OMP_ID)["launch"]
            self.assertEqual((launch["requestedCompactAt"], launch["requestedTier"]), (150000, "default"))
            self.assertEqual([e for e in self.omp_events() if e[0] == "options"],
                             [["options", "work", "read", "always-ask", "off"]] * 2)
        finally:
            stopped = self.omp_control("stop", OMP_ID, "--kill-processes")
        self.assertTrue(stopped["interrupted"])
        self.assertEqual(stopped["resume"], released["resume"])

    def test_omp_queue_refuses_to_drop_or_persist_sensitive_launch_options(self):
        secret = "private-launch-value"
        for flag, value in (("--env", "TOKEN=" + secret), ("-c", "custom.key=" + secret),
                            ("--append-system-prompt", secret)):
            with self.subTest(flag=flag):
                os.environ["XDG_STATE_HOME"] = os.path.join(self.tmp, "state", flag)
                cwd = self.saved_omp("started")
                try:
                    self.omp_control("start", "original", "--cwd", cwd, flag, value)
                    self.omp_control("stop", OMP_ID, "--kill-processes")
                    code, out, err = self.run_cli("queue", OMP_ID, "do not send")
                    self.assertNotEqual(code, 0, out + err)
                    self.assertTrue(json.loads(out)["error"])
                    self.assertNotIn(secret, out + err)
                    self.assertEqual([e[:2] for e in self.omp_events()], [["prompt", "original"]])
                    for root, _, names in os.walk(os.environ["XDG_STATE_HOME"]):
                        for name in names:
                            with open(os.path.join(root, name), "rb") as f:
                                self.assertNotIn(secret.encode(), f.read())
                finally:
                    self.run_cli("stop", OMP_ID, "--kill-processes", "--agent", "omp")

    def test_omp_queue_rejects_unsafe_resume_without_submitting(self):
        before_open = ("held", "unknown", "malformed", "wrong-header", "missing-cwd")
        for case in (*before_open, "cancelled", "fork", "redirect", "busy"):
            with self.subTest(case=case):
                self.saved_omp(case)
                code, out, err = self.run_cli("queue", OMP_ID, "do not send")
                if code == 0:
                    self.run_cli("stop", OMP_ID, "--kill-processes", "--agent", "omp")
                self.assertNotEqual(code, 0, out + err)
                self.assertTrue(json.loads(out)["error"])
                events = self.omp_events()
                self.assertEqual([e for e in events if e[0] != "open"], [])
                self.assertEqual(bool(events), case not in before_open, events)

    def test_omp_queue_detects_move_on_first_write_without_resubmitting(self):
        self.saved_omp("moved-on-write")
        try:
            code, out, err = self.run_cli("queue", OMP_ID, "only once")
            self.assertNotEqual(code, 0, out + err)
            self.assertRegex(json.loads(out)["error"], r"unknown|unconfirmed|may have|retry")
            self.assertEqual([e[:3] for e in self.omp_events() if e[0] != "open"], [["prompt", "only once", OMP_ID]])
        finally:
            self.run_cli("stop", OMP_ID, "--kill-processes", "--agent", "omp")

    def test_concurrent_omp_queue_cannot_launch_a_second_owner(self):
        with socket.socket() as gate, ThreadPoolExecutor(1) as pool:
            gate.bind(("127.0.0.1", 0))
            gate.settimeout(5)
            gate.listen()
            cwd = self.saved_omp(gate=gate.getsockname()[1])
            first = pool.submit(self.omp_control, "queue", OMP_ID[:8], "first", "--model", "chosen/new", "--effort", "low")
            try:
                # Race the full ID against the prefix before there is a worker socket to discover.
                with gate.accept()[0]:
                    code, out, err = self.run_cli("queue", OMP_ID, "second", "--max-wait-previous", "0")
                queued = first.result()
                self.assertNotEqual(code, 0, out + err)
                self.assertIn("nothing was queued", json.loads(out)["error"])
                self.assertEqual((queued["model"], queued["effort"]), ("chosen/new", "low"))
                events = self.omp_events()
                self.assertEqual(sum(e[0] == "open" for e in events), 1)
                self.assertEqual([e for e in events if e[0] != "open"],
                                 [["prompt", "first", OMP_ID, cwd, dict(provider="chosen", id="new"), "low"]])
            finally:
                self.run_cli("stop", OMP_ID, "--kill-processes", "--agent", "omp")

    def test_omp_profile_and_launcher_disconnect(self):
        path = os.path.join(self.tmp, "profile", "sessions", "-work-omp", f"session_{OMP_ID}.jsonl")
        write_jsonl(path, omp_rows())
        exe = os.path.join(self.tmp, "omp-rpc")
        with open(exe, "w") as f:
            f.write(f'''#!{sys.executable}
import json, os, socket, sys
print(json.dumps(dict(type="ready")), flush=True)
for line in sys.stdin:
    req = json.loads(line)
    state = dict(isSettled=True, sessionId="{OMP_ID}", sessionFile={path!r}, agentInvoked=False)
    if req["type"] == "prompt":
        with socket.create_connection(("127.0.0.1", int(os.environ["TEST_PORT"])), 2) as ready:
            ready.recv(1)
    print(json.dumps(dict(type="response", success=True, id=req["id"], data=state)), flush=True)
''')
        os.chmod(exe, 0o700)
        with socket.socket() as ready:
            ready.bind(("127.0.0.1", 0))
            ready.settimeout(5)
            ready.listen()
            env = dict(os.environ, THREAD_OMP_BIN=exe, TEST_PORT=str(ready.getsockname()[1]))
            for disconnect in (False, True):
                client, child = socket.socketpair()
                with self.subTest(disconnect=disconnect), client, child, subprocess.Popen(
                        [binary, "_omp"], stdin=child, env=env) as proc:
                    try:
                        child.close()
                        client.settimeout(5)
                        req = dict(command="start", message="go")
                        if disconnect:
                            req["profile"] = "work's $(echo unsafe)"
                        else:
                            req["env"] = {"PI_CODING_AGENT_DIR": os.path.join(self.tmp, "profile")}
                        client.sendall(json.dumps(req).encode() + b"\n")
                        with ready.accept()[0] as prompt:
                            # Native code has received the work but has not replied.
                            if disconnect:
                                client.close()
                            prompt.sendall(b"1")
                        if not disconnect:
                            self.assertEqual(json.loads(client.recv(8192))["result"]["threadId"], OMP_ID)
                        code, out, _ = self.run_cli("status", OMP_ID, "--agent", "omp")
                        self.assertEqual(code, 0, out)
                        released = self.omp_control("release", OMP_ID)
                        if disconnect:
                            self.assertEqual(shlex.split(released["resume"]),
                                             ["omp", "--profile", req["profile"], "--resume", OMP_ID])
                        self.assertEqual(proc.wait(timeout=5), 0)
                        self.assertIn("Build script tidied.", json.dumps(self.read_session(OMP_ID)))
                    finally:
                        if proc.poll() is None:
                            proc.terminate()

    def test_live_prefix_collides_with_history(self):
        self.claude()
        self.claude_cli(f'print(json.dumps([{{"sessionId": "{CLAUDE_ID2}"}}]))')
        code, out, _ = self.run_cli("status", CLAUDE_ID[:8], "--agent", "claude")
        self.assertNotEqual(code, 0, out)
        self.assertIn("matches 2", json.loads(out)["error"])
        self.claude_cli(f'print(json.dumps([{{"sessionId": "{CLAUDE_ID}", "status": "idle"}}]))')
        code, out, _ = self.run_cli("status", CLAUDE_ID[:8], "--agent", "claude")
        self.assertEqual(code, 0, out)
        self.assertEqual(json.loads(out)["threadId"], CLAUDE_ID)

    def test_release_codex_without_daemon(self):
        self.codex()
        for ref in (CODEX_ID, CODEX_ID[:8]):
            with self.subTest(ref=ref):
                code, out, _ = self.run_cli("release", ref)
                self.assertNotEqual(code, 0, out)
                result = json.loads(out)
                self.assertEqual(result["threadId"], CODEX_ID)
                self.assertIn("nothing to release", result["error"])

    def test_claude_stop_then_release_between_processes(self):
        self.claude()
        state = Path(self.tmp, "job")
        self.claude_cli(f'''
from pathlib import Path
job = Path({str(state)!r})
state = job.read_text()
if sys.argv[1] == "agents":
    print(json.dumps([dict(sessionId="{CLAUDE_ID}", id="11111111", kind="background", state=state)]))
elif sys.argv[1:] == ["stop", "11111111"] and state in ("working", "blocked"):
    if job.with_suffix(".refuse").exists():
        sys.exit("stop refused")
    job.write_text("stopped")
elif sys.argv[1:] != ["rm", "11111111"] or state != "stopped":
    sys.exit("unexpected command")
''')
        for initial in ("working", "blocked"):
            with self.subTest(initial=initial):
                state.write_text(initial)
                code, out, _ = self.run_cli("release", CLAUDE_ID)
                self.assertNotEqual(code, 0, out)
                self.assertIn("stop", json.loads(out)["error"])
                state.with_suffix(".refuse").touch()
                code, out, _ = self.run_cli("stop", CLAUDE_ID)
                self.assertNotEqual(code, 0, out)
                self.assertIn("stop refused", json.loads(out)["error"])
                state.with_suffix(".refuse").unlink()
                for expected in (True, False):
                    code, out, _ = self.run_cli("stop", CLAUDE_ID)
                    self.assertEqual(code, 0, out)
                    self.assertIs(json.loads(out)["stopped"], expected)
                code, out, _ = self.run_cli("release", CLAUDE_ID)
                self.assertEqual(code, 0, out)
                self.assertTrue(json.loads(out)["released"])

    def test_claude_release_only_removes_settled_background_sessions(self):
        self.claude()
        log = os.path.join(self.tmp, "removed")
        job = Path(os.environ["CLAUDE_CONFIG_DIR"], "jobs", "11111111", "state.json")
        job.parent.mkdir(parents=True)
        for fields, tasks in [({"kind": "interactive"}, 0), ({"status": "busy"}, 0),
                              ({"state": "blocked"}, 0), ({"state": "working"}, 0), ({"status": "idle"}, 1)]:
            with self.subTest(fields=fields, tasks=tasks):
                row = dict(sessionId=CLAUDE_ID, id="11111111", kind="background", pid=1)
                row.update(fields)
                job.write_text(json.dumps({"inFlight": {"tasks": tasks}}))
                self.claude_cli(f'''
if sys.argv[1] == "agents":
    print(json.dumps([{row!r}]))
else:
    open({log!r}, "w").close()
''')
                code, out, _ = self.run_cli("release", CLAUDE_ID)
                self.assertNotEqual(code, 0, out)
                self.assertFalse(os.path.exists(log))
                if row["kind"] == "background":
                    self.assertRegex(json.loads(out)["error"], "wait.*stop")

        self.claude_cli(f'''
if sys.argv[1] == "agents":
    print(json.dumps([dict(sessionId="{CLAUDE_ID}", id="11111111", kind="background", state="done")]))
elif sys.argv[1:] == ["rm", "11111111"]:
    if not os.path.exists({log!r}):
        open({log!r}, "w").close()
        sys.exit("refusing to discard unpushed commits")
else:
    sys.exit("unexpected arguments")
''')
        code, out, _ = self.run_cli("release", CLAUDE_ID)
        self.assertNotEqual(code, 0, out)
        self.assertIn("refusing to discard unpushed commits", json.loads(out)["error"])
        code, out, _ = self.run_cli("release", CLAUDE_ID)
        self.assertEqual(code, 0, out)
        released = json.loads(out)
        self.assertTrue(released["released"])
        self.assertEqual(released["resume"], "claude --resume " + CLAUDE_ID)
        self.assertIn("worktree", released["note"])

    def test_concurrent_claude_queue_cannot_interrupt_handoff(self):
        path = self.claude([])
        self.claude_cli(f'''
if sys.argv[1] == "agents":
    print(json.dumps([{{"sessionId": "{CLAUDE_ID}", "id": "11111111", "kind": "background", "cwd": os.getcwd()}}]))
elif sys.argv[1] == "--bg":
    message = sys.argv[-1]
    if message == "first":
        # A second CLI races the first exactly while it is submitting.
        result = subprocess.run([{binary!r}, "queue", "{CLAUDE_ID}", "second", "--max-wait-previous", "0"],
                                capture_output=True, text=True, timeout=3)
        with open("second.json", "w") as dest:
            dest.write(result.stdout)
        release = subprocess.run([{binary!r}, "release", "{CLAUDE_ID}"], capture_output=True, text=True, timeout=3)
        with open("release.json", "w") as dest:
            dest.write(release.stdout)
    with open({path!r}, "a") as dest:
        print(json.dumps({{"type":"user","promptId":message,"message":{{"content": message}}}}), file=dest)
    print("backgrounded · 11111111")
else:
    sys.exit(2)
''')
        result = subprocess.run([binary, "queue", CLAUDE_ID, "first"], cwd=self.tmp,
                                capture_output=True, text=True, timeout=8)
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(json.loads(result.stdout)["turnId"], "first")
        with open(os.path.join(self.tmp, "second.json")) as f:
            self.assertIn("nothing was queued", json.load(f)["error"])
        with open(os.path.join(self.tmp, "release.json")) as f:
            self.assertIn("busy", json.load(f)["error"])
        with open(path) as f:
            self.assertEqual([json.loads(line)["promptId"] for line in f], ["first"])

    def test_mismatched_harness_and_read_only_agent(self):
        self.omp()
        code, out, _ = self.run_cli("steer", OMP_ID, "stop", "--agent", "claude")
        self.assertNotEqual(code, 0)
        self.assertIn("belongs to omp", json.loads(out)["error"])
        code, out, _ = self.run_cli("status", OMP_ID[:8])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out)["threadStatus"], "disconnected")
        self.assertEqual(json.loads(out)["agent"], "omp")
        for cmd in (("start", "hello"), ("stop", AGY_ID)):
            code, out, _ = self.run_cli(*cmd, "--agent", "agy")
            self.assertNotEqual(code, 0)
            self.assertIn("read-only", json.loads(out)["error"])

    def test_role_precedence_and_harness_constraints(self):
        root = os.path.join(os.environ["XDG_CONFIG_HOME"], "thread")
        os.makedirs(root)
        with open(os.path.join(root, "roles.toml"), "w") as f:
            f.write('''default_role = "worker"
[roles.worker]
agent = "omp"
compact_at = 200000
effort = "high"
tools = ["read", "bash"]
[roles.worker.config]
"providers.cacheWarming" = "idle"
''')
        code, out, _ = self.run_cli("start", "--dry-run", "--compact-at", "150k",
                                    "-c", "providers.cacheWarming=off", "--env", "TOKEN=private")
        self.assertEqual(code, 0, out)
        launch = json.loads(out)
        self.assertEqual(launch["compactAt"], 150000)
        self.assertEqual(launch["tools"], ["read", "bash"])
        self.assertEqual(launch["effort"], "high")
        self.assertEqual(launch["config"]["providers.cacheWarming"], "off")
        self.assertNotIn("private", out)
        for args in (("--role", "worker", "--agent", "codex"),
                     ("--agent", "claude", "--compact-at", "50k"),
                     ("--agent", "omp", "--sandbox", "read-only"),
                     ("--compact-at", "0")):
            self.assertNotEqual(self.run_cli("start", "--dry-run", *args)[0], 0)
        code, out, _ = self.run_cli("start", "--agent", "claude", "--dry-run", "--compact-at", "1M")
        self.assertEqual(code, 0, out)
        self.assertNotIn("role", json.loads(out))
        self.assertEqual(json.loads(out)["compactAt"], 1000000)


class BudgetTests(Base):
    def long_thread(self, turns=40):
        rows, parent = [], None
        for n in range(turns):
            uid, aid, tid, rid = f"u{n}", f"a{n}", f"t{n}", f"r{n}"
            rows.append(dict(type="user", uuid=uid, parentUuid=parent, timestamp=iso(n * 10), cwd="/w",
                             message={"role": "user", "content": f"PROMPT{n:02d} " + "please do the thing " * 30}))
            rows.append(dict(type="assistant", uuid=f"x{n}", parentUuid=uid, timestamp=iso(n * 10 + 1),
                             message={"role": "assistant", "content": [{"type": "tool_use", "id": tid, "name": "Bash",
                                                                         "input": {"command": f"echo {n}"}}]}))
            rows.append(dict(type="user", uuid=rid, parentUuid=f"x{n}", timestamp=iso(n * 10 + 2),
                             message={"role": "user", "content": [{"type": "tool_result", "tool_use_id": tid, "content": "out"}]}))
            rows.append(dict(type="assistant", uuid=aid, parentUuid=rid, timestamp=iso(n * 10 + 3),
                             message={"role": "assistant", "content": [{"type": "text", "text": f"REPLY{n:02d} " + "detail " * 300}]}))
            parent = aid
        return rows

    def test_fits_budget_and_keeps_prompts(self):
        self.claude(self.long_thread())
        code, out, _ = self.run_cli("read", CLAUDE_ID)
        self.assertEqual(code, 0)
        self.assertLessEqual(len(out), 12000)
        for n in range(40):
            self.assertIn(f"PROMPT{n:02d}", out)
        self.assertIn("PROMPT39 " + "please do the thing " * 29, out)
        self.assertIn("REPLY39 " + "detail " * 299, out)
        self.assertIn("[trimmed to fit 12000 chars", out)
        self.assertIn("--since", out)

    def test_larger_and_unlimited_read_budgets(self):
        self.claude(self.long_thread(5))
        for args in (("--budget", "20000"), ("--budget", "0"), ("--tools", "--budget", "0"), ("--full",)):
            with self.subTest(args=args):
                code, out, err = self.run_cli("read", CLAUDE_ID, *args)
                self.assertEqual(code, 0, err)
                self.assertIn("REPLY00 " + "detail " * 299, out)
                if "--tools" in args or "--full" in args:
                    self.assertIn("$ echo 4", out)
                else:
                    self.assertIn("1 tool call: shell", out)
                    self.assertNotIn("$ echo 4", out)
                self.assertNotIn("[trimmed", out)

    def test_huge_newest_turn_is_thinned_in_the_middle(self):
        # One long autonomous turn: hundreds of short commentary + tool-call pairs (seen in real Codex threads).
        rows = [dict(type="user", uuid="u0", parentUuid=None, timestamp=iso(0), cwd="/w",
                     message={"role": "user", "content": "BIGPROMPT run the whole plan"})]
        parent = "u0"
        for n in range(600):
            rows.append(dict(type="assistant", uuid=f"c{n}", parentUuid=parent, timestamp=iso(1 + n),
                             message={"role": "assistant", "content": [
                                 {"type": "text", "text": f"STEP{n:03d} checking progress " + "x" * 120},
                                 {"type": "tool_use", "id": f"t{n}", "name": "Bash", "input": {"command": f"echo {n}"}}]}))
            rows.append(dict(type="user", uuid=f"r{n}", parentUuid=f"c{n}", timestamp=iso(1 + n),
                             message={"role": "user", "content": [{"type": "tool_result", "tool_use_id": f"t{n}", "content": "ok"}]}))
            parent = f"r{n}"
        rows.append(dict(type="assistant", uuid="fin", parentUuid=parent, timestamp=iso(700),
                         message={"role": "assistant", "content": [{"type": "text", "text": "FINALREPLY all done"}]}))
        self.claude(rows)
        code, out, _ = self.run_cli("read", CLAUDE_ID)
        self.assertEqual(code, 0)
        self.assertLessEqual(len(out), 12000)
        for want in ("BIGPROMPT", "FINALREPLY all done", "STEP000", "STEP599", "skipped; find them with grep"):
            self.assertIn(want, out)

    def test_tiny_budget_omits_old_turns_with_pointer(self):
        self.claude(self.long_thread())
        code, out, _ = self.run_cli("read", CLAUDE_ID, "--budget", "4000")
        self.assertIn("omitted to fit; read them with --turns", out)

    def test_turn_selection_and_since(self):
        self.claude(self.long_thread(5))
        code, out, _ = self.run_cli("read", CLAUDE_ID, "--turns", "2-3")
        self.assertIn("PROMPT01", out)
        self.assertIn("PROMPT02", out)
        self.assertNotIn("PROMPT03", out)
        code, out, _ = self.run_cli("read", CLAUDE_ID, "--turns", "-1")
        self.assertIn("PROMPT04", out)
        self.assertNotIn("PROMPT03", out)
        code, out, _ = self.run_cli("read", CLAUDE_ID, "--since", iso(32))
        self.assertIn("REPLY03", out)
        self.assertNotIn("PROMPT03", out)
        self.assertIn("(continued)", out)
        code, out, _ = self.run_cli("read", CLAUDE_ID, "--after-turn", "5")
        self.assertIn("(no turns match)", out)

    def test_tool_detail_flags(self):
        self.claude()
        for flag in ("--tools", "--outputs", "--full"):
            with self.subTest(flag=flag):
                code, out, err = self.run_cli("read", CLAUDE_ID, "--turns", "1", flag)
                self.assertEqual(code, 0, err)
                self.assertIn("edit /work/proj/src/parse.py", out)
                self.assertIn("✗ $ make test (exit 1)", out)
                self.assertNotIn("1 tool call: edit", out)
                self.assertEqual("SECRET_TOKEN" in out, flag != "--tools")
                self.assertEqual("+x = 2" in out, flag != "--tools")

    def test_explicit_tools_keep_newest_calls_and_their_results(self):
        rows = self.long_thread(1)
        rows[1]["message"]["content"] = [
            dict(type="tool_use", id=f"t{n}", name="Bash",
                 input={"command": f"inspect-{n:03d} " + "x" * 100}) for n in range(150)]
        rows[2]["message"]["content"] = [
            dict(type="tool_result", tool_use_id=f"t{n}", content=f"result-{n:03d}") for n in range(150)]
        self.claude(rows)
        for flag in ("--tools", "--outputs"):
            with self.subTest(flag=flag):
                args = ("read", CLAUDE_ID, "--turns", "1", flag)
                code, out, err = self.run_cli(*args)
                self.assertEqual(code, 0, err)
                self.assertLessEqual(len(out), 12000)
                shown = out.count("$ inspect-")
                self.assertGreater(shown, 1)
                self.assertLess(shown, 150)
                self.assertIn(f"{150 - shown} earlier tool calls omitted", out)
                self.assertIn(f"{flag} --budget 0", out)
                self.assertNotIn("tool calls: shell", out)
                self.assertIn("REPLY00", out)
                lines = out.splitlines()
                calls = [line.split("$ inspect-")[1][:3] for line in lines if "$ inspect-" in line]
                results = [line.split("result-")[1] for line in lines if "result-" in line]
                self.assertEqual(calls, [f"{n:03d}" for n in range(150 - shown, 150)])
                self.assertEqual(results, calls if flag == "--outputs" else [])
                self.assertEqual(self.run_cli(*args, "--budget", "0")[1].count("$ inspect-"), 150)

    def test_parse_turns(self):
        self.claude(self.long_thread(10))
        for spec, want in [("1,3-4,-2", [1, 3, 4, 9, 10]), ("8-", [8, 9, 10])]:
            turns = json.loads(self.run_cli("read", CLAUDE_ID, "--turns", spec, "--json")[1])["turns"]
            self.assertEqual([t["index"] for t in turns], want)
        self.assertNotEqual(self.run_cli("read", CLAUDE_ID, "--turns", "x")[0], 0)


class ListFindTests(Base):
    def test_list_and_filters(self):
        self.claude()
        self.codex()
        self.omp()
        code, out, _ = self.run_cli("list")
        lines = out.strip().splitlines()
        self.assertEqual(len(lines), 3)
        self.assertTrue(lines[0].startswith(OMP_ID))  # newest first
        code, out, _ = self.run_cli("list", "--agent", "codex")
        self.assertIn(CODEX_ID, out)
        self.assertNotIn(OMP_ID, out)
        code, out, _ = self.run_cli("list", "--cwd", "/work/omp")
        self.assertEqual(out.strip().splitlines()[0].split()[0], OMP_ID)
        code, out, _ = self.run_cli("list", "--json")
        self.assertEqual({r["agent"] for r in json.loads(out)}, {"claude", "codex", "omp"})

    def test_linked_codex_store(self):
        self.codex()
        root = os.environ["CODEX_HOME"]
        store = os.path.join(root, "sessions")
        moved = os.path.join(self.tmp, "relocated")
        os.rename(store, moved)
        os.symlink(moved, store)
        self.assertIn("All fixed.", json.dumps(self.read_session(CODEX_ID)))
        year = os.path.join(moved, "2026")
        archive = os.path.join(self.tmp, "archive")
        os.rename(year, archive)
        os.symlink(archive, year)
        os.symlink(moved, os.path.join(archive, "cycle"))
        os.symlink("missing", os.path.join(moved, "dangling"))
        self.assertIn("All fixed.", json.dumps(self.read_session(CODEX_ID)))

    def test_native_omp_store(self):
        self.omp()
        os.environ["PI_CODING_AGENT_DIR"] = os.environ.pop("THREAD_OMP_DIR")
        self.assertIn("Build script tidied.", json.dumps(self.read_session(OMP_ID)))
        os.environ["THREAD_OMP_DIR"] = os.path.join(self.tmp, "other")
        self.assertNotEqual(self.run_cli("read", OMP_ID)[0], 0)

    def test_historical_subagent(self):
        self.codex()
        with sqlite3.connect(os.path.join(os.environ["CODEX_HOME"], "state_5.sqlite")) as db:
            db.execute("CREATE TABLE threads (id TEXT, thread_source TEXT)")
            db.execute("INSERT INTO threads VALUES (?, 'subagent')", (CODEX_ID,))
        self.assertEqual(json.loads(self.run_cli("list", "--json")[1]), [])
        rows = json.loads(self.run_cli("list", "--all", "--json")[1])
        self.assertEqual([(r["id"], r["sub"]) for r in rows], [(CODEX_ID, True)])

    def test_unlimited_text_budget(self):
        self.codex()
        for args, want in [(("grep", CODEX_ID, "fixed"), "All »fixed«."),
                           (("changes", CODEX_ID, "--diff"), "-a\n+b")]:
            with self.subTest(args=args):
                code, out, err = self.run_cli(*args, "--budget", "0")
                self.assertEqual((code, err), (0, ""))
                self.assertIn(want, out)
                self.assertNotIn(want, self.run_cli(*args, "--budget", "1")[1])

    def test_find_json_escape_variants(self):
        text = 'first\n<second> & "tail"'
        self.claude([dict(type="user", uuid="prompt", message=dict(role="user", content=text))])
        code, out, err = self.run_cli("find", text, "--json")
        self.assertEqual((code, err), (0, ""))
        self.assertEqual([r["id"] for r in json.loads(out)], [CLAUDE_ID])

    def test_find_index_matches_direct_search(self):
        self.claude()
        self.codex()
        self.omp()
        for phrase, scope, want in [
            ("abandoned follow-up", "user", []), ("edited follow-up", "user", [CODEX_ID]),
            ("implement the feature", "user", [CODEX_ID]), ("also update the docs", "user", [CLAUDE_ID]),
            ("old question", "user", []), ("tidy the build", "user", [OMP_ID]),
            ("SECRET_TOKEN", "user", []), ("SECRET_TOKEN", "outputs", [CLAUDE_ID]),
            ("SECRET_TOKEN", "all", [CLAUDE_ID]), ("swift test", "tools", [CODEX_ID]),
            ("build", "assistant", [OMP_ID]),
        ]:
            with self.subTest(phrase=phrase, scope=scope):
                args = ("find", phrase, "--in", scope, "--json")
                direct = self.run_cli(*args, "--no-cache")
                self.assertEqual(self.run_cli(*args), direct)
                self.assertEqual(self.run_cli(*args), direct)
                self.assertEqual((direct[0], direct[2]), (0, ""))
                self.assertEqual([r["id"] for r in json.loads(direct[1])], want)

    def test_find_index_codex_branch_and_ancestor(self):
        active = Path(self.codex())
        base, = [p for p in active.parent.glob("*.jsonl") if p != active]
        def matches(text):
            code, out, err = self.run_cli("find", text, "--json")
            self.assertEqual((code, err), (0, ""))
            return bool(json.loads(out))

        with sqlite3.connect(Path(self.tmp) / "codex" / "state_5.sqlite") as db:
            db.execute("CREATE TABLE threads(id TEXT PRIMARY KEY, rollout_path TEXT)")
            db.execute("INSERT INTO threads VALUES (?,?)", (CODEX_ID, str(active)))
            db.commit()
            self.assertFalse(matches("abandoned follow-up"))
            rows = codex_rows_seg1()
            rows[2]["payload"]["item"]["content"][0]["text"] = "modified ancestor"
            write_jsonl(base, rows)
            self.age(base, 7200)
            self.assertTrue(matches("modified ancestor"))
            self.assertFalse(matches("abandoned follow-up"))
            db.execute("UPDATE threads SET rollout_path=?", (str(base),))
            db.commit()
            self.assertTrue(matches("abandoned follow-up"))
            self.assertFalse(matches("edited follow-up"))

    def test_find_index_refresh(self):
        def search(*extra):
            code, out, err = self.run_cli("find", "海洋潮汐", "--json", *extra)
            self.assertEqual((code, err), (0, ""))
            return [r["id"] for r in json.loads(out)]

        rows = [dict(type="user", message=dict(content="海洋潮汐"))]
        first = self.claude(rows, age=120)
        second = self.claude(rows, sid=CLAUDE_ID2, age=3600)
        self.assertEqual(search("--no-cache"), [CLAUDE_ID, CLAUDE_ID2])
        self.assertFalse(list(Path(self.tmp).rglob("v*.sqlite")))
        self.assertEqual(search("--since", "10m"), [CLAUDE_ID])
        self.assertEqual(search("-n", "1"), [CLAUDE_ID])
        self.assertEqual(search(), [CLAUDE_ID, CLAUDE_ID2])
        cache, = Path(self.tmp).rglob("v*.sqlite")
        with sqlite3.connect(cache) as db:
            self.assertEqual(db.execute("select count(*) from sessions").fetchone()[0], 2)
        write_jsonl(first, [dict(type="user", message=dict(content="unrelated"))])
        self.assertEqual(search(), [CLAUDE_ID2])
        os.remove(second)
        self.assertEqual(search(), [])
        write_jsonl(first, rows)
        self.assertEqual(search(), [CLAUDE_ID])
        cache.write_bytes(b"invalid SQLite file")
        code, out, err = self.run_cli("find", "海洋潮汐", "--json")
        self.assertEqual(code, 0)
        self.assertIn("scanning directly", err)
        self.assertEqual([r["id"] for r in json.loads(out)], [CLAUDE_ID])

    def test_find(self):
        self.claude()
        self.codex()
        self.omp()
        code, out, _ = self.run_cli("find", "tidy the build", "--since", "3650d")
        self.assertIn(OMP_ID, out)
        self.assertNotIn(CLAUDE_ID, out)
        code, out, _ = self.run_cli("find", "SECRET_TOKEN", "--since", "3650d")
        self.assertIn("no thread", out)                        # outputs not searched by default
        code, out, _ = self.run_cli("find", "SECRET_TOKEN", "--since", "3650d", "--in", "all")
        self.assertIn(CLAUDE_ID, out)

    def test_meta_json(self):
        self.codex()
        code, out, _ = self.run_cli("meta", CODEX_ID, "--json")
        d = json.loads(out)
        self.assertEqual(d["agent"], "codex")
        self.assertEqual(len(d["turns"]), 2)
        self.assertEqual(d["files"][0]["path"], "/work/cx/Sources/Lexer.swift")


if __name__ == "__main__":
    unittest.main()
