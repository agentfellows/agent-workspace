import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { mock, test } from "node:test";

import { WebhookError, readWebhook } from "../dist/index.js";

const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw";

test("the example of the Standard Webhooks specification is read", async () => {
  mock.timers.enable({ apis: ["Date"], now: 1614265330_000 });
  try {
    const m = await readWebhook(secret, new Headers({
      "Webhook-Id": "msg_p5jXN8AQM9LWM0D4loKWxJek",
      "Webhook-Timestamp": "1614265330",
      "Webhook-Signature": "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=",
    }), '{"test": 2432232314}');
    assert.deepEqual(m, { test: 2432232314, id: "msg_p5jXN8AQM9LWM0D4loKWxJek" });
  } finally {
    mock.timers.reset();
  }
});

test("what is not signed with the secret, or is old, is refused", async () => {
  const body = '{"type":"session.ended"}';
  const signed = (key, at) => {
    const mac = createHmac("sha256", Buffer.from(key.slice(6), "base64")).update(`msg_1.${at}.${body}`).digest("base64");
    return { "webhook-id": "msg_1", "webhook-timestamp": String(at), "webhook-signature": `v1,${mac}` };
  };
  const now = Math.floor(Date.now() / 1000);
  const good = signed(secret, now);
  assert.equal((await readWebhook(secret, good, body)).type, "session.ended");
  assert.equal((await readWebhook(secret, { ...good, "webhook-signature": `v1,bm90IHRoaXM= v1a,x v1,!! ${good["webhook-signature"]}` }, Buffer.from(body))).id, "msg_1");
  for (const [name, headers, text] of [
    ["another secret", signed("whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", now), body],
    ["another body", good, body + " "],
    ["another ID", { ...good, "webhook-id": "msg_2" }, body],
    ["too old", signed(secret, now - 360), body],
    ["from the future", signed(secret, now + 360), body],
    ["no headers", {}, body],
  ]) {
    await assert.rejects(readWebhook(secret, headers, text), WebhookError, name);
  }
});
