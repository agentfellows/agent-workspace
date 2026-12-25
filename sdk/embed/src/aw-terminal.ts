// <aw-terminal url="..."> shows a shared Agent Workspace session's terminal
// (RFC 0005). url is what the service answers when asked for a join token or
// an observer token. On an application's own page, load this file from the
// service, which must be started with --embed-origin for that page's site:
//
//   <script type="module" src="https://aw.example.com/share/aw-terminal.js"></script>
//   <aw-terminal url="..."></aw-terminal>
//
// It fires connected, reconnecting, ended (detail.outcome) and error
// (detail.code, detail.message). Style it as any block element; the font is
// --aw-font-family and --aw-font-size.

// The parts of xterm.js used here. It is loaded as a script beside this file.
interface Xterm {
  readonly cols: number;
  readonly rows: number;
  readonly element?: HTMLElement;
  options: { disableStdin?: boolean };
  open(parent: HTMLElement): void;
  loadAddon(addon: object): void;
  write(data: string | Uint8Array, done?: () => void): void;
  reset(): void;
  resize(cols: number, rows: number): void;
  focus(): void;
  dispose(): void;
  onData(f: (data: string) => void): void;
  onBinary(f: (data: string) => void): void;
}
interface Fit {
  fit(): void;
}
interface Globals {
  Terminal: new (options: object) => Xterm;
  FitAddon: { FitAddon: new () => Fit };
}

type Message =
  | { type: "welcome"; name: string; session: string; role: Role; paste: boolean; lease?: string; cols: number; rows: number }
  | { type: "replay" }
  | { type: "live" }
  | { type: "state"; phase: string; outcome?: string; participant: boolean; observers?: number; cols: number; rows: number }
  | { type: "status"; remaining_s: number; tokens: number; token_budget?: number; cost_usd: number; cost_budget?: number }
  | { type: "refused"; code: string; message: string }
  | { type: "bye"; reason: string };

type Role = "participant" | "observer";

const base = new URL(".", import.meta.url).href;

function script(path: string): Promise<void> {
  return new Promise((resolve, reject) => {
    const s = document.createElement("script");
    s.src = base + path;
    s.onload = () => resolve();
    s.onerror = () => reject(new Error(`could not load ${path}`));
    document.head.append(s);
  });
}

let library: Promise<Globals> | undefined;
function loadXterm(): Promise<Globals> {
  library ??= script("vendor/xterm.js")
    .then(() => script("vendor/addon-fit.js"))
    .then(() => globalThis as unknown as Globals);
  return library;
}

const outcomes: Record<string, string> = {
  completed: "The session has ended.",
  harness_failed: "The agent stopped with an error.",
  budget_exhausted: "The session has ended: its budget is spent.",
  expired: "The session has ended: its time is up.",
  revoked: "The session was ended by its owner.",
  not_joined: "The session has ended: nobody joined in time.",
  interrupted: "The session has ended: the service stopped.",
};

const refusals: Record<string, string> = {
  used: "This link has already been used. Ask for a new one.",
  expired: "This link has expired. Ask for a new one.",
  ended: "This session has ended.",
  full: "Too many people are watching this session.",
  unknown: "This link does not work, or its session has ended.",
};

const css = `
:host { display: flex; flex-direction: column; height: 100%; min-height: 12rem; background: #14161a; color: #d7dae0;
  font: 13px/1.4 system-ui, sans-serif; }
.bar { display: flex; flex-wrap: wrap; gap: .25rem 1.25rem; align-items: center; padding: .45rem .8rem;
  background: #1d2026; border-bottom: 1px solid #2c3038; }
.name { font-weight: 600; overflow-wrap: anywhere; }
.role { color: #aab0bb; }
.gap { flex: 1; }
.low { color: #ffb454; font-weight: 600; }
.screen { position: relative; flex: 1; min-height: 0; overflow: hidden; padding: .4rem; }
.term { width: 100%; height: 100%; transform-origin: 0 0; }
.cover { position: absolute; inset: 0; display: grid; place-content: center; padding: 1rem; text-align: center;
  font-size: 1rem; background: #14161ae0; }
.cover[hidden], .note[hidden] { display: none; }
.note { position: absolute; right: .8rem; bottom: .8rem; padding: .5rem .8rem; background: #2c3038;
  border: 1px solid #4a505c; border-radius: 4px; }
`;

