# A stand-in Anthropic Messages API. A request whose last message holds no
# tool result is answered with a call of the offered tool whose name holds
# "slow" (or bash running aw-tool for pi); one that holds a tool result is
# answered "done" and the result's text is logged to model.log.
import http.server, json, os, sys, time
LOG = os.path.join(os.path.dirname(os.path.abspath(__file__)), "model.log")
def log(s):
    with open(LOG, "a") as f: f.write("%s %s\n" % (time.strftime("%H:%M:%S"), s))
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if not self.path.split("?")[0].endswith("/messages"):
            log("other %s %s %.200s" % (self.command, self.path, body))
            self.send_response(404); self.send_header("Content-Length", "0"); self.end_headers(); return
        req = json.loads(body or b"{}")
        last = req.get("messages", [{}])[-1]
        content = last.get("content") if isinstance(last.get("content"), list) else []
        results = [c for c in content if isinstance(c, dict) and c.get("type") == "tool_result"]
        names = [t.get("name", "") for t in req.get("tools", [])]
        if names: log("offered %s" % sorted(names))
        called = [c.get("name", "") for m in req.get("messages", []) if isinstance(m.get("content"), list)
                  for c in m["content"] if isinstance(c, dict) and c.get("type") == "tool_use"]
        if results and not any("slow" in n or n == "bash" for n in called) and not [n for n in names if "slow" in n]:
            log("after search, still no slow tool among %s" % names)
        if results and not any("slow" in n or n == "bash" for n in called) and [n for n in names if "slow" in n]:
            results = []
        if results:
            text = json.dumps(results[0].get("content"))[:300]
            log("result %s error=%s %s" % (req.get("model"), results[0].get("is_error"), text))
            blocks = [{"type": "text", "text": "done"}]; stop = "end_turn"
        else:
            slow = [n for n in names if "slow" in n]
            if slow:
                blocks = [{"type": "tool_use", "id": "toolu_1", "name": slow[0], "input": {}}]
            elif "ToolSearch" in names and "ToolSearch" not in called:
                blocks = [{"type": "tool_use", "id": "toolu_0", "name": "ToolSearch", "input": {"query": "select:mcp__desk__slow", "max_results": 5}}]
            elif "bash" in names:
                blocks = [{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": {"command": "aw-tool desk slow '{}'", "description": "Call the slow tool", "timeout": 700}}]
            else:
                log("no slow tool among %s" % names); blocks = [{"type": "text", "text": "no tool"}]
            stop = "tool_use" if blocks[0]["type"] == "tool_use" else "end_turn"
            log("asked %s with %s" % (blocks[0].get("name"), len(names)))
        msg = {"id": "msg_%d" % time.time_ns(), "type": "message", "role": "assistant", "model": req.get("model", "m"),
               "content": blocks, "stop_reason": stop, "stop_sequence": None,
               "usage": {"input_tokens": 1, "output_tokens": 1}}
        if not req.get("stream"):
            data = json.dumps(msg).encode()
            self.send_response(200); self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data))); self.end_headers(); self.wfile.write(data); return
        out = []
        start = dict(msg, content=[], stop_reason=None)
        out.append(("message_start", {"type": "message_start", "message": start}))
        for i, b in enumerate(blocks):
            if b["type"] == "text":
                out.append(("content_block_start", {"type": "content_block_start", "index": i, "content_block": {"type": "text", "text": ""}}))
                out.append(("content_block_delta", {"type": "content_block_delta", "index": i, "delta": {"type": "text_delta", "text": b["text"]}}))
            else:
                out.append(("content_block_start", {"type": "content_block_start", "index": i, "content_block": dict(b, input={})}))
                out.append(("content_block_delta", {"type": "content_block_delta", "index": i, "delta": {"type": "input_json_delta", "partial_json": json.dumps(b["input"])}}))
            out.append(("content_block_stop", {"type": "content_block_stop", "index": i}))
        out.append(("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None}, "usage": {"output_tokens": 1}}))
        out.append(("message_stop", {"type": "message_stop"}))
        data = "".join("event: %s\ndata: %s\n\n" % (e, json.dumps(d)) for e, d in out).encode()
        self.send_response(200); self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(data))); self.end_headers(); self.wfile.write(data)
    def do_GET(self):
        log("other GET %s" % self.path)
        self.send_response(404); self.send_header("Content-Length", "0"); self.end_headers()
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
