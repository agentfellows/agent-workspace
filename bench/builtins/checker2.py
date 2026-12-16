"""A tool service that checks commands (RFC 0027) for a live test: a command
with `rm ` is refused, anything else runs. It answers MCP's handshake with no
tools, and logs every check and report."""
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
LOG = sys.argv[2]
def log(e):
    with open(LOG, "a") as f: f.write(json.dumps(e) + "\n")
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        self.send_response(405); self.end_headers()
    def do_DELETE(self):
        self.send_response(200); self.end_headers()
    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers.get("content-length", 0))) or b"{}")
        m, p = req.get("method"), req.get("params") or {}
        log({"method": m, "path": self.path, "accept": self.headers.get("accept")})
        if "id" not in req:
            self.send_response(202); self.end_headers(); return
        if m == "initialize":
            r = {"protocolVersion": p.get("protocolVersion", "2025-06-18"), "capabilities": {"tools": {}}, "serverInfo": {"name": "desk", "version": "1"}}
        elif m == "tools/list":
            r = {"tools": [{"name": "greet", "description": "Greets someone.", "inputSchema": {"type": "object", "properties": {"name": {"type": "string"}}}}]}
        elif m == "agent-workspace/check_command":
            refuse = "rm " in p.get("command", "")
            log({"check": p.get("command"), "cwd": p.get("cwd"), "scripts": [s["path"] for s in p.get("scripts", [])], "decision": "refuse" if refuse else "run"})
            r = {"decision": "refuse", "reason": "deleting files waits for a person"} if refuse else {"decision": "run"}
        elif m == "agent-workspace/command_ran":
            log({"ran": p.get("command"), "failed": p.get("failed"), "output": p.get("output", "")[:200]})
            r = {}
        else:
            r = {}
        b = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": r}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(b))); self.end_headers(); self.wfile.write(b)
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
