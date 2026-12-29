"""This client against the real service, which internal/testservice starts."""

import json
import queue
import subprocess
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

from agentfellows_workspace import APIError, Client, Code, Outcome, Webhook, WebhookError, read_webhook

MANIFEST = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"


class ClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        repo = Path(__file__).parents[3]
        cls.service = subprocess.Popen(
            ["go", "run", "./internal/testservice"], cwd=repo, stdin=subprocess.PIPE, stdout=subprocess.PIPE
        )
        at = json.loads(cls.service.stdout.readline())
        cls.url = at["url"]
        cls.owner = Client(cls.url + "/", at["key"])
        cls.site = Client(cls.url, cls.owner.create_app({"name": "site", "cap_usd": 50})["key"])

    @classmethod
    def tearDownClass(cls):
        cls.service.communicate()  # closes its input, and waits

    def refused(self, code, status, call, *args, **kwargs):
        with self.assertRaises(APIError) as caught:
            call(*args, **kwargs)
        self.assertEqual((caught.exception.code, caught.exception.status), (code, status))

    def test_a_session_runs_and_its_record_and_output_are_read(self):
        site = self.site
        s = site.create_session({"manifest": MANIFEST, "prompt": "hello ✓", "labels": {"customer": "c-81"}})
        self.assertEqual((s["replayed"], s["app"]), (False, "site"))
        events = list(site.follow(s["id"]))
        self.assertEqual([e["seq"] for e in events], list(range(1, len(events) + 1)))
        self.assertEqual(events[0]["type"], "session.created")
        self.assertEqual(events[0]["data"]["labels"], {"customer": "c-81"})

        ended = site.wait(s["id"])
        self.assertEqual((ended["outcome"], ended["totals"]["tokens"]), (Outcome.COMPLETED, 1500))
        self.assertEqual(site.output(s["id"]), "got: hello ✓\n")
        self.assertEqual(b"".join(site.follow_output(s["id"])).decode(), "got: hello ✓\n")
        self.assertEqual(len(site.events(s["id"], after=1)["events"]), len(events) - 1)
        self.assertIn(s["id"], [one["id"] for one in site.sessions()])

        used = site.usage(group_by="label:customer")
        self.assertEqual({g["group"]: g["tokens"] for g in used["groups"]}["c-81"], 1500)

    def test_an_idempotency_key_returns_the_same_session(self):
        request = {"manifest": MANIFEST, "prompt": "hello"}
        first = self.site.create_session(request, idempotency_key="job-1")
        again = self.site.create_session(request, idempotency_key="job-1")
        self.assertEqual(again["id"], first["id"])
        self.assertEqual((first["replayed"], again["replayed"]), (False, True))
        other = {**request, "prompt": "other"}
        self.refused(
            Code.IDEMPOTENCY_KEY_REUSED, 422, self.site.create_session, other, idempotency_key="job-1"
        )

    def test_a_session_is_stopped(self):
        s = self.site.create_session({"manifest": MANIFEST, "prompt": "please sleep"})
        for event in self.site.follow(s["id"]):
            if event["type"] == "budget.consumed":
                break  # the connection closes
        self.site.revoke(s["id"])
        self.assertEqual(self.site.wait(s["id"])["outcome"], Outcome.REVOKED)

    def test_what_the_service_refuses_is_an_error_with_its_code(self):
        self.refused(Code.NOT_FOUND, 404, self.site.session, "no/such?one")
        self.refused(Code.UNAUTHORIZED, 401, Client(self.url, "wrong").sessions)
        self.refused(Code.FORBIDDEN, 403, self.site.apps)
        dear = {"manifest": MANIFEST.replace("1}", "51}"), "prompt": "x"}
        self.refused(Code.SPEND_CAP, 402, self.site.create_session, dear)
        with self.assertRaises(APIError):
            Client(self.url + "/nothing", "k").capacity()
        result = self.site.validate_manifest("version: 1\nname: a\n")
        self.assertTrue(not result["ok"] and result["errors"])

    def test_the_owner_manages_applications(self):
        owner = self.owner
        app = owner.create_app({"name": "desk", "sessions": 2})
        second = owner.create_app_key("desk")
        owner.drop_app_key("desk", 1)
        self.refused(Code.UNAUTHORIZED, 401, Client(self.url, app["key"]).capacity)
        self.assertEqual(Client(self.url, second["key"]).capacity()["slots"], 2)
        self.assertEqual(owner.change_app("desk", {"sessions": 3})["sessions"], 3)
        owner.remove_app("desk")
        self.assertNotIn("desk", [a["name"] for a in owner.apps()])
        self.assertTrue(owner.set_draining(True)["draining"])
        self.assertFalse(owner.set_draining(False)["draining"])

    def test_a_webhook_of_the_service_is_read(self):
        got = queue.Queue()
        secret = ""

        class Receiver(BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers["Content-Length"]))
                try:
                    got.put(read_webhook(secret, self.headers, body))
                except WebhookError as e:
                    got.put(e)
                self.send_response(204)
                self.end_headers()

            def log_message(self, *_):
                pass

        with HTTPServer(("127.0.0.1", 0), Receiver) as receiver:
            threading.Thread(target=receiver.serve_forever, daemon=True).start()
            app = self.owner.create_app(
                {"name": "told", "webhook": f"http://127.0.0.1:{receiver.server_port}/"}
            )
            secret = app["webhook_secret"]
            s = Client(self.url, app["key"]).create_session({"manifest": MANIFEST, "prompt": "hello"})
            while (m := got.get(timeout=20))["type"] != Webhook.ENDED:
                pass
            receiver.shutdown()
        self.assertTrue(m["id"].startswith("msg_"))
        self.assertEqual((m["data"]["id"], m["data"]["outcome"]), (s["id"], Outcome.COMPLETED))


if __name__ == "__main__":
    unittest.main()
