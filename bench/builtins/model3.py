"""A scripted stand-in for Anthropic's Messages API, for a live test of a
checked shell. With a shell tool offered (shell, Bash or bash, in that
order), it asks for the scripted commands in turn, then finishes. It logs
the tools offered and each request's tool results."""
import json, sys, uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = sys.argv[2]
SCRIPT = json.load(open(sys.argv[3])) if len(sys.argv) > 3 else [
    "mkdir -p /workspace/data && touch /workspace/data/keep.txt && ls /workspace",
    "rm -rf /workspace/data",
    "ls /workspace/data",
]

def log(entry):
    with open(LOG, "a") as f:
        f.write(json.dumps(entry) + "\n")

def results(messages):
    out = []
    for m in messages:
        if isinstance(m.get("content"), list):
            for b in m["content"]:
                if b.get("type") == "tool_result":
                    c = b.get("content")
                    if isinstance(c, list):
                        c = " ".join(x.get("text", "") for x in c if isinstance(x, dict))
                    out.append({"is_error": b.get("is_error", False), "content": c})
    return out

class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass

    def do_POST(self):
        if self.path.startswith("/tools/"):
            import urllib.request
            data = self.rfile.read(int(self.headers.get("content-length", 0)))
            req = urllib.request.Request("http://127.0.0.1:7492" + self.path, data=data, method="POST",
                headers={"content-type": "application/json", "accept": self.headers.get("accept", "")})
            try:
                r = urllib.request.urlopen(req); out = r.read(); code = r.status
            except urllib.error.HTTPError as e:
                out, code = e.read(), e.code
            self.send_response(code); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out); return
        body = json.loads(self.rfile.read(int(self.headers.get("content-length", 0))) or b"{}")
        if self.path.startswith("/v1/messages/count_tokens"):
            return self.json({"input_tokens": 100})
        tools = [t.get("name") for t in body.get("tools", [])]
        shell = next((n for n in ("shell", "Bash", "bash") if n in tools), None)
        done = results(body.get("messages", []))
        with open(LOG + ".raw", "a") as f: f.write(json.dumps(body) + "\n")
        if tools:
            log({"tools": sorted(tools), "shell": shell, "results_so_far": done})
        step = len(done)
        if shell and step < len(SCRIPT):
            block = {"type": "tool_use", "id": "toolu_" + uuid.uuid4().hex[:20], "name": shell,
                     "input": {"command": SCRIPT[step], "description": "step %d" % (step + 1)}}
            stop = "tool_use"
        else:
            block = {"type": "text", "text": "Done." if shell else "ok"}
            stop = "end_turn"
        msg = {"id": "msg_" + uuid.uuid4().hex[:20], "type": "message", "role": "assistant",
               "model": body.get("model", "stand-in"), "content": [block], "stop_reason": stop,
               "stop_sequence": None, "usage": {"input_tokens": 100, "output_tokens": 20}}
        if not body.get("stream"):
            return self.json(msg)
        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.end_headers()
        def ev(name, data):
            self.wfile.write(("event: %s\ndata: %s\n\n" % (name, json.dumps(data))).encode())
        start = dict(msg, content=[], stop_reason=None, usage={"input_tokens": 100, "output_tokens": 1})
        ev("message_start", {"type": "message_start", "message": start})
        if block["type"] == "tool_use":
            ev("content_block_start", {"type": "content_block_start", "index": 0,
               "content_block": {"type": "tool_use", "id": block["id"], "name": block["name"], "input": {}}})
            ev("content_block_delta", {"type": "content_block_delta", "index": 0,
               "delta": {"type": "input_json_delta", "partial_json": json.dumps(block["input"])}})
        else:
            ev("content_block_start", {"type": "content_block_start", "index": 0,
               "content_block": {"type": "text", "text": ""}})
            ev("content_block_delta", {"type": "content_block_delta", "index": 0,
               "delta": {"type": "text_delta", "text": block["text"]}})
        ev("content_block_stop", {"type": "content_block_stop", "index": 0})
        ev("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None},
           "usage": {"output_tokens": 20}})
        ev("message_stop", {"type": "message_stop"})

    def json(self, obj):
        b = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
