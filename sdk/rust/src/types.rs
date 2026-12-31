//! The service API's wire format, as the Go SDK's `types.go` defines it.
//! Times are RFC 3339 text, as sent.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::Value;

/// Session statuses.
pub mod status {
    /// Accepted, not yet running.
    pub const CREATED: &str = "created";
    pub const RUNNING: &str = "running";
    /// The clock ran out; becomes final when it has ended.
    pub const EXPIRED: &str = "expired";
    pub const ENDED: &str = "ended";
    /// A warm session between turns (RFC 0032).
    pub const IDLE: &str = "idle";
    /// A shared session nobody has joined yet (RFC 0005).
    pub const WAITING: &str = "waiting";
    /// Accepted by a fleet, and no worker has room yet (RFC 0035).
    pub const QUEUED: &str = "queued";
}

/// Session outcomes, set when a session has ended.
pub mod outcome {
    /// The harness exited 0.
    pub const COMPLETED: &str = "completed";
    /// The harness exited non-zero.
    pub const HARNESS_FAILED: &str = "harness_failed";
    /// The gateway refused a request over budget.
    pub const BUDGET_EXHAUSTED: &str = "budget_exhausted";
    /// The duration ran out.
    pub const EXPIRED: &str = "expired";
    /// Revoked through the API.
    pub const REVOKED: &str = "revoked";
    /// The process running it was stopped.
    pub const INTERRUPTED: &str = "interrupted";
    /// The session could not be run.
    pub const ERROR: &str = "error";
    /// A warm session ended while idle; its `reason` says why (RFC 0032).
    pub const IDLE_ENDED: &str = "idle_ended";
    /// Nobody joined a shared session by its `join_by` (RFC 0005).
    pub const NOT_JOINED: &str = "not_joined";
}

/// Why a warm session ended while idle, in [`Session::reason`] (RFC 0032).
pub mod reason {
    /// Its quiet time ran out.
    pub const QUIET: &str = "quiet";
    /// Its life ran out.
    pub const LIFE: &str = "life";
    /// Its owner ended it.
    pub const END: &str = "end";
    /// Another session needed its named workspace.
    pub const WORKSPACE: &str = "workspace";
    /// The service stopped.
    pub const STOPPED: &str = "stopped";
}

/// Error codes in error responses.
pub mod code {
    pub const UNAUTHORIZED: &str = "unauthorized";
    pub const NOT_FOUND: &str = "not_found";
    pub const INVALID: &str = "invalid_request";
    pub const CONFLICT: &str = "conflict";
    /// The idempotency key was used before for a different request.
    pub const IDEMPOTENCY_KEY_REUSED: &str = "idempotency_key_reused";
    pub const INTERNAL: &str = "internal";
    pub const UNIMPLEMENTED: &str = "unimplemented";
    /// Every slot is taken. Try again later, or elsewhere (RFC 0035).
    pub const FULL: &str = "full";
    /// The service takes no new sessions.
    pub const DRAINING: &str = "draining";
    /// The machine that has the session is not connected to the fleet's server
    /// now. Try again.
    pub const UNAVAILABLE: &str = "unavailable";
    /// Only the owner's key may do this (RFC 0036).
    pub const FORBIDDEN: &str = "forbidden";
    /// The budget does not fit under the application's spending cap (RFC 0036).
    pub const SPEND_CAP: &str = "spend_cap";
    /// A turn's manifest differs from its session's in a field a turn
    /// cannot change (RFC 0032).
    pub const TURN_MISMATCH: &str = "turn_mismatch";
}

