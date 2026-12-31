import type {
  App, AppList, Capacity, ChangeAppRequest, CreateAppRequest, CreateSessionRequest, CreateTurnRequest, ErrorBody,
  Event, EventPage, JoinCode, NewApp, NewAppKey, Session, SessionList, ShareToken, Upstream, UpstreamList,
  UsageReport, ValidateResult, Worker, WorkerList, Workspace, WorkspaceList,
} from "./types.js";

/** An error answer from the service. `code` is one of `Code`. */
export class APIError extends Error {
  constructor(readonly status: number, readonly code: string, message: string) {
    super(`agent-workspace: ${code} (${status}): ${message}`);
    this.name = "APIError";
  }
}

export interface ClientOptions {
  /** Used in place of the global fetch, such as to trust a certificate of your own. */
  fetch?: typeof fetch;
}

/** Every call takes a signal, to give up on it. */
interface CallOptions {
  signal?: AbortSignal;
}

export interface RepeatOptions extends CallOptions {
  /**
   * Makes the request safe to repeat: a later one with the same key and the same content
   * returns the session that the first one started.
   */
  idempotencyKey?: string;
}

export interface FollowOptions extends CallOptions {
  /** Only events with a greater seq. */
  after?: number;
  /** Only this turn of a warm session, the first being 1. */
  turn?: number;
}

/** `replayed` says that an earlier request with the same key started it. */
export type CreatedSession = Session & { replayed: boolean };

type Query = Record<string, string | number | undefined>;

interface SendOptions extends RepeatOptions {
  query?: Query;
  body?: unknown;
}

const pause = (ms: number, signal?: AbortSignal) =>
  new Promise<void>((resolve, reject) => {
    const stop = () => {
      clearTimeout(timer);
      reject(signal!.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", stop);
      resolve();
    }, ms);
    if (signal?.aborted) stop();
    else signal?.addEventListener("abort", stop, { once: true });
  });

/**
 * Calls one Agent Workspace service. For servers: the key must not reach a browser.
 *
 *     const client = new Client("http://127.0.0.1:7171", key);
 *     const { id } = await client.createSession({ manifest, prompt: "Summarise the open issues" });
 *     const session = await client.wait(id);
 *     console.log(session.outcome, await client.output(id));
 */
export class Client {
  readonly #base: string;
  readonly #key: string;
  readonly #fetch: typeof fetch;

  constructor(baseURL: string, apiKey: string, options: ClientOptions = {}) {
    this.#base = baseURL.replace(/\/+$/, "");
    this.#key = apiKey;
    this.#fetch = options.fetch ?? fetch;
  }

  /** Checks a manifest, and lists every problem at once. */
  validateManifest(manifest: string, o?: CallOptions): Promise<ValidateResult> {
    return this.#json("POST", "/v1/manifests/validate", { ...o, body: { manifest } });
  }

  /** Starts a session, and returns at once, before it has run. */
  createSession(request: CreateSessionRequest, o?: RepeatOptions): Promise<CreatedSession> {
    return this.#start("/v1/sessions", request, o);
  }

  /** Gives an idle warm session its next turn. */
  createTurn(id: string, request: CreateTurnRequest, o?: RepeatOptions): Promise<CreatedSession> {
    return this.#start(session(id, "/turns"), request, o);
  }

  /** A session's current state. */
  session(id: string, o?: CallOptions): Promise<Session> {
    return this.#json("GET", session(id), o);
  }

