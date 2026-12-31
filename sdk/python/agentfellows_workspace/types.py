"""What the service sends and takes: dicts, with these keys.

Made by `make api` from sdk/go/types.go. Do not change it by hand.
A time is text, such as "2026-12-28T19:44:50Z".
"""

from __future__ import annotations

from typing import Any, NotRequired, TypedDict


class Status:
    """Session statuses."""

    # accepted, not yet running
    CREATED = "created"
    RUNNING = "running"
    # the clock ran out; becomes final when it has ended
    EXPIRED = "expired"
    ENDED = "ended"
    # a warm session between turns (RFC 0032)
    IDLE = "idle"
    # a shared session nobody has joined yet (RFC 0005)
    WAITING = "waiting"
    # accepted by a fleet, and no worker has room yet (RFC 0035)
    QUEUED = "queued"


class Outcome:
    """Session outcomes, set when a session has ended."""

    # the harness exited 0
    COMPLETED = "completed"
    # the harness exited non-zero, or did nothing
    HARNESS_FAILED = "harness_failed"
    # the gateway refused a request over budget
    BUDGET_EXHAUSTED = "budget_exhausted"
    # the duration ran out
    EXPIRED = "expired"
    # revoked through the API
    REVOKED = "revoked"
    # the process running it was stopped
    INTERRUPTED = "interrupted"
    # the session could not be run
    ERROR = "error"
    # a warm session ended while idle; Reason says why (RFC 0032)
    IDLE_ENDED = "idle_ended"
    # nobody joined a shared session by its join_by (RFC 0005)
    NOT_JOINED = "not_joined"


class Code:
    """Error codes."""

    UNAUTHORIZED = "unauthorized"
    NOT_FOUND = "not_found"
    INVALID = "invalid_request"
    CONFLICT = "conflict"
    # the idempotency key was used before for a different request (RFC 0015).
    IDEMPOTENCY_KEY_REUSED = "idempotency_key_reused"
    INTERNAL = "internal"
    UNIMPLEMENTED = "unimplemented"
    # a turn's manifest differs from its session's in a field a turn cannot change (RFC
    # 0032).
    TURN_MISMATCH = "turn_mismatch"
    # every slot is taken. Try again later, or elsewhere (RFC 0035).
    FULL = "full"
    # the service takes no new sessions.
    DRAINING = "draining"
    # the machine that has the session is not connected to the fleet's server now. Try
    # again (RFC 0035).
    UNAVAILABLE = "unavailable"
    # only the owner's key may do this (RFC 0036).
    FORBIDDEN = "forbidden"
    # the budget does not fit under the application's spending cap (RFC 0036).
    SPEND_CAP = "spend_cap"


class Reason:
    """Why a warm session ended while idle, in Session.Reason (RFC 0032)."""

    # its quiet time ran out
    QUIET = "quiet"
    # its life ran out
    LIFE = "life"
    # its owner ended it
    END = "end"
    # another session needed its named workspace
    WORKSPACE = "workspace"
    # the service stopped
    STOPPED = "stopped"


class Webhook:
    """What a webhook is about, in WebhookMessage.Type."""

    # it has a sandbox, and its clock runs
    STARTED = "session.started"
    # a turn of a warm session is over
    IDLE = "session.idle"
    # it is over, with its outcome
    ENDED = "session.ended"


class CreateSessionRequest(TypedDict):
    """CreateSessionRequest starts a headless session: the prompt goes in, the agent
    works alone under the manifest, and the session ends with an outcome.
    """

    # `manifest` is the session manifest, as YAML or JSON text.
    manifest: str
    # `prompt` is the task. Required, except for a shared session, whose manifest has
    # sharing.join and whose participant types instead.
    prompt: NotRequired[str]
    # `join_by` is when a shared session ends if nobody has joined it, at most 7 days
    # ahead. Without it, 24 hours from when it is ready (RFC 0005).
    join_by: NotRequired[str]
    # `output_format` is what the harness prints: text (default), json or stream-json.
    output_format: NotRequired[str]
    # `upstream` names the service's upstream profile the session's model calls go to (RFC
    # 0010); empty is the service's default.
    upstream: NotRequired[str]
    # `labels` are your own names for the session, such as a run ID: at most 16, a key of
    # up to 40 lowercase letters, digits, '_', '.' or '-', a value of up to 200
    # characters. They come back with the session, are in its record and on its telemetry
    # (RFC 0007), and never reach the sandbox. Do not put a person's name or email in
    # them.
    labels: NotRequired[dict[str, str]]
    # `needs` are labels that the worker must have, such as region=eu. Only a fleet has
    # workers to choose between (RFC 0035).
    needs: NotRequired[dict[str, str]]


