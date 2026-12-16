# Passes Anthropic-style requests to Ollama and logs the tool names each one offers.
import http.server, json, os, urllib.request
LOG = os.path.join(os.path.dirname(os.path.abspath(__file__)), "offered.jsonl")
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        try:
            d = json.loads(body); open(LOG, "a").write(json.dumps({"path": self.path, "tools": [t.get("name") for t in d.get("tools", [])], "system_chars": len(json.dumps(d.get("system", "")))}) + "\n")
        except Exception: pass
        req = urllib.request.Request("http://127.0.0.1:11434" + self.path, data=body, method="POST", headers={k: v for k, v in self.headers.items() if k.lower() not in ("host", "content-length")})
        with urllib.request.urlopen(req, timeout=900) as r:
            self.send_response(r.status)
            for k, v in r.headers.items():
                if k.lower() not in ("transfer-encoding", "connection", "content-length"): self.send_header(k, v)
            self.send_header("Connection", "close"); self.end_headers()
            while chunk := r.read(4096): self.wfile.write(chunk); self.wfile.flush()
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", 11500), H).serve_forever()
