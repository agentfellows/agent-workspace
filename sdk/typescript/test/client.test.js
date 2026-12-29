// This client against the real service, which internal/testservice starts.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { createServer } from "node:http";
import { after, before, test } from "node:test";
import { createInterface } from "node:readline/promises";

import { APIError, Client, Code, Outcome, Webhook, readWebhook } from "../dist/index.js";

const manifest = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n";

let service, owner, site, url;

before(async () => {
  const repo = new URL("../../..", import.meta.url);
  service = spawn("go", ["run", "./internal/testservice"], { cwd: repo, stdio: ["pipe", "pipe", "inherit"] });
  for await (const line of createInterface({ input: service.stdout })) {
    const at = JSON.parse(line);
    url = at.url;
    owner = new Client(url + "/", at.key);
    break;
  }
  const { key } = await owner.createApp({ name: "site", cap_usd: 50 });
  site = new Client(url, key);
});

after(() => service.stdin.end());

const refused = (code, status) => (e) => e instanceof APIError && e.code === code && e.status === status;

test("a session runs, and its record and output are read", async () => {
  const s = await site.createSession({ manifest, prompt: "hello ✓", labels: { customer: "c-81" } });
  assert.equal(s.replayed, false);
  assert.equal(s.app, "site");
  const events = [];
  for await (const event of site.follow(s.id)) events.push(event);
  assert.deepEqual(events.map((e) => e.seq), events.map((_, i) => i + 1));
  assert.equal(events[0].type, "session.created");
  assert.equal(events[0].data.labels.customer, "c-81");

  const ended = await site.wait(s.id);
  assert.equal(ended.outcome, Outcome.completed);
  assert.equal(ended.totals.tokens, 1500);
  assert.equal(await site.output(s.id), "got: hello ✓\n");
  assert.equal(await new Response(await site.followOutput(s.id)).text(), "got: hello ✓\n");
  const page = await site.events(s.id, { after: 1 });
  assert.equal(page.events.length, events.length - 1);
  assert.ok((await site.sessions()).some((one) => one.id === s.id));

  const used = await site.usage({ groupBy: "label:customer" });
  assert.equal(used.groups.find((g) => g.group === "c-81").tokens, 1500);
});

test("an idempotency key returns the same session", async () => {
  const request = { manifest, prompt: "hello" };
  const first = await site.createSession(request, { idempotencyKey: "job-1" });
  const again = await site.createSession(request, { idempotencyKey: "job-1" });
  assert.equal(again.id, first.id);
  assert.ok(!first.replayed && again.replayed);
  await assert.rejects(site.createSession({ manifest, prompt: "other" }, { idempotencyKey: "job-1" }), refused(Code.idempotencyKeyReused, 422));
});

test("a session is stopped, and a wait can be given up", async () => {
  const s = await site.createSession({ manifest, prompt: "please sleep" });
  await assert.rejects(site.wait(s.id, { signal: AbortSignal.timeout(300) }), { name: "TimeoutError" });
  for await (const event of site.follow(s.id)) if (event.type === "budget.consumed") break; // the connection closes
  await site.revoke(s.id);
  assert.equal((await site.wait(s.id)).outcome, Outcome.revoked);
});

test("what the service refuses is an error with its code", async () => {
  await assert.rejects(site.session("no/such?one"), refused(Code.notFound, 404));
  await assert.rejects(new Client(url, "wrong").sessions(), refused(Code.unauthorized, 401));
  await assert.rejects(site.apps(), refused(Code.forbidden, 403));
  await assert.rejects(site.createSession({ manifest: manifest.replace("1}", "51}"), prompt: "x" }), refused(Code.spendCap, 402));
  await assert.rejects(new Client(url + "/nothing", "k").capacity(), APIError);
  const { ok, errors } = await site.validateManifest("version: 1\nname: a\n");
  assert.ok(!ok && errors.length > 0);
});

test("the owner manages applications", async () => {
  const app = await owner.createApp({ name: "desk", sessions: 2 });
  const second = await owner.createAppKey("desk");
  await owner.dropAppKey("desk", 1);
  await assert.rejects(new Client(url, app.key).capacity(), refused(Code.unauthorized, 401));
  assert.equal((await new Client(url, second.key).capacity()).slots, 2);
  assert.equal((await owner.changeApp("desk", { sessions: 3 })).sessions, 3);
  await owner.removeApp("desk");
  assert.ok(!(await owner.apps()).some((a) => a.name === "desk"));
  assert.equal((await owner.setDraining(true)).draining, true);
  assert.equal((await owner.setDraining(false)).draining, false);
});

test("a webhook of the service is read", async () => {
  const got = [];
  let secret;
  const done = Promise.withResolvers();
  const receiver = createServer(async (request, response) => {
    try {
      const body = Buffer.concat(await request.toArray());
      got.push(await readWebhook(secret, request.headers, body));
      if (got.at(-1).type === Webhook.ended) done.resolve();
    } catch (e) {
      done.reject(e);
    }
    response.end();
  });
  await new Promise((ready) => receiver.listen(0, "127.0.0.1", ready));
  try {
    const app = await owner.createApp({ name: "told", webhook: `http://127.0.0.1:${receiver.address().port}/` });
    secret = app.webhook_secret;
    const { id } = await new Client(url, app.key).createSession({ manifest, prompt: "hello" });
    await done.promise;
    assert.match(got[0].id, /^msg_/);
    const end = got.find((m) => m.type === Webhook.ended);
    assert.ok(end.data.id === id && end.data.outcome === Outcome.completed);
  } finally {
    receiver.close();
  }
});
