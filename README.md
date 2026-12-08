<h1 align="center">Harsh Edge Testbed</h1>

<p align="center"><b>Find out how your edge AI behaves offline, throttled and corrupted, before it ships.</b></p>

<p align="center">
  <a href="https://github.com/riva-labs-ai/harsh-edge-testbed/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/riva-labs-ai/harsh-edge-testbed/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="LICENSE"><img alt="License: Apache 2.0" src="https://img.shields.io/badge/license-Apache%202.0-blue.svg"></a>
  <img alt="Go 1.22+" src="https://img.shields.io/badge/go-1.22%2B-00ADD8.svg">
  <img alt="Status: 0.2, early" src="https://img.shields.io/badge/status-0.2%20early-orange.svg">
</p>

<p align="center">
  <img src="demo/remote-iot-demo.gif" alt="Recorded session: a remote IoT site simulated for 72 hours, then a real agent traced by Riva run on a kind cluster under the same site's link outages, power cuts and CPU caps, scored, and compared naive against resilient" width="900">
  <br>
  <sub>A remote IoT site: 72 hours simulated, then a real agent on Kubernetes under the same faults, traced by <a href="https://github.com/riva-labs-ai/riva">Riva</a>, scored and compared. Unedited apart from shortened waits. <a href="demo/remote-iot-demo.mp4">MP4</a> · <a href="demo/README.md">what happens when</a></sub>
</p>

Teams are putting AI workloads on machines in rough places: gateways at remote industrial sites, drones, satellites. Today they mostly find out how the models behave under link loss, power limits, heat and data corruption after deployment. Two failures matter most and neither is visible from outside: silent wrong answers (a corrupted or stale model still returns results) and model updates broken by a power cut or a dropped link.

`harshedge` describes such an environment as a profile, compiles it into a reproducible schedule of faults, plays that schedule against real containers on a local Kubernetes cluster, scores how the workload coped, and reports what to fix.

```
profile (remote-site.yaml) ─► fault timeline ─► kind + Chaos Mesh ─► records ─► scorecard ─► gap report ─► fix ─► re-run, compare
```

## What you get

**A scorecard** against a fault-free baseline: what was completed, redone, lost, delivered twice, or wrong, and why it was wrong.

<img src="docs/images/scorecard.png" alt="Scorecard of a naive agent at a remote site: 84.7% completed, 197 actions redone after 7 interruptions, 30 silent errors (21 while the link was down), coverage 100%" width="760">

**A gap report**: each failure pattern mapped to a known fix, with the evidence and the number a re-run must bring to zero.

<img src="docs/images/gap-report.png" alt="Gap report with two gaps: No checkpoint (102 items) and Acts on stale input while the link is down (21 items), each with evidence, fix and proof on re-run" width="760">

**A before-and-after comparison** that proves the fix, gap by gap.

<img src="docs/images/compare.png" alt="Gap comparison: both gaps fixed, wrong_by_cause.during_link_down 21 to 0 and work_redone_per_interruption 28.1 to 0" width="760">

**The faults as they were really applied**, per node, from the runner's own clock.

<img src="docs/images/fault-timeline.png" alt="Fault timeline across three nodes: link outages, a 150-second low-power period, power cuts and reboots" width="760">

All four come from the recorded remote IoT run above ([HTML reports](demo/run-remote-iot/)). The numbers come from a stand-in workload under illustrative site values, compressed 288 times; they show what is measured, not how any real system behaves.

## Quick start

No cluster needed. `go.mod` asks for Go 1.22 or later. It compiles with 1.22.12; the tests were run with 1.27.4 only. There are no other dependencies.

```bash
make build                         # or: go build -o bin/harshedge ./cmd/harshedge
./bin/harshedge profiles
./bin/harshedge simulate --profile orbit-leo --duration 6h
./bin/harshedge report latest      # the scorecard and gap report again
```

`simulate` prints the path of the run's `report.html`; open it in a browser.

Example output of `simulate`, followed by a gap report per variant:

