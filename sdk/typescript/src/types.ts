// Made by `make api` from sdk/go/types.go. Do not change it by hand.
// A time is text, such as "2026-12-28T19:44:50Z".

/** Session statuses. */
export const Status = {
  /** accepted, not yet running */
  created: "created",
  running: "running",
  /** the clock ran out; becomes final when it has ended */
  expired: "expired",
  ended: "ended",
  /** a warm session between turns (RFC 0032) */
  idle: "idle",
  /** a shared session nobody has joined yet (RFC 0005) */
  waiting: "waiting",
  /** accepted by a fleet, and no worker has room yet (RFC 0035) */
  queued: "queued",
} as const;

/** Session outcomes, set when a session has ended. */
export const Outcome = {
  /** the harness exited 0 */
  completed: "completed",
  /** the harness exited non-zero, or did nothing */
  harnessFailed: "harness_failed",
  /** the gateway refused a request over budget */
  budgetExhausted: "budget_exhausted",
  /** the duration ran out */
  expired: "expired",
  /** revoked through the API */
  revoked: "revoked",
  /** the process running it was stopped */
  interrupted: "interrupted",
  /** the session could not be run */
  error: "error",
  /** a warm session ended while idle; Reason says why (RFC 0032) */
  idleEnded: "idle_ended",
  /** nobody joined a shared session by its join_by (RFC 0005) */
  notJoined: "not_joined",
} as const;

/** Error codes. */
export const Code = {
  unauthorized: "unauthorized",
  notFound: "not_found",
  invalid: "invalid_request",
  conflict: "conflict",
  /** the idempotency key was used before for a different request (RFC 0015). */
  idempotencyKeyReused: "idempotency_key_reused",
  internal: "internal",
  unimplemented: "unimplemented",
  /** a turn's manifest differs from its session's in a field a turn cannot change (RFC 0032). */
  turnMismatch: "turn_mismatch",
  /** every slot is taken. Try again later, or elsewhere (RFC 0035). */
  full: "full",
  /** the service takes no new sessions. */
  draining: "draining",
  /**
   * the machine that has the session is not connected to the fleet's server now. Try again
   * (RFC 0035).
   */
  unavailable: "unavailable",
  /** only the owner's key may do this (RFC 0036). */
  forbidden: "forbidden",
  /** the budget does not fit under the application's spending cap (RFC 0036). */
  spendCap: "spend_cap",
} as const;

/** Why a warm session ended while idle, in Session.Reason (RFC 0032). */
export const Reason = {
  /** its quiet time ran out */
  quiet: "quiet",
  /** its life ran out */
  life: "life",
  /** its owner ended it */
  end: "end",
  /** another session needed its named workspace */
  workspace: "workspace",
  /** the service stopped */
  stopped: "stopped",
} as const;

/** What a webhook is about, in WebhookMessage.Type. */
export const Webhook = {
  /** it has a sandbox, and its clock runs */
  started: "session.started",
  /** a turn of a warm session is over */
  idle: "session.idle",
  /** it is over, with its outcome */
  ended: "session.ended",
} as const;

/**
 * CreateSessionRequest starts a headless session: the prompt goes in, the agent works alone
 * under the manifest, and the session ends with an outcome.
 */
export interface CreateSessionRequest {
  /** `manifest` is the session manifest, as YAML or JSON text. */
  manifest: string;
  /**
   * `prompt` is the task. Required, except for a shared session, whose manifest has
   * sharing.join and whose participant types instead.
   */
  prompt?: string;
  /**
   * `join_by` is when a shared session ends if nobody has joined it, at most 7 days ahead.
   * Without it, 24 hours from when it is ready (RFC 0005).
   */
  join_by?: string;
  /** `output_format` is what the harness prints: text (default), json or stream-json. */
  output_format?: string;
  /**
   * `upstream` names the service's upstream profile the session's model calls go to (RFC
   * 0010); empty is the service's default.
   */
  upstream?: string;
  /**
   * `labels` are your own names for the session, such as a run ID: at most 16, a key of up
   * to 40 lowercase letters, digits, '_', '.' or '-', a value of up to 200 characters. They
   * come back with the session, are in its record and on its telemetry (RFC 0007), and never
   * reach the sandbox. Do not put a person's name or email in them.
   */
  labels?: Record<string, string>;
  /**
   * `needs` are labels that the worker must have, such as region=eu. Only a fleet has
   * workers to choose between (RFC 0035).
   */
  needs?: Record<string, string>;
}