class Session(TypedDict):
    """Session is a session's current state, derived from its record."""

    id: str
    name: NotRequired[str]
    mode: NotRequired[str]
    status: str
    outcome: NotRequired[str]
    harness_exit_code: NotRequired[int]
    error: NotRequired[str]
    workspace: NotRequired[str]
    created_at: NotRequired[str]
    started_at: NotRequired[str]
    expires_at: NotRequired[str]
    ended_at: NotRequired[str]
    totals: Totals
    budget_exhausted: NotRequired[bool]
    # `unenforced` lists manifest policies the sandbox could not enforce.
    unenforced: NotRequired[list[str]]
    # A warm session's turns (RFC 0032): how many have started, when it ends if no turn
    # comes, when it can take no more, and why it ended when it ended while idle.
    turns: NotRequired[int]
    idle_until: NotRequired[str]
    life_ends_at: NotRequired[str]
    reason: NotRequired[str]
    # `join_by` is when a shared session ends if nobody has joined it.
    join_by: NotRequired[str]
    # `labels` are those the session was created with.
    labels: NotRequired[dict[str, str]]
    # `app` is the application it belongs to, empty for the owner's own (RFC 0036).
    app: NotRequired[str]


class Totals(TypedDict):
    """Totals is what a session has used so far."""

    requests: int
    tokens: int
    cost_usd: float


class Event(TypedDict):
    """Event is one entry in a session's record, as written by Agent Workspace's trusted
    components. The types and payloads are listed in docs/rfcs/0002-event-ledger.md.
    """

    seq: int
    time: str
    session_id: str
    source: str
    type: str
    data: NotRequired[Any]


class EventPage(TypedDict):
    """EventPage is one page of a session's events."""

    events: list[Event]
    # `next` is the seq to pass as after for the next page. It equals the request's after
    # when there were no new events.
    next: int


class SessionList(TypedDict):
    """SessionList is the answer to listing sessions, newest first."""

    sessions: list[Session]


class ShareToken(TypedDict):
    """ShareToken opens a shared session's terminal in a browser (RFC 0005). It is good
    for one session and for no API call.
    """

    token: str
    # `url` is the page to send a person to, or to give the <aw-terminal> element. It
    # holds the token: treat it as the secret it is.
    url: str
    expires_at: str
    # SSH joins from a terminal in place of the `url`. A service without SSH does not have
    # it, nor does a link to watch.
    ssh: NotRequired[SSHJoin]


class SSHJoin(TypedDict):
    """SSHJoin is what a person needs to join a shared session from their own terminal
    (RFC 0005). It is the same invitation as the link beside it: once one is used,
    neither works.
    """

    # `command` is what they run.
    command: str
    # `code` is what they are asked for. Like the link, it is a secret.
    code: str
    # `host_key` is the fingerprint their terminal shows the first time.
    host_key: str


class ValidateRequest(TypedDict):
    """ValidateRequest asks whether a manifest is valid."""

    manifest: str


class ValidateResult(TypedDict):
    """ValidateResult lists every problem with a manifest at once."""

    ok: bool
    errors: NotRequired[list[str]]


class Workspace(TypedDict):
    """Workspace is a named workspace that outlives sessions."""

    name: str
    in_use: bool
    sessions: int
    last_session: NotRequired[str]
    created_at: str
    last_used_at: NotRequired[str]
    repository: NotRequired[str]
    # `size_bytes` is what its files took on disk when a session last ended with it.
    size_bytes: int
    # `app` is the application it belongs to, empty for the owner's own (RFC 0036). Two
    # applications may each have one with the same name.
    app: NotRequired[str]


class WorkspaceList(TypedDict):
    """WorkspaceList is the answer to listing workspaces."""

    workspaces: list[Workspace]


class ErrorBody(TypedDict):
    """ErrorBody is the shape of every error response."""

    error: dict[str, Any]


class CreateTurnRequest(TypedDict):
    """CreateTurnRequest is the body of POST /v1/sessions/{id}/turns: a warm session's
    next turn (RFC 0032). Its manifest may differ from the session's only in name,
    duration, budget, inputs, skills and each tool service's token; the session's
    output format and upstream apply.
    """

    manifest: str
    prompt: str


class Capacity(TypedDict):
    """Capacity is how much room the service has (RFC 0035)."""

    # `slots` is how many sessions it has at once; 0 is no limit, and `free` then says
    # nothing.
    slots: int
    # `used` counts every session that is not over, idle and waiting ones too.
    used: int
    free: int
    # `draining` is true while it takes no new sessions.
    draining: bool
    # `waiting` is how many sessions a fleet has accepted and has no room for yet. Start
    # more machines when it stays above 0.
    waiting: NotRequired[int]