```
run 20261203-102339-orbit-leo: profile orbit-leo, seed 42, 3 nodes, 21600s of environment time in a 21600s run (1x)
events (naive, applied): 14 link_down, 12 power_low, 1 reboot, 6 bit_flip, 3 model_file_flip, 18 throttle
events (resilient, applied): 14 link_down, 12 power_low, 1 reboot, 6 bit_flip, 3 model_file_flip, 18 throttle

                        NAIVE                                           RESILIENT
completed               82.2% (15980/19440)                             86.8% (16882/19440)
work redone             1532 items, 1532 per interruption (1)           0 items, 0 per interruption (1)
recovery time           median 1.6s, max 3846.2s                        median 1.6s, max 3846.2s
silent errors           4074 (25.5% of delivered)                       2 (0% of delivered)
caught errors           0 (0 never completed)                           2 (0 never completed)
missing items           3460 (0 lost, 3460 not reached)                 2558 (0 lost, 2558 not reached)
duplicate deliveries    0                                               0
wrong answers by cause  4074 model_corrupted                            2 model_corrupted
deadline misses         no deadlines set                                no deadlines set
p95 latency             3000ms normal (11731), 8000ms throttled (5781)  3000ms normal (11149), 8000ms throttled (5733)
fleet version spread    longest split 0s, 0% non-latest (0/17512)       longest split 0s, 0% non-latest (0/16882)
coverage                100% (1/1 steps)                                50% (1/2 steps)
```

These numbers come from a synthetic workload and illustrative profile values. They show what the scorecard measures. They are not a claim about any real system.

### On a cluster

Needs Docker, kind, kubectl and Helm. Versions used are in the [tech stack](docs/tech-stack.md); a Docker VM of about 8 GiB is enough.

```bash
make cluster-up        # kind cluster "harshedge" (1 control plane, 3 workers) and Chaos Mesh 2.8.9
make e2e               # builds and loads both images, then baseline, naive, resilient, compare
make cluster-down
```

`make e2e` takes about 25 minutes: three runs of seven minutes each of the `model-update` example under `examples/model-update/demo-profile.yaml`. It writes the run directories to `.harshedge/runs/e2e-<stamp>-*`, each with `report.html`, and `compare.html` in the resilient one.

All three targets were run from nothing on the one laptop: `make cluster-up` took 69 s and `make e2e` 23.5 minutes. They have not been run on Linux or on another machine.

## How it works

| Layer | What it does | State |
|---|---|---|
| Simulate | A profile becomes a reproducible fault timeline, played against real containers on Kubernetes | Works on kind: link outages and link quality, power cuts, CPU budget, model updates, model-file bit flips |
| Diagnose | A scorecard against a fault-free baseline, with each failure tied to its cause | Works: nine numbers, cause links, coverage |
| Fix | A gap report: each failure mapped to a known fix, and a re-run that proves it | Works: nine rules, `report --compare` |

Design documents: [AI workloads spec](docs/ai-workloads-spec.md) and [tech stack](docs/tech-stack.md). The spec gives the measurements behind the design.

## Demo

Two recorded sessions are in [`demo/`](demo/README.md). Nothing in them is staged: every command shown ran, and every number came from that session.

| Session | What it shows |
|---|---|
| [Remote IoT site with Riva](demo/remote-iot-demo.gif) ([MP4](demo/remote-iot-demo.mp4), 2 min 52 s) | The `remote-site` profile simulated for 72 hours, then the `agent-loop` example on kind under the same site values, its actions traced by Riva, scored and compared. Naive: 84.7% completed, 30 wrong actions, 2 gaps. Resilient: 100%, none |
| [Model update over a bad link](demo/harshedge-demo.gif) (2 min 55 s, 12 MB) | The `model-update` example: model updates pushed through link outages, power cuts and corrupted model files. Naive: 93.6% completed, 155 silent errors, one broken update. Resilient: 100%, none |

Files of the model-update session:

| File | What it is |
|---|---|
| [`demo/harshedge-demo.gif`](demo/harshedge-demo.gif) | The recording, 2 min 55 s (12 MB). Waits are shortened; the session took 26 min 35 s |
| `demo/harshedge-demo.cast` | The same session for `asciinema play`, about 6 minutes |
| `demo/demo.sh` | The script that was recorded; `./demo/demo.sh` repeats it on your cluster in about 27 minutes |
| `demo/run/` | The run files of that session: records, applied-faults logs, scorecards, `naive/report.html`, `resilient/report.html`, `compare.html` and screenshots of the three pages |
| [`demo/README.md`](demo/README.md) | What happens when in the recording, the numbers of the session, and what they do and do not show |
| [`demo/VALIDATION.md`](demo/VALIDATION.md), `demo/validation/` | The validation of the whole stack: every check, its result and its evidence, and what was not done |

In that session the naive variant completed 93.6% of the items with 155 silent errors and one broken update; the resilient variant completed 100% with none. These are numbers from a stand-in model under a compressed profile, in one run.

## Status

This is version 0.2 in progress. Everything below was built and run on one laptop and one kind cluster on 3 Dec 2026. "Run on kind" means the `model-update` example was played end to end on that cluster: baseline, naive and resilient runs under the same seed, in several passes. The checks made, with their evidence, are in [`demo/VALIDATION.md`](demo/VALIDATION.md). Nothing here has been run by anyone else yet.