/** Session is a session's current state, derived from its record. */
export interface Session {
  id: string;
  name?: string;
  mode?: string;
  status: string;
  outcome?: string;
  harness_exit_code?: number;
  error?: string;
  workspace?: string;
  created_at?: string;
  started_at?: string;
  expires_at?: string;
  ended_at?: string;
  totals: Totals;
  budget_exhausted?: boolean;
  /** `unenforced` lists manifest policies the sandbox could not enforce. */
  unenforced?: string[];
  /**
   * A warm session's turns (RFC 0032): how many have started, when it ends if no turn comes,
   * when it can take no more, and why it ended when it ended while idle.
   */
  turns?: number;
  idle_until?: string;
  life_ends_at?: string;
  reason?: string;
  /** `join_by` is when a shared session ends if nobody has joined it. */
  join_by?: string;
  /** `labels` are those the session was created with. */
  labels?: Record<string, string>;
  /** `app` is the application it belongs to, empty for the owner's own (RFC 0036). */
  app?: string;
}

/** Totals is what a session has used so far. */
export interface Totals {
  requests: number;
  tokens: number;
  cost_usd: number;
}

/**
 * Event is one entry in a session's record, as written by Agent Workspace's trusted
 * components. The types and payloads are listed in docs/rfcs/0002-event-ledger.md.
 */
export interface Event {
  seq: number;
  time: string;
  session_id: string;
  source: string;
  type: string;
  data?: unknown;
}

/** EventPage is one page of a session's events. */
export interface EventPage {
  events: Event[];
  /**
   * `next` is the seq to pass as after for the next page. It equals the request's after when
   * there were no new events.
   */
  next: number;
}

/** SessionList is the answer to listing sessions, newest first. */
export interface SessionList {
  sessions: Session[];
}

/**
 * ShareToken opens a shared session's terminal in a browser (RFC 0005). It is good for one
 * session and for no API call.
 */
export interface ShareToken {
  token: string;
  /**
   * `url` is the page to send a person to, or to give the <aw-terminal> element. It holds
   * the token: treat it as the secret it is.
   */
  url: string;
  expires_at: string;
  /**
   * SSH joins from a terminal in place of the `url`. A service without SSH does not have it,
   * nor does a link to watch.
   */
  ssh?: SSHJoin;
}

/**
 * SSHJoin is what a person needs to join a shared session from their own terminal (RFC
 * 0005). It is the same invitation as the link beside it: once one is used, neither works.
 */
export interface SSHJoin {
  /** `command` is what they run. */
  command: string;
  /** `code` is what they are asked for. Like the link, it is a secret. */
  code: string;
  /** `host_key` is the fingerprint their terminal shows the first time. */
  host_key: string;
}

/** ValidateRequest asks whether a manifest is valid. */
export interface ValidateRequest {
  manifest: string;
}

/** ValidateResult lists every problem with a manifest at once. */
export interface ValidateResult {
  ok: boolean;
  errors?: string[];
}

/** Workspace is a named workspace that outlives sessions. */
export interface Workspace {
  name: string;
  in_use: boolean;
  sessions: number;
  last_session?: string;
  created_at: string;
  last_used_at?: string;
  repository?: string;
  /** `size_bytes` is what its files took on disk when a session last ended with it. */
  size_bytes: number;
  /**
   * `app` is the application it belongs to, empty for the owner's own (RFC 0036). Two
   * applications may each have one with the same name.
   */
  app?: string;
}

/** WorkspaceList is the answer to listing workspaces. */
export interface WorkspaceList {
  workspaces: Workspace[];
}

/** ErrorBody is the shape of every error response. */
export interface ErrorBody {
  error: { code: string; message: string; };
}

/**
 * CreateTurnRequest is the body of POST /v1/sessions/{id}/turns: a warm session's next turn
 * (RFC 0032). Its manifest may differ from the session's only in name, duration, budget,
 * inputs, skills and each tool service's token; the session's output format and upstream
 * apply.
 */
export interface CreateTurnRequest {
  manifest: string;
  prompt: string;
}

/** Capacity is how much room the service has (RFC 0035). */
export interface Capacity {
  /**
   * `slots` is how many sessions it has at once; 0 is no limit, and `free` then says
   * nothing.
   */
  slots: number;
  /** `used` counts every session that is not over, idle and waiting ones too. */
  used: number;
  free: number;
  /** `draining` is true while it takes no new sessions. */
  draining: boolean;
  /**
   * `waiting` is how many sessions a fleet has accepted and has no room for yet. Start more
   * machines when it stays above 0.
   */
  waiting?: number;
}