class SetCapacityRequest(TypedDict):
    """SetCapacityRequest is the body of PUT /v1/capacity."""

    draining: bool


class App(TypedDict):
    """App is an application that uses the service with keys of its own (RFC 0036)."""

    name: str
    # `sessions` is how many it may have at once, those that wait included; 0 is no limit.
    sessions: int
    # `cap_usd` is the most its sessions may cost in a calendar month, in UTC; 0 is no
    # cap. With one, each session and turn needs budget.cost_usd.
    cap_usd: float
    # `upstreams` are the upstream profiles its sessions may name. Empty is the service's
    # default one only.
    upstreams: NotRequired[list[str]]
    # `webhook` is the address that is told when its sessions start, are idle and end,
    # with a WebhookMessage.
    webhook: NotRequired[str]
    # `webhook_secret` signs the messages. It is only in the answer to the request that
    # set the address.
    webhook_secret: NotRequired[str]
    keys: list[AppKey]
    created_at: str


class AppKey(TypedDict):
    """AppKey is one of an application's keys, without the key itself: the service does
    not have it.
    """

    number: int
    created_at: str


class NewApp(App):
    """NewApp is an application as it was made, with its first key. The key is not shown
    again.
    """

    key: str


class NewAppKey(AppKey):
    """NewAppKey is a further key of an application. It is not shown again."""

    key: str


class AppList(TypedDict):
    """AppList is the answer to GET /v1/apps."""

    apps: list[App]


class CreateAppRequest(TypedDict):
    """CreateAppRequest is the body of POST /v1/apps."""

    # `name` is up to 63 lowercase letters, digits and dashes. It cannot be changed, or
    # used again after the application was removed.
    name: str
    sessions: NotRequired[int]
    cap_usd: NotRequired[float]
    upstreams: NotRequired[list[str]]
    webhook: NotRequired[str]


class ChangeAppRequest(TypedDict):
    """ChangeAppRequest is the body of PATCH /v1/apps/{name}. What is left out stays as
    it is.
    """

    sessions: NotRequired[int]
    cap_usd: NotRequired[float]
    upstreams: NotRequired[list[str]]
    # `webhook` makes a new secret each time it is set, also to the address it has. "" is
    # none, and what waits to be sent is dropped.
    webhook: NotRequired[str]


class Usage(Totals):
    """Usage is what the sessions of one group used."""

    # `group` is the day, model, application or label's value. It is empty for a session
    # without the label, for the owner's own sessions, and for model calls that a crash
    # cut short: what those cost is a guess, of no model.
    group: str
    # `sessions` is how many used something.
    sessions: int


# UsageReport is the answer to GET /v1/usage.
UsageReport = TypedDict(
    "UsageReport",
    {
        # the first day, in UTC
        "from": str,
        # the day after the last
        "to": str,
        "groups": list[Usage],
        "total": Usage,
    },
)


class JoinCode(TypedDict):
    """JoinCode lets one machine join a fleet, once (RFC 0035)."""

    code: str
    expires_at: str


class Worker(TypedDict):
    """Worker is a machine of a fleet."""

    name: str
    # `online` is whether it is connected now.
    online: bool
    # `draining` is true while the server gives it no new sessions.
    draining: bool
    joined_at: str
    # when it last connected
    connected_at: NotRequired[str]
    # `status` is what it last said about itself. It is not there when it has never
    # connected.
    status: NotRequired[WorkerStatus]


class WorkerStatus(Capacity):
    """WorkerStatus is what a worker says about itself."""

    version: str
    sandbox: str
    os: str
    arch: str
    labels: NotRequired[dict[str, str]]


class WorkerList(TypedDict):
    """WorkerList is the answer to GET /v1/fleet/workers."""

    workers: list[Worker]


class SetWorkerRequest(TypedDict):
    """SetWorkerRequest is the body of PUT /v1/fleet/workers/{name}."""

    draining: bool


class Upstream(TypedDict):
    """Upstream is one of the service's upstream profiles, as GET /v1/upstreams lists
    them: never its credential (RFC 0010).
    """

    name: str
    kind: str
    # `ready` is false when the profile names a key the service does not have.
    ready: bool
    default: NotRequired[bool]


class UpstreamList(TypedDict):
    """UpstreamList is the answer of GET /v1/upstreams."""

    upstreams: list[Upstream]


class WebhookMessage(TypedDict):
    """WebhookMessage is a webhook's body."""

    type: str
    # when it happened
    timestamp: str
    # `data` is the session as it was then. Messages may arrive out of order.
    data: Session