| Part | State |
|---|---|
| Profiles (`orbit-leo`, `drone-fleet`, `remote-site`) and custom profile files, with the `model` section | Working, tested |
| Compiler: profile to deterministic fault timeline, with model updates and an at-risk download | Working, tested |
| Heat and power model | Working, tested |
| Collector: result intake over HTTP, with the AI record fields | Working, tested, run on kind |
| Scorecard: nine numbers, JSON and HTML report | Working, tested, run on kind |
| Gap report and `report --compare` | Working, tested, run on kind. One "fixed" verdict in the example comparison is not earned, see known limits |
| `simulate`: synthetic workload against a timeline, no cluster | Working, tested |
| `run`, `baseline`, `score`: the CLI plays a timeline against a kind cluster and scores the records | Working, run on kind: all 30 planned events applied in each of eight faulted runs (four same-seed passes). Heat throttle and Ctrl-C cleanup are tested against a fake cluster only |
| Chaos Mesh Workflow output (`plan --format chaos-mesh`) | Accepted by Chaos Mesh 2.8.9 for all three built-in profiles (server dry-run); run once on two nodes. `run` does not use it |
| `model-update` example, naive and resilient | Working, run on kind. No real model: see [its README](examples/model-update/README.md) |
| `agent-loop` example (class D), naive and resilient, traced by [Riva](https://github.com/riva-labs-ai/riva) through `harshedge riva-bridge` | Working, run on kind three times; scorecard matches the agents' own action logs. The model endpoint is a stub: see [its README](examples/agent-loop/README.md) |
| CI (`.github/workflows/ci.yml`) | `unit` and `chaos-schema` pass on GitHub since 8 Dec 2026; the manual `e2e` job has never run |
| Environment API for workloads | Specified, not built |
| `safety-camera`, `leak-detect`, `pump-health` examples with real models | Specified, not built |
| Reproducibility across repeated cluster runs | Target not met. Three validation passes with the same seed: item counts repeat to within 1.2% of the items, timing-derived numbers differ by up to 33%, and the naive run reported 4, 4 and 5 gaps. A fourth pass after a cluster rebuild gave 4. The planned 10-run proof was not made |

## Focus

The first target is AI at remote industrial sites, using the `remote-site` profile. Four use cases, each meant to have a naive and a resilient example workload:

| Use case | Question it answers | Example |
|---|---|---|
| Model update over a satellite link (lead) | Does a power cut mid-download leave a broken box or a fleet on mixed versions? | Built, with a stand-in model |
| Safety cameras | Does it keep detecting through a long outage and deliver every alert once? | Not built |
| Leak and flare detection | Does a corrupted or stale model quietly miss leaks? | Not built |
| Predictive maintenance | Does heat throttling make the model late or wrong? | Not built |

The same system covers drones (`drone-fleet`) and satellites (`orbit-leo`) with other profiles.

## Commands

```bash
harshedge profiles                      # list built-in profiles
harshedge plan --profile drone-fleet --duration 2h --nodes 4
harshedge plan --profile orbit-leo --duration 3h --time-scale 10x --format json
harshedge simulate --profile remote-site --duration 72h --workload both
harshedge report latest                 # scorecard and gap report of the last run made without --out
harshedge report <run-a> <run-b>        # scorecards of several runs side by side, then each gap report
harshedge report --compare <run-a> <run-b>   # before and after, gap by gap
harshedge collector --listen 127.0.0.1:8080 --out records.jsonl
harshedge riva-bridge --run r-42 --riva http://127.0.0.1:8585 --collector http://127.0.0.1:8080   # an agent's spans in Riva -> records
```

On a kind cluster (`--context` is required; the current kubectl context is never used silently):

```bash
NODES=harshedge-worker,harshedge-worker2,harshedge-worker3
PROFILE=examples/model-update/demo-profile.yaml

# what a run would do; preflight only, nothing is changed
harshedge run --dry-run --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update

# the workload with no faults: only the model updates are played.
# --reference-cmd adds the right answer for every item under every model version
harshedge baseline --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update --run-id base-1 \
    --reference-cmd "kubectl --context kind-harshedge -n harshedge-far exec deploy/modelserver -c modelserver -- python /app/expected.py --nodes $NODES --items 1080"

# the same timeline with its faults, scored against the baseline
harshedge run --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update --run-id naive-1 \
    --workload naive --baseline .harshedge/runs/base-1/baseline.jsonl

# score stored records again, for example after a scorecard change
harshedge score --records records.jsonl --baseline baseline.jsonl \
    --timeline timeline.json --applied applied.json

# the link faults as one Chaos Mesh Workflow; node pod CIDRs are looked up with kubectl
harshedge plan --profile remote-site --duration 3h --time-scale 10x \
    --node-names $NODES --context kind-harshedge --format chaos-mesh > link.yaml
```

The workload must already be deployed, and each run needs a fresh deployment and a run id of its own: the workload puts the run id in its records. `deploy/e2e.sh` shows the whole sequence, including the deployment (1080 items for the fleet, which is what `--items` above must match).

For a workload that updates its model, give `baseline` a `--reference-cmd`. Without one the baseline knows each item only under the version the baseline run happened to produce it with, and a faulted run that produced it under another version is scored as unverified or as a stale-model error. Measured on the example with the same records: 155 silent errors with the reference records, 172 (17 of them `stale_model`) and 151 unverified items without. `harshedge <command> -h` lists every flag.

`--profile` takes a built-in name or a path to your own YAML file. `--seed` overrides the profile's seed. The same profile, seed, node list and duration always give the same timeline. `run` and `baseline` also take `--timeline <file>` to play a timeline compiled earlier.

Make targets:

| Target | What it does |
|---|---|
| `make build` | Builds `bin/harshedge` |
| `make test`, `make vet` | `go test ./...`, `go vet ./...` |
| `make test-example` | The example's own tests (host `python3`, 3.9 or later; about 30 s) |
| `make cluster-up`, `make cluster-down` | Creates or deletes the kind cluster with Chaos Mesh |
| `make images` | Builds the collector and example images and loads them into kind |
| `make e2e` | `build`, `images`, then the end-to-end run |
| `make e2e-agent` | The same for the `agent-loop` example: builds its image and Riva's, then baseline, naive, resilient, compare (about 20 minutes) |

## What a run does

`harshedge run` is the controller: it schedules every fault from its own clock. Nothing of harshedge runs inside the cluster except the collector.

| Event | How it is applied on kind |
|---|---|
| Link quality while up | One Chaos Mesh NetworkChaos per site node (netem: delay, loss, rate), on the far-side pods, held for the run |
| `link_down` | A NetworkChaos partition for the node's pod CIDR, on the far-side pods |
| `power_cut`, `reboot` | `docker kill` of the node container, then `docker start` |
| `power_low`, heat throttle | In-place resize of the pod's CPU limit. A budget of 50% means 50% of the limit in the manifest |
| `model_published` | A publish command (`--publish-cmd`) |
| Fault during a download | Triggered when the download progress the workload reports reaches the planned fraction, not at a planned time |
| `model_file_flip` | One random bit flipped in the model file on the node |

Before it changes anything it checks the cluster and refuses to start when something is off: a namespace without the label `harshedge.io/allow=true` or the annotation `chaos-mesh.org/inject=enabled`, a workload pod that is not pinned to its node or has no CPU limit and request, far-side pods on a site node, a run id the collector has seen before.

It writes `applied.json`: what was really applied and when, what was skipped and why. The scorecard uses that log, not the plan.

A run uses two namespaces. The site namespace holds the workload pods, one per worker node. The far namespace holds everything on the other end of the link (collector, model server), on the control-plane node, which is never power-cut. "Link" means site to far only: site-local traffic, DNS and kubelet probes stay up. `deploy/namespaces.yaml`, `deploy/collector.yaml` and `examples/model-update/k8s/` are working manifests. The rules a workload's manifest must follow are in section 6.8 of the spec.

## Profiles

A profile has four sections, an optional `model` section, `time_scale` and `seed`. See `profiles/` for the three built-ins.

| Section | What it models |
|---|---|
| `link` | Connectivity. `windows` mode gives one contact window per period, such as a ground pass. `random` mode alternates up and down periods, with optional outages that hit every node at once. `up` holds delay, jitter, loss and bandwidth while the link is up; `delay_ms` is one-way |
| `power` | The compute budget. A cycle lowers it for part of each period, such as an eclipse or night. Cuts remove power without warning |
| `heat` | Temperature rises with CPU use and falls toward ambient. Above a threshold the CPU is capped until the node cools |
| `corruption` | Bit flips in stored data and sudden reboots, as rates per node hour. `model_file_share_pct` aims a share of the flips at the model file |
| `model` | Size of the model file, how often a new version is published, and whether one download per run must be interrupted |

The built-in values are illustrative defaults. They are not calibrated against flight or field data. One value is measured: `remote-site` sets `link.up.effective_kbps: 650`, the TCP throughput seen over its shaped link, and computes download time from it.

Profile files use a small YAML subset: nested `key: value` maps and comments. Lists and other YAML features are rejected with an error, and so are unknown fields, so a typo cannot silently turn a fault off.

## Scorecard

Nine numbers per run, compared with a fault-free baseline of the same workload. The first five apply to any workload; the last four need the AI record fields.

1. **Completed.** Share of baseline items delivered at least once.
2. **Work redone.** Items produced a second time because progress was lost, in total and per power cut or reboot.
3. **Recovery time.** From the end of a link outage, power cut or reboot to the next correct result received from that node.
4. **Silent errors.** Items delivered with a wrong output and no error raised. Counted beside them: caught errors (the workload reported the failure itself), degraded and unverified items.
5. **Data integrity.** Missing items and duplicate deliveries. A duplicate is the same result received twice; it is not work redone. Missing items are split into lost (the node went on to later work without delivering them) and not reached (the tail of work a node never got to before the run ended); only lost items point to an in-memory queue.
6. **Wrong answers by cause.** Model file corrupted, stale model version, during throttling, or other. Decided by evidence in the record (checksum, version), not by which fault came last.
7. **Deadline misses.** Share of items late, how many of those under a CPU cap, and p95 latency throttled against not.
8. **Update outcome.** Per published version and node: applied, rolled back, left on old, or broken.
9. **Fleet version spread.** Longest time nodes ran different versions, and the share of outputs from a superseded version.

The report then adds:

- **Cause links.** Each wrong, late, missing, duplicated or redone item with its cause and the most recent fault on its node.
- **Coverage.** Share of workload steps that were hit by a link outage and by a power cut or reboot. Below 100% the report says the run is too short to trust.
- **Gap report.** Each failure signature mapped to a gap, a known fix and the number that must change on a re-run. Gaps the run could not have shown are listed as not tested.

## Workload contract

A workload posts one record per unit of work to the collector:

```json
{"run": "r-42", "item": "img-00317", "output_hash": "9f2c...", "node": "node-2", "ts": "2026-12-01T10:15:04Z",
 "model_version": "v7", "model_sha256": "5bd8...", "phase": "infer",
 "latency_ms": 184, "deadline_ms": 500, "error": "", "degraded": false}
```

`POST /v1/results` accepts one record, or one per line. `item` and `output_hash` are required; the rest is optional. The collector stamps the time it received each record. A batch with a bad record is rejected whole. `GET /v1/records?run=<id>` returns what it holds.

| Field | Why send it |
|---|---|
| `ts` | When the result was produced. Without it the record is marked `ts_missing`, and a re-sent result can be told from a second production only by its `output_hash` |
| `model_version`, `model_sha256` | Version and checksum of the model as loaded. They are the evidence for "stale" and "corrupted", and the baseline is keyed by item and version |
| `phase` | The workload step (`download`, `load`, `infer`, ...). Coverage is measured from it |
| `latency_ms`, `deadline_ms` | Deadline misses |
| `error` | Set it, with `output_hash` `"error"`, when the workload knows an item failed. That is a caught error, not a silent one |
| `degraded` | True on an answer reduced on purpose, such as one from a fallback model |

A model update is reported as records with `item` `update:<version>` and the checksum of the loaded file as `output_hash`.

For `run` to trigger a fault mid-download and to flip bits in the model file, the workload pod carries two annotations, `harshedge.io/progress-path` and `harshedge.io/model-path`, naming files under `/var/lib/harshedge/` on the node. Details are in the spec, sections 6 and 8.

## The simulated workload

`simulate` exists so the pipeline can be tried without a cluster. It models a batch job in two variants:

- **naive** keeps its position and its unsent results in memory and never checks its model file.
- **resilient** checkpoints after every item, keeps unsent results on disk and verifies the model checksum before each item. It pays a small CPU cost per item for this.

A `bit_flip` changes outputs with an assumed probability (`--flip-hits-output-pct`, default 30), and a `model_file_flip` always corrupts the model. Both are assumptions, not measurements.

## Known limits

- Everything on the cluster side was run on one kind cluster on one laptop. Scorecard numbers do not repeat within the 2% the spec asks for: across three validation passes with the same seed, item counts moved by up to 12 of 1080 items, recovery time by up to 12%, p95 latency by up to 16%, and the naive run reported 4, 4 and 5 gaps (`demo/VALIDATION.md`).
- In the example comparison "No degraded mode" is reported as fixed, and that is not earned: neither variant switches to a smaller model. The naive variant runs behind its schedule and its late items under a CPU cap are counted against that gap; the resilient variant stays on schedule.
- `run` works on kind only: a power cut is `docker kill` of the node container. It stops every process at once, but data already handed to `write()` is never lost that way, so a missing fsync is not detected.
- Bit flips are single random flips in the model file on disk. They do not reproduce real radiation behaviour, they rarely change an output, and they do nothing until the workload loads the file again. In the end-to-end naive runs every silent error came from a half-downloaded file, none from a flip; in two runs a node loaded a flipped file and its 35 outputs were all still right. A targeted flip mode is not built.
- Coverage in every end-to-end faulted run was 66.7%: the download step was not counted as hit, although the download was cut, because the example reports a download only when it completes. The reports carry "run too short to trust".
- The heat throttle and the cleanup on Ctrl-C are tested against a fake cluster only. The demo profile has heat switched off.
- Only the far-to-site direction of the link is shaped: downloads are rate limited, uploads are not.
- Link realism needs pod MTU 1500 on both ends; kind's default is 65535. The example and collector pods set it themselves. A workload of your own must too.
- Fault times are good to about a second. One exception: for about 20 s after a node comes back from a power cut or reboot, the container's CPU limit in the cgroup can differ from the limit the runner set, in either direction. `applied.json` records when the resize was called, not when the cgroup followed.
- The cause-link list in a report stops at 100 links, earliest first, so the examples under a gap come from the start of the run. The counts are exact.
- Heat and power are simple models, not physics.
- Time scaling compresses the fault schedule only. A real workload and a real download still run at real speed, so high scale factors make faults denser than reality.
- A run id is used once per collector: `run` refuses an id for which the collector already holds records older than the workload pods.
- The model download time of `remote-site` uses measured throughput. The other two built-in profiles have not been measured and use `bandwidth_kbps`, which is a lower bound on the download time.
- The simulator is a model of a workload. It does not run your containers. It cannot update its model, so it reports no update outcomes: the `model_published` events of a profile are not applied to it.
- The `model-update` example has no real model. The profile keys `model.endpoint` and `model.accelerator_cap_follows_cpu` are accepted and have no effect yet.
- `plan --format chaos-mesh` renders the link faults only, at one-second resolution. `run` does not use it.

## Roadmap

The same build order as section 14 of the [AI workloads spec](docs/ai-workloads-spec.md).

| Step | Deliverable | State |
|---|---|---|
| 1 | Chaos Mesh output run on kind and corrected | Done |
| 2 | `model-update` example, naive and resilient | Done, with a stand-in model |
| 3 | Profile `model` section and compiler events | Done |
| 4 | Collector and scorecard: record fields, numbers 6 to 9, cause links, coverage | Done |
| 5 | Gap report and `report --compare` | Done |
| 6 | The CLI as controller: `run`, `baseline`, `score` | Done on kind; partly verified |
| 7 | CI | Partly: unit and Chaos Mesh schema jobs pass on GitHub; the end-to-end job has never run |
| 8 | Reproducibility proof and a run long enough for 100% coverage | Partly: 4 passes instead of 10, 2% target not met; no run with 100% coverage |
| 9 | Environment API (`link_up`, `next_link_window_s`, `power_budget_pct`, `temperature_c`, ...) so workloads can plan around the predictable part of the schedule | Not built |
| 10 | Targeted bit-flip mode | Not built |
| 11 | `safety-camera`, `leak-detect` and `pump-health` examples with real models | Not built |
| 12 | Runs against open-source edge AI stacks and a public report of what broke | Not built |

Later: a VM harness (system updaters, lost unsynced writes), K3s, an in-cluster operator, GPU nodes, the agent-loop class with a real language model.

## Layout

```
cmd/harshedge/        CLI
profiles/             built-in profiles
internal/profile/     profile type, loading, validation
internal/miniyaml/    the small YAML subset parser
internal/rng/         seeded random streams
internal/compiler/    profile -> timeline, model updates
internal/model/       heat and power model
internal/collector/   result intake
internal/scorecard/   the nine numbers, cause links, coverage, HTML report
internal/gaps/        gap rules, gap report, run comparison
internal/sim/         synthetic workload, no cluster
internal/chaosmesh/   Chaos Mesh Workflow and NetworkChaos output
internal/runner/      plays a timeline against a kind cluster, applied-faults log
internal/rivabridge/  turns the spans an agent pushed to Riva into records
deploy/               kind config, Chaos Mesh values, namespaces, collector, cluster and end-to-end scripts
examples/model-update/  the example workload, its model server and manifests
examples/agent-loop/    a tool-using agent traced by Riva (class D), stub endpoint, manifests
demo/                 recorded sessions, their run files, validation report and evidence
docs/                 AI workloads spec, tech stack, README images
.github/              CI, issue and pull request templates
Makefile              build, test, cluster and end-to-end targets
```

## Contributing

Bug reports, profiles from real sites, new example workloads and gap rules are all welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md); report security issues as described in [SECURITY.md](SECURITY.md). Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).

## Licence

Apache 2.0, see [LICENSE](LICENSE).