export class AwTerminal extends HTMLElement {
  static observedAttributes = ["url"];

  #endpoint = ""; // the link without its token
  #token = "";
  #role: Role = "participant";
  #ownPage = false; // served by the service itself, which keeps the lease in a cookie
  #socket?: WebSocket;
  #term?: Xterm;
  #fit?: Fit;
  #resizes?: ResizeObserver;
  #retry?: number;
  #tries = 0;
  #done = false;
  #run = 0; // goes up at each start, so an older one's events are ignored
  #paste = true;
  #replaying = false;
  #size = { cols: 0, rows: 0 };
  #remaining?: { until: number };
  #ticker?: number;
  #noteTimer?: number;
  #parts: Record<string, HTMLElement> = {};

  connectedCallback(): void {
    if (!this.shadowRoot) this.#build();
    void this.#start();
  }

  disconnectedCallback(): void {
    this.#stop();
  }

  attributeChangedCallback(_name: string, before: string | null, after: string | null): void {
    if (this.isConnected && this.shadowRoot && before !== after) void this.#start();
  }

  #build(): void {
    const root = this.attachShadow({ mode: "open" });
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = base + "vendor/xterm.css";
    const style = document.createElement("style");
    style.textContent = css;
    const make = (name: string, parent: Node, tag = "div"): HTMLElement => {
      const e = document.createElement(tag);
      e.className = name;
      parent.appendChild(e);
      this.#parts[name] = e;
      return e;
    };
    root.append(link, style);
    const bar = make("bar", root);
    for (const n of ["name", "role", "gap", "watching", "budget", "time", "link"]) make(n, bar, "span");
    this.#parts["link"]!.setAttribute("role", "status");
    const screen = make("screen", root);
    make("term", screen);
    make("cover", screen).setAttribute("role", "status");
    make("note", screen).setAttribute("role", "status");
    this.#parts["note"]!.hidden = true;
    // Before xterm.js sees it.
    screen.addEventListener("paste", (e) => this.#pasted(e), true);
  }

