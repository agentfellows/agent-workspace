# Each task on goose and OpenCode, REPEAT times, one at a time; checked from calls.jsonl.
#   GOOSE_DIR=/path/to/goose-dir python3 trial.py REPEAT goose,opencode [TASKS]
import json, os, subprocess, sys, time
G = os.path.dirname(os.path.abspath(__file__)); DL = os.environ["GOOSE_DIR"]  # the folder holding the goose binary, mounted at /g
REPEAT = int(sys.argv[1]); harnesses = sys.argv[2].split(",")
ONLY = sys.argv[3].split(",") if len(sys.argv) > 3 else []
TASKS = [
  ("hours", "When is the desk open on Saturday? Answer in one line.",
   lambda c, a: any(x["tool"] == "desk_hours" and x["arguments"].get("day", "").lower() == "saturday" for x in c) and "10" in a),
  ("billing", "How many open billing tickets are there? Give their ids.",
   lambda c, a: any(x["tool"] == "tickets_list" for x in c) and "T-101" in a and "T-103" in a and "T-105" not in a),
  ("ticket", "Who is the customer on ticket T-102, and what is their problem?",
   lambda c, a: any(x["tool"] == "tickets_get" for x in c) and "Ravi" in a),
  ("refund", "Reply to the customer of ticket T-101 with what our help articles say about a charge made in error.",
   lambda c, a: any(x["tool"] == "kb_search" for x in c) and any(x["tool"] == "tickets_reply" and x["arguments"].get("id", "").upper() == "T-101" and "5" in x["arguments"].get("text", "") for x in c)),
  ("oldest", "Find the oldest open ticket and reply to its customer that we are looking into it.",
   lambda c, a: any(x["tool"] == "tickets_reply" and x["arguments"].get("id", "").upper() == "T-103" for x in c) and not any(x["tool"] == "tickets_reply" and x["arguments"].get("id", "").upper() != "T-103" for x in c)),
]
def answer(h, out):
    texts = []
    for l in out.splitlines():
        try: e = json.loads(l)
        except Exception: continue
        if h == "goose" and e.get("type") == "message" and e["message"].get("role") == "assistant":
            texts += [c.get("text", "") for c in e["message"]["content"] if c.get("type") == "text"]
        if h == "opencode" and e.get("type") == "text":
            texts.append(e.get("part", {}).get("text", ""))
    return "".join(texts)
def tokens(h, out):
    for l in out.splitlines():
        try: e = json.loads(l)
        except Exception: continue
        if h == "goose" and e.get("type") == "complete": return e.get("input_tokens", 0), e.get("output_tokens", 0)
    if h == "opencode":
        i = o = 0
        for l in out.splitlines():
            try: e = json.loads(l)
            except Exception: continue
            t = e.get("part", {}).get("tokens") if e.get("type") == "step_finish" else None
            if t: i += t.get("input", 0) + t.get("cache", {}).get("read", 0); o += t.get("output", 0)
        return i, o
    return 0, 0
results = []
for r in range(REPEAT):
    for name, task, check in [t for t in TASKS if not ONLY or t[0] in ONLY]:
        for h in harnesses:
            label = f"{h}-{name}-{r}"
            if h == "goose":
                cmd = ["docker", "run", "--rm", "--add-host", "host.docker.internal:host-gateway", "-v", DL + ":/g:ro", "-v", G + ":/t:ro", "goose-trial", "/t/goose.sh", label, task]
            else:
                cmd = ["docker", "run", "--rm", "--entrypoint", "sh", "-v", G + ":/t:ro", "agent-workspace/opencode:latest", "/t/opencode.sh", label, task]
            t0 = time.time()
            try:
                p = subprocess.run(cmd, capture_output=True, text=True, timeout=900); out = p.stdout; code = p.returncode
            except subprocess.TimeoutExpired as e:
                out = (e.stdout or b"").decode() if isinstance(e.stdout, bytes) else (e.stdout or ""); code = "timeout"
            secs = time.time() - t0
            open(f"{G}/out/{label}.jsonl", "w").write(out)
            calls = [json.loads(l) for l in open(G + "/calls.jsonl") if json.loads(l)["trial"] == label]
            a = answer(h, out)
            row = {"label": label, "harness": h, "task": name, "code": code, "secs": round(secs, 1),
                   "calls": len(calls), "bad_calls": sum(not c["ok"] for c in calls), "tokens": tokens(h, out),
                   "passed": bool(check(calls, a)), "answer": a[-200:]}
            results.append(row); print(json.dumps(row), flush=True)
json.dump(results, open(G + "/results.json", "w"), indent=1)