/// Starts a headless session: the prompt goes in, the agent works alone
/// under the manifest, and the session ends with an outcome.
#[derive(Clone, Debug, Default, Serialize)]
pub struct CreateSessionRequest {
    /// The session manifest, as YAML or JSON text.
    pub manifest: String,
    /// The task. Required, except for a shared session, whose manifest has
    /// `sharing.join` and whose participant types instead.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub prompt: String,
    /// When a shared session ends if nobody has joined it, as RFC 3339 text,
    /// at most 7 days ahead. `None` is 24 hours from when it is ready.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub join_by: Option<String>,
    /// What the harness prints: text (the default), json or stream-json.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub output_format: String,
    /// The service's upstream profile the session's model calls go to
    /// (RFC 0010); empty is the service's default.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub upstream: String,
    /// Your own names for the session, such as a run ID: at most 16, a key
    /// of up to 40 lowercase letters, digits, `_`, `.` or `-`, a value of up
    /// to 200 characters. They come back with the session, are in its record
    /// and on its telemetry (RFC 0007), and never reach the sandbox. Do not
    /// put a person's name or email in them.
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub labels: BTreeMap<String, String>,
    /// Labels that the worker must have, such as `region` = `eu`. Only a
    /// fleet has workers to choose between (RFC 0035).
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub needs: BTreeMap<String, String>,
    /// If set, makes the request safe to repeat: a later request with the
    /// same key and the same content returns the session the first one
    /// created. Sent as the Idempotency-Key header, not in the body.
    #[serde(skip)]
    pub idempotency_key: Option<String>,
}

/// A warm session's next turn (RFC 0032). The manifest may differ from
/// the session's only in name, duration, budget, inputs, skills and each
/// tool service's token; the session's output format and upstream apply.
#[derive(Clone, Debug, Default, Serialize)]
pub struct CreateTurnRequest {
    pub manifest: String,
    pub prompt: String,
    /// If set, makes the request safe to repeat: a repeat returns the
    /// session with the turn the first request started. Sent as the
    /// Idempotency-Key header, not in the body.
    #[serde(skip)]
    pub idempotency_key: Option<String>,
}

/// A session's current state, derived from its record.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct Session {
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub mode: String,
    pub status: String,
    #[serde(default)]
    pub outcome: String,
    pub harness_exit_code: Option<i32>,
    #[serde(default)]
    pub error: String,
    #[serde(default)]
    pub workspace: String,
    pub created_at: Option<String>,
    pub started_at: Option<String>,
    pub expires_at: Option<String>,
    pub ended_at: Option<String>,
    pub totals: Totals,
    #[serde(default)]
    pub budget_exhausted: bool,
    /// Manifest policies the sandbox could not enforce.
    #[serde(default)]
    pub unenforced: Vec<String>,
    /// A warm session's turns so far (RFC 0032); 0 for one recorded before
    /// turns existed.
    #[serde(default)]
    pub turns: i64,
    /// When an idle warm session ends if no turn comes.
    pub idle_until: Option<String>,
    /// When a warm session can take no more turns.
    pub life_ends_at: Option<String>,
    /// Why a warm session ended while idle: one of [`reason`].
    #[serde(default)]
    pub reason: String,
    /// When a shared session ends if nobody has joined it.
    pub join_by: Option<String>,
    /// Those the session was created with.
    #[serde(default)]
    pub labels: BTreeMap<String, String>,
    /// The application it belongs to, empty for the owner's own (RFC 0036).
    #[serde(default)]
    pub app: String,
    /// Set by `create_session` when the request repeated an earlier one with
    /// the same idempotency key, and this is the session that one created.
    #[serde(skip)]
    pub replayed: bool,
}

impl Session {
    /// Whether the session has finished. Its outcome is then set.
    pub fn ended(&self) -> bool {
        !self.outcome.is_empty()
    }
}

/// Opens a shared session's terminal in a browser (RFC 0005). It is good for
/// one session and for no API call.
#[derive(Clone, Debug, Deserialize)]
pub struct ShareToken {
    pub token: String,
    /// The page to send a person to, or to give the `<aw-terminal>` element.
    /// It holds the token: treat it as the secret it is.
    pub url: String,
    pub expires_at: String,
}

/// What a session has used so far.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct Totals {
    pub requests: i64,
    pub tokens: i64,
    pub cost_usd: f64,
}

/// One entry in a session's record, written by Agent Workspace's trusted
/// components.
#[derive(Clone, Debug, Deserialize)]
pub struct Event {
    pub seq: i64,
    pub time: String,
    pub session_id: String,
    pub source: String,
    #[serde(rename = "type")]
    pub kind: String,
    /// The event's payload, if it has one.
    #[serde(default)]
    pub data: Option<Value>,
}

