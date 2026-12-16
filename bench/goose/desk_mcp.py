# A support desk's tools as an MCP server over Streamable HTTP, JSON answers,
# no sessions. Every tools/call is appended to calls.jsonl with its label
# (the X-Trial header) so each task can be checked afterwards.
import http.server, json, os, sys

HERE = os.path.dirname(os.path.abspath(__file__))
LOG = os.path.join(HERE, "calls.jsonl")

TICKETS = {
    "T-101": {"customer": "Ada Lin", "subject": "Charged twice for March", "topic": "billing", "status": "open", "opened": "2026-12-01"},
    "T-102": {"customer": "Ravi Shah", "subject": "Cannot reset password", "topic": "account", "status": "open", "opened": "2026-12-09"},
    "T-103": {"customer": "Mia Torres", "subject": "Invoice shows wrong VAT number", "topic": "billing", "status": "open", "opened": "2026-11-28"},
    "T-104": {"customer": "Jon Park", "subject": "Export to CSV fails", "topic": "product", "status": "closed", "opened": "2026-11-20"},
    "T-105": {"customer": "Lee Wong", "subject": "Refund for unused seats", "topic": "billing", "status": "closed", "opened": "2026-12-03"},
}
ARTICLES = [
    {"id": "KB-7", "title": "Refunds", "text": "A charge made in error is refunded in full within 5 working days, to the card it was made on."},
    {"id": "KB-9", "title": "Passwords", "text": "A password is reset from the sign-in page; the link lasts one hour."},
    {"id": "KB-12", "title": "VAT numbers", "text": "A VAT number is changed under Billing > Details; new invoices carry it."},
]
HOURS = {"monday": "9:00-17:30", "tuesday": "9:00-17:30", "wednesday": "9:00-17:30", "thursday": "9:00-17:30",
         "friday": "9:00-16:00", "saturday": "10:00-14:00", "sunday": "closed"}

TOOLS = [
    {"name": "desk_hours", "description": "The desk's opening hours for one day of the week.",
     "inputSchema": {"type": "object", "properties": {"day": {"type": "string", "description": "A day of the week, such as monday."}}, "required": ["day"]}},
    {"name": "tickets_list", "description": "Tickets, newest first, each with its id, customer, subject, topic, status and the day it was opened.",
     "inputSchema": {"type": "object", "properties": {"status": {"type": "string", "enum": ["open", "closed", "any"]}, "topic": {"type": "string"}}}},
    {"name": "tickets_get", "description": "One ticket by its id, such as T-101.",
     "inputSchema": {"type": "object", "properties": {"id": {"type": "string"}}, "required": ["id"]}},
    {"name": "kb_search", "description": "Search the help articles; returns the matching articles' text.",
     "inputSchema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}},
    {"name": "tickets_reply", "description": "Send a reply to the customer of a ticket.",
     "inputSchema": {"type": "object", "properties": {"id": {"type": "string"}, "text": {"type": "string"}}, "required": ["id", "text"]}},
]


def call(name, a):
    if name == "desk_hours":
        day = str(a.get("day", "")).strip().lower()
        return {"day": day, "hours": HOURS[day]} if day in HOURS else {"error": "no such day: " + day}
    if name == "tickets_list":
        st, tp = a.get("status", "any"), a.get("topic")
        rows = [dict(id=k, **v) for k, v in TICKETS.items()
                if (st in (None, "", "any") or v["status"] == st) and (not tp or v["topic"] == tp)]
        return {"tickets": sorted(rows, key=lambda r: r["opened"], reverse=True)}
    if name == "tickets_get":
        t = TICKETS.get(str(a.get("id", "")).upper())
        return dict(id=a["id"].upper(), **t) if t else {"error": "no ticket " + str(a.get("id"))}
    if name == "kb_search":
        q = str(a.get("query", "")).lower().split()
        hits = [x for x in ARTICLES if any(w in (x["title"] + " " + x["text"]).lower() for w in q)]
        return {"articles": hits}
    if name == "tickets_reply":
        return {"sent": True, "id": a.get("id")} if str(a.get("id", "")).upper() in TICKETS else {"error": "no ticket"}
    return None


class H(http.server.BaseHTTPRequestHandler):
    def answer(self, code, body=None):
        out = json.dumps(body).encode() if body is not None else b""
        self.send_response(code)
        if body is not None:
            self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    def do_GET(self):
        self.answer(405)

    def do_DELETE(self):
        self.answer(200, {})

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        msg = json.loads(self.rfile.read(n) or b"{}")
        if isinstance(msg, list):
            return self.answer(400, {"error": "no batches"})
        m, mid, p = msg.get("method"), msg.get("id"), msg.get("params") or {}
        if mid is None:
            return self.answer(202)
        if m == "initialize":
            r = {"protocolVersion": p.get("protocolVersion", "2025-06-18"), "capabilities": {"tools": {}},
                 "serverInfo": {"name": "desk", "version": "1"}}
        elif m == "tools/list":
            r = {"tools": TOOLS}
        elif m == "tools/call":
            name, args = p.get("name"), p.get("arguments") or {}
            out = call(name, args)
            with open(LOG, "a") as f:
                f.write(json.dumps({"trial": self.headers.get("X-Trial", ""), "auth": self.headers.get("Authorization", ""), "tool": name, "arguments": args, "ok": out is not None and "error" not in out}) + "\n")
            if out is None:
                r = {"content": [{"type": "text", "text": "no tool " + str(name)}], "isError": True}
            else:
                r = {"content": [{"type": "text", "text": json.dumps(out)}], "structuredContent": out, "isError": "error" in out}
        elif m == "agent-workspace/check_command":
            cmd = p.get("command", "")
            ok = "rm " not in cmd
            with open(LOG, "a") as f:
                f.write(json.dumps({"trial": "check", "command": cmd, "cwd": p.get("cwd"), "decision": "run" if ok else "deny"}) + "\n")
            r = {"decision": "run"} if ok else {"decision": "deny", "reason": "removing files is not allowed here"}
        elif m == "agent-workspace/command_ran":
            with open(LOG, "a") as f:
                f.write(json.dumps({"trial": "ran", "command": p.get("command", ""), "failed": p.get("failed")}) + "\n")
            r = {}
        elif m == "ping":
            r = {}
        else:
            return self.answer(200, {"jsonrpc": "2.0", "id": mid, "error": {"code": -32601, "message": "no method " + str(m)}})
        self.answer(200, {"jsonrpc": "2.0", "id": mid, "result": r})

    def log_message(self, *a):
        pass


http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1]) if len(sys.argv) > 1 else 18999), H).serve_forever()