  #stop(): void {
    this.#run++;
    clearTimeout(this.#retry);
    clearInterval(this.#ticker);
    this.#resizes?.disconnect();
    this.#socket?.close();
    this.#term?.dispose();
    this.#socket = undefined;
    this.#term = undefined;
  }

  async #start(): Promise<void> {
    this.#stop();
    const run = this.#run;
    this.#done = false;
    this.#tries = 0;
    const attr = this.getAttribute("url");
    if (!attr) return;
    const url = new URL(attr, location.href);
    this.#token = url.hash.slice(1);
    url.hash = "";
    this.#endpoint = url.href.replace(/\/$/, "");
    this.#role = /\/watch\/[^/]+$/.test(url.pathname) ? "observer" : "participant";
    this.#ownPage = url.origin === location.origin;
    this.#cover("Connecting…");
    try {
      const x = await loadXterm();
      if (run !== this.#run) return;
      this.#open(x);
      if (this.#token && this.#ownPage) {
        await this.#redeem();
        if (run !== this.#run) return;
      }
    } catch (e) {
      if (run === this.#run) this.#fail("load", e instanceof Error ? e.message : String(e));
      return;
    }
    if (!this.#done) this.#connect();
    this.#ticker = window.setInterval(() => this.#showTime(), 1000);
  }

  #open(x: Globals): void {
    const style = getComputedStyle(this);
    const term = new x.Terminal({
      cursorBlink: true,
      disableStdin: this.#role === "observer",
      fontFamily: style.getPropertyValue("--aw-font-family") || "ui-monospace, Menlo, Consolas, monospace",
      fontSize: Number.parseInt(style.getPropertyValue("--aw-font-size")) || 14,
      scrollback: 10000,
      theme: { background: "#14161a", foreground: "#d7dae0" },
      // Links are shown as text: an agent wrote them.
      linkHandler: { activate: () => {}, allowNonHttpProtocols: false },
    });
    this.#fit = new x.FitAddon.FitAddon();
    term.loadAddon(this.#fit);
    term.open(this.#parts["term"]!);
    const send = (bytes: Uint8Array<ArrayBuffer>) => {
      // The terminal answers some of what is replayed to it, as if typed.
      if (!this.#replaying && this.#role === "participant" && this.#socket?.readyState === WebSocket.OPEN) {
        this.#socket.send(bytes);
      }
    };
    term.onData((d) => send(new TextEncoder().encode(d)));
    term.onBinary((d) => send(Uint8Array.from(d, (c) => c.charCodeAt(0))));
    this.#term = term;
    this.#resizes = new ResizeObserver(() => this.#layout());
    this.#resizes.observe(this.#parts["screen"]!);
    this.#layout();
  }

  // The participant's window sets the terminal's size. An observer's
  // terminal has that size too, drawn smaller when it does not fit.
  #layout(): void {
    const term = this.#term;
    if (!term) return;
    if (this.#role === "participant") {
      this.#fit?.fit();
      this.#sendSize();
      return;
    }
    if (this.#size.cols > 0) term.resize(this.#size.cols, this.#size.rows);
    const box = this.#parts["screen"]!;
    const el = term.element?.querySelector<HTMLElement>(".xterm-screen");
    if (!el || !el.offsetWidth) return;
    const scale = Math.min(1, (box.clientWidth - 24) / el.offsetWidth, (box.clientHeight - 12) / el.offsetHeight);
    this.#parts["term"]!.style.transform = `scale(${scale})`;
  }

  #sendSize(): void {
    const t = this.#term;
    if (!t || this.#socket?.readyState !== WebSocket.OPEN) return;
    if (t.cols === this.#size.cols && t.rows === this.#size.rows) return;
    this.#size = { cols: t.cols, rows: t.rows };
    this.#socket.send(JSON.stringify(this.#size));
  }

  // On the service's own page the token becomes a cookie no script can read.
  async #redeem(): Promise<void> {
    const r = await fetch(this.#endpoint + "/token", {
      method: "POST",
      body: JSON.stringify({ token: this.#token }),
    });
    this.#token = "";
    if (r.ok) return;
    const body = (await r.json().catch(() => null)) as { error?: { code: string; message: string } } | null;
    const code = body?.error?.code ?? "unknown";
    this.#fail(code, body?.error?.message ?? r.statusText);
  }

  // On an application's page the lease is kept by the browser for that site,
  // so a tab closed by mistake can be opened again.
  get #leaseKey(): string {
    return "aw-lease " + this.#endpoint;
  }

  #connect(): void {
    const run = this.#run;
    const ws = new WebSocket(this.#endpoint.replace(/^http/, "ws") + "/attach");
    ws.binaryType = "arraybuffer";
    this.#socket = ws;
    ws.onopen = () => {
      const lease = this.#ownPage ? null : localStorage.getItem(this.#leaseKey);
      const t = this.#term!;
      this.#size = { cols: t.cols, rows: t.rows };
      ws.send(JSON.stringify({ ...this.#size, token: lease ? undefined : this.#token || undefined, lease: lease ?? undefined }));
    };
    ws.onmessage = (e: MessageEvent<string | ArrayBuffer>) => {
      if (run !== this.#run) return;
      if (typeof e.data === "string") this.#message(JSON.parse(e.data) as Message);
      else this.#term?.write(new Uint8Array(e.data));
    };
    ws.onclose = () => {
      if (run !== this.#run || this.#done) return;
      this.#cover("Connection lost. Reconnecting…");
      this.#text("link", "reconnecting");
      this.#fire("reconnecting");
      const wait = Math.min(500 * 2 ** this.#tries++, 10_000);
      this.#retry = window.setTimeout(() => this.#connect(), wait);
    };
  }

  #message(m: Message): void {
    switch (m.type) {
      case "welcome":
        this.#tries = 0;
        this.#paste = m.paste;
        if (m.lease) localStorage.setItem(this.#leaseKey, m.lease);
        this.#token = "";
        this.#text("name", m.name || m.session);
        this.#text("role", m.role === "observer" ? "watching only" : "you are typing");
        this.#text("link", "connected");
        if (m.role === "observer") {
          this.#size = { cols: m.cols, rows: m.rows };
          this.#layout();
        }
        this.#fire("connected", { role: m.role, session: m.session });
        break;
      case "replay":
        this.#replaying = true;
        this.#term?.reset();
        break;
      case "live":
        this.#term?.write("", () => {
          this.#replaying = false;
        });
        break;
      case "state":
        this.#state(m);
        break;
      case "status": {
        this.#remaining = { until: Date.now() + m.remaining_s * 1000 };
        const parts: string[] = [];
        let share = 0;
        if (m.cost_budget) {
          parts.push(`$${m.cost_usd.toFixed(2)} of $${m.cost_budget.toFixed(2)}`);
          share = Math.max(share, m.cost_usd / m.cost_budget);
        }
        if (m.token_budget) {
          parts.push(`${m.tokens.toLocaleString()} of ${m.token_budget.toLocaleString()} tokens`);
          share = Math.max(share, m.tokens / m.token_budget);
        }
        this.#text("budget", parts.join(" · "));
        this.#parts["budget"]!.classList.toggle("low", share >= 0.8);
        this.#showTime();
        break;
      }
      case "refused": {
        const kept = !this.#ownPage && localStorage.getItem(this.#leaseKey) !== null;
        if (kept && this.#token) {
          // The lease was from an earlier link. Use the new one.
          localStorage.removeItem(this.#leaseKey);
          break; // the socket closes, and connects again with the token
        }
        this.#fail(m.code, m.message);
        break;
      }
      case "bye":
        if (m.reason === "moved") {
          this.#finish("The session is open in another window.");
          this.#fire("error", { code: "moved", message: "another connection took over" });
        }
        // ended has come as a state. slow connects again by itself.
        break;
    }
  }

  #state(m: Extract<Message, { type: "state" }>): void {
    if (m.phase === "ended") {
      const outcome = m.outcome ?? "";
      this.#finish(outcomes[outcome] ?? "The session has ended.");
      this.#text("link", "ended");
      if (!this.#ownPage) localStorage.removeItem(this.#leaseKey);
      this.#fire("ended", { outcome });
      return;
    }
    const n = m.observers ?? 0;
    this.#text("watching", n === 0 ? "" : this.#role === "observer" ? `${n} watching` : n === 1 ? "someone is watching" : `${n} people are watching`);
    if (m.phase === "preparing") {
      this.#cover(this.#role === "observer" && !m.participant ? "Waiting for the participant to join…" : "Preparing the workspace…");
    } else {
      this.#cover("");
      if (this.#role === "participant") this.#term?.focus();
    }
    if (this.#role === "observer") {
      if (!m.participant && m.phase === "running") this.#text("link", "the participant is away");
      else this.#text("link", "connected");
      this.#size = { cols: m.cols, rows: m.rows };
      this.#layout();
    }
  }

  #pasted(e: Event): void {
    if (this.#paste || this.#role === "observer") return;
    e.preventDefault();
    e.stopImmediatePropagation();
    this.#text("note", "Pasting is turned off for this session. Please type instead.");
    this.#parts["note"]!.hidden = false;
    clearTimeout(this.#noteTimer);
    this.#noteTimer = window.setTimeout(() => (this.#parts["note"]!.hidden = true), 4000);
  }

  #showTime(): void {
    if (!this.#remaining || this.#done) return;
    const s = Math.max(0, Math.round((this.#remaining.until - Date.now()) / 1000));
    const two = (n: number) => String(n).padStart(2, "0");
    const h = Math.floor(s / 3600);
    this.#text("time", `${h ? h + ":" + two(Math.floor(s / 60) % 60) : Math.floor(s / 60)}:${two(s % 60)} left`);
    this.#parts["time"]!.classList.toggle("low", s <= 120);
  }

  #finish(message: string): void {
    this.#done = true;
    clearTimeout(this.#retry);
    this.#cover(message);
    if (this.#term) this.#term.options.disableStdin = true;
  }

  #fail(code: string, message: string): void {
    this.#finish(refusals[code] ?? message);
    this.#text("link", "not connected");
    this.#fire("error", { code, message });
  }

  #cover(message: string): void {
    this.#text("cover", message);
    this.#parts["cover"]!.hidden = message === "";
  }

  // Only ever as text: names and messages are never read as HTML.
  #text(part: string, value: string): void {
    const e = this.#parts[part]!;
    if (e.textContent !== value) e.textContent = value;
  }

  #fire(type: string, detail?: object): void {
    this.dispatchEvent(new CustomEvent(type, { detail }));
  }
}

customElements.define("aw-terminal", AwTerminal);
