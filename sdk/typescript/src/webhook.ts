import type { WebhookMessage } from "./types.js";

/** A message is not to be trusted: it is not signed with this secret, or is too old. */
export class WebhookError extends Error {
  constructor() {
    super("agent-workspace: not a webhook signed with this secret, or too old");
    this.name = "WebhookError";
  }
}

/**
 * `id` is the same each time the message is sent. One may arrive twice, so keep the IDs of
 * those you have dealt with.
 */
export type ReceivedWebhook = WebhookMessage & { id: string };

/** An old message may be sent again by someone who has seen it. */
const maxAge = 5 * 60; // seconds, before now and after

/**
 * Checks that a request to your webhook's address comes from the service, and returns its
 * message. Throws a WebhookError if it does not.
 *
 * `body` is the request's body as it arrived: not parsed, and not written again. `secret` is
 * what `aw app set --webhook` printed. Answer with a 2xx status once you have dealt with the
 * message. Any other has the service send it again later.
 */
export async function readWebhook(
  secret: string,
  headers: Headers | Record<string, string | string[] | undefined>,
  body: string | Uint8Array,
): Promise<ReceivedWebhook> {
  const header = (name: string) => {
    const value = headers instanceof Headers ? headers.get(name) : headers[name];
    return typeof value === "string" ? value : "";
  };
  const id = header("webhook-id");
  const at = header("webhook-timestamp");
  const age = Math.abs(Date.now() / 1000 - Number(at));
  if (!id || !/^\d+$/.test(at) || age > maxAge) throw new WebhookError();

  const key = await crypto.subtle.importKey(
    "raw", fromBase64(secret.replace(/^whsec_/, "")), { name: "HMAC", hash: "SHA-256" }, false, ["verify"]);
  const bytes = typeof body === "string" ? new TextEncoder().encode(body) : body;
  const start = new TextEncoder().encode(`${id}.${at}.`);
  const signed = new Uint8Array(start.length + bytes.length);
  signed.set(start);
  signed.set(bytes, start.length);
  // There may be several, while a secret is being replaced.
  for (const signature of header("webhook-signature").split(" ")) {
    const [version, value] = signature.split(",");
    if (version !== "v1" || !value) continue;
    let mac;
    try {
      mac = fromBase64(value);
    } catch {
      continue; // not base64
    }
    if (await crypto.subtle.verify("HMAC", key, mac, signed)) {
      return { ...(JSON.parse(new TextDecoder().decode(bytes)) as WebhookMessage), id };
    }
  }
  throw new WebhookError();
}

function fromBase64(text: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(text), (c) => c.charCodeAt(0));
}
