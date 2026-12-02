"""Throwaway ACP client for the Antigravity harness spike (#3939, item 14).

Standard library only; run with `python3 -I`. It starts the command after
`--` (an `agy acp` in a guest, started by antigravity-harness.zsh), speaks
newline-delimited JSON-RPC 2.0 on its stdin and stdout, and writes every
message, in both directions, to TRANSCRIPT. It prints a summary of shapes
(methods, update kinds, field names, stop reasons), never message text,
so a reader can see the exchange without seeing the account or any token.

Usage: antigravity-harness-acp.py SCENARIO TRANSCRIPT [PROMPT] -- CMD...
  init    initialize and open one session, then stop
  prompt  init, then one prompt; answer each permission by the fixed rule
  full    init, then the given prompt with a mid-turn steer, then a second
          prompt cancelled once its first update arrives
  usage   init, then the prompt `/usage` and the prompt `/credits`
  logout  initialize, then sign out through the agent's advertised
          `auth.logout` capability (item 6's signed-out case)

The permission rule is fixed: allow once when the tool call's kind is read,
search, or think and every path it names lies under /work or /spike; refuse
once for every other call. A read with no path named is refused too, so no
answer of this client lets the model open the home that holds the sign-in.

Google models only: a scenario that prompts requires AGY_SPIKE_MODEL to name
a Gemini model, and sends no prompt unless the session's current model is
that one, set through session/set_model when the session reports another.
"""

import json
import os
import subprocess
import sys
import threading
import time

ALLOW_KINDS = {"read", "search", "think"}
ALLOW_ROOTS = ("/work", "/spike")


def named_paths(call):
    """Every path a tool call names, in its locations or its raw input."""
    paths = [loc.get("path", "") for loc in call.get("locations") or [] if isinstance(loc, dict)]
    raw = call.get("rawInput")
    if isinstance(raw, dict):
        for k, v in raw.items():
            if isinstance(v, str) and ("path" in k.lower() or "file" in k.lower() or "dir" in k.lower()):
                paths.append(v)
    return paths


def inside(path):
    norm = os.path.normpath(path) if path else ""
    return any(norm == r or norm.startswith(r + "/") for r in ALLOW_ROOTS)
STEER = "Also say, in one sentence, which file the change touches."


def shape(value, depth=0):
    """Field names and types of a JSON value, never its strings."""
    if isinstance(value, dict):
        if depth > 4:
            return "{...}"
        return {k: shape(v, depth + 1) for k, v in value.items()}
    if isinstance(value, list):
        return [shape(value[0], depth + 1)] if value else []
    if isinstance(value, str):
        return "str@" if "@" in value else "str"
    return type(value).__name__


