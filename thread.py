#!/usr/bin/env python3
"""Read any Claude Code, Codex, OMP, or Antigravity CLI session by id.

`thread read <id>` prints a compact transcript that fits in an agent's context: a header (agent,
cwd, branch, model, status, files changed, related threads), every user message, the assistant's
text, and one line per tool call. Older material is shortened first when the thread is too long
for the character budget. `grep`, `changes`, `--turns` and `--outputs` reach whatever the compact
view leaves out. Reads the session files directly; needs no daemon. Standard library only.
"""

import argparse
import base64
import datetime as dt
import glob
import hashlib
import http.client
import io
import json
import os
import re
import socket
import sqlite3
import subprocess
import sys
import time
from collections import Counter, OrderedDict
from pathlib import Path
from urllib.parse import unquote

DEFAULT_BUDGET = 20000      # stays under Claude Code's ~30k-character tool-output spill limit
RUNNING_WINDOW = 15 * 60    # seconds of silence after which an unfinished turn is not "running"
UUID = r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
ID_IN_TEXT = re.compile(r"(?<![0-9a-f])" + UUID + r"(?![0-9a-f])")
CODEX_FILE = re.compile(r"^rollout-.*?(?P<a>" + UUID + r")(?:_(?P<b>" + UUID + r"))?\.jsonl(?:\.zst)?$")
OMP_FILE = re.compile(r"_(?P<a>" + UUID + r")\.jsonl$")
AGENTS = ("claude", "codex", "omp", "agy")


class ThreadError(Exception):
    pass


# ---------------------------------------------------------------- locations

def claude_home():
    return os.environ.get("CLAUDE_CONFIG_DIR") or os.path.expanduser("~/.claude")


def codex_home():
    return os.environ.get("CODEX_HOME") or os.path.expanduser("~/.codex")


def omp_home():
    return os.environ.get("THREAD_OMP_DIR") or os.path.expanduser("~/.omp/agent")


def _agy_home():
    return Path.home() / ".gemini" / "antigravity-cli"


def short_path(p):
    if not p:
        return p
    h = os.path.expanduser("~")
    return "~" + p[len(h):] if p == h or p.startswith(h + os.sep) else p


# ---------------------------------------------------------------- file reading

def open_text(path):
    if path.endswith(".zst"):
        try:
            import compression.zstd as zstd  # Python 3.14+
            return zstd.open(path, "rt", encoding="utf-8", errors="replace")
        except ImportError:
            try:
                out = subprocess.run(["zstd", "-dcq", path], capture_output=True, check=True).stdout
            except (OSError, subprocess.CalledProcessError) as e:
                raise ThreadError(f"cannot decompress {path}: needs Python 3.14+ or the zstd command ({e})")
            return io.StringIO(out.decode("utf-8", "replace"))
    return open(path, encoding="utf-8", errors="replace")


def read_rows(path, skip_prefixes=('{"type":"api-request',)):
    """Parse a JSONL file, skipping request blobs and a partially written last line."""
    rows = []
    with open_text(path) as f:
        for line in f:
            if not line.strip() or line.startswith(skip_prefixes):
                continue
            try:
                rows.append(json.loads(line))
            except ValueError:
                continue
    return rows


def read_raw(path):
    with open_text(path) as f:
        return f.read()


def head_tail(path, head=65536, tail=262144):
    """Cheap peek at an uncompressed JSONL file: rows from its first and last bytes."""
    rows_h, rows_t = [], []
    try:
        size = os.path.getsize(path)
        with open(path, "rb") as f:
            h = f.read(head)
            f.seek(max(0, size - tail))
            t = f.read(tail)
    except OSError:
        return rows_h, rows_t
    for chunk, out, drop_first in ((h, rows_h, False), (t, rows_t, size > tail)):
        lines = chunk.split(b"\n")
        if drop_first:
            lines = lines[1:]
        for line in lines:
            if not line.strip() or line.startswith(b'{"type":"api-request'):
                continue
            try:
                out.append(json.loads(line))
            except ValueError:
                continue
    return rows_h, rows_t


# ---------------------------------------------------------------- index and resolution

class Entry:
    """One thread on disk. Codex threads can span several rollout files (segments)."""

    def __init__(self, agent, tid):
        self.agent, self.id = agent, tid
        self.files = {}  # segment id -> path (claude/omp: the thread id)

    @property
    def mtime(self):
        return max((safe_mtime(p) for p in self.files.values()), default=0)

    @property
    def path(self):
        return max(self.files.values(), key=safe_mtime) if self.files else None


def safe_mtime(p):
    try:
        return os.path.getmtime(p)
    except OSError:
        return 0


_INDEX = None


def index():
    """All threads on disk, keyed by (agent, id)."""
    global _INDEX
    if _INDEX is not None:
        return _INDEX
    out = {}

    def add(agent, tid, seg, path):
        e = out.setdefault((agent, tid), Entry(agent, tid))
        old = e.files.get(seg)
        if old is None or safe_mtime(path) > safe_mtime(old):
            e.files[seg] = path

    for p in glob.glob(os.path.join(claude_home(), "projects", "*", "*.jsonl")):
        sid = os.path.basename(p)[:-6]
        if re.fullmatch(UUID, sid):
            add("claude", sid, sid, p)
    for base in ("sessions", "archived_sessions"):
        for p in glob.glob(os.path.join(codex_home(), base, "**", "rollout-*.jsonl*"), recursive=True):
            m = CODEX_FILE.match(os.path.basename(p))
            if m:
                add("codex", m["a"], m["b"] or m["a"], p)
    for p in glob.glob(os.path.join(omp_home(), "sessions", "*", "*.jsonl")):
        m = OMP_FILE.search(os.path.basename(p))
        if m:
            add("omp", m["a"], m["a"], p)
    for folder in (_agy_home() / "brain").glob("*"):
        if re.fullmatch(UUID, folder.name):
            entry = _agy_entry(folder)
            if entry:
                out["agy", entry.id] = entry
    _INDEX = out
    return out


def entry_for_path(path):
    path = os.path.abspath(os.path.expanduser(path))
    name = os.path.basename(path)
    m = CODEX_FILE.match(name)
    if m:
        e = index().get(("codex", m["a"]))
        if e:
            return e
        e = Entry("codex", m["a"])
        e.files[m["b"] or m["a"]] = path
        return e
    m = OMP_FILE.search(name)
    if m and os.path.abspath(omp_home()) in path:
        e = Entry("omp", m["a"])
        e.files[m["a"]] = path
        return e
    if name.endswith(".jsonl"):
        for folder in Path(path).parents:
            if folder.name == ".system_generated":
                entry = _agy_entry(folder.parent)
                if entry and (path in entry.files.values() or name in ("transcript.jsonl", "transcript_full.jsonl")):
                    return entry
                break
    # Sniff the content.
    with open_text(path) as f:
        first = [json.loads(l) for l in (next(f, "") for _ in range(5)) if l.strip().startswith("{")]
    types = {r.get("type") for r in first}
    if "session_meta" in types:
        meta = next(r for r in first if r.get("type") == "session_meta")["payload"]
        e = Entry("codex", meta.get("id") or name)
    elif "session" in types or "title" in types:
        sess = next((r for r in first if r.get("type") == "session"), {})
        e = Entry("omp", sess.get("id") or name)
    else:
        sid = next((r.get("sessionId") for r in first if r.get("sessionId")), name)
        e = Entry("claude", sid)
    e.files[e.id] = path
    return e


def resolve(ref, agent=None):
    """Find a thread by id, id prefix, codex:// link, transcript path, or exact title."""
    raw = ref
    ref = ref.strip().strip("<>\"'`")
    ref = re.sub(r"^codex://threads/", "", ref)
    if os.path.isfile(os.path.expanduser(ref)):
        return entry_for_path(ref)
    idx = index()
    m = ID_IN_TEXT.search(ref.lower())
    if m:
        hits = [e for (a, i), e in idx.items() if i == m.group(0) and (not agent or a == agent)]
        if hits:
            return pick_unique(raw, hits)
        raise ThreadError(f"no Claude, Codex, OMP or AGY session has id {m.group(0)}"
                          + (f" (searched only {agent})" if agent else "")
                          + "; it may have been deleted, or it belongs to another machine")
    key = ref.lower()
    if re.fullmatch(r"[0-9a-f][0-9a-f-]{5,35}", key):
        hits = [e for (a, i), e in idx.items() if i.startswith(key) and (not agent or a == agent)]
        if hits:
            return pick_unique(raw, hits)
        raise ThreadError(f"no session id starts with {ref!r}")
    if len(key) < 3:
        raise ThreadError(f"{raw!r} is not a session id; pass the id the user gave you")
    # Title or name.
    rows = list_rows(limit=None, agent=agent, since=90 * 86400)
    exact = [r for r in rows if (r.get("title") or "").strip().lower() == key]
    if not exact:
        exact = [r for r in rows if key in (r.get("title") or "").lower()]
    if exact:
        return pick_unique(raw, [idx[(r["agent"], r["id"])] for r in exact])
    raise ThreadError(f"{raw!r} matches no session id or title (titles searched over the last 90 days)")


def pick_unique(ref, hits):
    if len(hits) == 1:
        return hits[0]
    hits.sort(key=lambda e: -e.mtime)
    lines = [f"{ref!r} matches {len(hits)} threads; pass more of the id:"]
    for e in hits[:12]:
        p = peek(e)
        lines.append(f"  {e.id}  {e.agent:6} {fmt_time(e.mtime)}  {clip1(p.get('title') or '', 60)}")
    raise ThreadError("\n".join(lines))


# ---------------------------------------------------------------- small helpers

def parse_ts(v):
    if v is None:
        return None
    if isinstance(v, (int, float)):
        return v / 1000 if v > 1e11 else float(v)
    try:
        return dt.datetime.fromisoformat(str(v).replace("Z", "+00:00")).timestamp()
    except ValueError:
        return None


def fmt_time(ts, rel=True):
    if not ts:
        return "?"
    s = dt.datetime.fromtimestamp(ts).strftime("%Y-%m-%d %H:%M")
    return f"{s} ({ago(ts)})" if rel else s


def ago(ts):
    d = max(0, time.time() - ts)
    for unit, n in (("d", 86400), ("h", 3600), ("m", 60)):
        if d >= n:
            return f"{int(d // n)}{unit} ago"
    return "just now"


