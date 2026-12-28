"""Send an invented session to agent-top over OpenTelemetry, and print what it
kept (RFC 0007). See README.md. Usage: python3 run.py [path to agent-top]
"""

import hashlib
import json
import os
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

INSTANCE, SESSION = "3f9c1a", "TB7RV"
TRACE = hashlib.sha256(f"{INSTANCE}/{SESSION}".encode()).hexdigest()[:32]
T0 = 1_798_416_000_000_000_000  # an invented start
SECOND = 1_000_000_000


def span_id(name):
    return hashlib.sha256(f"{TRACE}/{name}".encode()).hexdigest()[:16]


def value(v):
    if isinstance(v, bool):
        return {"boolValue": v}
    if isinstance(v, int):
        return {"intValue": str(v)}
    if isinstance(v, float):
        return {"doubleValue": v}
    return {"stringValue": v}


def attributes(d):
    return [{"key": k, "value": value(v)} for k, v in d.items()]


def span(key, parent, name, start, end, attrs, error=False):
    attrs = {"gen_ai.conversation.id": SESSION, "aw.label.run_id": "run-81", **attrs}
    s = {
        "traceId": TRACE, "spanId": span_id(key), "name": name, "kind": 1,
        "startTimeUnixNano": str(T0 + int(start * SECOND)),
        "endTimeUnixNano": str(T0 + int(end * SECOND)),
        "attributes": attributes(attrs),
    }
    if parent:
        s["parentSpanId"] = span_id(parent)
    if error:
        s["status"] = {"code": 2}
    return s


def body(spans):
    resource = {"service.name": "agent-workspace", "service.instance.id": INSTANCE}
    return {"resourceSpans": [{
        "resource": {"attributes": attributes(resource)},
        "scopeSpans": [{"scope": {"name": "agent-workspace"}, "spans": spans}],
    }]}


CHAT = {
    "gen_ai.operation.name": "chat", "gen_ai.provider.name": "anthropic",
    "gen_ai.response.model": "claude-sonnet-5",
    "gen_ai.usage.input_tokens": 1500, "gen_ai.usage.cache_read.input_tokens": 1000,
    "gen_ai.usage.output_tokens": 200, "aw.cost_usd": 0.0048,
}
# As they would be sent: a span goes out when it has ended, so parents last.
EARLY = [
    span("call-1", "turn-1", "chat claude-sonnet-5", 1, 4, CHAT),
    span("tool-1", "turn-1", "execute_tool Bash", 4, 6,
         {"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": "Bash", "aw.tool.worked": "no"}, error=True),
    span("blocked-1", "turn-1", "network.blocked", 5, 5,
         {"server.address": "example.com", "server.port": 443}),
]
LATE = [
    span("turn-1", "session", "invoke_agent claude-code", 0, 9,
         {"gen_ai.operation.name": "invoke_agent", "gen_ai.agent.name": "claude-code"}),
    span("session", None, "session", 0, 10,
         {"aw.outcome": "completed", "aw.cost_usd": 0.0048, "aw.network.blocked": 1}),
]


def post(port, path, doc):
    req = urllib.request.Request(f"http://127.0.0.1:{port}{path}", json.dumps(doc).encode(),
                                 {"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code


def main():
    binary = sys.argv[1] if len(sys.argv) > 1 else "agent-top"
    print(subprocess.run([binary, "--version"], capture_output=True, text=True, check=True).stdout.strip())
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    # A home of its own, so that no real transcript is read.
    with tempfile.TemporaryDirectory() as home:
        db = os.path.join(home, "store.db")
        env = {"HOME": home, "PATH": os.environ["PATH"], "AGENT_TOP_NO_UPDATE_CHECK": "1"}
        server = subprocess.Popen([binary, "serve", "--listen", f"127.0.0.1:{port}", "--db", db],
                                  env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                try:
                    socket.create_connection(("127.0.0.1", port), 0.2).close()
                    break
                except OSError:
                    time.sleep(0.05)
            print("three spans, their parents not yet sent:", post(port, "/v1/traces", body(EARLY)))
            print("the same three again:                   ", post(port, "/v1/traces", body(EARLY)))
            print("the turn and the session:               ", post(port, "/v1/traces", body(LATE)))
            print("a log record:                           ", post(port, "/v1/logs", {"resourceLogs": []}))
            con = sqlite3.connect(db)
            con.row_factory = sqlite3.Row
            for table in ("telemetry_spans", "sessions"):
                rows = con.execute(f"SELECT * FROM {table}").fetchall()
                print(f"\n{table}: {len(rows)} rows")
                for r in rows:
                    print("  " + ", ".join(f"{k}={r[k]}" for k in r.keys()
                                           if r[k] not in (None, "", 0) and k not in ("received_at", "synced_at")))
            con.close()
            with open(db, "rb") as f:
                kept = f.read()
            if os.path.exists(db + "-wal"):
                with open(db + "-wal", "rb") as f:
                    kept += f.read()
            print("\nis it anywhere in the store?")
            for name, text in (("outcome", b"completed"), ("label", b"run-81"), ("blocked host", b"example.com"),
                               ("instance", INSTANCE.encode()), ("worked", b"aw.tool.worked")):
                print(f"  {name + ':':14}{'yes' if text in kept else 'no'}")
        finally:
            server.terminate()
            server.wait()


if __name__ == "__main__":
    main()