/// One page of a session's events.
#[derive(Clone, Debug, Deserialize)]
pub struct EventPage {
    pub events: Vec<Event>,
    /// The seq to pass as `after` for the next page. It equals the request's
    /// `after` when there were no new events.
    pub next: i64,
}

#[derive(Deserialize)]
pub(crate) struct SessionList {
    pub sessions: Vec<Session>,
}

/// Every problem with a manifest at once.
#[derive(Clone, Debug, Deserialize)]
pub struct ValidateResult {
    pub ok: bool,
    #[serde(default)]
    pub errors: Vec<String>,
}

/// A named workspace that outlives sessions.
#[derive(Clone, Debug, Deserialize)]
pub struct Workspace {
    pub name: String,
    pub in_use: bool,
    pub sessions: i64,
    #[serde(default)]
    pub last_session: String,
    pub created_at: String,
    pub last_used_at: Option<String>,
    #[serde(default)]
    pub repository: String,
    /// What its files took on disk when a session last ended with it.
    #[serde(default)]
    pub size_bytes: i64,
    /// The application it belongs to, empty for the owner's own (RFC 0036).
    #[serde(default)]
    pub app: String,
}

#[derive(Deserialize)]
pub(crate) struct WorkspaceList {
    pub workspaces: Vec<Workspace>,
}

/// One of the service's upstream profiles (RFC 0010): never its key.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct Upstream {
    pub name: String,
    pub kind: String,
    /// False when the profile names a key the service does not have.
    pub ready: bool,
    #[serde(default)]
    pub default: bool,
}

/// How much room the service has (RFC 0035).
#[derive(Clone, Debug, Deserialize)]
pub struct Capacity {
    /// How many sessions it has at once; 0 is no limit, and `free` then says
    /// nothing.
    pub slots: i64,
    /// Every session that is not over, idle and waiting ones too.
    pub used: i64,
    pub free: i64,
    /// Whether it takes no new sessions now.
    pub draining: bool,
    /// How many sessions a fleet has accepted and has no room for yet.
    #[serde(default)]
    pub waiting: i64,
}

#[derive(Deserialize)]
pub(crate) struct UpstreamList {
    pub upstreams: Vec<Upstream>,
}

/// What the sessions of one group used.
#[derive(Clone, Debug, Deserialize)]
pub struct Usage {
    /// The day, model, application or label's value. Empty for a session
    /// without the label, for the owner's own sessions, and for model calls
    /// that a crash cut short.
    pub group: String,
    /// How many sessions used something.
    pub sessions: i64,
    /// `flatten` reads these from the same JSON object as the fields above.
    #[serde(flatten)]
    pub totals: Totals,
}

/// What sessions used from one day until another (RFC 0036).
#[derive(Clone, Debug, Deserialize)]
pub struct UsageReport {
    /// The first day, in UTC.
    pub from: String,
    /// The day after the last.
    pub to: String,
    pub groups: Vec<Usage>,
    pub total: Usage,
}

/// What a webhook is about, in [`WebhookMessage::kind`].
pub mod webhook_type {
    /// It has a sandbox, and its clock runs.
    pub const STARTED: &str = "session.started";
    /// A turn of a warm session is over.
    pub const IDLE: &str = "session.idle";
    /// It is over, with its outcome.
    pub const ENDED: &str = "session.ended";
}

/// A webhook's body (RFC 0036).
#[derive(Clone, Debug, Deserialize)]
pub struct WebhookMessage {
    /// The same each time the message is sent. One may arrive twice, so keep
    /// the IDs of those you have dealt with. It comes from a header.
    #[serde(skip)]
    pub id: String,
    /// One of [`webhook_type`].
    #[serde(rename = "type")]
    pub kind: String,
    /// When it happened.
    pub timestamp: String,
    /// The session as it was then. Messages may arrive out of order.
    pub data: Session,
}

#[derive(Deserialize)]
pub(crate) struct ErrorBody {
    pub error: ErrorDetail,
}

#[derive(Deserialize)]
pub(crate) struct ErrorDetail {
    pub code: String,
    pub message: String,
}
