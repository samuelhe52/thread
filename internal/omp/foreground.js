// Installed by thread omp install
import { randomUUID } from "node:crypto";
import { lstatSync, mkdirSync } from "node:fs";
import { createServer } from "node:net";

const extensionVersion = "THREAD_EXTENSION_VERSION";
const dir = "THREAD_SOCKET_DIR";
const textOf = m => typeof m.content === "string" ? m.content :
    m.content.filter(c => c.type === "text").map(c => c.text).join("");
const clip = (text, limit) => text && text.length > limit ? text.slice(0, limit) + "…" : text;

// One listener per session generation. No socket, subscription or outstanding
// queue may follow /new, /resume or a branch into another conversation.
function serve(pi, ctx) {
    const id = ctx.sessionManager.getSessionId();
    if (!/^[a-f0-9-]{36}$/.test(id)) return;
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    const stat = lstatSync(dir);
    if (!stat.isDirectory() || stat.uid !== process.getuid() || (stat.mode & 0o777) !== 0o700) {
        throw new Error(`Unsafe thread socket directory: ${dir}`);
    }
    const generation = randomUUID().slice(0, 8);
    const path = `${dir}/${id}.${generation}.tui`;
    const clients = new Set(), observers = new Set(), questions = new Set();
    const ring = new Array(1024);
    let updated = new Date(), count = 0, seq = 0, closed = false;
    let current, latest;
    const valid = () => !closed && ctx.sessionManager.getSessionId() === id;
    const active = () => current?.status === "inProgress";
    function begin() {
        current = { id: `${generation}-${++seq}`, status: "inProgress", commands: 0, failed: 0, text: null };
        updated = new Date();
        return current;
    }
    function record(event, fields = {}) {
        updated = new Date();
        ring[count++ % ring.length] = { event, turn: current.id, ...fields };
    }
    function events(from, end, limit, chars, turns) {
        const start = Math.max(from, count - ring.length, end - limit);
        const rows = [];
        for (let i = start; i < end; i++) {
            const e = ring[i % ring.length];
            if (turns && Number(e.turn.split("-")[1]) <= seq - turns) continue;
            rows.push({ ...e, text: clip(e.text, chars) });
        }
        return { events: rows, droppedEvents: Math.min(end, start) - from };
    }
    function blocker() {
        if (ctx.getPendingToolApprovals().length) return "tool approval";
        if (ctx.getPendingPlanReview()) return "plan review";
        if (questions.size) return "question";
    }
    function target() {
        const model = ctx.model;
        return { ID: id, Agent: "omp", PID: process.pid, Cwd: ctx.cwd, Name: pi.getSessionName(),
            Model: model && `${model.provider}/${model.id}`, Effort: pi.getThinkingLevel(), Updated: updated,
            Status: blocker() ? "blocked" : active() ? "running" : "idle" };
    }
    function snapshot(t = current) {
        const info = target();
        const busy = t?.status === "inProgress";
        const needs = t === current && blocker();
        const out = { threadId: id, transport: "foreground", pid: process.pid, cwd: info.Cwd,
            name: info.Name, model: info.Model, effort: info.Effort, turnId: t?.id, turnStatus: t?.status,
            activeTurnId: busy ? t.id : null, threadStatus: needs ? "blocked" : busy ? "active" : "idle",
            finished: !busy && !needs, error: t?.error };
        if (needs) out.serverRequest = { needs, note: "Answer in the original OMP terminal." };
        return out;
    }
    function reply(t) {
        return { turnId: t?.id, turnStatus: t?.status, text: t?.text ?? null,
            commands: t?.commands, failedCount: t?.failed };
    }
    function notify() {
        for (const check of [...observers]) check();
    }
    // Go's durations are nanoseconds. Losing a wait or a queued client never
    // cancels the user's work, and a disconnected queue must not submit later.
    function until(socket, ready, duration) {
        return new Promise(resolve => {
            const deadline = duration ? Date.now() + duration / 1e6 : Infinity;
            let timer;
            function check() {
                clearTimeout(timer);
                const left = deadline - Date.now();
                if (valid() && !socket.destroyed && !socket.readableEnded && !ready() && left > 0) {
                    if (duration) timer = setTimeout(check, Math.min(left, 2147483647));
                    return;
                }
                observers.delete(check);
                socket.off("close", check);
                socket.off("end", check);
                resolve();
            }
            socket.on("close", check).on("end", check);
            observers.add(check);
            check();
        });
    }
    async function request(r, socket) {
        function verify() {
            if (!valid() || r.ID !== id || socket.destroyed || socket.readableEnded) {
                throw new Error("OMP session or client disconnected");
            }
        }
        verify();
        switch (r.Command) {
            case "target": return { target: target() };
            case "status": return { result: { ...snapshot(), extensionVersion,
                recent: events(0, count, r.Last, r.Chars, r.Turns).events } };
            case "result": return { result: { ...snapshot(), ...reply(latest ?? current) } };
            case "watch":
            case "wait": {
                const watch = r.Command === "watch", cursor = count;
                let t = watch && r.WaitStart && !active() ? undefined : current;
                if (active() || (watch && r.WaitStart)) {
                    await until(socket, () => {
                        if (!t && current?.status === "inProgress") t = current;
                        return blocker() || (t && t.status !== "inProgress");
                    }, r.Wait);
                    verify();
                }
                const out = snapshot(t);
                if (watch) Object.assign(out, events(cursor, Math.max(cursor, t?.end ?? count), r.MaxEvents, r.Chars));
                else Object.assign(out, reply(t));
                return { result: out };
            }
            case "queue":
            case "steer": {
                if (r.Model || r.Effort || r.Tier || r.CompactAt || Object.keys(r.Config ?? {}).length) {
                    throw new Error("Change foreground settings in the OMP terminal");
                }
                const queue = r.Command === "queue";
                if (queue && active() && r.Previous) {
                    await until(socket, () => !active() || blocker(), r.Previous);
                    verify();
                }
                if (blocker()) throw new Error("OMP needs input in the original terminal; nothing sent");
                if (queue && (active() || !ctx.isIdle() || ctx.hasPendingMessages())) {
                    throw new Error("OMP is busy; nothing queued");
                }
                if (!queue && !active()) throw new Error("No active OMP work to steer; use queue");
                const t = queue ? begin() : current;
                try {
                    if (queue) {
                        // An idle send can await the entire generation. The first
                        // agent_start acknowledges admission, not completion.
                        const started = new Promise(resolve => { t.started = resolve; });
                        await Promise.race([started, pi.sendUserMessage(r.Message, { attribution: "agent" })]);
                    } else {
                        await pi.sendUserMessage(r.Message, { deliverAs: "steer", attribution: "agent" });
                    }
                } catch (error) {
                    if (queue && !t.invoked && current === t) {
                        t.error = error.message;
                        finish("failed");
                    }
                    throw error;
                }
                return { result: { ...snapshot(t), [queue ? "queued" : "steered"]: true } };
            }
            case "stop":
                if (!r.KillProcesses) {
                    const interrupted = active();
                    if (interrupted) ctx.abort();
                    return { result: { ...snapshot(), interrupted } };
                }
                // fall through
            case "release": throw new Error("You already own this OMP session in your terminal; use stop to interrupt");
            default: throw new Error("Unsupported foreground operation");
        }
    }
    function finish(status) {
        current.status = status;
        current.end = count;
        questions.clear();
        notify();
    }
    function observe(e) {
        if (!valid()) return;
        // An agent_end with willContinue is a loop pause, even when isIdle()
        // is true. Background deliveries belong to the same wait ticket.
        switch (e.type) {
            case "agent_start":
                if (!active()) begin();
                current.invoked = true;
                current.started?.();
                current.started = undefined;
                record(e.type);
                break;
            case "agent_end":
                if (!active()) return;
                record(e.type);
                if (!e.willContinue && !e.awaitingAsyncWork) finish(current.outcome ?? "completed");
                return;
            case "message_update":
                if (active() && e.assistantMessageEvent.type === "text_delta") {
                    record(e.type, { text: clip(e.assistantMessageEvent.delta, 4096) });
                }
                return;
            case "message_end": {
                const m = e.message;
                if (!active() || m.role !== "assistant") return;
                const text = textOf(m);
                if (text) { current.text = text; latest = current; }
                current.outcome = m.stopReason === "aborted" ? "interrupted" : m.stopReason === "error" ? "failed" : undefined;
                current.error = m.errorMessage;
                record(e.type, { text: clip(text, 4096), failed: current.outcome === "failed" });
                return;
            }
            case "tool_execution_start":
                if (e.toolName === "ask") questions.add(e.toolCallId);
                if (active()) {
                    current.commands++;
                    record(e.type, { tool: e.toolName, text: clip(e.intent, 4096) });
                }
                break;
            case "tool_execution_end":
                questions.delete(e.toolCallId);
                if (active()) {
                    if (e.isError) current.failed++;
                    record(e.type, { tool: e.toolName, failed: e.isError });
                }
                break;
        }
        notify();
    }
    const last = ctx.sessionManager.getBranch().findLast(e => e.type === "message" && e.message.role === "assistant" && textOf(e.message));
    if (last) latest = { id: last.id, text: textOf(last.message) };
    if (!ctx.isIdle() || ctx.hasPendingMessages() || ctx.getAsyncJobSnapshot()?.running.length) begin();
    const server = createServer(socket => {
        clients.add(socket);
        socket.on("error", () => socket.destroy()).on("close", () => clients.delete(socket));
        socket.setTimeout(10000, () => socket.destroy());
        let line = "";
        socket.setEncoding("utf8").on("data", function read(chunk) {
            line += chunk;
            if (line.length > 2 * 1024 * 1024) return socket.destroy();
            if (!line.includes("\n")) return;
            socket.off("data", read);
            socket.setTimeout(0);
            Promise.resolve().then(() => request(JSON.parse(line), socket))
                .catch(error => ({ error: error.message }))
                .then(result => { if (!socket.destroyed) socket.end(JSON.stringify(result) + "\n"); });
        });
    });
    server.on("error", err => ctx.ui.notify(`thread: ${err.message}`, "error"));
    server.listen(path);
    server.unref();
    return { observe, close() {
        closed = true;
        server.close();
        for (const socket of clients) socket.destroy();
        notify();
    } };
}

export default function thread(pi) {
    let host;
    for (const event of ["session_start", "session_switch", "session_branch", "session_clear", "session_tree", "session_shutdown"]) {
        pi.on(event, (_, ctx) => {
            if (ctx.mode !== "tui" || ctx.agent.kind !== "main") return;
            host?.close();
            host = event === "session_shutdown" ? undefined : serve(pi, ctx);
        });
    }
    for (const event of ["agent_start", "agent_end", "message_update", "message_end", "tool_execution_start", "tool_execution_end",
                         "tool_approval_requested", "tool_approval_resolved", "plan_review_requested", "plan_review_resolved"]) {
        pi.on(event, e => host?.observe(e));
    }
}
