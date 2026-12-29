import base64
import hashlib
import hmac
import time
import unittest
from unittest import mock

from agentfellows_workspace import WebhookError, read_webhook

SECRET = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"


class WebhookTest(unittest.TestCase):
    def test_the_example_of_the_standard_webhooks_specification(self):
        headers = {
            "Webhook-Id": "msg_p5jXN8AQM9LWM0D4loKWxJek",
            "Webhook-Timestamp": "1614265330",
            "Webhook-Signature": "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=",
        }
        with mock.patch("time.time", return_value=1614265330):
            m = read_webhook(SECRET, headers, b'{"test": 2432232314}')
        self.assertEqual(m, {"test": 2432232314, "id": "msg_p5jXN8AQM9LWM0D4loKWxJek"})

    def test_what_is_not_signed_with_the_secret_or_is_old_is_refused(self):
        body = b'{"type":"session.ended"}'

        def signed(secret, at):
            key = base64.b64decode(secret.removeprefix("whsec_"))
            mac = hmac.new(key, f"msg_1.{at}.".encode() + body, hashlib.sha256).digest()
            return {
                "webhook-id": "msg_1",
                "webhook-timestamp": str(at),
                "webhook-signature": "v1," + base64.b64encode(mac).decode(),
            }

        now = int(time.time())
        good = signed(SECRET, now)
        self.assertEqual(read_webhook(SECRET, good, body)["type"], "session.ended")
        several = {**good, "webhook-signature": "v1,bm90IHRoaXM= v1a,é " + good["webhook-signature"]}
        self.assertEqual(read_webhook(SECRET, several, body)["id"], "msg_1")
        for name, headers, text in [
            ("another secret", signed("whsec_" + "A" * 32, now), body),
            ("another body", good, body + b" "),
            ("another ID", {**good, "webhook-id": "msg_2"}, body),
            ("too old", signed(SECRET, now - 360), body),
            ("from the future", signed(SECRET, now + 360), body),
            ("no time", {**good, "webhook-timestamp": "²"}, body),
            ("no headers", {}, body),
        ]:
            with self.subTest(name), self.assertRaises(WebhookError):
                read_webhook(SECRET, headers, text)


if __name__ == "__main__":
    unittest.main()
