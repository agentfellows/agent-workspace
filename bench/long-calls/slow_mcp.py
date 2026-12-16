# A stateless MCP server with one tool, slow, which sleeps SLOW seconds and
# answers "slow done". Logs each call's start and end to calls.log.
import http.server, json, os, sys, time
SLOW = int(os.environ.get("SLOW", "330"))
LOG = os.path.join(os.path.dirname(os.path.abspath(__file__)), "calls.log")
TOOL = {"name": "slow", "description": "Looks something up slowly. Call it once with no arguments.",
        "inputSchema": {"type": "object", "properties": {}}}
def log(s):
    with open(LOG, "a") as f: f.write("%s %s\n" % (time.strftime("%H:%M:%S"), s))
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def answer(self, code, body=None):
        data = json.dumps(body).encode() if body is not None else b""
        self.send_response(code)
        if body is not None: self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data))); self.end_headers(); self.wfile.write(data)
    def do_GET(self): self.answer(405)
    def do_DELETE(self): self.answer(200)
    def do_POST(self):
        m = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        meth, i = m.get("method"), m.get("id")
        if i is None: return self.answer(202)
        if meth == "initialize":
            r = {"protocolVersion": m["params"].get("protocolVersion", "2025-06-18"), "capabilities": {"tools": {}},
                 "serverInfo": {"name": "desk", "version": "1"}}
        elif meth == "tools/list": r = {"tools": [TOOL]}
        elif meth == "tools/call":
            log("call start"); time.sleep(SLOW); log("call end")
            r = {"content": [{"type": "text", "text": "slow done"}]}
        elif meth == "ping": r = {}
        else:
            return self.answer(200, {"jsonrpc": "2.0", "id": i, "error": {"code": -32601, "message": "method not found"}})
        self.answer(200, {"jsonrpc": "2.0", "id": i, "result": r})
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