class Client:
    def __init__(self, cmd, transcript):
        self.proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
        self.log = open(transcript, "a")
        self.next_id = 0
        self.waiting = {}
        self.lock = threading.Lock()
        self.updates = []
        self.summary = {"agent_requests": {}, "update_kinds": {}, "permission_requests": [], "notes": []}
        threading.Thread(target=self.reader, daemon=True).start()

    def write(self, msg):
        line = json.dumps(msg)
        with self.lock:
            self.log.write(json.dumps({"t": time.time(), "dir": "out", "msg": msg}) + "\n")
            self.log.flush()
            self.proc.stdin.write(line + "\n")
            self.proc.stdin.flush()

    def request(self, method, params, wait=True, timeout=900):
        with self.lock:
            self.next_id += 1
            rid = self.next_id
            box = {"event": threading.Event()}
            self.waiting[rid] = box
        self.write({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
        if not wait:
            return box
        return self.await_box(box, method, timeout)

    def await_box(self, box, method, timeout=900):
        if not box["event"].wait(timeout):
            self.summary["notes"].append(f"{method}: no response in {timeout}s")
            return None
        return box.get("msg")

    def notify(self, method, params):
        self.write({"jsonrpc": "2.0", "method": method, "params": params})

    def reader(self):
        for line in self.proc.stdout:
            line = line.strip()
            if not line:
                continue
            try:
                msg = json.loads(line)
            except ValueError:
                self.summary["notes"].append("non-JSON line on stdout")
                continue
            with self.lock:
                self.log.write(json.dumps({"t": time.time(), "dir": "in", "msg": msg}) + "\n")
                self.log.flush()
            if "method" in msg and "id" in msg:
                self.answer(msg)
            elif "method" in msg:
                if msg["method"] == "session/update":
                    kind = msg.get("params", {}).get("update", {}).get("sessionUpdate", "?")
                    self.summary["update_kinds"][kind] = self.summary["update_kinds"].get(kind, 0) + 1
                    self.updates.append(kind)
                else:
                    k = "notify:" + msg["method"]
                    self.summary["agent_requests"][k] = self.summary["agent_requests"].get(k, 0) + 1
            elif "id" in msg and msg["id"] in self.waiting:
                box = self.waiting.pop(msg["id"])
                box["msg"] = msg
                box["event"].set()

    def answer(self, msg):
        method = msg["method"]
        self.summary["agent_requests"][method] = self.summary["agent_requests"].get(method, 0) + 1
        if method == "session/request_permission":
            params = msg.get("params", {})
            call = params.get("toolCall", {})
            options = params.get("options", [])
            kind = call.get("kind", "")
            paths = named_paths(call)
            ok = kind in ALLOW_KINDS and paths and all(inside(x) for x in paths)
            want = "allow_once" if ok else "reject_once"
            chosen = next((o for o in options if o.get("kind") == want), None)
            self.summary["permission_requests"].append({
                "fields": sorted(params.keys()),
                "toolCall_fields": sorted(call.keys()),
                "kind": kind,
                "paths_named": len(paths),
                "paths_inside": sum(1 for x in paths if inside(x)),
                "option_kinds": [o.get("kind") for o in options],
                "answered": want if chosen else "cancelled",
            })
            outcome = {"outcome": "selected", "optionId": chosen["optionId"]} if chosen else {"outcome": "cancelled"}
            self.write({"jsonrpc": "2.0", "id": msg["id"], "result": {"outcome": outcome}})
        else:
            self.write({"jsonrpc": "2.0", "id": msg["id"],
                        "error": {"code": -32601, "message": "not supported by the spike client"}})

    def close(self):
        try:
            self.proc.stdin.close()
        except OSError:
            pass
        try:
            self.proc.wait(timeout=30)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self.summary["exit"] = self.proc.returncode


def result_shape(resp):
    if resp is None:
        return None
    if "error" in resp:
        return {"error": {"code": resp["error"].get("code"), "message_len": len(str(resp["error"].get("message", "")))}}
    return {"result": shape(resp.get("result"))}


def google_model_gate(c, out, session, result):
    """The session id when its model is the Gemini model the owner's approval
    allows, else None, so no prompt is sent."""
    want = os.environ.get("AGY_SPIKE_MODEL", "")
    if not want.lower().startswith("gemini"):
        out["model_gate"] = "refused: AGY_SPIKE_MODEL is not a Gemini model"
        return None
    models = result.get("models") or {}
    current = models.get("currentModelId", "")
    ids = [m.get("modelId", "") for m in models.get("availableModels") or [] if isinstance(m, dict)]
    out["models_offered"] = ids
    if current != want:
        r = c.request("session/set_model", {"sessionId": session, "modelId": want}, timeout=60)
        out["set_model"] = result_shape(r)
        if not r or "error" in r:
            out["model_gate"] = "refused: the session's model is not the approved one and set_model failed"
            return None
    out["model_gate"] = "ok"
    return session


def main():
    sep = sys.argv.index("--")
    args, cmd = sys.argv[1:sep], sys.argv[sep + 1:]
    scenario, transcript = args[0], args[1]
    prompt = args[2] if len(args) > 2 else ""
    c = Client(cmd, transcript)
    out = {"scenario": scenario}
    init = c.request("initialize", {
        "protocolVersion": 1,
        "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False},
        "clientInfo": {"name": "freeside-agy-spike", "version": "0"},
    }, timeout=120)
    out["initialize"] = result_shape(init)
    session = None
    if scenario == "logout":
        # ACP names the method `logout`; the agent advertises it as
        # agentCapabilities.auth.logout. No session is needed.
        caps = ((init or {}).get("result") or {}).get("agentCapabilities", {})
        out["logout_advertised"] = "logout" in (caps.get("auth") or {})
        if out["logout_advertised"]:
            out["logout"] = result_shape(c.request("logout", {}, timeout=60))
        c.close()
        out.update(c.summary)
        print(json.dumps(out, indent=1))
        return
    if init and "result" in init:
        new = c.request("session/new", {"cwd": "/work", "mcpServers": []}, timeout=180)
        out["session/new"] = result_shape(new)
        if new and "result" in new:
            session = new["result"].get("sessionId")
            if scenario != "init":
                session = google_model_gate(c, out, session, new["result"])
    if session and scenario == "prompt":
        r = c.request("session/prompt", {"sessionId": session, "prompt": [{"type": "text", "text": prompt}]})
        out["prompt"] = result_shape(r)
    elif session and scenario == "usage":
        for p in ("/usage", "/credits"):
            r = c.request("session/prompt", {"sessionId": session, "prompt": [{"type": "text", "text": p}]}, timeout=300)
            out["prompt " + p] = result_shape(r)
    elif session and scenario == "full":
        n0 = len(c.updates)
        first = c.request("session/prompt", {"sessionId": session, "prompt": [{"type": "text", "text": prompt}]}, wait=False)
        # Steer once the turn is under way: a second prompt sent mid-turn,
        # after three updates that belong to this turn.
        t0 = time.time()
        while len(c.updates) - n0 < 3 and time.time() - t0 < 120 and not first["event"].is_set():
            time.sleep(0.2)
        out["steer_sent_after_updates"] = len(c.updates) - n0
        out["steer_while_turn_pending"] = not first["event"].is_set()
        steer = c.request("session/prompt", {"sessionId": session, "prompt": [{"type": "text", "text": STEER}]}, wait=False)
        out["prompt"] = result_shape(c.await_box(first, "session/prompt"))
        out["steer"] = result_shape(c.await_box(steer, "session/prompt (steer)"))
        # Cancel: a new prompt, cancelled once its first update arrives.
        n = len(c.updates)
        third = c.request("session/prompt", {"sessionId": session, "prompt": [{"type": "text",
                          "text": "List every file in the repository with a one-line description of each."}]}, wait=False)
        t0 = time.time()
        while len(c.updates) == n and time.time() - t0 < 120:
            time.sleep(0.1)
        c.notify("session/cancel", {"sessionId": session})
        out["cancel"] = result_shape(c.await_box(third, "session/prompt (cancelled)", timeout=120))
        if third.get("msg") and "result" in third["msg"]:
            out["cancel_stopReason"] = third["msg"]["result"].get("stopReason")
        if first.get("msg") and "result" in first["msg"]:
            out["prompt_stopReason"] = first["msg"]["result"].get("stopReason")
    c.close()
    out.update(c.summary)
    print(json.dumps(out, indent=1))


if __name__ == "__main__":
    main()
