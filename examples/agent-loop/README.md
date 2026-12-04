# agent-loop example (class D), with Riva as the trace source

A small tool-using agent works through a task list. For each task it asks a remote model endpoint for a plan and carries out the plan's actions. The example shows what the agent does when the endpoint cannot be reached or the node loses power.

The agent knows nothing about harshedge. It only emits OpenTelemetry spans, one per action, to [Riva](https://github.com/riva-labs-ai/riva) running next to it. `harshedge riva-bridge` reads the spans back from Riva and posts them to the collector as records. Any agent that can send OTLP traces can be scored this way without implementing the workload contract.

This is a rough example. The endpoint is a stub, not a language model: it returns a plan that is a fixed function of the task, so a faulted run can be compared with a fault-free one action by action.

## Parts

```
site pod (one per node)                              far side
+--------------------------------------------+       +------------------+
| agent --OTLP span per action--> riva       |  link | endpoint (stub)   |
|   |                              |         | <---> | collector        |
|   +-- plan request --------------|---------|-----> |                  |
|                     bridge <-----+ --------|-----> |                  |
+--------------------------------------------+       +------------------+
```

| File | What it is |
|---|---|
| `agent.py` | The agent, `VARIANT=naive` or `resilient`. Standard library only |
| `endpoint.py` | Far-side stub of the model endpoint: `GET /plan?task=<id>` |
| `Dockerfile` | Image for the agent and the endpoint |
| `Dockerfile.riva` | Riva 0.5.0 from PyPI |
| `k8s/` | `far.yaml` (endpoint), `workload.yaml` (agent + riva + bridge), `render.sh` |
| `demo-profile.yaml` | Compressed five-minute fault profile. Not a real site |
| `e2e.sh` | Baseline, naive, resilient, compare. `make e2e-agent` runs it |

## The two variants

| | naive | resilient |
|---|---|---|
| Place in the task list | In memory. After a restart it starts from the first task and repeats every action | Each action is one fsynced line in `actions.jsonl`; after a restart it skips what is there |
| Endpoint unreachable | Carries on with the last plan it got, which belongs to another task | Takes no action and tries again |
| Spans | Sent once, dropped if Riva does not answer | Kept until Riva confirmed them, sent again with their original time |

`actions.jsonl` on the node (`/var/lib/harshedge/agent-loop/agent/`) is the ground truth of what the agent did. `e2e.sh` copies it into each run directory so the records can be checked against it.

## How a span becomes a record

Riva stores each span as an event: span name as `tool_name`, start time as `timestamp`, attributes as `metadata`. It does not keep the span status, end time or span id, so the agent puts what the scorecard needs into attributes.

| Span attribute | Record field |
|---|---|
| `harshedge.run` | `run` (spans of other runs are skipped) |
| `harshedge.item`, e.g. `task-0007/step-1` | `item` |
| `harshedge.node` | `node` |
| `harshedge.action` (tool and arguments, canonical JSON) | `output_hash` = first 16 hex digits of its SHA-256 |
| `harshedge.error` (optional) | `error`, and `output_hash` = `error` |
| span start time | `ts` |

On the scorecard this gives:

- **Work redone**: the same item acted on more than once (an action repeated after a restart).
- **Silent errors**: an action that differs from the fault-free run's action for that item (acting on the wrong plan).
- **Missing**: an item never acted on, or acted on but never seen by Riva.

The bridge keeps Riva's event id as a cursor on the node's disk and advances it only after the collector accepted a batch, so a batch whose answer was lost with the link is sent again. The bridge is part of the test set-up, not of the agent, so it posts with `?dedup=1` and the collector drops a record whose run, item, node and time it already holds. Without that, the first two runs reported 5 to 12 duplicate deliveries per run that were the bridge's and not the agent's.

## Run it

```bash
make cluster-up        # once
make e2e-agent         # builds the images, then baseline, naive, resilient, compare
```

By hand, for one node:

```bash
NODE=harshedge-worker VARIANT=resilient RUN_ID=r1 examples/agent-loop/k8s/render.sh examples/agent-loop/k8s/workload.yaml \
  | kubectl --context kind-harshedge apply -f -
```

## Measured

Three passes on kind (3 workers, Kubernetes 1.37, Chaos Mesh 2.8.9, Riva 0.5.0), same profile and seed, 4 Dec 2026. Each faulted run had 14 link outages, 2 power cuts and 1 reboot, all applied. The table is the third pass, the first with the bridge's de-duplication.

| | naive | resilient |
|---|---|---|
| Completed | 90% (486 of 540 actions) | 100% |
| Work redone (actions repeated) | 146 | 0 |
| Silent errors (wrong action) | 33: 24 while the link was down, 9 other | 0 |
| Missing | 54, all not reached | 0 |
| Duplicate deliveries | 0 | 0 |
| Gaps found | No checkpoint; acts on stale input while the link is down | none |

Checked against `actions.jsonl` of every node, which the scorecard never sees: the naive agents carried out 657 actions, 25 of them after the run had ended; the other 632 are exactly the 632 records. 171 actions were repeats, 146 of them inside the run. 33 items had an action that differs from the fault-free plan. The resilient agents carried out 540 actions, each once, none wrong. Riva lost no span in any of the three passes, across six node kills.

Across the three passes the naive numbers were 147, 150, 146 actions redone and 36, 30, 33 wrong; the resilient variant was at zero each time.

The 9 wrong actions with cause `other` were taken just after a short outage had ended: the plan request failed during the outage and the agent acted on the old plan a second or two later. The cause is decided by whether the action falls inside an outage, so these are not attributed.

## Limits

- The endpoint is a stub. Nothing here says how a real language model behaves.
- Riva sees an action only if the span reached it. An action carried out just before a power cut, whose span was not yet sent, is in `actions.jsonl` but not on the scorecard for the naive variant.
- Riva's pattern detection (`retry_loop`, `dead_end`) is not used: it works on Claude Code session files, not on OTLP events. The repeated-action and wrong-action numbers come from the harshedge scorecard.
- Riva's `/api/events` returns the newest events of a time window up to a limit. The bridge asks for 24 hours and 100,000 events; a longer or busier run needs paging that Riva does not offer yet.
- Riva's web server is Flask's development server, bound to localhost inside the pod.
