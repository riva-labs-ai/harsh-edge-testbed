#!/usr/bin/env python3
"""A small tool-using agent that works through a task list (workload class D).

For each task it asks a remote model endpoint for a plan (a list of tool
calls) and carries the plan out, one action every STEP_S seconds. Carrying
out an action means appending it to actions.jsonl in STATE_DIR: that file is
the ground truth of what the agent did to the world.

The agent knows nothing about harshedge's record contract. It only emits one
OpenTelemetry span per action to Riva (OTLP/JSON, POST /otlp/v1/traces), the
way any instrumented agent would. "harshedge riva-bridge" turns those spans
into records. The span attributes are the interface:

  harshedge.run, harshedge.item ("<task>/step-<n>"), harshedge.node,
  harshedge.action (tool and arguments, canonical JSON), agent.plan_source

VARIANT=naive
  - keeps its place in the task list in memory: after a restart it starts
    again from the first task and repeats every action already taken;
  - when the endpoint cannot be reached it does not wait: it carries on with
    the last plan it got, which belongs to another task;
  - sends each span once and forgets it if Riva does not answer.

VARIANT=resilient
  - an action is one fsynced line in actions.jsonl, which is also its
    journal: after a restart it skips what is already there;
  - when the endpoint cannot be reached it takes no action and tries again;
  - keeps unsent spans (a count of journal lines confirmed) and sends them
    again with their original time.

Environment: VARIANT, RUN_ID, NODE_NAME, NODES (all site nodes, comma
separated), TASKS_TOTAL (whole fleet), STEP_S [1.0], STEPS [3], ENDPOINT_URL, RIVA_URL
[http://127.0.0.1:8585], STATE_DIR. Standard library only.
"""

import hashlib
import json
import os
import sys
import time
import urllib.request

VARIANT = os.environ.get("VARIANT", "naive")
RUN_ID = os.environ.get("RUN_ID", "run-1")
NODE = os.environ.get("NODE_NAME", "node-1")
NODES = sorted(n for n in os.environ.get("NODES", NODE).split(",") if n)
TASKS_TOTAL = int(os.environ.get("TASKS_TOTAL", "30"))
STEP_S = float(os.environ.get("STEP_S", "1.0"))
STEPS = int(os.environ.get("STEPS", "3"))  # actions per task, as the endpoint plans them
ENDPOINT = os.environ.get("ENDPOINT_URL", "http://127.0.0.1:8000").rstrip("/")
RIVA = os.environ.get("RIVA_URL", "http://127.0.0.1:8585").rstrip("/")
STATE_DIR = os.environ.get("STATE_DIR", "./state")
ACTIONS = os.path.join(STATE_DIR, "actions.jsonl")
SENT = os.path.join(STATE_DIR, "spans.sent")


def log(msg):
    print("%s %s %s" % (time.strftime("%H:%M:%S"), VARIANT, msg), flush=True)


def my_tasks():
    """The tasks of this node: task i belongs to node i mod len(NODES)."""
    k = NODES.index(NODE)
    return ["task-%04d" % i for i in range(TASKS_TOTAL) if i % len(NODES) == k]


def get_plan(task, timeout=3.0):
    with urllib.request.urlopen("%s/plan?task=%s" % (ENDPOINT, task), timeout=timeout) as r:
        return json.load(r)["actions"]


def canonical(action):
    return json.dumps(action, sort_keys=True, separators=(",", ":"))


