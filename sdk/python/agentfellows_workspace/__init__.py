"""Client for Agent Workspace's service API.

from agentfellows_workspace import Client

client = Client("http://127.0.0.1:7171", key)
session = client.create_session({"manifest": manifest, "prompt": "Summarise the open issues"})
session = client.wait(session["id"])
print(session["outcome"], client.output(session["id"]))
"""

from .client import APIError, Client, CreatedSession
from .types import *  # every type and constant of the API
from .webhook import ReceivedWebhook, WebhookError, read_webhook

__all__ = [
    "APIError",
    "App",
    "AppKey",
    "Capacity",
    "ChangeAppRequest",
    "Client",
    "Code",
    "CreateAppRequest",
    "CreateSessionRequest",
    "CreateTurnRequest",
    "CreatedSession",
    "Event",
    "EventPage",
    "JoinCode",
    "NewApp",
    "NewAppKey",
    "Outcome",
    "Reason",
    "ReceivedWebhook",
    "Session",
    "ShareToken",
    "Status",
    "Totals",
    "Upstream",
    "Usage",
    "UsageReport",
    "ValidateResult",
    "Webhook",
    "WebhookError",
    "WebhookMessage",
    "Worker",
    "WorkerStatus",
    "Workspace",
    "read_webhook",
]
