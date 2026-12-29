"""A small web application that gives each visitor an agent of their own.

It uses only the public API. docs/building-an-application.md explains it, and says how to
run it.
"""

import json
import os
import secrets
import threading
from http.cookies import SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from agentfellows_workspace import APIError, Client, Code, WebhookError, read_webhook

HERE = Path(__file__).parent
AW_URL = os.environ.get("AW_URL", "http://127.0.0.1:7171")
WEBHOOK_SECRET = os.environ["AW_WEBHOOK_SECRET"]
client = Client(AW_URL, os.environ["AW_APP_KEY"])

# What each visitor has: {"id", "link", "result"}. A real application keeps this in its
# database.
visitors: dict[str, dict] = {}
lock = threading.Lock()


def start(visitor: str) -> dict:
    """Starts a session for a visitor, and makes the link to its terminal."""
    with lock:
        mine = visitors.get(visitor)
    if mine and not mine["result"]:
        return mine  # one at a time
    session = client.create_session(
        {
            "manifest": (HERE / "session.yaml").read_text(),
            # The webhook brings this back. It is an ID, and never a name or an email.
            "labels": {"visitor": visitor},
        }
    )
    link = client.create_join_token(session["id"])["url"]
    with lock:
        visitors[visitor] = {"id": session["id"], "link": link, "result": None}
        return visitors[visitor]


def told(message: dict) -> None:
    """Keeps a session's result. The same message may come twice, which changes nothing."""
    session = message["data"]
    if message["type"] != "session.ended":
        return
    with lock:
        mine = visitors.get(session.get("labels", {}).get("visitor", ""))
        if mine and mine["id"] == session["id"]:
            mine["result"] = {
                "outcome": session["outcome"],
                "requests": session["totals"]["requests"],
                "cost_usd": session["totals"]["cost_usd"],
            }


class Handler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        if self.path == "/":
            page = (HERE / "page.html").read_text().replace("AW_URL", AW_URL)
            # Lax: another site's page cannot start a session in the visitor's name.
            visitor = self.visitor() or secrets.token_hex(16)
            cookie = f"visitor={visitor}; HttpOnly; SameSite=Lax; Path=/"
            self.answer(200, page.encode(), "text/html; charset=utf-8", {"Set-Cookie": cookie})
        elif self.path == "/mine":
            with lock:
                self.json(200, visitors.get(self.visitor(), {}))
        else:
            self.json(404, {"error": "there is no such page"})

    def do_POST(self) -> None:
        if self.path == "/webhook":
            self.webhook()
        elif self.path == "/start" and self.visitor():
            try:
                self.json(200, start(self.visitor()))
            except APIError as e:
                busy = e.code in (Code.FULL, Code.SPEND_CAP, Code.DRAINING)
                print("could not start a session:", e)
                self.json(503, {"error": "all agents are taken, try later" if busy else "something is wrong"})
        else:
            self.json(404, {"error": "there is no such page"})

    def webhook(self) -> None:
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        try:
            message = read_webhook(WEBHOOK_SECRET, self.headers, body)
        except WebhookError:
            self.json(401, {"error": "not from the service"})
            return
        told(message)
        self.json(200, {})

    def visitor(self) -> str:
        cookie = SimpleCookie(self.headers.get("Cookie", "")).get("visitor")
        return cookie.value if cookie else ""

    def json(self, status: int, value: object) -> None:
        self.answer(status, json.dumps(value).encode(), "application/json", {})

    def answer(self, status: int, body: bytes, kind: str, headers: dict[str, str]) -> None:
        self.send_response(status)
        for name, value in {"Content-Type": kind, "Content-Length": str(len(body)), **headers}.items():
            self.send_header(name, value)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_: object) -> None:
        pass


if __name__ == "__main__":
    at = ("127.0.0.1", int(os.environ.get("PORT", "8000")))
    server = ThreadingHTTPServer(at, Handler)  # listens from here on
    print(f"open http://{at[0]}:{at[1]}")
    server.serve_forever()