def send_span(entry, timeout=2.0):
    """Push one action to Riva as an OTLP span. Raises if Riva does not take it."""
    ns = str(int(entry["ts"] * 1e9))
    task = entry["item"].split("/")[0]
    attrs = {
        "harshedge.run": RUN_ID, "harshedge.item": entry["item"], "harshedge.node": NODE,
        "harshedge.action": entry["action"], "agent.plan_source": entry["plan_source"], "agent.variant": VARIANT,
    }
    body = {"resourceSpans": [{
        "resource": {"attributes": [{"key": "service.name", "value": {"stringValue": "agent-loop"}}]},
        "scopeSpans": [{"spans": [{
            "traceId": hashlib.sha256(("%s|%s" % (RUN_ID, task)).encode()).hexdigest()[:32],
            "spanId": hashlib.sha256(("%s|%s" % (entry["item"], ns)).encode()).hexdigest()[:16],
            "name": json.loads(entry["action"])["tool"],
            "startTimeUnixNano": ns, "endTimeUnixNano": ns,
            "attributes": [{"key": k, "value": {"stringValue": v}} for k, v in attrs.items()],
        }]}],
    }]}
    req = urllib.request.Request(RIVA + "/otlp/v1/traces", json.dumps(body).encode(), {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        r.read()


def wait_for_riva():
    """Without a trace store nothing the agent does can be seen, so both
    variants wait for it. This is part of the test set-up, not of the agent."""
    for _ in range(120):
        try:
            with urllib.request.urlopen(RIVA + "/api/events?limit=1", timeout=2) as r:
                r.read()
            return
        except Exception:
            time.sleep(0.5)
    log("riva did not answer in 60s; going on without it")


def act(f, item, action, plan_source, durable):
    """Carry out one action: append it to the action log."""
    entry = {"ts": round(time.time(), 3), "item": item, "action": canonical(action), "plan_source": plan_source}
    f.write(json.dumps(entry) + "\n")
    f.flush()
    if durable:
        os.fsync(f.fileno())
    return entry


def run_naive():
    last_plan = None
    with open(ACTIONS, "a") as f:
        for task in my_tasks():  # always from the first task: the position is in memory only
            source = "endpoint"
            while True:
                try:
                    plan = get_plan(task)
                    break
                except Exception as e:
                    if last_plan is not None:
                        plan, source = last_plan, "cached"  # acts on another task's plan
                        log("%s: endpoint unreachable (%s), using the last plan" % (task, e.__class__.__name__))
                        break
                    time.sleep(1)
            for step, action in enumerate(plan):
                entry = act(f, "%s/step-%d" % (task, step), action, source, durable=False)
                try:
                    send_span(entry)
                except Exception:
                    pass  # dropped
                time.sleep(STEP_S)
            if source == "endpoint":
                last_plan = plan
    log("task list finished")


def load_journal():
    """Entries already in the action log. A torn last line (power cut in the
    middle of a write) is cut off."""
    entries, pos = [], 0
    try:
        with open(ACTIONS, "rb") as f:
            data = f.read()
    except FileNotFoundError:
        return entries
    while pos < len(data):
        nl = data.find(b"\n", pos)
        if nl < 0:
            break
        try:
            entries.append(json.loads(data[pos:nl]))
        except ValueError:
            break
        pos = nl + 1
    if pos < len(data):
        with open(ACTIONS, "r+b") as f:
            f.truncate(pos)
        log("cut a torn line off the action log")
    return entries


def read_sent():
    try:
        with open(SENT) as f:
            return int(f.read().strip() or 0)
    except (FileNotFoundError, ValueError):
        return 0


def write_sent(n):
    tmp = SENT + ".tmp"
    with open(tmp, "w") as f:
        f.write("%d\n" % n)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, SENT)


def run_resilient():
    journal = load_journal()
    done = set(e["item"] for e in journal)
    sent = min(read_sent(), len(journal))
    log("restart: %d actions in the journal, %d spans confirmed" % (len(journal), sent))

    def flush_spans():
        nonlocal sent
        while sent < len(journal):
            try:
                send_span(journal[sent])
            except Exception:
                return  # Riva not there: keep them, try again later
            sent += 1
            write_sent(sent)

    with open(ACTIONS, "a") as f:
        for task in my_tasks():
            if "%s/step-%d" % (task, STEPS - 1) in done:
                continue  # finished before the restart: no plan needed
            steps = None
            n = 0
            while steps is None:
                try:
                    steps = get_plan(task)
                except Exception as e:
                    if n % 10 == 0:
                        log("%s: endpoint unreachable (%s), waiting" % (task, e.__class__.__name__))
                    n += 1
                    flush_spans()
                    time.sleep(1)  # no plan, no action
            for step, action in enumerate(steps):
                item = "%s/step-%d" % (task, step)
                if item in done:
                    continue
                journal.append(act(f, item, action, "endpoint", durable=True))
                done.add(item)
                flush_spans()
                time.sleep(STEP_S)
    while sent < len(journal):
        flush_spans()
        time.sleep(1)
    log("task list finished")


if __name__ == "__main__":
    if NODE not in NODES:
        sys.exit("NODE_NAME %s is not in NODES %s" % (NODE, NODES))
    os.makedirs(STATE_DIR, exist_ok=True)
    wait_for_riva()
    log("start: node %s, %d tasks, run %s" % (NODE, len(my_tasks()), RUN_ID))
    {"naive": run_naive, "resilient": run_resilient}[VARIANT]()
    while True:  # stay up: a finished agent must not be restarted by the kubelet
        time.sleep(3600)