/** SetCapacityRequest is the body of PUT /v1/capacity. */
export interface SetCapacityRequest {
  draining: boolean;
}

/** App is an application that uses the service with keys of its own (RFC 0036). */
export interface App {
  name: string;
  /** `sessions` is how many it may have at once, those that wait included; 0 is no limit. */
  sessions: number;
  /**
   * `cap_usd` is the most its sessions may cost in a calendar month, in UTC; 0 is no cap.
   * With one, each session and turn needs budget.cost_usd.
   */
  cap_usd: number;
  /**
   * `upstreams` are the upstream profiles its sessions may name. Empty is the service's
   * default one only.
   */
  upstreams?: string[];
  /**
   * `webhook` is the address that is told when its sessions start, are idle and end, with a
   * WebhookMessage.
   */
  webhook?: string;
  /**
   * `webhook_secret` signs the messages. It is only in the answer to the request that set
   * the address.
   */
  webhook_secret?: string;
  keys: AppKey[];
  created_at: string;
}

/**
 * AppKey is one of an application's keys, without the key itself: the service does not have
 * it.
 */
export interface AppKey {
  number: number;
  created_at: string;
}

/** NewApp is an application as it was made, with its first key. The key is not shown again. */
export interface NewApp extends App {
  key: string;
}

/** NewAppKey is a further key of an application. It is not shown again. */
export interface NewAppKey extends AppKey {
  key: string;
}

/** AppList is the answer to GET /v1/apps. */
export interface AppList {
  apps: App[];
}

/** CreateAppRequest is the body of POST /v1/apps. */
export interface CreateAppRequest {
  /**
   * `name` is up to 63 lowercase letters, digits and dashes. It cannot be changed, or used
   * again after the application was removed.
   */
  name: string;
  sessions?: number;
  cap_usd?: number;
  upstreams?: string[];
  webhook?: string;
}

/** ChangeAppRequest is the body of PATCH /v1/apps/{name}. What is left out stays as it is. */
export interface ChangeAppRequest {
  sessions?: number;
  cap_usd?: number;
  upstreams?: string[];
  /**
   * `webhook` makes a new secret each time it is set, also to the address it has. "" is
   * none, and what waits to be sent is dropped.
   */
  webhook?: string;
}

/** Usage is what the sessions of one group used. */
export interface Usage extends Totals {
  /**
   * `group` is the day, model, application or label's value. It is empty for a session
   * without the label, for the owner's own sessions, and for model calls that a crash cut
   * short: what those cost is a guess, of no model.
   */
  group: string;
  /** `sessions` is how many used something. */
  sessions: number;
}

/** UsageReport is the answer to GET /v1/usage. */
export interface UsageReport {
  /** the first day, in UTC */
  from: string;
  /** the day after the last */
  to: string;
  groups: Usage[];
  total: Usage;
}

/** JoinCode lets one machine join a fleet, once (RFC 0035). */
export interface JoinCode {
  code: string;
  expires_at: string;
}

/** Worker is a machine of a fleet. */
export interface Worker {
  name: string;
  /** `online` is whether it is connected now. */
  online: boolean;
  /** `draining` is true while the server gives it no new sessions. */
  draining: boolean;
  joined_at: string;
  /** when it last connected */
  connected_at?: string;
  /** `status` is what it last said about itself. It is not there when it has never connected. */
  status?: WorkerStatus;
}

/** WorkerStatus is what a worker says about itself. */
export interface WorkerStatus extends Capacity {
  version: string;
  sandbox: string;
  os: string;
  arch: string;
  labels?: Record<string, string>;
}

/** WorkerList is the answer to GET /v1/fleet/workers. */
export interface WorkerList {
  workers: Worker[];
}

/** SetWorkerRequest is the body of PUT /v1/fleet/workers/{name}. */
export interface SetWorkerRequest {
  draining: boolean;
}

/**
 * Upstream is one of the service's upstream profiles, as GET /v1/upstreams lists them: never
 * its credential (RFC 0010).
 */
export interface Upstream {
  name: string;
  kind: string;
  /** `ready` is false when the profile names a key the service does not have. */
  ready: boolean;
  default?: boolean;
}

/** UpstreamList is the answer of GET /v1/upstreams. */
export interface UpstreamList {
  upstreams: Upstream[];
}

/** WebhookMessage is a webhook's body. */
export interface WebhookMessage {
  type: string;
  /** when it happened */
  timestamp: string;
  /** `data` is the session as it was then. Messages may arrive out of order. */
  data: Session;
}
