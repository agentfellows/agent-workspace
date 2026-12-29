"""Checking the messages that the service sends to an application."""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import time
from collections.abc import Mapping

from .types import WebhookMessage

# How old a message may be, in seconds, or how far ahead of this machine's clock. An old
# one may be sent again by someone who has seen it.
_MAX_AGE = 5 * 60


class WebhookError(Exception):
    """A message is not to be trusted: not signed with this secret, or too old."""

    def __init__(self) -> None:
        super().__init__("agent-workspace: not a webhook signed with this secret, or too old")


class ReceivedWebhook(WebhookMessage):
    """A message that was checked."""

    # The same each time the message is sent. One may arrive twice, so keep the IDs of
    # those you have dealt with.
    id: str


def read_webhook(secret: str, headers: Mapping[str, str], body: bytes) -> ReceivedWebhook:
    """Checks that a request to your webhook's address comes from the service, and returns
    its message. Raises WebhookError if it does not.

    body is the request's body as it arrived: not parsed, and not written again. secret is
    what `aw app set --webhook` printed. Answer with a 2xx status once you have dealt with
    the message. Any other has the service send it again later.
    """
    given = {name.lower(): value for name, value in headers.items()}
    id, at = given.get("webhook-id", ""), given.get("webhook-timestamp", "")
    if not id or not (at.isascii() and at.isdigit()) or abs(time.time() - int(at)) > _MAX_AGE:
        raise WebhookError
    key = base64.b64decode(secret.removeprefix("whsec_"))
    mac = hmac.new(key, f"{id}.{at}.".encode() + body, hashlib.sha256).digest()
    want = b"v1," + base64.b64encode(mac)
    # There may be several, while a secret is being replaced.
    for signature in given.get("webhook-signature", "").split():
        if hmac.compare_digest(signature.encode(), want):
            message: ReceivedWebhook = json.loads(body)
            message["id"] = id
            return message
    raise WebhookError