  /** The sessions, newest first. */
  async sessions(o?: CallOptions): Promise<Session[]> {
    return (await this.#json<SessionList>("GET", "/v1/sessions", o)).sessions;
  }

  /** A page of a session's record. */
  events(id: string, { after, turn, signal }: FollowOptions = {}): Promise<EventPage> {
    return this.#json("GET", session(id, "/events"), { signal, query: { after, turn } });
  }

  /**
   * A session's events as they are written, until its last one:
   *
   *     for await (const event of client.follow(id)) console.log(event.type);
   */
  async *follow(id: string, { after, turn, signal }: FollowOptions = {}): AsyncGenerator<Event, void, void> {
    const answer = await this.#send("GET", session(id, "/events"), { signal, query: { after, turn, follow: 1 } });
    let kind = "";
    for await (const line of lines(answer.body!)) {
      if (line.startsWith("event: ")) kind = line.slice(7);
      if (!line.startsWith("data: ")) continue;
      const data = JSON.parse(line.slice(6));
      if (kind === "error") throw new Error(`agent-workspace: the stream failed: ${data}`);
      yield data as Event;
    }
  }

  /** Waits until a session has ended, and returns its final state. */
  async wait(id: string, { signal }: CallOptions = {}): Promise<Session> {
    let now = await this.session(id, { signal });
    while (!now.outcome) {
      for await (const _ of this.follow(id, { signal }));
      now = await this.session(id, { signal });
      if (!now.outcome) await pause(500, signal); // the stream was cut before the end
    }
    return now;
  }

  /** What the agent printed. It is the agent's own account, not evidence. */
  async output(id: string, { turn, signal }: { turn?: number } & CallOptions = {}): Promise<string> {
    return (await this.#send("GET", session(id, "/output"), { signal, query: { turn } })).text();
  }

  /**
   * What the agent prints, as it prints it, until the session is over. Node's own fetch gives
   * up when nothing is printed for 5 minutes: pass a fetch that waits longer if that can be.
   */
  async followOutput(id: string, { turn, signal }: { turn?: number } & CallOptions = {}): Promise<ReadableStream<Uint8Array>> {
    return (await this.#send("GET", session(id, "/output"), { signal, query: { turn, follow: 1 } })).body!;
  }

  /** A shared session's terminal, as an asciicast v2 file. */
  async recording(id: string, o?: CallOptions): Promise<string> {
    return (await this.#send("GET", session(id, "/recording"), o)).text();
  }

  /** Stops a session. It ends with outcome revoked: wait to see it end. */
  async revoke(id: string, o?: CallOptions): Promise<void> {
    await this.#nothing("POST", session(id, "/revoke"), o);
  }

  /** Ends an idle warm session: wait to see it end. */
  async endSession(id: string, o?: CallOptions): Promise<void> {
    await this.#nothing("POST", session(id, "/end"), o);
  }

  /** A link that lets one person type in a shared session. It works once, within 15 minutes. */
  createJoinToken(id: string, o?: CallOptions): Promise<ShareToken> {
    return this.#json("POST", session(id, "/join-tokens"), o);
  }

  /** A link to watch a shared session, which works for an hour. */
  createObserverToken(id: string, o?: CallOptions): Promise<ShareToken> {
    return this.#json("POST", session(id, "/observer-tokens"), o);
  }

  async workspaces(o?: CallOptions): Promise<Workspace[]> {
    return (await this.#json<WorkspaceList>("GET", "/v1/workspaces", o)).workspaces;
  }

  /**
   * Deletes a named workspace and its files for good. One that a session holds,
   * an idle warm one included, is refused as a conflict: end the session first.
   */
  deleteWorkspace(name: string, o?: CallOptions): Promise<void> {
    return this.#nothing("DELETE", path`/v1/workspaces/${name}`, o);
  }

  /** The upstream profiles that a session may name. */
  async upstreams(o?: CallOptions): Promise<Upstream[]> {
    return (await this.#json<UpstreamList>("GET", "/v1/upstreams", o)).upstreams;
  }

  /**
   * Adds up what sessions used, this month if no days are given. `from` is the first day and
   * `to` the day after the last, such as "2026-12-31". `groupBy` is day, model, app or label:NAME.
   */
  usage({ from, to, groupBy, signal }: { from?: string; to?: string; groupBy?: string } & CallOptions = {}): Promise<UsageReport> {
    return this.#json("GET", "/v1/usage", { signal, query: { from, to, group_by: groupBy } });
  }

  capacity(o?: CallOptions): Promise<Capacity> {
    return this.#json("GET", "/v1/capacity", o);
  }

  // The rest needs the owner's key.

  /** Has the service take no new sessions, or take them again. */
  setDraining(draining: boolean, o?: CallOptions): Promise<Capacity> {
    return this.#json("PUT", "/v1/capacity", { ...o, body: { draining } });
  }

  /** Adds an application. Its key is in the answer, and is not shown again. */
  createApp(request: CreateAppRequest, o?: CallOptions): Promise<NewApp> {
    return this.#json("POST", "/v1/apps", { ...o, body: request });
  }

  async apps(o?: CallOptions): Promise<App[]> {
    return (await this.#json<AppList>("GET", "/v1/apps", o)).apps;
  }

  /** Changes what is set in the request. */
  changeApp(name: string, request: ChangeAppRequest, o?: CallOptions): Promise<App> {
    return this.#json("PATCH", path`/v1/apps/${name}`, { ...o, body: request });
  }

  /** Removes an application: its keys stop working, and its sessions end as revoked. */
  removeApp(name: string, o?: CallOptions): Promise<void> {
    return this.#nothing("DELETE", path`/v1/apps/${name}`, o);
  }

  /** A second key for an application, to replace the first with. */
  createAppKey(name: string, o?: CallOptions): Promise<NewAppKey> {
    return this.#json("POST", path`/v1/apps/${name}/keys`, o);
  }

  dropAppKey(name: string, number: number, o?: CallOptions): Promise<void> {
    return this.#nothing("DELETE", path`/v1/apps/${name}/keys/${number}`, o);
  }

  // Only a fleet's server answers these.

  /** A code with which one machine can join the fleet. */
  createJoinCode(o?: CallOptions): Promise<JoinCode> {
    return this.#json("POST", "/v1/fleet/join-codes", o);
  }

  async workers(o?: CallOptions): Promise<Worker[]> {
    return (await this.#json<WorkerList>("GET", "/v1/fleet/workers", o)).workers;
  }

  setWorkerDraining(name: string, draining: boolean, o?: CallOptions): Promise<void> {
    return this.#nothing("PUT", path`/v1/fleet/workers/${name}`, { ...o, body: { draining } });
  }

  /** Takes a worker out of the fleet at once. */
  removeWorker(name: string, o?: CallOptions): Promise<void> {
    return this.#nothing("DELETE", path`/v1/fleet/workers/${name}`, o);
  }

  async #start(where: string, body: unknown, o?: RepeatOptions): Promise<CreatedSession> {
    const answer = await this.#send("POST", where, { ...o, body });
    const started = (await answer.json()) as Session;
    return { ...started, replayed: answer.headers.get("Idempotent-Replayed") === "true" };
  }

  async #json<T>(method: string, where: string, o?: SendOptions): Promise<T> {
    return (await this.#send(method, where, o)).json() as Promise<T>;
  }

  async #nothing(method: string, where: string, o?: SendOptions): Promise<void> {
    await (await this.#send(method, where, o)).arrayBuffer();
  }

  async #send(method: string, where: string, { query = {}, body, idempotencyKey, signal }: SendOptions = {}): Promise<Response> {
    const given = Object.entries(query).filter(([, value]) => value !== undefined);
    const search = new URLSearchParams(given.map(([name, value]) => [name, String(value)]));
    const headers: Record<string, string> = { Authorization: `Bearer ${this.#key}` };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (idempotencyKey !== undefined) headers["Idempotency-Key"] = idempotencyKey;
    const send = this.#fetch; // called without `this`, as the global one must be
    const answer = await send(this.#base + where + (given.length ? `?${search}` : ""), {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
      redirect: "manual", // the service sends nobody elsewhere
    });
    if (answer.ok) return answer;
    const said = (await answer.json().catch(() => undefined)) as Partial<ErrorBody> | undefined;
    throw new APIError(answer.status, said?.error?.code ?? "internal", said?.error?.message ?? answer.statusText);
  }
}

/** Puts values in a path, so that none can change which address it is. */
function path(parts: TemplateStringsArray, ...values: (string | number)[]): string {
  return String.raw({ raw: parts }, ...values.map((v) => encodeURIComponent(v)));
}

function session(id: string, rest = ""): string {
  return path`/v1/sessions/${id}` + rest;
}

async function* lines(body: ReadableStream<Uint8Array>): AsyncGenerator<string, void, void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let rest = "";
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      const parts = (rest + decoder.decode(value, { stream: true })).split("\n");
      rest = parts.pop()!;
      yield* parts;
    }
  } finally {
    await reader.cancel().catch(() => {}); // also when the caller stops early
  }
}