def iso(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ") if ts else None


def parse_since(v):
    """'30m', '2h', '3d', an ISO time, or epoch seconds -> epoch seconds."""
    if v is None:
        return None
    m = re.fullmatch(r"(\d+(?:\.\d+)?)([smhdw])", v.strip())
    if m:
        mult = {"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800}[m[2]]
        return time.time() - float(m[1]) * mult
    ts = parse_ts(v)
    if ts is None:
        try:
            ts = float(v)
        except ValueError:
            raise ThreadError(f"cannot parse time {v!r}; use 30m, 2h, 3d or an ISO time")
    return ts


PRIVATE_USE = re.compile("[\ue000-\uf8ff\U000f0000-\U0010ffff]")


def clip1(s, n):
    """One line, at most n characters (icon-font glyphs removed)."""
    s = re.sub(r"\s+", " ", PRIVATE_USE.sub("", s or "")).strip()
    return s if len(s) <= n else s[: n - 1] + "…"


def plural(n, word):
    return f"{n} {word}" + ("s" if n != 1 else "")


def clip(s, n):
    if s is None or len(s) <= n:
        return s
    return s[:n] + f" …[+{len(s) - n} chars]"


def clip_mid(s, n):
    if s is None or len(s) <= n:
        return s
    h = n * 2 // 3
    return s[:h] + f"\n…[{len(s) - n} chars cut]…\n" + s[-(n - h):]


def text_of(content):
    if content is None:
        return ""
    if isinstance(content, str):
        return content
    if isinstance(content, dict):
        return content.get("text") or ""
    parts = []
    for c in content:
        if isinstance(c, str):
            parts.append(c)
        elif isinstance(c, dict) and c.get("type") in ("text", "input_text", "output_text", "Text"):
            parts.append(c.get("text") or "")
        elif isinstance(c, dict) and c.get("type") == "tool_result":
            parts.append(text_of(c.get("content")))
    return "\n".join(p for p in parts if p)


def rel(path, cwd):
    if path and cwd and path.startswith(cwd.rstrip("/") + "/"):
        return path[len(cwd.rstrip("/")) + 1:]
    return short_path(path)


REMINDER = re.compile(r"<system-reminder>.*?</system-reminder>\s*", re.S)


def clean_user_text(t):
    t = REMINDER.sub("", t or "")
    m = re.search(r"<command-name>(.*?)</command-name>", t, re.S)
    if m:
        args = re.search(r"<command-args>(.*?)</command-args>", t, re.S)
        return (m.group(1).strip() + " " + (args.group(1).strip() if args else "")).strip()
    return t.strip()


# ---------------------------------------------------------------- thread model

class Thread:
    def __init__(self, entry):
        self.entry, self.agent, self.id = entry, entry.agent, entry.id
        self.title = self.cwd = self.branch = self.model = self.effort = None
        self.created = self.updated = None
        self.turns = []
        self.related = OrderedDict()   # id -> relation
        self.attachments = []          # (turn index, description)
        self.compactions = 0
        self.prs = []
        self.segments = 1
        self.status = "unknown"
        self.status_detail = ""
        self.notes = []                # caveats about how the transcript was read

    # turns -------------------------------------------------------
    def new_turn(self, ts, origin="user", tid=None):
        t = {"index": len(self.turns) + 1, "ts": ts, "origin": origin, "status": "open", "items": [], "id": tid}
        self.turns.append(t)
        return t

    def add(self, item):
        if not self.turns:
            self.new_turn(item.get("ts"), "start")
        item.setdefault("kind", "note")
        self.turns[-1]["items"].append(item)
        if item.get("ts"):
            self.updated = max(self.updated or 0, item["ts"])
        return item

    def tools(self):
        return [i for t in self.turns for i in t["items"] if i["kind"] == "tool"]

    def file_changes(self):
        """path -> list of (turn index, op, item)."""
        out = OrderedDict()
        for t in self.turns:
            for i in t["items"]:
                for path, op in i.get("files") or []:
                    out.setdefault(path, []).append((t["index"], op, i))
        return out


def add_attachment(th, desc):
    idx = th.turns[-1]["index"] if th.turns else 0
    th.attachments.append((idx, desc))


# ---------------------------------------------------------------- active branch (rewinds)

def active_rows(rows, idk, pk, alt=None, typed_user=None):
    """Drop branches abandoned by a rewind/edit, keeping parallel tool-call siblings.

    Messages form a tree through parent links. The live conversation is the path from the last
    message back to the root. Off-path subtrees that contain a typed user message are abandoned
    branches; other off-path nodes (parallel tool calls and their results) are kept.
    """
    by = {r[idk]: r for r in rows if isinstance(r, dict) and r.get(idk)}
    msgs = [r for r in rows if r.get(idk) and r.get("type") in ("user", "assistant", "message")]
    if not msgs:
        return rows
    on, cur = set(), msgs[-1]
    while cur is not None:
        if cur[idk] in on:
            return rows
        on.add(cur[idk])
        p = cur.get(pk) or (cur.get(alt) if alt else None)
        if not p:
            break
        if p not in by:
            return rows  # broken chain: keep file order
        cur = by[p]
    children = {}
    for r in by.values():
        p = r.get(pk) or (r.get(alt) if alt else None)
        if p:
            children.setdefault(p, []).append(r[idk])
    drop = set()
    for r in by.values():
        if r[idk] in on:
            continue
        p = r.get(pk) or (r.get(alt) if alt else None)
        if p not in on:
            continue
        sub, stack = [], [r[idk]]
        while stack:
            n = stack.pop()
            sub.append(n)
            stack.extend(children.get(n, []))
        if any(typed_user(by[n]) for n in sub):
            drop.update(sub)
    if not drop:
        return rows
    return [r for r in rows if not (isinstance(r, dict) and r.get(idk) in drop)]


# ---------------------------------------------------------------- Claude Code

FILE_EDIT_TOOLS = {"Edit": "edit", "MultiEdit": "edit", "Write": "write", "NotebookEdit": "edit"}


def claude_typed(r):
    if r.get("type") != "user" or r.get("isMeta"):
        return False
    c = (r.get("message") or {}).get("content")
    if isinstance(c, list):
        return not any(isinstance(b, dict) and b.get("type") == "tool_result" for b in c)
    return bool(c)


def claude_tool(block):
    name, inp = block.get("name") or "?", block.get("input") or {}
    item = {"kind": "tool", "name": name, "input": json.dumps(inp, ensure_ascii=False)}
    fp = inp.get("file_path") or inp.get("notebook_path")
    if name == "Bash":
        item["line"] = "$ " + (inp.get("command") or "")
    elif name in FILE_EDIT_TOOLS and fp:
        item["files"] = [(fp, FILE_EDIT_TOOLS[name])]
        item["line"] = f"{name.lower()} {fp}"
        if name == "Edit":
            item["diff"] = diff_from_strings(inp.get("old_string"), inp.get("new_string"))
        elif name == "MultiEdit":
            item["diff"] = "\n".join(diff_from_strings(e.get("old_string"), e.get("new_string"))
                                     for e in inp.get("edits") or [])
        elif name == "Write":
            body = inp.get("content") or ""
            item["diff"] = f"(whole file, {body.count(chr(10)) + 1} lines)\n" + "\n".join(
                "+" + l for l in body.splitlines())
    elif name == "Read":
        item["line"] = f"read {fp}" + (f":{inp['offset']}" if inp.get("offset") else "")
    elif name in ("Grep", "Glob"):
        item["line"] = f"{name.lower()} {inp.get('pattern', '')} {inp.get('path', '') or ''}".rstrip()
    elif name == "WebFetch":
        item["line"] = f"fetch {inp.get('url', '')}"
    elif name == "WebSearch":
        item["line"] = f"search {inp.get('query', '')}"
    elif name in ("Agent", "Task"):
        item["line"] = f"agent {inp.get('subagent_type') or ''}: {inp.get('description') or ''}"
    elif name == "Skill":
        item["line"] = f"skill {inp.get('skill', '')} {inp.get('args', '') or ''}".rstrip()
    elif name.startswith("mcp__"):
        _, server, tool = (name.split("__", 2) + ["", ""])[:3]
        item["line"] = f"mcp {server}.{tool} {first_str(inp)}".rstrip()
    else:
        item["line"] = f"{name} {first_str(inp)}".rstrip()
    return item


def first_str(d):
    for k, v in (d or {}).items():
        if isinstance(v, str) and v.strip() and k not in ("content",):
            return v
    return ""


def diff_from_strings(old, new):
    out = [f"-{l}" for l in (old or "").splitlines()] + [f"+{l}" for l in (new or "").splitlines()]
    return "\n".join(out) if out else "(empty edit)"


def parse_claude(th, entry):
    path = entry.path
    rows = read_rows(path)
    rows = active_rows(rows, "uuid", "parentUuid", "logicalParentUuid", claude_typed)
    pending = {}
    titles = {}
    for r in rows:
        t = r.get("type")
        ts = parse_ts(r.get("timestamp"))
        if ts:
            th.created = th.created or ts
        if r.get("cwd"):
            th.cwd = r["cwd"]
        if r.get("gitBranch") and r["gitBranch"] != "HEAD":
            th.branch = r["gitBranch"]
        if t == "custom-title":
            titles["custom"] = r.get("customTitle")
        elif t == "agent-name":
            titles["agent"] = r.get("agentName")
        elif t == "ai-title":
            titles["ai"] = r.get("aiTitle")
        elif t == "pr-link" and r.get("prUrl"):
            th.prs.append(r["prUrl"])
        elif t == "continued-in" and r.get("continuedInSessionId"):
            th.related[r["continuedInSessionId"]] = "continued in"
        if r.get("isSidechain"):
            continue
        if t == "user":
            msg = r.get("message") or {}
            c = msg.get("content")
            if isinstance(c, list) and any(isinstance(b, dict) and b.get("type") == "tool_result" for b in c):
                for b in c:
                    if isinstance(b, dict) and b.get("type") == "tool_result":
                        item = pending.pop(b.get("tool_use_id"), None)
                        if item is not None:
                            out = text_of(b.get("content"))
                            item["output"] = out
                            m = re.match(r"\s*(?:Error: )?Exit code (\d+)", out or "")
                            item["failed"] = bool(b.get("is_error")) or bool(m and m.group(1) != "0")
                            if m:
                                item["exit"] = int(m.group(1))
                continue
            if r.get("isMeta"):
                continue
            raw = text_of(c)
            images = [b for b in (c if isinstance(c, list) else []) if isinstance(b, dict) and b.get("type") == "image"]
            text = clean_user_text(raw)
            if not text and not images:
                continue
            if r.get("isCompactSummary") or text.startswith("This session is being continued from a previous conversation"):
                th.add({"kind": "note", "ts": ts, "text": "[context compacted; summary: " + clip1(text, 600) + "]",
                        "full": text})
                continue
            if text.startswith("<local-command-caveat>"):
                continue
            if text.startswith("<local-command-stdout>") or text.startswith("<local-command-stderr>"):
                body = re.sub(r"</?local-command-std(out|err)>", "", text).strip()
                if body:
                    th.add({"kind": "note", "ts": ts, "text": f"[command output] {clip1(body, 300)}"})
                continue
            for m in re.finditer(r"\[Image: source: ([^\]]+)\]", text):
                add_attachment(th, m.group(1).strip())
            if re.fullmatch(r"\[Image: source: [^\]]+\]", text) and th.turns:
                continue  # path of an image already counted with the previous message
            if text.startswith("<task-notification>"):
                summary = re.search(r"<summary>(.*?)</summary>", text, re.S)
                status = re.search(r"<status>(.*?)</status>", text, re.S)
                note = clip1((summary or status).group(1) if (summary or status) else text, 300)
                th.new_turn(ts, "notification")
                th.add({"kind": "note", "ts": ts, "text": f"[background task notification] {note}"})
                continue
            if text.startswith("[Request interrupted"):
                th.add({"kind": "note", "ts": ts, "text": "[interrupted by the user]"})
                if th.turns:
                    th.turns[-1]["status"] = "interrupted"
                continue
            th.new_turn(ts, "command" if text.startswith("/") else "user")
            for _ in images:
                add_attachment(th, "pasted image")
            th.add({"kind": "user", "ts": ts, "text": text, "images": len(images)})
        elif t == "attachment":
            a = r.get("attachment") or {}
            if a.get("type") == "queued_command" and a.get("prompt"):
                prompt = a["prompt"] if isinstance(a["prompt"], str) else text_of(a["prompt"])
                th.add({"kind": "user", "ts": ts, "text": clean_user_text(prompt), "queued": True})
        elif t == "assistant":
            msg = r.get("message") or {}
            if msg.get("model") and msg["model"] != "<synthetic>":
                th.model = msg["model"]
            if r.get("effort"):
                th.effort = r["effort"]
            if r.get("isApiErrorMessage") or r.get("error"):
                th.add({"kind": "note", "ts": ts, "text": "[API error] " + clip1(text_of(msg.get("content")) or str(r.get("error")), 300)})
                continue
            for b in msg.get("content") or []:
                if not isinstance(b, dict):
                    continue
                if b.get("type") == "text" and (b.get("text") or "").strip():
                    th.add({"kind": "assistant", "ts": ts, "text": b["text"].strip()})
                elif b.get("type") == "tool_use":
                    item = claude_tool(b)
                    item["ts"] = ts
                    pending[b.get("id")] = item
                    th.add(item)
        elif t == "system":
            st = r.get("subtype")
            if st == "compact_boundary":
                th.compactions += 1
            elif st in ("turn_duration", "local_command") and th.turns and th.turns[-1]["status"] == "open":
                th.turns[-1]["status"] = "completed"
    th.title = titles.get("custom") or titles.get("agent") or titles.get("ai")
    for item in pending.values():
        item["pending"] = True
    claude_status(th, path)


def claude_registry():
    out = {}
    for p in glob.glob(os.path.join(claude_home(), "sessions", "*.json")):
        try:
            with open(p) as f:
                d = json.load(f)
            pid = int(d.get("pid") or os.path.basename(p)[:-5])
            if pid <= 0:
                continue
        except (OSError, ValueError, TypeError, AttributeError):
            continue
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            continue
        except PermissionError:
            pass
        if d.get("sessionId"):
            d["pid"] = pid
            out[d["sessionId"]] = d
    return out


def claude_status(th, path):
    reg = claude_registry().get(th.id)
    last = th.turns[-1] if th.turns else None
    if reg:
        s = reg.get("status")
        kind = reg.get("kind") or "session"
        if s == "busy":
            th.status, th.status_detail = "running", f"{kind} session is working"
        elif s == "waiting":
            th.status, th.status_detail = "waiting", f"{kind} session is waiting on a person"
        else:
            th.status = "idle" if s == "idle" else "open"
            th.status_detail = f"{kind} session is open (pid {reg.get('pid')})"
        if last and last["status"] == "open" and s in ("idle", "waiting"):
            last["status"] = "completed" if s == "idle" else "waiting"
        th.title = th.title or reg.get("name")
        return
    th.status = "closed"
    if last and last["status"] == "open":
        last["status"] = "interrupted" if time.time() - safe_mtime(path) > RUNNING_WINDOW else "open"
        if last["status"] == "open":
            th.status, th.status_detail = "running?", "last turn has no end marker and the file changed recently"
            return
    th.status_detail = "no live process" + (f"; last turn {last['status']}" if last else "")


# ---------------------------------------------------------------- Codex

def codex_db():
    p = os.path.join(codex_home(), "state_5.sqlite")
    if not os.path.exists(p):
        cands = sorted(glob.glob(os.path.join(codex_home(), "state_*.sqlite")))
        if not cands:
            return None
        p = cands[-1]
    try:
        con = sqlite3.connect(f"file:{p}?mode=ro", uri=True, timeout=2)
        con.row_factory = sqlite3.Row
        return con
    except sqlite3.Error:
        return None


def codex_db_rows(ids=None):
    con = codex_db()
    if con is None:
        return {}
    try:
        cols = {r[1] for r in con.execute("PRAGMA table_info(threads)")}
        if ids is None:
            q, args = "SELECT * FROM threads", ()
        else:
            ids = list(ids)
            if not ids:
                return {}
            q, args = f"SELECT * FROM threads WHERE id IN ({','.join('?' * len(ids))})", ids
        out = {r["id"]: dict(r) for r in con.execute(q, args)}
        if "id" not in cols:
            return {}
        return out
    except sqlite3.Error:
        return {}
    finally:
        con.close()


def codex_edges(tid):
    con = codex_db()
    if con is None:
        return []
    try:
        down = [(r[0], "spawned") for r in con.execute(
            "SELECT child_thread_id FROM thread_spawn_edges WHERE parent_thread_id = ?", (tid,))]
        up = [(r[0], "spawned by") for r in con.execute(
            "SELECT parent_thread_id FROM thread_spawn_edges WHERE child_thread_id = ?", (tid,))]
        return up + down
    except sqlite3.Error:
        return []
    finally:
        con.close()


def codex_segment_rows(entry, db_row=None):
    """Rows of the live history: the newest segment plus the prefixes it was built on.

    Each segment `<thread>_<segment>` starts with a session_meta whose history_base names the
    segment it continues and the ordinal where it branched off. Editing an earlier message starts a
    new segment, so rows past that ordinal in the base segment were abandoned.
    """
    files = entry.files
    latest = None
    if db_row and db_row.get("rollout_path"):
        want = os.path.basename(db_row["rollout_path"]).replace(".zst", "")
        latest = next((s for s, p in files.items() if os.path.basename(p).replace(".zst", "") == want), None)
    if latest is None:
        latest = max(files, key=lambda s: safe_mtime(files[s]))
    chain, cur, limit, seen = [], latest, None, set()
    while cur and cur not in seen:
        seen.add(cur)
        rows = read_rows(files[cur])
        if limit is not None:
            rows = [r for r in rows if r.get("ordinal", 0) < limit]
        chain.insert(0, rows)
        meta = next((r.get("payload") or {} for r in rows if r.get("type") == "session_meta"), {})
        base = meta.get("history_base") or {}
        cur, limit = base.get("thread_id"), base.get("end_ordinal_exclusive")
        if cur and cur not in files:
            chain.insert(0, [{"type": "_note", "text": f"earlier history is in segment {cur}, which is not on disk"}])
            break
    return [r for rows in chain for r in rows], len(seen)


def codex_command(cmd):
    if isinstance(cmd, list):
        if len(cmd) >= 3 and cmd[1] in ("-lc", "-c"):
            return cmd[2]
        return " ".join(str(c) for c in cmd)
    return str(cmd or "")


def codex_item(th, it, ts):
    t = it.get("type")
    if t == "UserMessage":
        parts, images = [], 0
        for c in it.get("content") or []:
            if not isinstance(c, dict):
                continue
            if c.get("type") in ("text", "Text"):
                parts.append(c.get("text") or "")
            elif "image" in str(c.get("type", "")).lower():
                images += 1
                add_attachment(th, c.get("path") or c.get("url") or c.get("image_url") or "pasted image")
        text = "\n".join(parts).strip()
        if text or images:
            if th.turns and any(i["kind"] == "user" for i in th.turns[-1]["items"]):
                th.add({"kind": "user", "ts": ts, "text": text, "steer": True, "images": images})
            else:
                th.add({"kind": "user", "ts": ts, "text": text, "images": images})
    elif t == "AgentMessage":
        text = text_of(it.get("content")).strip()
        if text:
            th.add({"kind": "assistant", "ts": ts, "text": text, "final": it.get("phase") == "final_answer"})
    elif t == "CommandExecution":
        cmd = codex_command(it.get("command"))
        code = it.get("exit_code")
        th.add({"kind": "tool", "ts": ts, "name": "shell", "line": "$ " + cmd, "input": cmd,
                "output": it.get("aggregated_output") or "", "exit": code,
                "failed": (code not in (0, None)) or it.get("status") == "failed"})
    elif t == "FileChange":
        changes = it.get("changes") or {}
        files, diffs = [], []
        for p, ch in changes.items():
            op = {"add": "add", "update": "edit", "delete": "delete"}.get((ch or {}).get("type"), "edit")
            if (ch or {}).get("move_path"):
                op = "move"
            files.append((p, op))
            diffs.append((ch or {}).get("unified_diff") or (ch or {}).get("content") or "")
        th.add({"kind": "tool", "ts": ts, "name": "patch", "files": files,
                "line": "patch " + ", ".join(rel(p, th.cwd) for p, _ in files),
                "input": " ".join(p for p, _ in files), "diff": "\n".join(diffs),
                "output": (it.get("stdout") or "") + (it.get("stderr") or ""),
                "failed": it.get("status") == "failed"})
    elif t == "McpToolCall":
        args = it.get("arguments")
        res = it.get("result") or {}
        out = text_of(res.get("content")) if isinstance(res, dict) else str(res)
        th.add({"kind": "tool", "ts": ts, "name": f"mcp {it.get('server')}.{it.get('tool')}",
                "line": f"mcp {it.get('server')}.{it.get('tool')} {first_str(args if isinstance(args, dict) else {})}".rstrip(),
                "input": json.dumps(args, ensure_ascii=False), "output": out,
                "failed": it.get("status") == "failed"})
    elif t == "Extension":
        q = it.get("query") or first_str(it.get("action") or {})
        th.add({"kind": "tool", "ts": ts, "name": it.get("kind") or "extension",
                "line": f"{it.get('kind') or 'extension'} {q or ''}".rstrip(), "input": json.dumps(it, ensure_ascii=False)})
    elif t == "ImageView":
        p = (it.get("path") or "").replace("file://", "")
        add_attachment(th, p)
        th.add({"kind": "tool", "ts": ts, "name": "view_image", "line": f"view image {p}", "input": p})
    elif t == "SubAgentActivity":
        cid = it.get("agent_thread_id")
        if cid:
            th.related.setdefault(cid, "subagent")
        th.add({"kind": "tool", "ts": ts, "name": "subagent", "line": f"subagent {cid} ({it.get('kind')})",
                "input": json.dumps(it, ensure_ascii=False)})
    elif t == "ExitedReviewMode":
        findings = ((it.get("review_output") or {}).get("findings")) or []
        lines = [f"Review findings ({len(findings)}):"]
        for f in findings:
            loc = f.get("code_location") or {}
            lr = loc.get("line_range") or {}
            where = rel(loc.get("absolute_file_path"), th.cwd) or ""
            if lr.get("start"):
                where += f":{lr['start']}" + (f"-{lr['end']}" if lr.get("end") and lr["end"] != lr["start"] else "")
            lines.append(f"- {f.get('title')} ({where})\n  {f.get('body', '').strip()}")
        explanation = (it.get("review_output") or {}).get("overall_explanation")
        if explanation:
            lines.append(explanation)
        th.add({"kind": "assistant", "ts": ts, "text": "\n".join(lines), "final": True})
    elif t == "EnteredReviewMode":
        th.add({"kind": "note", "ts": ts, "text": f"[review mode: {it.get('user_facing_hint') or (it.get('target') or {}).get('type')}]"})
    elif t == "ContextCompaction":
        th.compactions += 1
        th.add({"kind": "note", "ts": ts, "text": "[context compacted]"})
    elif t in ("Reasoning",):
        return
    else:
        th.add({"kind": "tool", "ts": ts, "name": t or "item", "line": t or "item",
                "input": json.dumps(it, ensure_ascii=False)[:2000]})


def codex_fallback(th, p, ts, pending):
    """Rollouts without item_completed events: read response items."""
    pt = p.get("type")
    if pt == "message" and p.get("role") == "user":
        text = text_of(p.get("content")).strip()
        if text and not text.startswith(("<environment_context>", "<user_instructions>", "# AGENTS.md", "<permissions")):
            if not th.turns or th.turns[-1]["items"]:
                th.new_turn(ts)
            th.add({"kind": "user", "ts": ts, "text": text})
    elif pt == "message" and p.get("role") == "assistant":
        text = text_of(p.get("content")).strip()
        if text:
            th.add({"kind": "assistant", "ts": ts, "text": text})
    elif pt in ("function_call", "custom_tool_call", "local_shell_call"):
        arg = p.get("arguments") or p.get("input") or p.get("action") or ""
        arg = arg if isinstance(arg, str) else json.dumps(arg, ensure_ascii=False)
        item = th.add({"kind": "tool", "ts": ts, "name": p.get("name") or pt, "line": f"{p.get('name') or pt} {arg}", "input": arg})
        pending[p.get("call_id")] = item
    elif pt in ("function_call_output", "custom_tool_call_output"):
        item = pending.pop(p.get("call_id"), None)
        if item is not None:
            o = p.get("output")
            item["output"] = o if isinstance(o, str) else text_of(o)


def parse_codex(th, entry):
    db = codex_db_rows([entry.id]).get(entry.id) or {}
    rows, th.segments = codex_segment_rows(entry, db)
    structured = any(r.get("type") == "event_msg" and (r.get("payload") or {}).get("type") == "item_completed" for r in rows)
    by_turn = {}
    pending = {}
    last_task = None
    for r in rows:
        t, p = r.get("type"), r.get("payload") or {}
        ts = parse_ts(r.get("timestamp"))
        if t == "_note":
            th.notes.append(r["text"])
            continue
        if ts:
            th.created = th.created or ts
            th.updated = max(th.updated or 0, ts)
        if t == "session_meta":
            th.cwd = th.cwd or p.get("cwd")
            git = p.get("git") or {}
            th.branch = th.branch or git.get("branch")
        elif t == "turn_context":
            th.cwd = p.get("cwd") or th.cwd
            th.model = p.get("model") or th.model
            th.effort = p.get("effort") or p.get("reasoning_effort") or th.effort
        elif t == "event_msg":
            pt = p.get("type")
            if pt == "task_started":
                turn = th.new_turn(ts, "user", p.get("turn_id"))
                turn["status"] = "open"
                by_turn[p.get("turn_id")] = turn
                last_task = ("started", ts)
            elif pt in ("task_complete", "turn_aborted"):
                turn = by_turn.get(p.get("turn_id")) or (th.turns[-1] if th.turns else None)
                if turn is not None:
                    turn["status"] = "completed" if pt == "task_complete" else f"aborted ({p.get('reason') or 'interrupted'})"
                last_task = ("ended", ts)
            elif pt == "thread_settings_applied":
                s = p.get("thread_settings") or {}
                th.model = s.get("model") or th.model
                th.effort = s.get("reasoning_effort") or s.get("effort") or th.effort
                th.cwd = s.get("cwd") or th.cwd
            elif pt == "item_completed":
                codex_item(th, p.get("item") or {}, ts)
        elif t == "response_item" and not structured:
            codex_fallback(th, p, ts, pending)
    th.title = db.get("name") or db.get("title") or th.title
    if th.title and len(th.title) > 120:
        th.title = clip1(th.title, 120)
    th.cwd = db.get("cwd") or th.cwd
    th.branch = db.get("git_branch") or th.branch
    th.model = db.get("model") or th.model
    th.effort = db.get("reasoning_effort") or th.effort
    if db.get("agent_nickname") or db.get("agent_role"):
        th.notes.append(f"subagent thread ({db.get('agent_nickname') or ''} {db.get('agent_role') or ''})".strip())
    if db.get("attached_thread_parent_id"):
        th.related.setdefault(db["attached_thread_parent_id"], "parent")
    for cid, relation in codex_edges(entry.id):
        th.related.setdefault(cid, relation)
    if db.get("archived"):
        th.notes.append("archived in Codex")
    # Transcript estimate; read and meta prefer a live runtime snapshot.
    age = time.time() - entry.mtime
    last = th.turns[-1] if th.turns else None
    if last and last["status"] == "open":
        if age < RUNNING_WINDOW:
            th.status, th.status_detail = "running?", f"unfinished turn (rollout updated {ago(entry.mtime)})"
        else:
            last["status"] = "unfinished"
            th.status, th.status_detail = "stalled?", ("last turn never completed and the rollout has been quiet since "
                                                        f"{fmt_time(entry.mtime, False)}; the daemon may have stopped")
    else:
        th.status = "idle"
        th.status_detail = f"last turn {last['status']}" if last else "no turns"


# ---------------------------------------------------------------- OMP

def omp_typed(r):
    return r.get("type") == "message" and (r.get("message") or {}).get("role") == "user"


def omp_tool(block, cwd):
    name = block.get("name") or "?"
    args = block.get("arguments") or {}
    intent = args.get("i") or block.get("intent") or ""
    item = {"kind": "tool", "name": name, "input": json.dumps(args, ensure_ascii=False)}
    detail = ""
    files = []
    if name == "bash":
        detail = "$ " + (args.get("command") or "")
    elif name in ("read", "write", "ast_edit") or args.get("path"):
        detail = f"{name} {args.get('path') or ''}"
        if name in ("write", "ast_edit") and args.get("path"):
            files.append((args["path"].split(":")[0], "write" if name == "write" else "edit"))
    if name == "edit":
        paths = re.findall(r"^\[([^\]#]+)(?:#[^\]]*)?\]", args.get("input") or "", re.M)
        if args.get("path"):
            paths.append(args["path"])
        for p in dict.fromkeys(paths):
            files.append((p if os.path.isabs(p) or not cwd else os.path.join(cwd, p), "edit"))
        detail = "edit " + ", ".join(dict.fromkeys(paths))
        item["diff"] = args.get("input") or ""
    elif name == "write":
        item["diff"] = "\n".join("+" + l for l in (args.get("content") or "").splitlines())
    elif name in ("grep", "glob"):
        detail = f"{name} {args.get('pattern', '')} {args.get('path', '') or ''}".rstrip()
    elif name == "task":
        detail = "task " + clip1(args.get("context") or "", 80)
    if not detail:
        detail = f"{name} {first_str({k: v for k, v in args.items() if k != 'i'})}".rstrip()
    files = [(p if os.path.isabs(p) or not cwd else os.path.join(cwd, p), op) for p, op in files]
    item["files"] = list(dict.fromkeys(files))
    item["line"] = f"{detail}" + (f"  — {intent}" if intent and intent not in detail else "")
    return item


def parse_omp(th, entry):
    path = entry.path
    rows = active_rows(read_rows(path), "id", "parentId", None, omp_typed)
    pending = {}
    open_session = None
    last_stop = None
    for r in rows:
        t = r.get("type")
        ts = parse_ts(r.get("timestamp"))
        if ts:
            th.created = th.created or ts
        if t == "session":
            th.cwd = r.get("cwd") or th.cwd
        elif t in ("title", "title_change"):
            th.title = r.get("title") or th.title
        elif t == "model_change":
            th.model = r.get("model") or th.model
        elif t == "thinking_level_change":
            th.effort = r.get("thinkingLevel") or th.effort
        elif t == "custom":
            ct = r.get("customType")
            if ct == "session_activation":
                open_session = True
            elif ct == "session_exit":
                open_session = False
            elif ct and "attachment" in ct:
                add_attachment(th, f"{ct}: {clip1(json.dumps(r.get('data') or r.get('content'), ensure_ascii=False), 120)}")
        elif t == "reset_boundary":
            th.add({"kind": "note", "ts": ts, "text": "[context reset]"})
            th.compactions += 1
        elif t == "message":
            m = r.get("message") or {}
            role = m.get("role")
            c = m.get("content")
            if role == "user":
                text = clean_user_text(text_of(c))
                images = [b for b in (c if isinstance(c, list) else []) if isinstance(b, dict) and b.get("type") == "image"]
                if not text and not images:
                    continue
                th.new_turn(ts)
                for _ in images:
                    add_attachment(th, "pasted image")
                th.add({"kind": "user", "ts": ts, "text": text, "images": len(images)})
                last_stop = None
            elif role == "assistant":
                if m.get("model"):
                    th.model = m["model"]
                for b in c or []:
                    if not isinstance(b, dict):
                        continue
                    if b.get("type") == "text" and (b.get("text") or "").strip():
                        th.add({"kind": "assistant", "ts": ts, "text": b["text"].strip()})
                    elif b.get("type") == "toolCall":
                        item = omp_tool(b, th.cwd)
                        item["ts"] = ts
                        pending[b.get("id")] = item
                        th.add(item)
                last_stop = m.get("stopReason")
                if th.turns and last_stop and last_stop != "toolUse":
                    th.turns[-1]["status"] = {"stop": "completed", "end_turn": "completed"}.get(last_stop, last_stop)
            elif role == "toolResult":
                item = pending.pop(m.get("toolCallId"), None)
                if item is not None:
                    item["output"] = text_of(c)
                    item["failed"] = bool(m.get("isError"))
    age = time.time() - safe_mtime(path)
    last = th.turns[-1] if th.turns else None
    if open_session is False:
        th.status, th.status_detail = "closed", "session exited"
        if last and last["status"] == "open":
            last["status"] = "interrupted"
    elif last and last["status"] == "open" and age < RUNNING_WINDOW:
        th.status, th.status_detail = "running?", f"unfinished turn (updated {ago(safe_mtime(path))})"
    elif last and last["status"] == "open":
        last["status"] = "unfinished"
        th.status, th.status_detail = "stalled?", "last turn never finished and no session exit was recorded"
    else:
        th.status = "idle" if age < 86400 else "idle?"
        th.status_detail = "no session exit recorded; the session may still be open" if open_session else "last turn completed"


# ---------------------------------------------------------------- Antigravity CLI

def _agy_entry(folder):
    logs = folder / ".system_generated" / "logs"
    for stem in ("transcript_full", "transcript"):
        path = logs / (stem + ".jsonl")
        files = [path] if path.is_file() else sorted((logs / "chunks" / stem).glob("*.jsonl"))
        if files:
            entry = Entry("agy", folder.name)
            entry.files = {p.name: str(p) for p in files}
            return entry
    return None


_AGY_DB = None


def _agy_summaries():
    global _AGY_DB
    if _AGY_DB is None:
        _AGY_DB = {}
        path = _agy_home() / "conversation_summaries.db"
        try:
            db = sqlite3.connect(path.as_uri() + "?mode=ro", uri=True, timeout=0.2)
        except sqlite3.Error:
            return _AGY_DB
        try:
            db.row_factory = sqlite3.Row
            for row in db.execute("SELECT conversation_id, title, preview, workspace_uris, parent_conversation_id, "
                                  "last_modified_time, status, not_fully_idle, killed FROM conversation_summaries"):
                info = dict(row)
                try:
                    uris = json.loads(row["workspace_uris"] or "[]")
                except ValueError:
                    uris = []
                if isinstance(uris, list):
                    info["cwd"] = next((unquote(u[7:]) for u in uris if isinstance(u, str) and u.startswith("file:///")), None)
                _AGY_DB[row["conversation_id"]] = info
        except sqlite3.Error:
            pass  # The transcript mirror remains usable without a compatible summary index.
        finally:
            db.close()
    return _AGY_DB


def _agy_prompt(content):
    requests = re.findall(r"<USER_REQUEST>\n?(.*?)\n?</USER_REQUEST>", content, re.S)
    return "\n\n".join(requests) if requests else content


def _agy_tool(call, cwd, compact):
    name = call.get("name") or "?"
    args = call.get("args") or {}
    if compact:
        # Compact mirrors JSON-encode each argument separately, sometimes truncating it.
        for key, value in args.items():
            if isinstance(value, str):
                try:
                    args[key] = json.loads(value)
                except ValueError:
                    pass
    path = args.get("Path") or args.get("TargetFile")
    item = {"kind": "tool", "name": name, "input": json.dumps(args, ensure_ascii=False), "pending": True}
    if name == "run_command":
        item["line"] = "$ " + (args.get("CommandLine") or "")
    else:
        item["line"] = f"{name} {path or args.get('query') or args.get('toolSummary') or first_str(args)}".rstrip()
    if path and name in ("write_file", "write_to_file", "edit_file", "replace_file_content", "multi_replace_file_content"):
        write = name in ("write_file", "write_to_file")
        item["files"] = [(os.path.join(cwd or "", path), "write" if write else "edit")]
        if write:
            item["diff"] = diff_from_strings("", args.get("Content") or args.get("CodeContent"))
        else:
            edits = args.get("Edits") or args.get("ReplacementChunks") or [args]
            if isinstance(edits, list):
                item["diff"] = "\n".join(diff_from_strings(e.get("Target", e.get("TargetContent")),
                                                           e.get("Replacement", e.get("ReplacementContent")))
                                         for e in edits if isinstance(e, dict))
    return item


def _parse_agy(th, entry):
    info = peek(entry)
    th.title, th.cwd = info["title"] or clip1(info["first"], 80), info["cwd"]
    parent = _agy_summaries().get(th.id, {}).get("parent_conversation_id")
    if parent:
        th.related[parent] = "parent"
    path = Path(next(iter(entry.files.values())))
    compact = path.name == "transcript.jsonl" or path.parent.name == "transcript"
    if compact:
        th.notes.append("Only the compact AGY transcript is available; arguments and output may be truncated.")
    # AGY logs steps on completion. Repeated indices replace earlier versions.
    rows = [r for path in entry.files.values() for r in read_rows(path)]
    if all(isinstance(r.get("step_index"), int) for r in rows):
        steps = {r["step_index"]: r for r in rows}
        rows = (steps[k] for k in sorted(steps))
    pending = {}
    for pos, r in enumerate(rows):
        idx = r.get("step_index", pos)
        kind, status = r.get("type"), r.get("status")
        ts = parse_ts(r.get("created_at"))
        th.created = th.created or ts
        text = r.get("content") or ""
        media = r.get("media") or []
        if kind == "USER_INPUT":
            prompt = _agy_prompt(text)
            if r.get("source") == "USER_IMPLICIT":
                th.add(dict(kind="note", ts=ts, text=prompt))
            else:
                th.new_turn(ts)
                th.add(dict(kind="user", ts=ts, text=prompt, images=len(media)))
        elif kind == "PLANNER_RESPONSE":
            th.model = r.get("model") or th.model
            calls = r.get("tool_calls") or []
            if text:
                th.add(dict(kind="assistant", ts=ts, text=text, final=not calls))
            for offset, call in enumerate(calls, 1):
                item = _agy_tool(call, th.cwd, compact)
                item["ts"] = ts
                pending[idx + offset] = th.add(item)
            if status in ("ERROR", "INVALID", "CANCELED", "INTERRUPTED"):
                th.add(dict(kind="note", ts=ts, text=r.get("error") or status))
                th.turns[-1]["status"] = "error" if status in ("ERROR", "INVALID") else "interrupted"
            elif not calls and status == "DONE" and th.turns:
                th.turns[-1]["status"] = "completed"
        elif kind == "ERROR_MESSAGE":
            th.add(dict(kind="note", ts=ts, text=r.get("error") or text or "AGY error"))
            th.turns[-1]["status"] = "error"
        elif kind == "CHECKPOINT":
            th.compactions += 1
            th.add(dict(kind="note", ts=ts, text="[context compacted]"))
        elif r.get("source") == "MODEL" and idx in pending:
            item = pending.pop(idx)
            output = re.sub(r"^(?:Step Id: \d+\n)?Created At: [^\n]*\n(?:Completed At: [^\n]*\n)?", "", text)
            item["output"] = output or r.get("error") or ""
            item["pending"] = status in ("PENDING", "RUNNING", "WAITING")
            item["failed"] = status in ("ERROR", "INVALID", "CANCELED", "INTERRUPTED")
            exit_code = re.match(r"Command exited with code (-?\d+)\.", output)
            if item["name"] == "run_command" and exit_code:
                item["exit"] = int(exit_code[1])
                item["failed"] |= item["exit"] != 0
            if item["failed"] or item["pending"]:
                item.pop("files", None)
                item.pop("diff", None)
        for attachment in media:
            add_attachment(th, clip1(attachment.get("uri") or attachment.get("mime_type") or "attachment", 160))
    for item in pending.values():
        item.pop("files", None)
        item.pop("diff", None)
    th.status = "unknown"
    th.status_detail = "last turn " + th.turns[-1]["status"] if th.turns else "no turns"


# ---------------------------------------------------------------- load

def load(entry):
    th = Thread(entry)
    {"claude": parse_claude, "codex": parse_codex, "omp": parse_omp, "agy": _parse_agy}[entry.agent](th, entry)
    for n, t in enumerate(th.turns):
        items = t["items"]
        t["end"] = max([i["ts"] for i in items if i.get("ts")] or [t["ts"] or 0])
        if n < len(th.turns) - 1 and t["status"] == "open":
            # Superseded by a later turn without an end marker: slash commands, or a turn cut off.
            t["status"] = "completed" if t["origin"] in ("command", "notification") or any(
                i["kind"] == "assistant" for i in items) else "no reply"
    th.updated = max([t["end"] for t in th.turns] + [th.created or 0]) or entry.mtime
    find_mentions(th)
    return th


def find_mentions(th):
    """Other sessions this thread names (pasted ids, delegated threads)."""
    idx = index()
    known = {i: a for (a, i) in idx}
    for t in th.turns:
        for i in t["items"]:
            blob = (i.get("text") or "") + " " + (i.get("input") or "")
            for m in ID_IN_TEXT.findall(blob):
                if m != th.id and m in known and m not in th.related:
                    th.related[m] = "mentioned"


# ---------------------------------------------------------------- rendering

def related_line(th, limit=8):
    if not th.related:
        return None
    idx = index()
    by_id = {i: e for (a, i), e in idx.items()}
    parts = []
    for rid, relation in list(th.related.items())[:limit]:
        e = by_id.get(rid)
        if e:
            title = peek(e).get("title")
            parts.append(f"{rid} ({e.agent}, {relation}{': ' + clip1(title, 40) if title else ''})")
        else:
            parts.append(f"{rid} ({relation}, not on disk)")
    more = len(th.related) - limit
    return "related threads: " + " · ".join(parts) + (f" · +{more} more" if more > 0 else "")


def header(th, files_limit=15):
    e = th.entry
    tools = th.tools()
    failed = sum(1 for i in tools if i.get("failed"))
    users = sum(1 for t in th.turns for i in t["items"] if i["kind"] == "user")
    lines = [f"# {th.agent} thread {th.id}" + (f" — \"{clip1(th.title, 100)}\"" if th.title else "")]
    loc = [f"cwd: {short_path(th.cwd) or '?'}"]
    if th.branch:
        loc.append(f"branch: {th.branch}")
    if th.model:
        loc.append(f"model: {th.model}" + (f" ({th.effort})" if th.effort else ""))
    lines.append(" · ".join(loc))
    lines.append(f"started {fmt_time(th.created, False)} · last activity {fmt_time(th.updated)} · "
                 f"status: {th.status}" + (f" — {th.status_detail}" if th.status_detail else ""))
    counts = [plural(len(th.turns), "turn"), plural(users, "user message"), plural(len(tools), "tool call")
              + (f" ({failed} failed)" if failed else "")]
    if th.compactions:
        counts.append(f"{th.compactions} compaction{'s' * (th.compactions > 1)}")
    if th.segments > 1:
        counts.append(f"{th.segments} rollout segments")
    lines.append(" · ".join(counts))
    ch = th.file_changes()
    if ch:
        parts = []
        for p, uses in list(ch.items())[:files_limit]:
            ops = Counter(op for _, op, _ in uses)
            parts.append(f"{rel(p, th.cwd)} ({', '.join(f'{o}×{n}' if n > 1 else o for o, n in ops.items())})")
        more = len(ch) - files_limit
        lines.append(f"files changed ({len(ch)}): " + " · ".join(parts) + (f" · +{more} more" if more > 0 else ""))
    r = related_line(th)
    if r:
        lines.append(r)
    if th.attachments:
        shown = [f"turn {i}: {rel(d, th.cwd) if d.startswith('/') else d}" for i, d in th.attachments[:6]]
        lines.append(f"images and attachments ({len(th.attachments)}): " + " · ".join(shown)
                     + (f" · +{len(th.attachments) - 6} more" if len(th.attachments) > 6 else ""))
    if th.prs:
        lines.append("PRs: " + " · ".join(dict.fromkeys(th.prs)))
    for n in th.notes:
        lines.append(f"note: {n}")
    lines.append(f"file: {short_path(e.path)}")
    return "\n".join(lines)


def tool_line(i, width=160):
    mark = "✗ " if i.get("failed") else ""
    extra = f" (exit {i['exit']})" if i.get("failed") and i.get("exit") not in (None, 0) else ""
    pend = " (no result)" if i.get("pending") else ""
    line = (i.get("line") or i.get("name") or "").strip().replace("\n", " ⏎ ")
    return f"  · {mark}{clip1(line, width)}{extra}{pend}"


def tool_summary(items, cwd):
    names = Counter(short_name(i) for i in items)
    failed = sum(1 for i in items if i.get("failed"))
    files = list(dict.fromkeys(rel(p, cwd) for i in items for p, _ in i.get("files") or []))
    s = f"  · {len(items)} tool call{'s' * (len(items) > 1)}: " + ", ".join(f"{n}×{c}" if c > 1 else n for n, c in names.most_common(6))
    if len(names) > 6:
        s += ", …"
    if failed:
        s += f" [{failed} failed]"
    if files:
        s += " — changed " + ", ".join(files[:4]) + (f" +{len(files) - 4} more" if len(files) > 4 else "")
    return clip1(s, 400)


def short_name(i):
    line = i.get("line") or ""
    if line.startswith("$ "):
        return "shell"
    return (i.get("name") or line.split(" ", 1)[0] or "tool").lower()


def turn_head(t, partial=False):
    ts = dt.datetime.fromtimestamp(t["ts"]).strftime("%m-%d %H:%M") if t.get("ts") else "?"
    status = "" if t["status"] in ("completed", "open") else f" · {t['status']}"
    if t["status"] == "open":
        status = " · in progress"
    origin = {"user": "", "start": "", "notification": " · background notification", "command": " · slash command"}.get(t["origin"], "")
    return f"## turn {t['index']} · {ts}{origin}{status}{' (continued)' if partial else ''}"


def build_blocks(th, turns, outputs=False, item_chars=2000, roles=None):
    """Turn items into renderable blocks; consecutive tool calls form one group."""
    blocks = []
    for t in turns:
        blocks.append({"turn": t["index"], "kind": "head", "text": "\n" + turn_head(t, t.get("partial"))})
        group = []

        def flush():
            if group:
                blocks.append({"turn": t["index"], "kind": "tools", "items": list(group),
                               "text": "\n".join(tool_block(i, outputs, item_chars) for i in group)})
                group.clear()

        for i in t["items"]:
            if roles and i["kind"] not in roles and i["kind"] != "note":
                continue
            if i["kind"] == "tool":
                group.append(i)
                continue
            flush()
            if i["kind"] == "user":
                tag = "USER (queued while busy)" if i.get("queued") else "USER (sent mid-turn)" if i.get("steer") else "USER"
                img = f" [+{i['images']} image{'s' * (i['images'] > 1)}]" if i.get("images") else ""
                blocks.append({"turn": t["index"], "kind": "user", "text": f"{tag}:{img} {i['text']}"})
            elif i["kind"] == "assistant":
                blocks.append({"turn": t["index"], "kind": "assistant", "final": i.get("final"), "text": i["text"]})
            else:
                blocks.append({"turn": t["index"], "kind": "note", "text": i["text"]})
        flush()
    # mark the last assistant block of each turn
    last = {}
    for n, b in enumerate(blocks):
        if b["kind"] == "assistant":
            last[b["turn"]] = n
    for n in last.values():
        blocks[n]["last"] = True
    return blocks


def tool_block(i, outputs, item_chars):
    s = tool_line(i, 400 if outputs else 160)
    if outputs:
        if i.get("diff"):
            s += "\n" + indent(clip_mid(i["diff"], item_chars), "      ")
        if i.get("output"):
            s += "\n" + indent(clip_mid(i["output"].rstrip(), item_chars), "      │ ")
    return s


def indent(s, pre):
    return "\n".join(pre + l for l in (s or "").splitlines())


def fit(blocks, avail, protect_turns):
    """Shrink blocks until they fit `avail` characters; returns what was trimmed.

    Each rung applies to the oldest turns first and stops as soon as the text fits. User messages
    carry the intent and cost little, so they are cut late and kept even when a turn is reduced
    to its prompt. The newest turns (protect_turns) are touched only by the last rungs.
    """
    did = []
    live = lambda: [b for b in blocks if not b.get("drop")]

    def total():
        return sum(len(b["text"]) + 1 for b in live())

    def rung(label, pick, change, scope="old"):
        if total() <= avail:
            return True
        hit = []
        for b in live():
            if scope == "old" and b["turn"] in protect_turns:
                continue
            if pick(b):
                change(b)
                hit.append(b["turn"])
                if total() <= avail:
                    break
        if hit and label not in did:
            did.append(label)
        return total() <= avail

    def stub(n):
        def change(b):
            full = b.get("orig", b["text"])
            b.setdefault("orig", full)
            b["text"] = full[:n].rstrip() + f" …[+{len(full) - n} chars]"
            b["cut"] = n
        return change

    def longer(n, kind, **flags):
        def pick(b):
            if b["kind"] != kind or len(b.get("orig", b["text"])) <= n + 40 or b.get("cut", 10 ** 9) <= n:
                return False
            return all(bool(b.get(k)) == v for k, v in flags.items())
        return pick

    def collapse(b):
        b["text"], b["collapsed"] = tool_summary(b["items"], CWD[0]), True

    def drop(b):
        b["drop"] = True

    steps = [
        ("tool calls summarized", lambda b: b["kind"] == "tools" and not b.get("collapsed"), collapse, "old"),
        ("intermediate assistant messages shortened", longer(200, "assistant", last=False), stub(200), "old"),
        ("final replies shortened", longer(600, "assistant", last=True), stub(600), "old"),
        ("user messages shortened", longer(800, "user"), stub(800), "old"),
        ("tool summaries dropped", lambda b: b["kind"] == "tools", drop, "old"),
        ("intermediate assistant messages dropped", lambda b: b["kind"] == "assistant" and not b.get("last"), drop, "old"),
        ("notes dropped", lambda b: b["kind"] == "note", drop, "old"),
        ("final replies cut to a line", longer(160, "assistant", last=True), stub(160), "old"),
        ("user messages cut to a line", longer(240, "user"), stub(240), "old"),
        ("tool calls summarized", lambda b: b["kind"] == "tools" and not b.get("collapsed"), collapse, "all"),
        ("old replies dropped", lambda b: b["kind"] == "assistant", drop, "old"),
        ("old prompts cut to 120 chars", longer(120, "user"), stub(120), "old"),
    ]
    for label, pick, change, scope in steps:
        if rung(label, pick, change, scope):
            return did
    # Drop whole old turns, oldest first.
    dropped = []
    for tn in sorted({b["turn"] for b in live() if b["turn"] not in protect_turns}):
        if total() <= avail:
            break
        for b in blocks:
            if b["turn"] == tn:
                b["drop"] = True
        dropped.append(tn)
    if dropped:
        did.append(f"turns {span(dropped)} omitted")
        first = next(n for n, b in enumerate(blocks) if b["turn"] == dropped[0])
        blocks.insert(first, {"turn": dropped[0], "kind": "omitted",
                              "text": f"[turns {span(dropped)} omitted to fit; read them with --turns {span(dropped)}]"})
    if total() <= avail:
        return did
    # The newest turns alone are too long: shorten their commentary, then cut the longest blocks.
    for label, pick, change, scope in [
        ("intermediate assistant messages shortened", longer(300, "assistant", last=False), stub(300), "all"),
        ("notes shortened", longer(300, "note"), stub(300), "all"),
    ]:
        if rung(label, pick, change, scope):
            return did
    # Thin long newest turns from the middle: keep the prompt, the first two and the last eight
    # commentary/tool blocks, and the final reply.
    thinned = []
    for tn in sorted(protect_turns):
        if total() <= avail:
            break
        mids = [b for b in live() if b["turn"] == tn and b["kind"] in ("tools", "note", "assistant") and not b.get("last")]
        removable = mids[2:-8] if len(mids) > 10 else []
        if not removable:
            continue
        gone = []
        for b in removable:
            b["drop"] = True
            gone.append(b)
            if total() <= avail:
                break
        ncalls = sum(len(b.get("items") or []) for b in gone)
        nmsg = sum(1 for b in gone if b["kind"] == "assistant")
        # A second pass (render_read refits once for the footer) extends the marker it left before.
        at = blocks.index(gone[0])
        prev = next((b for b in blocks if b["turn"] == tn and b["kind"] == "omitted" and "nmsg" in b), None)
        if prev:
            at = min(at, blocks.index(prev))
            blocks.remove(prev)
            nmsg += prev["nmsg"]
            ncalls += prev["ncalls"]
        blocks.insert(at, {"turn": tn, "kind": "omitted", "nmsg": nmsg, "ncalls": ncalls,
                           "text": "  [… " + " and ".join(x for x in (nmsg and plural(nmsg, 'progress message'),
                                                                       ncalls and plural(ncalls, 'tool call')) if x)
                                   + f" skipped; find them with grep, or read them with --turns {tn} --budget 60000]"})
        thinned.append(tn)
    if thinned:
        did.append(f"the middle of turn{'s' * (len(thinned) > 1)} {span(thinned)} skipped")
    if total() <= avail:
        return did
    order = {"tools": 0, "note": 1, "assistant": 2, "user": 4}
    rank = lambda b: order[b["kind"]] + (1 if b["kind"] == "assistant" and b.get("last") else 0)
    cands = [b for b in live() if b["kind"] in order and len(b["text"]) > 500]
    while total() > avail and cands:
        b = min(cands, key=lambda b: (rank(b), -len(b["text"])))
        keep = max(400, len(b["text"]) - (total() - avail) - 100)
        if keep >= len(b["text"]):
            break
        b["text"] = clip_mid(b["text"], keep)
        if "long blocks in the newest turns cut in the middle" not in did:
            did.append("long blocks in the newest turns cut in the middle")
        cands.remove(b)
    return did


CWD = [None]  # cwd of the thread being rendered, for relative paths in summaries


def span(nums):
    nums = sorted(set(nums))
    if not nums:
        return ""
    out, start, prev = [], nums[0], nums[0]
    for n in nums[1:] + [None]:
        if n is not None and n == prev + 1:
            prev = n
            continue
        out.append(f"{start}" if start == prev else f"{start}-{prev}")
        if n is not None:
            start = prev = n
    return ",".join(out)


def parse_turns(spec, n):
    """'5', '3-7', '-3' (last three), '4-' (from 4), comma-separated."""
    want = set()
    for part in spec.split(","):
        part = part.strip()
        if not part:
            continue
        if re.fullmatch(r"-\d+", part):
            want.update(range(max(1, n - int(part[1:]) + 1), n + 1))
        elif re.fullmatch(r"\d+-", part):
            want.update(range(int(part[:-1]), n + 1))
        elif re.fullmatch(r"\d+-\d+", part):
            a, b = map(int, part.split("-"))
            want.update(range(a, b + 1))
        elif part.isdigit():
            want.add(int(part))
        else:
            raise ThreadError(f"cannot parse --turns {spec!r}; use 5, 3-7, -3 or 4-")
    return want


def select_turns(th, a):
    turns = th.turns
    if getattr(a, "turns", None):
        want = parse_turns(a.turns, len(turns))
        turns = [t for t in turns if t["index"] in want]
    if getattr(a, "tail", None):
        turns = turns[-a.tail:]
    if getattr(a, "after_turn", None) is not None:
        turns = [t for t in turns if t["index"] > a.after_turn]
    since = parse_since(getattr(a, "since", None))
    if since:
        out = []
        for t in turns:
            items = [i for i in t["items"] if (i.get("ts") or t["ts"] or 0) > since]
            if items:
                t2 = dict(t, items=items, partial=len(items) < len(t["items"]))
                out.append(t2)
        turns = out
    return turns


def render_read(th, a):
    CWD[0] = th.cwd
    turns = select_turns(th, a)
    roles = set(a.roles.split(",")) if a.roles else None
    if roles:
        roles = {"tool" if r in ("tool", "tools") else r for r in roles}
    budget = 0 if a.full else a.budget
    outputs = a.outputs or a.full
    blocks = build_blocks(th, turns, outputs=outputs, item_chars=a.item_chars if not a.full else 10 ** 9, roles=roles)
    head = header(th)
    newest = max((t["end"] for t in th.turns), default=0)
    hint = [f"more: thread read {th.id} --turns N (whole turn; add --outputs for tool output) · "
            f"thread grep {th.id} PATTERN · thread changes {th.id} --diff"]
    hint.append(f"new activity later: thread read {th.id} --since {iso(newest or th.updated)}")
    trimmed = []
    if budget:
        protect = {t["index"] for t in turns[-2:]}
        avail = max(budget - len(head) - sum(len(h) for h in hint) - 400, 2000)
        if outputs:
            # Shrink each tool output before giving up on outputs altogether.
            size = lambda bl: sum(len(b["text"]) + 1 for b in bl)
            chars = a.item_chars
            while size(blocks) > avail and chars > 120:
                chars = max(120, chars * 2 // 5)
                blocks = build_blocks(th, turns, outputs=True, item_chars=chars, roles=roles)
                if f"tool output clipped to {chars} chars each" not in trimmed:
                    trimmed = [f"tool output clipped to {chars} chars each"]
        trimmed += fit(blocks, avail, protect)

    def compose():
        body = "\n".join(b["text"] for b in blocks if not b.get("drop"))
        if not turns:
            body = "(no turns match)" if (a.turns or a.since or a.after_turn is not None or a.tail) else "(no messages)"
        foot = ["---"]
        if trimmed:
            # Name the last few steps only; they are the ones that matter for what is missing.
            shown = trimmed[-3:]
            foot.append(f"[trimmed to fit {budget} chars, oldest turns first: " + ("…; " if len(trimmed) > 3 else "")
                        + "; ".join(shown) + (". The newest turn is" if len(turns) < 2 else ". The newest two turns are")
                        + " intact unless noted.]")
        foot += hint
        return head + "\n\n" + body + "\n\n" + "\n".join(foot)

    out = compose()
    for _ in range(3):
        if not (budget and len(out) > budget and turns):
            break
        avail = max(avail - (len(out) - budget) - 50, 500)
        for label in fit(blocks, avail, protect):
            if label not in trimmed:
                trimmed.append(label)
        out = compose()
    return out


# ---------------------------------------------------------------- JSON

def thread_json(th, turns=None, full_items=False):
    def item(i):
        d = {k: v for k, v in i.items() if k in ("kind", "text", "name", "line", "failed", "exit", "final", "queued", "steer", "images")}
        d["ts"] = iso(i.get("ts"))
        if i.get("files"):
            d["files"] = [{"path": p, "op": op} for p, op in i["files"]]
        if full_items:
            for k in ("input", "output", "diff"):
                if i.get(k):
                    d[k] = i[k]
        return d

    return {
        "agent": th.agent, "id": th.id, "title": th.title, "cwd": th.cwd, "branch": th.branch,
        "model": th.model, "effort": th.effort, "created": iso(th.created),
        "lastActivity": iso(th.updated), "status": th.status,
        "statusDetail": th.status_detail, "turnCount": len(th.turns), "compactions": th.compactions,
        "files": [{"path": p, "ops": [op for _, op, _ in uses], "turns": sorted({n for n, _, _ in uses})}
                  for p, uses in th.file_changes().items()],
        "related": [{"id": k, "relation": v} for k, v in th.related.items()],
        "attachments": [{"turn": n, "what": d} for n, d in th.attachments],
        "prs": list(dict.fromkeys(th.prs)), "notes": th.notes, "paths": list(th.entry.files.values()),
        "turns": [{"index": t["index"], "ts": iso(t["ts"]), "origin": t["origin"], "status": t["status"],
                   "items": [item(i) for i in t["items"]]} for t in (turns if turns is not None else th.turns)],
    }


def emit_json(obj):
    print(json.dumps(obj, ensure_ascii=False, indent=1))


# ---------------------------------------------------------------- live runtimes

def _live_row(agent, tid, status, title, cwd, updated, pid=None, sub=False):
    return {"agent": agent, "id": tid, "status": status, "title": title, "cwd": cwd,
            "lastActivity": parse_ts(updated), "pid": pid, "sub": sub,
            "self": agent == "claude" and tid == os.environ.get("CLAUDE_CODE_SESSION_ID")}


def _claude_live():
    for tid, reg in claude_registry().items():
        status = {"busy": "running", "waiting": "waiting", "idle": "idle"}.get(reg.get("status"), "open")
        yield _live_row("claude", tid, status, reg.get("name"), reg.get("cwd"),
                        reg.get("lastActivity") or reg.get("startedAt"), reg["pid"])


def _omp_live():
    root = os.environ.get("OMP_DAEMON_DIR") or os.path.expanduser("~/.omp/run/daemon")
    with open(os.path.join(root, "token")) as f:
        token = f.read().strip()
    with socket.socket(socket.AF_UNIX) as sock, sock.makefile("rb") as stream:
        sock.settimeout(1)
        sock.connect(os.path.join(root, "daemon.sock"))

        def request(message):
            sock.sendall(json.dumps(message).encode() + b"\n")
            reply = json.loads(stream.readline())
            if "error" in reply:
                raise ThreadError(reply["error"])
            return reply

        hello = request({"v": 1, "token": token, "client": {"pid": os.getpid(), "build": "thread", "exe": []}})
        if hello["v"] != 1 or hello["caps"].get("agents") != 3:
            raise ThreadError("unsupported daemon or agents protocol")
        units = request({"id": "1", "op": "list", "kind": "agents"})["result"]["units"]
        if not units:
            return
        # Attach to the existing global room. Never open a unit or advertise a peer.
        request({"id": "2", "op": "attach", "unit": units[0]["id"]})
        roster = json.loads(stream.readline())
        if roster["t"] != "roster":
            raise ThreadError("expected an OMP roster")
    for peer in roster["peers"]:
        match = OMP_FILE.search(peer.get("sessionFile") or "")
        tid = peer.get("sessionId") or (match and match["a"])
        cwd = peer.get("cwd") or peer.get("project")
        if tid:
            yield _live_row("omp", tid, peer["status"], peer.get("title"), cwd,
                            peer.get("lastActivity"), peer["pid"])
        for child in peer.get("agents", []):
            match = OMP_FILE.search(child["sessionFile"])
            if match and child["status"] in ("running", "idle", "parked"):
                yield _live_row("omp", match["a"], child["status"], child["id"], cwd,
                                safe_mtime(child["sessionFile"]), peer["pid"], True)


class _CodexSocket:
    """Read-only JSON-RPC client for the shared app-server's Unix WebSocket."""

    def __init__(self, sock, stream):
        self.sock, self.stream = sock, stream
        self.seq = 0
        key = base64.b64encode(os.urandom(16))
        sock.sendall(b"GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\n"
                     b"Connection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + b"\r\n\r\n")
        if stream.readline(4096).split()[1:2] != [b"101"]:
            raise ThreadError("WebSocket upgrade failed")
        headers = http.client.parse_headers(stream)
        digest = hashlib.sha1(key + b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest()
        if headers.get("Sec-WebSocket-Accept") != base64.b64encode(digest).decode():
            raise ThreadError("invalid WebSocket handshake")
        self.call("initialize", {"clientInfo": {"name": "thread", "version": "1"}})
        self.send(1, b'{"method":"initialized"}')

    def send(self, opcode, data):
        mask = os.urandom(4)
        n = len(data)
        size = bytes([128 | n]) if n < 126 else b"\xfe" + n.to_bytes(2, "big")
        self.sock.sendall(bytes([128 | opcode]) + size + mask +
                          bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    def read(self, n):
        data = self.stream.read(n)
        if len(data) != n:
            raise ThreadError("Codex disconnected")
        return data

    def receive(self):
        data = bytearray()
        while True:
            first, n = self.read(2)
            op = first & 15
            if n >= 128 or op not in (0, 1, 9, 10):
                raise ThreadError("unexpected WebSocket frame or disconnect")
            if n >= 126:
                n = int.from_bytes(self.read(2 if n == 126 else 8), "big")
            if len(data) + n > 16 * 1024 * 1024:
                raise ThreadError("oversized Codex message")
            chunk = self.read(n)
            if op == 9:
                self.send(10, chunk)
            elif op != 10:
                data.extend(chunk)
                if first & 128:
                    return json.loads(data)

    def call(self, method, params):
        self.seq += 1
        self.send(1, json.dumps({"id": self.seq, "method": method, "params": params}).encode())
        while True:
            msg = self.receive()
            if msg.get("id") == self.seq and "method" not in msg:
                if "error" in msg:
                    raise ThreadError(f"{method}: {msg['error']['message']}")
                return msg["result"]


def _codex_live(target=None):
    path = os.environ.get("CODEXCTL_SOCK") or os.path.join(codex_home(), "app-server-control", "app-server-control.sock")
    with socket.socket(socket.AF_UNIX) as sock, sock.makefile("rb") as stream:
        sock.settimeout(1)
        sock.connect(os.path.expanduser(path))
        client = _CodexSocket(sock, stream)
        params = {}
        while True:
            page = client.call("thread/loaded/list", params)
            for tid in page["data"]:
                if target and tid != target:
                    continue
                th = client.call("thread/read", {"threadId": tid, "includeTurns": False})["thread"]
                state = th["status"]
                status = state["type"]
                if status == "notLoaded":
                    continue
                if status == "active":
                    flags = state.get("activeFlags", [])
                    status = "waiting" if "waitingOnApproval" in flags or "waitingOnUserInput" in flags else "running"
                source = th.get("source")
                sub = isinstance(source, dict) and "subAgent" in source
                yield _live_row("codex", tid, status, th.get("name") or th.get("preview"),
                                th.get("cwd"), th.get("updatedAt"), sub=sub)
                if target:
                    return
            if not page.get("nextCursor"):
                return
            params = {"cursor": page["nextCursor"]}


_AGY_LIST_ROW = re.compile(
    rf"^\s*({UUID})\s+[\d.]+\s*\w+\s+(\d{{4}}-\d\d-\d\d \d\d:\d\d)\s+(active|idle)(?:\s+(.*))?$")


def _agy_activity(tid, summary_time, listed_time):
    # AGY can publish Go's zero time until the first response finishes.
    if summary_time and not str(summary_time).startswith("0001-"):
        ts = parse_ts(summary_time)
        if ts and ts > 0:
            return ts
    db = _agy_home() / "conversations" / f"{tid}.db"
    listed = None if listed_time.startswith("0001-") else parse_ts(listed_time)
    return max(safe_mtime(db), safe_mtime(str(db) + "-wal"), listed or 0) or None


def _agy_live():
    try:
        result = subprocess.run(["agy", "conversations", "list", "--limit", "0"], capture_output=True,
                                text=True, errors="replace", timeout=3)
    except subprocess.TimeoutExpired:
        raise ThreadError("agy conversations list timed out") from None
    if result.returncode:
        raise ThreadError(clip1(result.stderr, 200) or f"agy exited with {result.returncode}")
    if result.stdout.strip() == "No saved conversations found.":
        return
    count = re.search(r"Saved conversations:\s*(\d+)", result.stdout)
    matches = [m for line in result.stdout.splitlines() if (m := _AGY_LIST_ROW.match(line))]
    if not count or len(matches) != int(count[1]):
        raise ThreadError("unrecognized agy conversations list output")
    for match in matches:
        tid, modified, presence, title = match.groups()
        if presence != "active":
            continue
        info = _agy_summaries().get(tid, {})
        state = info.get("status")
        status = "open"
        if not info.get("killed"):
            if info.get("not_fully_idle") or state in ("CASCADE_RUN_STATUS_RUNNING", "CASCADE_RUN_STATUS_BUSY"):
                status = "running"
            elif state == "CASCADE_RUN_STATUS_IDLE":
                status = "idle"
        yield _live_row("agy", tid, status, info.get("title") or title, info.get("cwd"),
                        _agy_activity(tid, info.get("last_modified_time"), modified),
                        sub=bool(info.get("parent_conversation_id")))


def _live_snapshot(agent, target=None):
    rows = {}
    try:
        if agent == "codex":
            sessions = _codex_live(target)
        elif agent == "agy":
            sessions = _agy_live()
        else:
            sessions = _claude_live() if agent == "claude" else _omp_live()
        for row in sessions:
            rows[row["id"]] = row
    except (OSError, ValueError, KeyError, TypeError, AttributeError, ThreadError, http.client.HTTPException) as e:
        return rows, str(e)
    return rows, None


def _live_rows(agent, cwd, include_sub, statuses=None, cutoff=None):
    if cwd:
        cwd = os.path.realpath(os.path.expanduser(cwd))
    rows = []
    for name in (agent,) if agent else AGENTS:
        snapshot, error = _live_snapshot(name)
        if error:
            print(f"thread: {name} live discovery unavailable: {error}", file=sys.stderr)
        for row in snapshot.values():
            if row["sub"] and not include_sub:
                continue
            if statuses and row["status"] not in statuses:
                continue
            if cutoff and (row["lastActivity"] or 0) < cutoff:
                continue
            if cwd and (not row["cwd"] or os.path.commonpath([cwd, os.path.realpath(row["cwd"])]) != cwd):
                continue
            rows.append(row)
    rows.sort(key=lambda r: r["lastActivity"] or 0, reverse=True)
    return rows


def cmd_live(a):
    statuses = {"running"} if a.running else {"waiting"} if a.waiting else None
    rows = _live_rows(a.agent, os.getcwd() if a.here else a.cwd, a.all, statuses)
    if a.json:
        emit_json([dict(r, lastActivity=iso(r["lastActivity"])) for r in rows])
    elif not rows:
        print("no matching live threads found")
    else:
        for r in rows:
            print(f"{r['id']}  {r['agent']:6} {r['pid'] or '-':>7}  {r['status']:9} "
                  f"{clip1(r['title'], 70)}  [{short_path(r['cwd']) or '?'}]")


# ---------------------------------------------------------------- peek and list

_PEEK = {}


def peek(entry):
    """Cheap metadata for listings: title, cwd, first prompt, subagent flag. No full parse."""
    key = (entry.agent, entry.id)
    if key in _PEEK:
        return _PEEK[key]
    info = {"title": None, "cwd": None, "first": None, "sub": False}
    path = entry.path
    if entry.agent == "agy":
        row = _agy_summaries().get(entry.id, {})
        info.update(title=row.get("title"), cwd=row.get("cwd"), first=row.get("preview"),
                    sub=bool(row.get("parent_conversation_id")))
        if not info["title"] and not info["first"]:
            head, _ = head_tail(next(iter(entry.files.values())), tail=0)
            info["first"] = next((_agy_prompt(r.get("content") or "") for r in head
                                  if r.get("type") == "USER_INPUT" and r.get("source") != "USER_IMPLICIT"), None)
    elif entry.agent == "codex":
        row = _CODEX_DB.get(entry.id) if _CODEX_DB else None
        if row is None:
            row = codex_db_rows([entry.id]).get(entry.id)
        if row:
            info.update(title=row.get("name") or row.get("title"), cwd=row.get("cwd"),
                        first=row.get("first_user_message") or row.get("preview"),
                        sub=bool(row.get("agent_path") or row.get("agent_role") or row.get("agent_nickname")
                                 or (row.get("thread_source") or "") in ("subagent", "spawned")),
                        model=row.get("model"))
        elif path and not path.endswith(".zst"):
            h, _ = head_tail(path, tail=0)
            meta = next((r.get("payload") or {} for r in h if r.get("type") == "session_meta"), {})
            info["cwd"] = meta.get("cwd")
    elif path and path.endswith(".jsonl"):
        h, t = head_tail(path)
        rows = h + t
        if entry.agent == "claude":
            titles = {}
            for r in rows:
                ty = r.get("type")
                if ty == "custom-title":
                    titles["c"] = r.get("customTitle")
                elif ty == "agent-name":
                    titles["a"] = r.get("agentName")
                elif ty == "ai-title":
                    titles["i"] = r.get("aiTitle")
                if r.get("cwd"):
                    info["cwd"] = r["cwd"]
            info["title"] = titles.get("c") or titles.get("a") or titles.get("i")
            for r in h:
                if claude_typed(r):
                    txt = clean_user_text(text_of((r.get("message") or {}).get("content")))
                    if txt and not txt.startswith("<"):
                        info["first"] = txt
                        break
        else:
            for r in rows:
                if r.get("type") == "session":
                    info["cwd"] = r.get("cwd")
                elif r.get("type") in ("title", "title_change") and r.get("title"):
                    info["title"] = r["title"]
            for r in h:
                if omp_typed(r):
                    info["first"] = clean_user_text(text_of((r.get("message") or {}).get("content")))
                    break
    if info["title"] and len(info["title"]) > 120:
        info["title"] = clip1(info["title"], 120)
    _PEEK[key] = info
    return info


_CODEX_DB = {}


def quick_status(entry):
    """Status for listings without a full parse."""
    if entry.agent == "agy":
        return "unknown"
    if entry.agent == "claude":
        return "closed"
    age = time.time() - entry.mtime
    path = entry.path
    tail = []
    try:
        if path.endswith(".zst"):
            if age > 2 * 86400:
                return "idle"
            tail = read_rows(path)[-60:]
        else:
            _, tail = head_tail(path, head=0, tail=131072)
    except (OSError, ThreadError):
        return "?"
    if entry.agent == "codex":
        for r in reversed(tail):
            pt = (r.get("payload") or {}).get("type")
            if pt in ("task_complete", "turn_aborted"):
                return "idle"
            if pt == "task_started":
                return "running?" if age < RUNNING_WINDOW else "stalled?"
        return "idle"
    for r in reversed(tail):
        if r.get("type") == "custom" and r.get("customType") == "session_exit":
            return "closed"
        if r.get("type") == "message":
            m = r.get("message") or {}
            if m.get("role") == "assistant" and m.get("stopReason") not in (None, "toolUse"):
                return "idle"
            return "running?" if age < RUNNING_WINDOW else "stalled?"
    return "idle"


def list_rows(limit=15, agent=None, cwd=None, since=None, running=False, include_sub=False):
    global _CODEX_DB
    cutoff = time.time() - since if since is not None else None
    if running:
        return _live_rows(agent, cwd, include_sub, {"running", "waiting"}, cutoff)[:limit]
    snapshots = {}
    entries = [e for (a, _), e in index().items() if not agent or a == agent]
    if cutoff:
        entries = [e for e in entries if e.mtime >= cutoff]
    entries.sort(key=lambda e: -e.mtime)
    if any(e.agent == "codex" for e in entries):
        _CODEX_DB = codex_db_rows()
    want_cwd = os.path.realpath(os.path.expanduser(cwd)) if cwd else None
    me = os.environ.get("CLAUDE_CODE_SESSION_ID")
    rows = []
    for e in entries:
        info = peek(e)
        if info.get("sub") and not include_sub:
            continue
        if want_cwd:
            c = info.get("cwd")
            if not c:
                continue
            rc = os.path.realpath(c)
            if not (rc == want_cwd or rc.startswith(want_cwd + os.sep)):
                continue
        st = None
        if limit is not None:  # title resolution needs no runtime connections
            if e.agent not in snapshots:
                snapshots[e.agent] = _live_snapshot(e.agent)
            snapshot, error = snapshots[e.agent]
            live = snapshot.get(e.id)
            if live:
                st = live["status"]
            elif e.agent == "agy" and not error:
                st = "closed"
            else:
                st = quick_status(e)
        rows.append({"id": e.id, "agent": e.agent, "lastActivity": e.mtime, "status": st,
                     "title": info.get("title") or clip1(info.get("first") or "", 80) or None,
                     "cwd": info.get("cwd"), "self": e.id == me})
        if limit is not None and len(rows) >= limit:
            break
    return rows


# ---------------------------------------------------------------- commands

def _load_with_status(a):
    th = load(resolve(a.ref, a.agent))
    if th.agent == "claude":  # parse_claude already consulted the registry
        return th
    snapshot, error = _live_snapshot(th.agent, th.id)
    live = snapshot.get(th.id)
    if th.agent == "agy" and not error and not live:
        th.status = "closed"
    if live:
        th.status = live["status"]
        th.status_detail = {"codex": "Codex app server", "omp": f"OMP mesh (pid {live['pid']})",
                            "agy": "Antigravity CLI"}[th.agent]
        if th.turns and th.turns[-1]["status"] in ("open", "unfinished"):
            if th.status in ("running", "waiting"):
                th.turns[-1]["status"] = "open" if th.status == "running" else "waiting"
            elif th.status == "idle":
                th.turns[-1]["status"] = "unfinished"
    return th


def cmd_read(a):
    th = _load_with_status(a)
    if a.json:
        turns = select_turns(th, a)
        emit_json(thread_json(th, turns, full_items=a.outputs or a.full))
        return
    print(render_read(th, a))


def cmd_meta(a):
    th = _load_with_status(a)
    if a.json:
        d = thread_json(th)
        d["turns"] = [{"index": t["index"], "ts": iso(t["ts"]), "status": t["status"],
                       "prompt": next((clip1(i["text"], 200) for i in t["items"] if i["kind"] == "user"), None)}
                      for t in th.turns]
        emit_json(d)
        return
    out = [header(th, files_limit=40), "", "turns:"]
    for t in th.turns:
        first = next((i for i in t["items"] if i["kind"] == "user"), None) or next(iter(t["items"]), None)
        ntools = sum(1 for i in t["items"] if i["kind"] == "tool")
        ts = dt.datetime.fromtimestamp(t["ts"]).strftime("%m-%d %H:%M") if t.get("ts") else "?"
        st = "" if t["status"] == "completed" else f" [{t['status']}]"
        out.append(f"  {t['index']:>3} {ts}{st} {ntools:>3} tools  {clip1(first['text'] if first else '', 110)}")
    out.append("---")
    out.append(f"read: thread read {th.id} [--turns N]")
    print("\n".join(out))


def cmd_list(a):
    rows = list_rows(limit=a.limit, agent=a.agent, cwd=(os.getcwd() if a.here else a.cwd),
                     since=parse_since_seconds(a.since), running=a.running, include_sub=a.all)
    if a.json:
        emit_json([dict(r, lastActivity=iso(r["lastActivity"])) for r in rows])
        return
    if not rows:
        print("no threads match")
        return
    for r in rows:
        mark = "  ← this session" if r["self"] else ""
        print(f"{r['id']}  {r['agent']:6} {fmt_time(r['lastActivity']):30} {r['status'] or '':9} "
              f"{clip1(r['title'] or '', 70)}  [{short_path(r['cwd']) or '?'}]{mark}")


def parse_since_seconds(v):
    if not v:
        return None
    ts = parse_since(v)
    return max(0, time.time() - ts)


def search_fields(th, scopes):
    for t in th.turns:
        for n, i in enumerate(t["items"]):
            k = i["kind"]
            if k == "user" and "user" in scopes:
                yield t, i, "user", "user message", i["text"]
            elif k == "assistant" and "assistant" in scopes:
                yield t, i, "assistant", "assistant", i["text"]
            elif k == "note" and "assistant" in scopes:
                yield t, i, "assistant", "note", i.get("full") or i["text"]
            elif k == "tool":
                label = clip1(i.get("line") or i.get("name"), 70)
                if "tools" in scopes:
                    yield t, i, "tools", f"tool call `{label}`", i.get("input") or i.get("line") or ""
                if "outputs" in scopes and i.get("output"):
                    yield t, i, "outputs", f"output of `{label}`", i["output"]
                if "diffs" in scopes and i.get("diff") and i.get("diff") != i.get("input"):
                    yield t, i, "diffs", f"diff of `{label}`", i["diff"]


def compile_pattern(p, ignore_case):
    flags = re.M | (re.I if ignore_case else 0)
    try:
        return re.compile(p, flags)
    except re.error:
        return re.compile(re.escape(p), flags)


def snippet(text, m, ctx):
    a, b = max(0, m.start() - ctx), min(len(text), m.end() + ctx)
    s = ("…" if a else "") + text[a:m.start()] + "»" + text[m.start():m.end()] + "«" + text[m.end():b] + ("…" if b < len(text) else "")
    return s.replace("\r", "").replace("\n", " ⏎ ")


def cmd_grep(a):
    th = load(resolve(a.ref, a.agent))
    rx = compile_pattern(a.pattern, a.ignore_case)
    scopes = set(a.scope.split(",")) if a.scope else {"user", "assistant", "tools", "outputs", "diffs"}
    hits = []
    for t, i, scope, label, text in search_fields(th, scopes):
        ms = list(rx.finditer(text or ""))
        if ms:
            hits.append((t, i, scope, label, text, ms))
    total = sum(len(h[5]) for h in hits)
    if a.json:
        emit_json({"id": th.id, "agent": th.agent, "matches": total, "hits": [
            {"turn": t["index"], "where": scope, "label": label, "ts": iso(i.get("ts")),
             "snippets": [snippet(text, m, a.context) for m in ms[:a.per_item]]}
            for t, i, scope, label, text, ms in hits[:a.max]]})
        return
    out = [f"{total} match{'es' * (total != 1)} for /{a.pattern}/ in {len(hits)} item{'s' * (len(hits) != 1)} "
           f"of {th.agent} thread {th.id}" + (f" — \"{clip1(th.title, 60)}\"" if th.title else "")]
    used = len(out[0])
    shown = 0
    for t, i, scope, label, text, ms in hits:
        if shown >= a.max or used > a.budget:
            break
        ts = dt.datetime.fromtimestamp(i["ts"]).strftime("%m-%d %H:%M") if i.get("ts") else "?"
        block = [f"\nturn {t['index']} · {label} · {ts}" + (f" ({len(ms)} matches)" if len(ms) > 1 else "")]
        for m in ms[:a.per_item]:
            block.append("  " + snippet(text, m, a.context))
        s = "\n".join(block)
        out.append(s)
        used += len(s)
        shown += 1
    if shown < len(hits):
        out.append(f"\n[{len(hits) - shown} more items match; narrow the pattern, add --in, or raise --max]")
    out.append(f"---\nwhole turn: thread read {th.id} --turns N --outputs")
    print("\n".join(out))


OP_LETTER = {"edit": "M", "write": "W", "add": "A", "delete": "D", "move": "R"}


def cmd_changes(a):
    th = load(resolve(a.ref, a.agent))
    ch = th.file_changes()
    if a.json:
        emit_json({"id": th.id, "agent": th.agent, "cwd": th.cwd, "files": [
            {"path": p, "changes": [{"turn": n, "op": op, "ts": iso(i.get("ts")),
                                     **({"diff": i.get("diff")} if a.diff else {})} for n, op, i in uses]}
            for p, uses in ch.items()]})
        return
    out = [f"files changed by {th.agent} thread {th.id}" + (f" — \"{clip1(th.title, 60)}\"" if th.title else "")
           + f" (cwd {short_path(th.cwd) or '?'})"]
    if not ch:
        out.append("  none recorded")
    for p, uses in ch.items():
        ops = Counter(op for _, op, _ in uses)
        letters = "".join(dict.fromkeys(OP_LETTER.get(op, "?") for _, op, _ in uses))
        out.append(f"  {letters:3} {rel(p, th.cwd)}  " + ", ".join(f"{o}×{n}" if n > 1 else o for o, n in ops.items())
                   + f" (turn{'s' * (len({n for n, _, _ in uses}) > 1)} {span([n for n, _, _ in uses])})")
    if a.diff and ch:
        budget, used = a.budget, sum(len(l) for l in out)
        for p, uses in ch.items():
            for n, op, i in uses:
                d = i.get("diff")
                if not d:
                    continue
                block = f"\n### {rel(p, th.cwd)} · turn {n} · {op}\n" + clip_mid(d, a.item_chars)
                if used + len(block) > budget:
                    out.append(f"\n[diffs cut at {budget} chars; raise --budget or use --json]")
                    used = budget + 1
                    break
                out.append(block)
                used += len(block)
            if used > budget:
                break
    out.append("---\nonly edits made through file tools are tracked; files written by shell commands are not")
    print("\n".join(out))


def _open_bytes(path):
    if path.endswith(".zst"):
        try:
            import compression.zstd as zstd
            return zstd.open(path, "rb")
        except ImportError:
            return io.BytesIO(subprocess.run(["zstd", "-dcq", path], capture_output=True).stdout)
    return open(path, "rb")


def _scan(job):
    """Worker: does any file of one thread contain one of the needles (ASCII case-insensitive)?"""
    paths, needles = job
    keep = max(len(n) for n in needles)
    for p in paths:
        try:
            with _open_bytes(p) as f:
                tail = b""
                while True:
                    chunk = f.read(32 << 20)
                    if not chunk:
                        break
                    buf = tail + chunk.lower()
                    if any(n in buf for n in needles):
                        return True
                    tail = buf[-keep:]
        except Exception:  # unreadable file: treat as no match
            continue
    return False


def cmd_find(a):
    since = parse_since_seconds(a.since) or 30 * 86400
    cutoff = time.time() - since
    me = os.environ.get("CLAUDE_CODE_SESSION_ID")
    entries = sorted((e for (ag, _), e in index().items()
                      if (not a.agent or ag == a.agent) and e.mtime >= cutoff and (a.include_self or e.id != me)),
                     key=lambda e: -e.mtime)
    needles = list(dict.fromkeys(n for n in (
        a.text.lower().encode(), json.dumps(a.text.lower(), ensure_ascii=True)[1:-1].encode(),
        json.dumps(a.text.lower(), ensure_ascii=False)[1:-1].encode()) if n))
    scopes = set(a.scope.split(",")) if a.scope else {"user", "assistant"}
    rx = compile_pattern(re.escape(a.text), True)
    results, scanned = [], 0
    jobs = [(list(e.files.values()) if e.agent == "agy" else
             [p for p in e.files.values() if safe_mtime(p) >= cutoff] or list(e.files.values()), needles) for e in entries]
    pool = None
    try:
        if len(jobs) > 8:
            from concurrent.futures import ProcessPoolExecutor
            pool = ProcessPoolExecutor(max_workers=min(8, os.cpu_count() or 4))
        batch = 48
        for start in range(0, len(jobs), batch):
            part = jobs[start:start + batch]
            flags = list(pool.map(_scan, part)) if pool else [_scan(j) for j in part]
            scanned += len(part)
            for e, hit in zip(entries[start:start + batch], flags):
                if not hit:
                    continue
                try:
                    th = load(e)
                except Exception:  # a corrupt file must not stop the search
                    continue
                hits = [(t, label, text, m) for t, i, scope, label, text in search_fields(th, scopes)
                        for m in [rx.search(text or "")] if m]
                if hits:
                    results.append((th, hits))
                if len(results) >= a.limit:
                    break
            if len(results) >= a.limit:
                break
    finally:
        if pool:
            pool.shutdown(cancel_futures=True)
    if a.json:
        emit_json([{"id": th.id, "agent": th.agent, "title": th.title, "cwd": th.cwd,
                    "lastActivity": iso(th.updated), "matches": len(hits),
                    "snippets": [{"turn": t["index"], "where": label, "text": snippet(text, m, 120)} for t, label, text, m in hits[:3]]}
                   for th, hits in results])
        return
    days = int(since // 86400) or 1
    if not results:
        print(f"no thread active in the last {days} days mentions {a.text!r} in " + ",".join(sorted(scopes))
              + ("" if "outputs" in scopes else " (add --in all to search tool calls and outputs too)"))
        return
    for th, hits in results:
        print(f"{th.id}  {th.agent:6} {fmt_time(th.updated):30} {clip1(th.title or '', 60)}  [{short_path(th.cwd) or '?'}]")
        for t, label, text, m in hits[:2]:
            print(f"    turn {t['index']} · {label}: {clip1(snippet(text, m, 90), 220)}")
        if len(hits) > 2:
            print(f"    +{len(hits) - 2} more matches")
    if len(results) >= a.limit and scanned < len(jobs):
        print(f"[stopped after {a.limit} threads, newest first; raise -n for more]")


# ---------------------------------------------------------------- CLI

class Parser(argparse.ArgumentParser):
    def error(self, message):
        self.print_usage(sys.stderr)
        print(f"thread: error: {message}", file=sys.stderr)
        sys.exit(2)


def build_parser():
    p = Parser(prog="thread", description=__doc__.strip().split("\n\n")[0],
               formatter_class=argparse.RawDescriptionHelpFormatter,
               epilog="REF is a session id (full or a unique prefix), a codex://threads/<id> link, a transcript\n"
                      "path, or a thread title. Claude, Codex, OMP and AGY stores are all searched.")
    sub = p.add_subparsers(dest="cmd", required=True, parser_class=Parser)

    def common(s, ref=True):
        if ref:
            s.add_argument("ref", help="session id, id prefix, codex:// link, transcript path, or title")
        s.add_argument("--agent", choices=AGENTS, help="only look in this agent's store")
        s.add_argument("--json", action="store_true", help="machine-readable output")

    s = sub.add_parser("read", help="compact transcript (default view fits in ~20k characters)",
                       description="Print the thread: header, every user message, assistant text, one line per "
                                   "tool call. Older material is shortened first when over --budget.")
    common(s)
    s.add_argument("--turns", help="only these turns: 5, 3-7, -3 (last three), 4- (from 4), or a comma list")
    s.add_argument("--tail", type=int, help="only the last N turns")
    s.add_argument("--since", help="only items after this time: 30m, 2h, 1d, or an ISO time (use the value "
                                    "the previous read printed to see only new activity)")
    s.add_argument("--after-turn", type=int, help="only turns after turn N")
    s.add_argument("--roles", help="comma list of user,assistant,tools to show (notes always shown)")
    s.add_argument("--outputs", action="store_true", help="include tool output and diffs, clipped to --item-chars each")
    s.add_argument("--item-chars", type=int, default=2000, help="per-item clip for --outputs (default 2000)")
    s.add_argument("--budget", type=int, default=DEFAULT_BUDGET, help=f"character budget (default {DEFAULT_BUDGET}; 0 = no limit)")
    s.add_argument("--full", action="store_true", help="everything, unclipped and without a budget")
    s.set_defaults(fn=cmd_read)

    s = sub.add_parser("meta", help="header and a one-line-per-turn index",
                       description="Agent, title, cwd, branch, model, status, files changed, related threads, and "
                                   "one line per turn with its prompt, for choosing --turns.")
    common(s)
    s.set_defaults(fn=cmd_meta)

    s = sub.add_parser("grep", help="search one thread, including tool calls, outputs and diffs")
    common(s)
    s.add_argument("pattern", help="regular expression (falls back to a literal if it doesn't compile)")
    s.add_argument("-i", "--ignore-case", action="store_true")
    s.add_argument("--in", dest="scope", help="comma list of user,assistant,tools,outputs,diffs (default: all)")
    s.add_argument("-C", "--context", type=int, default=160, help="characters of context per side (default 160)")
    s.add_argument("--max", type=int, default=40, help="most matching items to show (default 40)")
    s.add_argument("--per-item", type=int, default=3, help="most snippets per item (default 3)")
    s.add_argument("--budget", type=int, default=15000, help="character budget (default 15000)")
    s.set_defaults(fn=cmd_grep)

    s = sub.add_parser("changes", help="files the thread changed through file tools")
    common(s)
    s.add_argument("--diff", action="store_true", help="show each change's diff")
    s.add_argument("--item-chars", type=int, default=3000, help="per-diff clip (default 3000)")
    s.add_argument("--budget", type=int, default=DEFAULT_BUDGET, help=f"character budget for --diff (default {DEFAULT_BUDGET})")
    s.set_defaults(fn=cmd_changes)

    s = sub.add_parser("live", help="open sessions reported by local runtimes, including idle sessions")
    common(s, ref=False)
    s.add_argument("--here", action="store_true", help="only sessions in this directory or below")
    s.add_argument("--cwd", help="only sessions in this directory or below")
    state = s.add_mutually_exclusive_group()
    state.add_argument("--running", action="store_true", help="only sessions working now")
    state.add_argument("--waiting", action="store_true", help="only sessions waiting on a person")
    s.add_argument("--all", action="store_true", help="include subagents")
    s.set_defaults(fn=cmd_live)

    s = sub.add_parser("list", help="recent threads across Claude, Codex, OMP and AGY")
    common(s, ref=False)
    s.add_argument("-n", "--limit", type=int, default=15, help="how many (default 15)")
    s.add_argument("--here", action="store_true", help="only threads whose cwd is this directory or below")
    s.add_argument("--cwd", help="only threads whose cwd is this directory or below")
    s.add_argument("--since", help="only threads active since: 2h, 3d, or an ISO time")
    s.add_argument("--running", action="store_true", help="live threads working or waiting on a person")
    s.add_argument("--all", action="store_true", help="include subagent threads")
    s.set_defaults(fn=cmd_list)

    s = sub.add_parser("find", help="find threads whose messages mention some text")
    common(s, ref=False)
    s.add_argument("text", help="literal text, case-insensitive")
    s.add_argument("--since", default="30d", help="how far back (default 30d)")
    s.add_argument("--in", dest="scope", help="comma list of user,assistant,tools,outputs,diffs (default user,assistant); 'all' for everything")
    s.add_argument("-n", "--limit", type=int, default=10, help="most threads to report (default 10)")
    s.add_argument("--include-self", action="store_true", help="also search the calling Claude session")
    s.set_defaults(fn=cmd_find)
    return p


def main(argv=None):
    a = build_parser().parse_args(argv)
    if getattr(a, "scope", None) == "all":
        a.scope = "user,assistant,tools,outputs,diffs"
    try:
        a.fn(a)
    except ThreadError as e:
        print(f"thread: {e}", file=sys.stderr)
        return 1
    except BrokenPipeError:
        return 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
