"""The client: one method for each call of the service API."""

from __future__ import annotations

import json
import ssl
import time
import urllib.error
import urllib.request
from collections.abc import Iterator
from http.client import HTTPResponse
from typing import Any
from urllib.parse import quote, urlencode

from .types import (
    App,
    Capacity,
    ChangeAppRequest,
    CreateAppRequest,
    CreateSessionRequest,
    CreateTurnRequest,
    Event,
    EventPage,
    JoinCode,
    NewApp,
    NewAppKey,
    Session,
    ShareToken,
    Upstream,
    UsageReport,
    ValidateResult,
    Worker,
    Workspace,
)


class APIError(Exception):
    """An error answer from the service. code is one of Code."""

    def __init__(self, status: int, code: str, message: str) -> None:
        super().__init__(f"agent-workspace: {code} ({status}): {message}")
        self.status = status
        self.code = code
        self.message = message


class CreatedSession(Session):
    """A session as it was started."""

    # Whether an earlier request with the same idempotency key started it.
    replayed: bool


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """The service sends nobody elsewhere, and the key must not go there."""

    def redirect_request(self, *_: Any) -> None:
        return None


class Client:
    """Calls one Agent Workspace service. Threads may share one.

    timeout is how long the service may be silent, in seconds. It says something at least
    every 15 seconds while a session's events are followed. context is for a certificate
    that no public authority signed: ssl.create_default_context(cafile="ca.pem").

    With asyncio, call it as asyncio.to_thread(client.wait, id).
    """

    def __init__(
        self, base_url: str, api_key: str, *, timeout: float = 60, context: ssl.SSLContext | None = None
    ) -> None:
        self._base = base_url.rstrip("/")
        self._key = api_key
        self._timeout = timeout
        self._opener = urllib.request.build_opener(_NoRedirect, urllib.request.HTTPSHandler(context=context))

    def validate_manifest(self, manifest: str) -> ValidateResult:
        """Checks a manifest, and lists every problem at once."""
        return self._json("POST", "/v1/manifests/validate", body={"manifest": manifest})

    def create_session(
        self, request: CreateSessionRequest, *, idempotency_key: str | None = None
    ) -> CreatedSession:
        """Starts a session, and returns at once, before it has run.

        With an idempotency key the request is safe to repeat: a later one with the same key
        and the same content returns the session that the first one started.
        """
        return self._start("/v1/sessions", request, idempotency_key)

    def create_turn(
        self, id: str, request: CreateTurnRequest, *, idempotency_key: str | None = None
    ) -> CreatedSession:
        """Gives an idle warm session its next turn."""
        return self._start(_session(id, "/turns"), request, idempotency_key)

    def session(self, id: str) -> Session:
        """A session's current state."""
        return self._json("GET", _session(id))

    def sessions(self) -> list[Session]:
        """The sessions, newest first."""
        return self._json("GET", "/v1/sessions")["sessions"]

    def events(self, id: str, *, after: int = 0, turn: int | None = None) -> EventPage:
        """A page of a session's record, of events with a seq greater than after."""
        return self._json("GET", _session(id, "/events"), query={"after": after, "turn": turn})

    def follow(self, id: str, *, after: int = 0, turn: int | None = None) -> Iterator[Event]:
        """A session's events as they are written, until its last one."""
        query = {"after": after, "turn": turn, "follow": 1}
        with self._send("GET", _session(id, "/events"), query=query) as answer:
            kind = ""
            for raw in answer:
                line = raw.decode().rstrip("\n")
                if line.startswith("event: "):
                    kind = line[7:]
                if not line.startswith("data: "):
                    continue
                data = json.loads(line[6:])
                if kind == "error":
                    raise RuntimeError(f"agent-workspace: the stream failed: {data}")
                yield data

    def wait(self, id: str) -> Session:
        """Waits until a session has ended, and returns its final state."""
        now = self.session(id)
        while not now.get("outcome"):
            for _ in self.follow(id):
                pass
            now = self.session(id)
            if not now.get("outcome"):
                time.sleep(0.5)  # the stream was cut before the end
        return now

    def output(self, id: str, *, turn: int | None = None) -> str:
        """What the agent printed. It is the agent's own account, not evidence."""
        with self._send("GET", _session(id, "/output"), query={"turn": turn}) as answer:
            return answer.read().decode(errors="replace")

    def follow_output(self, id: str, *, turn: int | None = None) -> Iterator[bytes]:
        """What the agent prints, as it prints it, until the session is over."""
        # An agent may print nothing for a long time.
        query = {"turn": turn, "follow": 1}
        with self._send("GET", _session(id, "/output"), query=query, may_be_silent=True) as answer:
            while part := answer.read1():
                yield part

    def recording(self, id: str) -> str:
        """A shared session's terminal, as an asciicast v2 file."""
        with self._send("GET", _session(id, "/recording")) as answer:
            return answer.read().decode()

    def revoke(self, id: str) -> None:
        """Stops a session. It ends with outcome revoked: wait to see it end."""
        self._nothing("POST", _session(id, "/revoke"))

    def end_session(self, id: str) -> None:
        """Ends an idle warm session: wait to see it end."""
        self._nothing("POST", _session(id, "/end"))

    def create_join_token(self, id: str) -> ShareToken:
        """A link that lets one person type in a shared session. It works once, within 15
        minutes."""
        return self._json("POST", _session(id, "/join-tokens"))

    def create_observer_token(self, id: str) -> ShareToken:
        """A link to watch a shared session, which works for an hour."""
        return self._json("POST", _session(id, "/observer-tokens"))

    def workspaces(self) -> list[Workspace]:
        """The named workspaces."""
        return self._json("GET", "/v1/workspaces")["workspaces"]

    def delete_workspace(self, name: str) -> None:
        """Deletes a named workspace and its files for good. One that a session holds, an
        idle warm one included, is refused as a conflict: end the session first."""
        self._nothing("DELETE", _path("/v1/workspaces/{}", name))

    def upstreams(self) -> list[Upstream]:
        """The upstream profiles that a session may name."""
        return self._json("GET", "/v1/upstreams")["upstreams"]

    def usage(
        self, *, first: str | None = None, to: str | None = None, group_by: str | None = None
    ) -> UsageReport:
        """Adds up what sessions used, this month if no days are given.

        first is the first day and to the day after the last, such as "2026-12-31". group_by
        is day, model, app or label:NAME.
        """
        return self._json("GET", "/v1/usage", query={"from": first, "to": to, "group_by": group_by})

    def capacity(self) -> Capacity:
        """How much room there is."""
        return self._json("GET", "/v1/capacity")

    # The rest needs the owner's key.

    def set_draining(self, draining: bool) -> Capacity:
        """Has the service take no new sessions, or take them again."""
        return self._json("PUT", "/v1/capacity", body={"draining": draining})

    def create_app(self, request: CreateAppRequest) -> NewApp:
        """Adds an application. Its key is in the answer, and is not shown again."""
        return self._json("POST", "/v1/apps", body=request)

    def apps(self) -> list[App]:
        """The applications, by name."""
        return self._json("GET", "/v1/apps")["apps"]

    def change_app(self, name: str, request: ChangeAppRequest) -> App:
        """Changes what is set in the request."""
        return self._json("PATCH", _path("/v1/apps/{}", name), body=request)

    def remove_app(self, name: str) -> None:
        """Removes an application: its keys stop working, and its sessions end as revoked."""
        self._nothing("DELETE", _path("/v1/apps/{}", name))

    def create_app_key(self, name: str) -> NewAppKey:
        """A second key for an application, to replace the first with."""
        return self._json("POST", _path("/v1/apps/{}/keys", name))

    def drop_app_key(self, name: str, number: int) -> None:
        """Has a key stop working."""
        self._nothing("DELETE", _path("/v1/apps/{}/keys/{}", name, number))

    # Only a fleet's server answers these.

    def create_join_code(self) -> JoinCode:
        """A code with which one machine can join the fleet."""
        return self._json("POST", "/v1/fleet/join-codes")

    def workers(self) -> list[Worker]:
        """The fleet's machines."""
        return self._json("GET", "/v1/fleet/workers")["workers"]

    def set_worker_draining(self, name: str, draining: bool) -> None:
        """Has the server give a worker no new sessions, or give it some again."""
        self._nothing("PUT", _path("/v1/fleet/workers/{}", name), body={"draining": draining})

    def remove_worker(self, name: str) -> None:
        """Takes a worker out of the fleet at once."""
        self._nothing("DELETE", _path("/v1/fleet/workers/{}", name))

    def _start(self, path: str, body: Any, key: str | None) -> CreatedSession:
        with self._send("POST", path, body=body, idempotency_key=key) as answer:
            started: CreatedSession = json.load(answer)
            started["replayed"] = answer.headers.get("Idempotent-Replayed") == "true"
            return started

    def _json(self, method: str, path: str, **more: Any) -> Any:
        with self._send(method, path, **more) as answer:
            return json.load(answer)

    def _nothing(self, method: str, path: str, **more: Any) -> None:
        with self._send(method, path, **more) as answer:
            answer.read()

    def _send(
        self,
        method: str,
        path: str,
        *,
        query: dict[str, Any] | None = None,
        body: Any = None,
        idempotency_key: str | None = None,
        may_be_silent: bool = False,
    ) -> HTTPResponse:
        given = {name: value for name, value in (query or {}).items() if value is not None}
        url = self._base + path + ("?" + urlencode(given) if given else "")
        request = urllib.request.Request(url, method=method)
        request.add_header("Authorization", f"Bearer {self._key}")
        if body is not None:
            request.data = json.dumps(body).encode()
            request.add_header("Content-Type", "application/json")
        if idempotency_key is not None:
            request.add_header("Idempotency-Key", idempotency_key)
        try:
            return self._opener.open(request, timeout=None if may_be_silent else self._timeout)
        except urllib.error.HTTPError as answer:
            with answer:
                try:
                    said = json.load(answer)["error"]
                    code, message = said["code"], said["message"]
                except (ValueError, KeyError, TypeError):
                    code, message = "internal", str(answer.reason)
            raise APIError(answer.code, code, message) from None


def _path(form: str, *values: str | int) -> str:
    """Puts values in a path, so that none can change which address it is."""
    return form.format(*(quote(str(v), safe="") for v in values))


def _session(id: str, rest: str = "") -> str:
    return _path("/v1/sessions/{}", id) + rest
