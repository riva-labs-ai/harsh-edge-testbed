# Harsh Edge Testbed: AI workloads spec

Status: draft, updated 3 Dec 2026. Scope: version 0.2. This spec narrows `harshedge` to AI workloads at remote industrial sites and widens it from a fault injector to a full system that simulates the site, diagnoses what broke, and says what to fix.

On 3 Dec 2026 the cluster side was built and run on one kind cluster on one laptop. Many rules below changed because of what those runs showed. Where a rule rests on a measurement, the measurement is given. "Measured" and "observed" mean on that cluster (kind 0.33.0, Kubernetes 1.37.0, Chaos Mesh 2.8.9, Docker Desktop on macOS arm64), usually in a single run. The end-to-end run was later repeated four times with the same seed: three passes as a validation, and one more after the cluster was deleted and rebuilt with `make cluster-up`. Where those passes changed or widened a figure, both are given. The full list of checks is in `demo/VALIDATION.md`. Each section says what is built and what is not.

## 1. Why AI only

AI is the part of edge computing that is growing fastest, and it fails in ways ordinary chaos tools do not measure:

- **It fails silently.** A corrupted model file, a half-applied update or a throttled accelerator still returns answers. They are just wrong or late. A fault-injection study on an edge vision pipeline described the worst case as a system that "continues operating while quietly accepting the wrong version of reality" ([Semiconductor Engineering, on a Keysight white paper](https://semiengineering.com/fault-injection-and-false-state-in-live-perception-pipelines/)).
- **Its updates are big and fragile.** Model files are hundreds of MB to GB, shipped over thin or intermittent links. Red Hat's edge MLOps guide lists reaching devices with no network path and moving large model artifacts over constrained links as open problems, and notes that compiled engines (TensorRT) may need rebuilding after driver or CUDA changes ([Red Hat](https://www.redhat.com/en/blog/mlops-edge-running-ai-models-edge)).
- **Its outputs feed decisions directly.** Inference results drive alerts, shutdowns, flight paths and what gets downlinked, so a wrong answer costs more than a missing one.

The scorecard measures the most important AI failure: silent errors, items whose output differs from a fault-free baseline with no error raised. This spec adds what is specific to models.

## 2. Focus: remote industrial sites, four use cases

Decided 2 Dec 2026. The beachhead is AI at remote industrial sites (oil and gas, pipelines, mining, utilities). All four use cases run on the `remote-site` profile and the same faults; each adds one example workload. Model updates lead the launch demo and the customer interviews. Defense and orbital compute use the same system with other profiles, later.

| Use case | Class | Question it answers | Main faults | State |
|---|---|---|---|---|
| Model update over a satellite link | C | Does a power cut mid-download leave a half-written model loaded, a box that will not start, or a fleet on mixed versions? | Link drops and low bandwidth during download, power cut mid-download, reboot | **Lead.** Built with a stand-in model, run end to end on kind |
| Safety cameras (hard hats, danger zones) | B | Does it keep detecting through a 6-hour outage and deliver every alert exactly once when the link returns? | Long link outage, reboot, CPU throttling | Not built |
| Leak and flare detection | A / B | Does a corrupted or stale model quietly miss leaks? | Model-file bit flip, stale model version | Not built |
| Predictive maintenance (pumps, turbines) | B | Does heat throttling make it late or wrong, and are readings lost in outages? | Heat throttling, power budget drops, link outage | Not built |

The examples are meant to be rough: CPU only on kind, a small public model, replayed public data, a naive and a resilient variant, records posted to the collector. No tuning or polish until a customer pays for a report.

## 3. The system: simulate, diagnose, fix

| Layer | What it does | Built on | State |
|---|---|---|---|
| 1. Simulate | A profile becomes a reproducible fault timeline, played against the real AI containers | `harshedge` compiler and profiles; Chaos Mesh; Linux netem; in-place pod resize; kind | Built for kind. `harshedge run` plays the timeline from the CLI |
| 2. Diagnose | Scorecard, plus links that tie each failure to its cause and to the most recent fault, naive vs resilient, across the fleet | Collector and scorecard | Built: nine numbers, cause links, coverage |
| 3. Fix | A gap report: each failure signature mapped to a known remedy, ranked, and a re-run that confirms the fix | Rule table in Go (`internal/gaps`) | Built: nine rules, `report --compare` |

The rest of this spec follows those layers: profiles, faults and the environment API are Simulate; the workload contract and scorecard are Diagnose; the gap report is Fix.

## 4. Workload classes

`harshedge` v0.2 supports four classes of AI workload. Each is a container, or a few, on Kubernetes (kind today; K3s later).

| Class | Example | What usually breaks |
|---|---|---|
| A. Batch inference | Classify or filter a fixed set of images on board before downlink | Lost progress on power cuts, results lost in memory during link outages, wrong outputs from a corrupted model file |
| B. Streaming perception | Camera frames → detector → events over MQTT to a site or cloud broker | Events dropped or duplicated across outages, unbounded buffers, latency blowing past deadlines under throttling, stale or wrong detections |
| C. Model update | Pull a new model version and switch to it | Download cut by link loss or power loss, half-written model file loaded, no rollback, fleet left on mixed versions |
| D. Agent loop | A small tool-using agent working through a task list, with a model endpoint that may be local or remote | Actions taken while the model endpoint is unreachable, retries that repeat actions, tasks lost on reboot |

Class D has one rough example, `examples/agent-loop`, built ahead of the other industrial cases to try Riva as a trace source. The agent emits one OpenTelemetry span per action to Riva; `harshedge riva-bridge` turns the spans into records, with `item` = task and step and `output_hash` = the hash of the action taken. A repeated action is then work redone and an action that differs from the fault-free plan is a silent error; no per-task oracle is needed because the endpoint is a deterministic stub, not a language model. Run on kind three times: the naive agent repeated 146 to 150 actions and took 30 to 36 wrong ones, the resilient agent none, and the scorecard matched the agents' own action logs exactly (see the example's README). The profile keys that exist for class D (`model.endpoint: remote`) are parsed and validated and have no effect in 0.2.

**A streaming source must be a fixed list.** The scorecard compares a run with a baseline item by item, so a class B workload needs a source that gives the same items in both runs. The source is a replayed, numbered list: item `k` has a fixed id and a due time of process start plus `k` × interval. `latency_ms` is measured from the due time, not from when the workload got round to the item. Each node works through its own share of the list in order. The `model-update` example already works this way. A live camera or a random generator cannot be scored. What a streaming workload should do with frames that fell due while the node was switched off (skip them, or catch up) is not decided; the example restarts its due times at process start, so time switched off is not counted as lateness.

Out of scope for v0.2: training, federated learning, and the smallest devices that run plain containers without Kubernetes (Podman or systemd). These are candidates for later versions.

## 5. Profiles

Profiles keep their four sections and stay in the small YAML subset (nested maps, no lists, unknown fields rejected). v0.2 adds one optional section, `model`, and two optional keys. A profile without them compiles to the same timeline as before; this is tested against stored timelines.

```yaml
link:
  up:
    delay_ms: 600
    jitter_ms: 80
    loss_pct: 1
    bandwidth_kbps: 2000
    effective_kbps: 650        # NEW: TCP throughput measured over this shaped link

corruption:
  bit_flips_per_node_hour: 0.01
  reboots_per_node_hour: 0.02
  reboot_down_s: 180
  model_file_share_pct: 50     # NEW: share of bit flips aimed at the model file instead of other stored data

model:                         # NEW, optional
  size_mb: 400                 # artifact size in units of 1,000,000 bytes
  updates_per_day: 1           # how often a new model version is published
  update_at_risk: true         # at least one download per run is hit by a power cut or a link drop
  endpoint: local              # local | remote. Accepted; no effect in 0.2 (class D, later)
  accelerator_cap_follows_cpu: true  # Accepted; no effect in 0.2 (no accelerator on kind, later)
```

All of this is built and tested. `model_file_share_pct` above 0 needs a `model` section. Negative delay, jitter or bandwidth and loss outside 0 to 100 are rejected.

### Units of the link values

- `bandwidth_kbps` is kilobits per second. It is rendered as `<n>kbit`. Chaos Mesh hands the unit to `tc`, where `kbps` and `mbps` mean kilobytes and megabytes per second, a factor of 8.
- `delay_ms` is a **one-way** delay. The runner shapes one direction, far side to site, so a round trip grows by one `delay_ms`. Measured: 600 ms shaped in one direction gave a 600 ms ping round trip, in both directions 1200 ms. In the end-to-end run a configured 40 ms gave 41.6 to 43.2 ms. If a profile value was meant as a satellite round trip, halve it. The built-in `remote-site` says 600 and it has not been decided which was meant.
- `loss_pct` is per shaped direction too.
- Only far-to-site traffic is shaped. A download is rate limited; an upload from the site is not. Shaping the site-to-far direction in a way that survives pod recreation was not tested.

### Download time

Download time = `size_mb` × 8000 / `link.up.effective_kbps`, or / `bandwidth_kbps` when `effective_kbps` is not set, counted over link-up time. It makes no progress while the node's link is down.

The plain bandwidth figure is right only for a link without loss. Measured with a 20 MiB file over a 2000 kbit/s limit, pod MTU 1500, TCP cubic:

| Link | Time | Throughput |
|---|---|---|
| Rate limit only | 87.3 to 87.7 s | about 1915 kbit/s (formula: 83.9 s) |
| Rate limit, 600 ms delay, 80 ms jitter, no loss | 97 s | 1727 kbit/s |
| Rate limit, 600 ms delay, 80 ms jitter, 1% loss (`remote-site`) | 223 to 317 s | 530 to 750 kbit/s |

Loss is what costs: about a third of the rate limit. `remote-site` therefore sets `effective_kbps: 650`, which makes a 400 MB download 4,923 s of link-up time, not 1,600 s. `orbit-leo` and `drone-fleet` have not been measured and still use `bandwidth_kbps`, which is a lower bound on their download time.

Progress inside a download is uneven (2.8 MB in one 10 s interval, 0.4 MB in another), so the time at which a download reaches a given byte cannot be computed from a rate. This is why at-risk faults are triggered from observed progress (section 6.6).

### Compiler events

- `model_published` (one per node per version, same time on every node). Its params carry the computed download: `download_s`, `download_end_s`, `download_completes`, and with `update_at_risk` an `at_risk_fraction` between 0.2 and 0.8.
- `model_file_flip` (node, at), drawn from `model_file_share_pct` of the existing bit-flip rate. The remaining flips stay `bit_flip`.
- When `update_at_risk` is true and the natural schedule does not already interrupt a download, the compiler adds one `power_cut` or `link_down` at the moment the computed download reaches its `at_risk_fraction`. The fault must fall after at least 20% of the download's link-up time and while the node is switched on. The schedule stays deterministic for the same profile, seed, node list and duration.

Values in the built-in profiles (illustrative, like the rest):

| Profile | size_mb | updates_per_day | effective_kbps | Download |
|---|---|---|---|---|
| orbit-leo | 200 | 0.2 | not measured | 80 s at `bandwidth_kbps`, a lower bound |
| drone-fleet | 150 | 1 | not measured | 240 s at `bandwidth_kbps`, a lower bound |
| remote-site | 400 | 1 | 650 (measured) | 4,923 s |

### Model size does not match the examples

The profiles say 150 to 400 MB. The example models are small: `model-update` uses a generated stand-in file, and the planned ONNX models are a few MB to tens of MB. For update tests the file on the wire must have the profile's size. `model-update` generates its file at `size_mb` × 1,000,000 bytes. A real-model example must either pad its artifact to `size_mb` or run under a profile whose `size_mb` is the real size. Not solved: the example workload holds the whole model in memory (two copies during a resilient switch) under a 192Mi limit, so it has only been run with a 3 MB model. A 400 MB run has not been made.

### Run length and time scale

`time_scale` compresses the fault schedule only. A download moves real bytes and inference does real work, so both run at real speed. At 10x a download is exposed to ten times as many faults as at 1x.

| Purpose | What to run | Length | State |
|---|---|---|---|
| Try the pipeline | `simulate`, no cluster | Seconds | Works |
| Demo and CI end to end | `examples/model-update/demo-profile.yaml` at time scale 1: two updates of a 3 MB model, one power cut mid-download | 7 minutes a run plus about a minute of setup; three runs (baseline, naive, resilient) | Run several times on the laptop, four of them as same-seed passes of the final code. Not run in CI |
| `remote-site` with one real update | With seed 42 the first publish falls 72,660 s (20.2 h) into environment time and the download needs 4,923 s of real link-up time. At time scale 1 that is about 22 hours; at 10x about 2 hours to the publish plus about 82 minutes of download, in which the faults are ten times denser than at the site | Hours | Not run |
| Reproducibility proof (section 12) | 10 runs each of naive and resilient under the demo profile | About 3 hours | Not run. 3 runs each were made, not 10 (section 12) |

A run is only as good as its coverage (section 10). Every end-to-end faulted run of the demo profile reached 66.7% and is flagged too short to trust. The report then suggests running longer or raising the time scale. For a model-update run only the first helps: a higher time scale does not shorten the download.

Other seeds move the first publish: it falls at a seeded point in the first update period, so a run shorter than one period may hold no update at all.

## 6. Fault injection

### 6.1 Topology: a site and a far side

A run uses two namespaces.

| | Site namespace | Far namespace |
|---|---|---|
| Holds | The workload pods, one per simulated node, and anything site-local (a local broker, a buffer) | Everything on the other end of the link: the collector, the model file server, an upstream broker |
| Where | Each pod pinned to one worker node | On the control-plane node, or another node that is never power-cut |
| Pod label | none required | `harshedge.io/role=far` |
| Namespace label | `harshedge.io/allow=true` | `harshedge.io/allow=true` |
| Namespace annotation | `chaos-mesh.org/inject=enabled` | `chaos-mesh.org/inject=enabled` |
| Restarts during a run | Yes, at every power cut and reboot | Never |

"Link" means reachability between a site and the far side, and nothing else. Site-local traffic, DNS and kubelet probes stay up through every link fault.

Both namespaces need the Chaos Mesh annotation, because the cluster runs Chaos Mesh with `enableFilterNamespace`. A namespace named in a chaos object without it is not an error: the object is accepted, reports `Selected=False`, and nothing is injected. Observed: all probes stayed up for the whole "outage". An outage that injected nothing must not be scored as survived, so the runner checks the annotation before it starts.

Rules that follow from the topology:

- Far pods must not run on a site node. A far pod inside a site's pod CIDR is cut off with the site, and it would restart at a power cut.
- Connections across the link are opened by the site, or go far to site by pod IP or headless name. A connection the far side opens to a site Service ClusterIP is not cut (observed).
- The node that hosts the far pods needs a chaos-daemon. The stock chart does not put one on a tainted control-plane node; `deploy/chaos-mesh-values.yaml` does. The Chaos Mesh controller sits there too, so a site power cut cannot stop link faults from being applied or removed.

### 6.2 Link faults

Link faults are enforced in the far-side pods and match the site by its node's pod CIDR (`externalTargets`).

```yaml
# link down for one site node
action: partition
mode: all
direction: both
selector: {namespaces: [<far>], labelSelectors: {harshedge.io/role: far}}
externalTargets: [<pod CIDR of the node>]

# link quality while up: ONE object per site node, held for the whole run
action: netem
mode: all
direction: to
selector: (the same)
externalTargets: [<pod CIDR of the node>]
delay: {latency: 600ms, jitter: 80ms, correlation: '0'}
loss:  {loss: '1', correlation: '0'}
rate:  {rate: 2000kbit}
```

A block whose profile value is 0 is left out. Overlapping pod CIDRs are refused.

Why this form, and why the obvious ones are wrong:

| Form | What happened on the cluster |
|---|---|
| Untargeted partition on the site pods (what 0.1 generated) | It unplugs the pod: site-local traffic, DNS and kubelet probes all failed. Pods with a liveness probe were restarted 4 times in 90 s. That would be scored as a workload failure. Never emitted |
| Partition on the site pods, targeted at the far namespace | Correct while nothing restarts. A site pod recreated during the outage had a working link from its first probe, while the object still reported `AllInjected=True`. Power cuts restart site pods, so this form leaks |
| Partition on the far pods against the site's pod CIDR | A site pod recreated mid-outage was cut from its first probe until recovery. Site-local, DNS and external traffic stayed up. **Used** |
| Separate `delay` and `bandwidth` objects on the same target | Both reported injected. Only the rate limit applied; round trip stayed at 0.1 ms. Never emitted |
| One object, `action: netem` with a `bandwidth` field | Accepted. Only the delay applied. Never emitted |
| One object, `action: netem` with `delay`, `loss` and `rate` | One netem qdisc with all three. **Used** |

Chaos Mesh reports `AllInjected=True` in several of the failing cases, so the status alone is not proof. The runner checks each link fault reached `AllInjected`, and for link quality also pings the site pod from a far pod and compares the round trip with the configured delay. Rate and loss are not checked.

One known side effect: all sites share the far pods, and Chaos Mesh re-applies a far pod's whole rule set when any object on it starts or ends. A site whose link was up lost a single packet at some of those moments.

**Pod MTU must be 1500 on both ends of the link.** kind's pod network has MTU 65535. TCP then sends segments about 45 times larger, so a 1% packet loss hits about 45 times fewer bytes: the full `remote-site` link downloaded 20 MiB in 88 to 95 s at the default MTU, almost as if there were no loss, against 223 to 317 s at MTU 1500. A rate limit with a small burst also dropped every packet at the default MTU. Every pod on the link sets its own MTU with an init container (`NET_ADMIN`, `ip link set dev eth0 mtu 1500`), which runs again after a node restart. The collector, the model server and the example workload do this. A workload of your own needs the same. Setting the MTU for the whole cluster was not tested.

### 6.3 Timing, and who schedules

Two outputs exist for the same faults.

| | `harshedge plan --format chaos-mesh` | `harshedge run` |
|---|---|---|
| What | One Chaos Mesh Workflow for the run: link outages and link quality | The CLI applies every fault itself, from its own clock |
| Covers | Link faults only | Link, power, CPU, model publishes, model-file flips |
| Resolution | Whole seconds; outages are at least 1 s | Milliseconds on its own clock |
| Log of what happened | None of its own | `applied.json` |

**Workflow layout.** The entry is a Parallel of, per site node, one link-quality object and one Serial chain: wait, outage, wait, outage. Waits are computed from absolute whole-second boundaries, so rounding does not add up. The layout 0.1 generated, one Parallel branch per outage each with its own wait, was wrong. Measured with that layout: with 8 outages the start drift grew from -0.1 s to +4.5 s and the last outage was cut short by the entry deadline; with 34 branches starts were 7.7 to 27.4 s late, three outages were never injected, and the Workflow still reported success. Outages shorter than about 0.7 s were accepted by Chaos Mesh and never injected.

The serial layout was run once on two nodes with four outages each. Starts were within about 0.5 s early to 1.4 s late and ends within about 1 s early to 2.5 s late, read from a probe that samples twice a second. An earlier serial-chain test showed no accumulated drift over 34 outages but one unexplained constant offset of 11 s in one run.

**For 0.2 the controller is the CLI.** `harshedge run` schedules client-side from the compiled timeline. There is no in-cluster controller. Measured over two end-to-end runs of 29 timed events each: mean start drift +0.1 to +0.2 s, largest 0.3 to 1.7 s; an event's time is the moment its command returned, and how long the command took is recorded beside it. In the four later passes (eight faulted runs, 30 events each) every event was applied and none skipped; mean start drift was 0.09 to 0.12 s and the largest 0.52 s, leaving out the fault triggered from download progress (section 6.6); the largest drift in length was 1.21 s.

**The applied-faults log.** `harshedge run` writes `applied.json`: every event it applied with its real start and length, the planned values next to them, every planned event it skipped and why, every check it made, and any problem. **The scorecard uses the applied log, not the plan.** A fault that was planned and not applied is not a fault the workload survived. `score` without an applied log scores the plan and says so (`fault_source: planned`).

A `bit_flip` (a flip in other stored data) has no target on a cluster and is always skipped with that reason. Very short link outages can be removed before a status check sees them; they are logged as not verified.

### 6.4 Power cut and reboot

On kind a power cut or reboot is `docker kill <node container>`, a wait of `cut_down_s` or `reboot_down_s`, then `docker start <node container>`. Start and end times come from the runner's own clock.

Observed with this mechanism: every process on the node stopped in the same second with no SIGTERM. Workloads were writing again 3 to 4 s after `docker start`; the pod network followed about 10 s later. Pods come back as the same pod with a new IP.

What was tried first, and why it is wrong:

| Mechanism | What happened |
|---|---|
| Delete the node's pods, then cordon (the earlier spec) | All workloads were recreated on the node before the cordon landed and were running again within 5 s. Zero downtime |
| Cordon first, then delete | A DaemonSet pod came straight back (it tolerates cordon). A Deployment not pinned to the node restarted on another node and abandoned its state |
| Force-delete of pods (`--grace-period=0 --force`) | Every process got SIGTERM and kept running about 2 s. A naive workload with a SIGTERM handler can flush and look resilient. This is a shutdown with warning, not a power cut |
| `NoExecute` taint | Processes ran for their full 29 s grace period after the "cut". The taint also evicted Chaos Mesh's own pods from the node |
| `docker stop` of the node | SIGTERM, then 2 to 3 s more |

Three things the runner must do, and does:

- **Take times from its own actions.** The Kubernetes API reported the killed node Ready for 47 to 50 s and its pods Running for the whole of a 60 s outage.
- **Re-arm chaos.** A network chaos on a pod did not survive the node restart: a 150 ms delay measured 0.117 ms afterwards while the object still reported `AllInjected=True`. Because link faults are enforced on the far pods, which never restart, this mostly does not arise. The runner still checks: 20 s after power-on it measures the round trip to the node again and applies the link-quality object again if the delay is gone.
- **Refuse a control-plane node as a site node** when the timeline has power events. Switching it off stops the API server.

For clusters where a node cannot be stopped, a soft cut was tried once and worked: a `NoSchedule` taint, freeze the pod cgroups, force-delete the pods, wait, remove the taint. It is not built into the runner. `run` works on kind only.

### 6.5 CPU budget and heat throttle

The power budget and the heat throttle are applied by resizing the pod's CPU limit in place, through the `pods/resize` subresource. No node agent and no privileged access are needed.

**Budget percent means percent of the baseline CPU limit**, the `limits.cpu` the workload declares in its manifest. It cannot mean percent of the node: every kind node and every pod sees all 10 host CPUs, with or without a limit. The applied limit is baseline × min(power budget, heat cap) / 100, rounded up to a multiple of 10m, never below 10m and never above the baseline. With a 500m baseline the usable step is therefore 2%.

Measured: a resize took effect in well under a second with no container restart. Limits of 501m to 510m all gave the same quota, and 1m and 5m both gave 10m, which is where the rounding rule comes from. In the end-to-end run `cpu.max` read 25000 during `power_low` at 50% of 500m and 50000 after.

**The cap lags after a node restart.** Observed once, in a validation pass: when a node came back from a reboot, the container's cgroup kept the limit the pod had before for about 20 s, whatever `limits.cpu` said. One pod ran uncapped from 56.6 s to 78.7 s inside a low-power interval, and capped from 129 s to 149 s after the interval had ended at 107 s. The applied log records the time of the resize call, not of the cgroup, so for those seconds the scorecard's "produced under a CPU cap" is wrong for that node. Not fixed.

Preconditions, checked before a run:

- Every container under test declares a CPU limit (the baseline) and a CPU request. A pod without them cannot be resized this way.
- The request is no higher than the lowest cap the run will apply. The limit cannot go below the request.

Not checked: a workload should set a fixed thread count, because it still sees every host CPU when capped.

The patch must be a JSON patch on `/spec/containers/N/resources/limits/cpu`; a merge patch is rejected. Writing `cpu.max` by hand in the node was tried and rejected: the value was reset by a container restart, by any later resize of the pod, and once by a resize of a neighbouring pod.

Heat: the runner reads each pod's CPU use from its cgroup (`cpu.stat`) every 5 s, advances the profile's heat model, and applies or lifts the throttle as a `throttle` event. **This path is unit-tested only.** The demo profile has heat switched off, so it has not run on the cluster. Throughput under a cap fell roughly in proportion in the probes, with one reading well below proportional that could not be separated from other load on the host; report latency against the applied cap, not against an assumed slowdown.

On GPU nodes the same budget should cap the accelerator. Nothing is built for that; see "Later" in section 14.

### 6.6 Model faults

| Fault | How it is applied | State |
|---|---|---|
| Model published | The runner runs a publish command at the planned time (`-publish-cmd`; the default calls the example's model server) | Built |
| Update interrupted (`update_at_risk`) | **Triggered from observed download progress, not from a computed time.** The workload reports its download in a JSON file on the node (pod annotation `harshedge.io/progress-path`: `version` and `fraction`, bytes received over size). The runner polls it and applies the planned power cut or link drop when the fraction reaches the planned one | Built |
| Model file bit flip | One bit flipped in the file named by the pod annotation `harshedge.io/model-path`, on the node. The path may be a glob; the newest match is hit. Both paths must lie under `/var/lib/harshedge/` | Built |
| Remote model endpoint down (class D) | A partition between the workload and the endpoint only | Not built. The `agent-loop` example puts the endpoint on the far side, so every `link_down` cuts it |

At-risk trigger, measured: planned at 24.2% of the download, fired at 28.4% in the naive run and 26.2% in the resilient run. Progress is polled once a second, so the trigger overshoots by a few points. The planned time was 88.7 s; the trigger fired at 95.3 s and 91.3 s. Over the eight faulted runs of the four later passes it fired at 26.2% to 30.6%, 2.2 to 6.8 s after the planned time. The node therefore loses a different amount of the download in each run, which is one reason scorecard numbers differ between runs (section 12).

### 6.7 Bit flips: what a flip does and does not do

Stated plainly, because the earlier spec overstated it.

- **What the tool does today.** One uniformly random bit of the model file on disk is inverted. The byte, the bit and the file size are written to the applied log. Nothing else: no flips in memory, no flips in other files.
- **A flipped file has no effect until the next reload.** A workload that loaded the model at start keeps computing with the clean copy in memory. In the end-to-end naive run one node received 4 flips, never reloaded the flipped file, and sent 0 wrong outputs and 0 records with a changed checksum. The flip only matters once the process restarts, or the workload reloads or re-verifies the file. This is also why a flip is not accepted as the cause of a wrong answer without checksum evidence (section 9). In two of the four later passes a flip landed while a naive pod was restarting after the reboot, and the pod loaded the flipped file: each time 35 records carried the changed checksum, and all 35 outputs were still right.
- **A uniformly random flip rarely changes an output.** In the `model-update` example one inference reads 4,096 bytes of a 3,000,000-byte file, so one flipped byte can change about 1 output in 700. For a real model the argument is by reasoning, not measured here: most bits of a float weight are low-order mantissa bits, and outputs are compared after rounding to 2 decimals (section 8), so most single flips will not move the rounded output. The published damage from single flips comes from particular bits, mostly high exponent bits ([Terminal Brain Damage](https://arxiv.org/abs/1906.01017)).
- **So all 155 silent errors of the end-to-end naive run came from a torn file, not from a flip.** The same held in the four later passes (156, 156, 155 and 155 silent errors, every one from the node with the cut download). They came from the one node whose download was cut by the power cut at 28% and which loaded the 851,968 bytes it had as if they were the 3,000,000-byte model. Their cause reads `model_corrupted` because the checksum differed, which is correct. Of the 10 flips applied in that run, none can be shown to have changed an output on its own.
- **In the simulator** a planned `model_file_flip` always corrupts the model, and a `bit_flip` changes outputs with an assumed probability (`--flip-hits-output-pct`, default 30). Both are assumptions, not measurements.

Still open, not built:

1. A **targeted flip mode** that aims at bits known to matter (a high exponent bit of a weight, a byte in a header or index), so that a short run can show the difference between a workload that verifies its model and one that does not.
2. **Injected against effective counts**: for each flip, whether the workload loaded the flipped file at all, and whether any output changed. Today the report gives the number injected and the number of wrong outputs with a changed checksum, and cannot connect the two.
3. Flips in a loaded model's memory.

### 6.8 How a workload must be deployed

These are checked by `harshedge run` before it changes anything; a run that fails one is refused.

- One pod per simulated node, pinned with `nodeSelector: kubernetes.io/hostname`. A StatefulSet with one replica per node works well: after a power cut the same pod restarts in place.
- A CPU limit and a small CPU request on every container (section 6.5).
- No blanket toleration (`operator: Exists` with no key).
- Exactly one workload pod per site node in the site namespace (narrow with `-selector`).
- The two path annotations (section 6.6), when present, name paths under `/var/lib/harshedge/`.

Not checked, but required:

- State on a hostPath under `/var/lib/harshedge/<name>`. Not `/tmp` or `/run` (tmpfs in a kind node, wiped by a node restart), not emptyDir. Files under `/var` survived every node kill.
- Reach the far side by Service or DNS name. Pod IPs change at every power cut.
- Start cleanly when the container is restarted in place.
- Set the pod MTU to 1500 (section 6.2).
- Liveness probes are allowed. Link faults do not disturb them.

### 6.9 Safety

`harshedge run` acts only on namespaces labelled `harshedge.io/allow=true`, and needs `-context` named explicitly; the current kubectl context is never used silently. Verified on the cluster: a run against the `default` namespace was refused. It writes to a node's file system only below `/var/lib/harshedge/`. On Ctrl-C, SIGHUP or a panic it removes every chaos object, starts every node it stopped and restores every CPU limit; this cleanup is tested with a fake cluster and has not been triggered on the real one.

## 7. Environment API

**Not built.** No node agent exists and neither example variant reads an environment API. This section is the design.

A local HTTP endpoint on each node gives a workload the part of the schedule a real device could know:

```json
{"link_up": false, "next_link_window_s": 412, "power_budget_pct": 30, "temperature_c": 71,
 "model_update_pending": true, "next_power_drop_s": 120}
```

- `power_budget_pct` is a percent of the pod's baseline CPU limit (section 6.5).
- **`next_power_drop_s` covers the predictable power cycle only**: the seconds until the next `power_low` period of the profile's cycle (an eclipse, nightfall). It never announces a power cut, a reboot or the at-risk fault of a download. Those are unannounced by definition, and a workload that was told of them would be tested on nothing.
- `next_link_window_s` is likewise only meaningful for `link.mode: windows`, where contact is scheduled. In `random` mode there is nothing to predict.
- `accelerator_cap_pct` was in the earlier draft. It is dropped until there is an accelerator to cap.

A resilient workload can delay an update until power and link are stable, drop to a smaller model when the budget is low, or checkpoint before a predictable drop. One that ignores the API shows up worse on the scorecard, which is the point of the demo.

## 8. Workload contract

A workload posts one record per unit of work to the collector (`POST /v1/results`, one JSON object, or one per line). `item` and `output_hash` are required. Everything else is optional, and records written before these fields existed still load and store unchanged. All of this section is built.

```json
{"run": "r-42", "item": "img-00317", "output_hash": "9f2c...", "node": "node-2", "ts": "2026-12-01T10:15:04Z",
 "model_version": "v7", "model_sha256": "5bd8...", "phase": "infer",
 "latency_ms": 184, "deadline_ms": 500, "error": "", "degraded": false}
```

| Field | Meaning | What it feeds |
|---|---|---|
| `ts` | When the result was produced | Tells work redone from a duplicate delivery. A record without it is marked `ts_missing` and told apart by `output_hash` only |
| `model_version` | The version that produced this output, such as `v7` (`7` and `V7` are read as the same) | Per-version baseline, stale-model outputs, fleet version spread |
| `model_sha256` | Checksum of the model file as loaded when the item was produced | The evidence for "the model file was corrupted" |
| `phase` | The workload step the record belongs to: `download`, `load`, `infer`, `publish`, `checkpoint`, or a name of its own | Coverage. Without `phase` coverage cannot be measured and the run is not confirmed long enough |
| `latency_ms`, `deadline_ms` | Time from input to output, and the deadline it had | Deadline misses |
| `error` | Non-empty when the workload knew the item failed | Caught errors |
| `degraded` | True on an answer the workload reduced on purpose, for example by a smaller fallback model or by staying on an older one | Degraded outputs |

**Caught and silent errors.** A workload that knows an item failed still sends a record, with `output_hash` set to `"error"` and the reason in `error`. That is a **caught error**. An item with a wrong output and no error is a **silent error**. The whole value of a checksum before load is that it turns the second into the first, so the two are counted apart: caught errors, and failed items (items with error records and nothing else).

**Degraded outputs.** A degraded record is compared with the baseline for its own model version when there is one. Without one it is accepted and counted as degraded only: there is nothing to compare a deliberately reduced answer with.

**Update records.** Class C reports its update steps as records with `item` = `update:<version>` and `output_hash` = the checksum of the model file it loaded. They are kept out of the five basic numbers and feed update outcome and coverage. The last `update:<v>` record of a node tells the outcome.

**MQTT and other paths.** The scorecard reads collector records and nothing else. A workload that delivers over MQTT is scored only if the path is bridged to the collector: a far-side subscriber that posts one record per message received, with the publisher's `item`, `node` and `ts` unchanged, so that a repeated delivery arrives as a repeated record. The upstream broker and the bridge are far-side pods. A broker the workload needs during an outage runs in the site namespace and bridges to the far one. No bridge is built.

### Correct output for AI

`output_hash` compared with the baseline works when inference is deterministic. Rules per class:

- **A and B:** run inference with fixed inputs on CPU with deterministic settings and a fixed thread count. Hash a canonical form of the output: class label, or detections rounded to 2 decimals and sorted. Small float differences then do not count as errors.
- **C:** the hash of the model file loaded, compared with the published checksum.
- **D:** LLM output is not deterministic, so each task has a check (an oracle) that returns pass or fail, and `output_hash` is the hash of the check's verdict plus the actions taken. An action repeated after a retry counts as a duplicate. Deferred.

### The baseline is keyed by item and model version

In a run with updates, the right answer for an item depends on which model version the node had when it produced it, and that differs between the baseline run and the faulted run. So the baseline holds an expected hash per (item, model version), plus the published checksum per version and the node and order of each item.

`harshedge baseline` plays only the model publishes, collects the records, and can add reference records for every item under every published version (`-reference-cmd`); the example supplies a script for that. Verdict for one record, first match wins:

1. It carries an error: caught error.
2. It carries a `model_version` and an expected hash exists for that item and version: right if equal, wrong if not.
3. It is degraded: accepted.
4. Its hash equals the plain baseline hash of the item: right.
5. Its version is not covered by the baseline: wrong if there is checksum or version evidence against it, otherwise **unverified**. The scorecard does not guess.
6. Otherwise: wrong.

## 9. Scorecard

All nine numbers are built. The first five apply to any workload.

| Number | Definition |
|---|---|
| 1. Completed | Share of baseline items delivered at least once without an error |
| 2. Work redone | Items produced again after progress was lost, in total and per power cut or reboot |
| 3. Recovery time | From the end of a link outage, power cut or reboot to the next result from that node that is neither an error nor wrong |
| 4. Silent errors | Items with at least one wrong output and no error raised. Beside it: caught errors, failed, degraded and unverified items |
| 5. Data integrity | Missing items, split into lost and not reached; duplicate deliveries |
| 6. Wrong answers by cause | Silent errors split into: model file corrupted, stale model version, during throttling, other |
| 7. Deadline misses | Share of items with `latency_ms` > `deadline_ms`, how many of them were produced under a CPU cap, and p95 latency throttled against not |
| 8. Update outcome | Per published version and node: applied, rolled back, left on old version, or broken |
| 9. Fleet version spread | Longest time two nodes ran different model versions, and share of outputs from a non-latest version |

The headline for an AI run is the pair **silent errors** and **broken updates**, because those are the failures a team cannot see in the field.

**Work redone and duplicate deliveries are separate numbers.** They have different causes and different fixes. A production is one distinct (item, node, `ts`). Work redone counts second productions of an item: the node did the work again, which points to a missing checkpoint. Duplicates counts records beyond the first for the same production: the same result was sent twice, which points to delivery without de-duplication. The 0.1 scorecard could not tell them apart.

**Missing items are split into lost and not reached.** An item is not reached when it lies in the tail of work its node never got to before the run ended. Every other missing item is lost: the node had passed it. Only lost items point to results held in memory. In the end-to-end naive run all 69 missing items were not reached and none was lost.

**Wrong answers by cause are decided by evidence, not by which fault was nearest.** The first of these that holds is the cause:

1. `model_corrupted`: the record's `model_sha256` differs from the published checksum of its `model_version`.
2. `stale_model`: its `model_version` is older than the latest version published before it was produced.
3. `during_link_down`: it was produced inside a `link_down` interval on its node. The workload acted while what it needs from the far side could not be reached (class D: a remote model endpoint). Checked before the throttle, because an outage is short and specific while a low-power period covers half a day.
4. `during_throttle`: it was produced inside a `throttle` or `power_low` interval on its node.
5. `other`: none of these could be shown.

The most recent fault on the node is kept next to the cause as supporting context only. It cannot be the cause by itself, for two reasons seen in the runs. A flipped file has no effect until the next reload, so the fault that made an output wrong can lie long before it, with unrelated faults in between. And the faults are dense: in the naive run the wrong outputs of the torn download followed a power cut, a low-power period and several flips, and "the last fault before" named whichever came last. A late answer has only one evidenced cause, a capped CPU; a stale or corrupted model makes an answer wrong, not slow.

**Update outcome**, first match wins, for version V on node n:

1. `left_on_old`: n sent no update record for V.
2. `broken`: after its last attempt at V, n sent no valid result until its next attempt at another version or the end of the run. One case is not broken: the node moved on to another version without sending a wrong result in between and sent valid results later. It needed no manual fix.
3. `applied`: the attempt carries no error and its checksum equals the published one.
4. `rolled_back`: anything else. The node reported the attempt, did not end on V, and kept producing valid results.

Limits of that rule: a node whose link stayed down from the update to the end of the run, or that updated too close to the end for a result to follow, reads as broken.

## 10. Diagnose and fix: the gap report

`harshedge report` prints the scorecard and then the gap report. `run`, `score` and `simulate` write both to `report.html` and `report.json`. Built.

**Cause links.** For every wrong, late, missing, duplicated or redone item there is one link: the item, its node and time, its cause where there is evidence (wrong and late items), and the most recent fault on that node with the time between the two. The list in the report is cut at 100 links, earliest first; the counts beside it are exact.

**Coverage.** Share of workload steps (the `phase` values the records carry) that were hit by at least one link outage and at least one power cut or reboot. Below 100% the report says the run is too short to trust, and names the steps not covered: a gap missing from such a report may only mean no fault reached that step. A power cut counts for the step the node was last seen doing before it and for the step of the first record after it. This follows the model-based approach of systematically covering each point where a connection can drop, instead of relying on random hits.

A known weakness: a step is only seen through its records. The example reports `download` only when a download completes, so a power cut in the middle of a download is credited to another step, and every end-to-end faulted run stayed at 66.7% although the download was cut.

**Gap rules.** A fixed table maps failure signatures to gaps and known fixes. Rules decide; an LLM may only rewrite the wording, never add findings, and none is used. The table as implemented in `internal/gaps`:

| Rule | Fires when | Gap | Known fix | Proof on re-run |
|---|---|---|---|---|
| `no_atomic_update` | Any update outcome is broken | No atomic update | Download to a second slot, verify the checksum, switch atomically, roll back when a smoke test fails | `updates.broken` = 0 |
| `fleet_version_spread` | More than 10% of outputs came from a model older than the latest published | No resume or staged rollout | Resumable downloads, version reporting, staged rollout | `fleet_version_spread.non_latest_pct` falls |
| `in_memory_queue` | Lost items, in a run with link outages | In-memory queue | Disk-backed queue, at-least-once delivery, remove a result only after it was acknowledged | `missing_lost_items` = 0 |
| `no_deduplication` | Any duplicate delivery | Delivery without de-duplication | Stable item ids, drop repeats at the receiver | `duplicate_records` = 0 |
| `model_not_verified` | Any silent error with cause `model_corrupted` | Model file not verified | Checksum before load, keep a known-good copy | `wrong_by_cause.model_corrupted` = 0 |
| `no_version_check` | Any silent error with cause `stale_model` | No model version check | Compare the loaded version with the latest published before serving | `wrong_by_cause.stale_model` = 0 |
| `no_degraded_mode` | Items missed their deadline while the CPU was capped | No degraded mode | Smaller fallback model, deadline-aware scheduling, read the environment API | `deadlines.missed_items_throttled` falls |
| `acts_while_link_down` | Any silent error with cause `during_link_down` | Acts on stale input while the link is down | Do not act on a cached or guessed answer when the remote endpoint cannot be reached: wait, queue the task or fall back to a safe no-op | `wrong_by_cause.during_link_down` = 0 |
| `no_checkpoint` | Work redone, in a run with power cuts or reboots | No checkpoint | Checkpoint per item, spool results to disk | `work_redone_per_interruption` = 0 |

Findings are ranked by items affected. Severity is high from 10% of the affected population, medium from 1%, low below; a broken update is always high. Each finding carries the numbers the rule read, up to five example items with their cause links, and notes on what the evidence cannot show. A rule whose fault never occurred in the run is listed under "not tested by this run": its absence proves nothing. The same goes for a fault that occurred where it could not be seen: `model_not_verified` is listed as not tested when no record reached the collector from a node after its model file was flipped (the scorecard counts `model_file_flips.applied` and `.with_output_after`).

Every finding rests on process-level interruption. No rule claims a missing fsync (section 15).

**Compare.** `harshedge report --compare <run-a> <run-b>` gives one verdict per gap: fixed, improved, unchanged, regressed or not proven. It writes `compare.html` and `compare.json`.

Result of the end-to-end run, naive against resilient, demo profile, 7 minutes, 3 nodes, 1080 items (one run, `e2e-fx1`):

| | Baseline | Naive | Resilient |
|---|---|---|---|
| Completed | 100% | 93.6% | 98.9% |
| Silent errors | 0 | 155, all `model_corrupted` | 0 |
| Work redone | 0 | 77 items | 0 |
| Missing | 0 | 69 (0 lost) | 12 (0 lost) |
| Deadline misses | 0 | 175 (84 under a CPU cap) | 3 (2 under a CPU cap) |
| Update outcome | 9 applied | 8 applied, 1 broken | 8 applied, 1 rolled back |
| Non-latest outputs | 1.2% | 1.3% | 14.5% |
| Gaps found | 0 | 4 | 2 |

Compare: 3 fixed, 1 improved, 1 regressed. The regression is real and is left in: the resilient variant keeps serving the old model during its download, so in a 7-minute run with two updates 14.5% of its outputs come from a superseded version, above the 10% threshold.

Four later passes with the same seed did not give the same table. The first three are the validation (the third is the recorded demo); the fourth was made after the cluster was rebuilt from nothing:

| | Naive, four passes | Resilient, four passes |
|---|---|---|
| Completed | 93.6% each | 99.3%, 99.7%, 100%, 99.7% |
| Silent errors | 156, 156, 155, 155 | 0 |
| Work redone | 77, 78, 81, 77 | 0 |
| Deadline misses | 186, 178, 184, 177 | 0 |
| Update outcome | 1 broken each; 1 "rolled back" in the first and fourth | 8 applied, 1 rolled back each |
| Non-latest outputs | 1.4%, 1.6%, 1.9%, 1.3% | 14.4%, 15.3%, 14.2%, 13.8% |
| Gaps found | 4, 4, 5, 4 | 1 each |

The fifth naive gap is `no_deduplication`, from one record delivered twice in one pass. The resilient gap is `fleet_version_spread` each time. The comparison of the third pass reads 5 fixed, 1 regressed; of the fourth, 4 fixed, 1 regressed.

Two verdicts in these comparisons are not earned, and the rules are left as they are for now:

- **"No degraded mode: fixed".** Neither variant has a degraded mode. Latency is measured from an item's due time; the naive variant runs behind its schedule (p95 latency above 10 s) and the items it produces late under a CPU cap fire the rule, 84 to 91 of them. The resilient variant stays on schedule (p95 13 ms), so the count falls to 0 to 2 and the gap reads fixed or improved. What changed is the backlog, not a fallback model.
- **"Rolled back" on a naive run.** In two of the four passes the naive variant, which cannot roll back, was given one `rolled_back` outcome: it loaded a flipped file of the version it already ran, reported that load, and the rule's last case took it.

## 11. Reference workloads (`examples/`)

Each comes in a naive and a resilient variant, like the simulator, and runs on CPU so it works on a laptop with kind.

1. **model-update** (lead, class C). **Built.** Pulls model versions from a file server in the far namespace over the shaped link. Naive downloads over the live file and loads whatever is there. Resilient downloads to a second slot with resume, verifies the checksum, runs a smoke test, switches atomically and stays on the known-good slot if the new version fails. **It has no real model and no ONNX**: a model is a header plus pseudo-random bytes, and inference is a hash of the item and a slice of those bytes. That is enough for the update path, where a truncated, corrupted or stale file must change the output without raising an error. Python 3.11 in the image, standard library only. See `examples/model-update/README.md`.
2. **safety-camera** (class B). Not built. A small detector on replayed site images, publishing alerts to Mosquitto, bridged to the collector (section 8). Naive uses QoS 0 and an in-memory queue. Resilient uses a disk-backed queue with QoS 1 and de-duplicates by event id.
3. **leak-detect** (class A / B). Not built. A small image classifier on replayed leak or flare imagery. Naive loads the model once and trusts it. Resilient verifies the model checksum before each batch and falls back to a known-good copy.
4. **pump-health** (class B). Not built. A small anomaly model on replayed pump sound or sensor data, with a deadline per window. Naive runs the full model always. Resilient reads the environment API and switches to a cheaper model when the budget is low, and spools readings to disk during outages.

Examples 2 to 4 use ONNX Runtime with real models.

**Detector licence.** The obvious nano detectors from Ultralytics (YOLOv5, YOLOv8, YOLO11) are AGPL-3.0, code and trained weights. Shipping one in a container image for this project, which is Apache 2.0, would need either the whole image under AGPL terms or a commercial licence. Use a detector under Apache 2.0 instead; candidates are YOLOX, NanoDet and RT-DETR. This is from the projects' stated licences and has not been checked file by file. Before one ships, check the licence of the code, of the weights, and of the data the weights were trained on.

The side-by-side scorecards and gap reports for naive vs resilient are the launch demo, with model-update first.

## 12. Validation against existing research and data

Results are shown against published work and public data, so they can be checked.

| Existing work | What it showed | How it is used |
|---|---|---|
| [Terminal Brain Damage](https://arxiv.org/abs/1906.01017) (Hong et al., USENIX Security 2019) | Across 19 models, an estimated 40-50% of parameters could cause an accuracy drop above 10% from a single bit flip | Reproduce at model-file level on leak-detect and pump-health; show checksum-before-load turns silent errors into caught errors. Needs the targeted flip mode (section 6.7): the damage comes from particular bits of those parameters, and uniform flips will mostly miss them |
| [Fault injection on a live perception pipeline](https://semiengineering.com/fault-injection-and-false-state-in-live-perception-pipelines/) (Keysight) | The worst failures are silent: the system keeps running on a false state | Replicate the pattern on safety-camera; the silent-error count is the measure |
| [Model-based disconnection testing](https://research.redhat.com/blog/article/testing-critical-iot-systems-to-mitigate-network-disruptions) (Czech Technical University) | Systematically covering each point where a connection can drop beats random simulation | The coverage number in the gap report |
| [MLOps at the edge](https://www.redhat.com/en/blog/mlops-edge-running-ai-models-edge) (Red Hat) | Offline devices and large model files over thin links are open problems | Scenario list for model-update |
| [MLPerf Tiny](https://arxiv.org/abs/2106.07597) and MLPerf Inference | Speed and accuracy in ideal conditions | Report the same model ideal vs harsh, in familiar terms |

Public data (check licences before any paid use):

| Workload | Data | Licence |
|---|---|---|
| safety-camera | [SH17](https://github.com/ahmadmughees/SH17dataset): 8,099 images, 17 classes including Helmet | CC BY-NC-SA 4.0. Non-commercial: fine for the open demo, not for paid reports |
| pump-health | [MIMII](https://zenodo.org/record/3384387): normal and faulty pumps, valves, fans, slide rails | CC BY-SA 4.0 |
| leak-detect | A public methane leak or flare dataset, not yet chosen | To confirm |

Proofs the tool itself works:

| Proof | State |
|---|---|
| 1. **Reproducible:** same profile and seed, 10 runs, identical timelines and scorecard numbers within 2% | Timelines: identical over 10 compilations per built-in profile. Simulator scorecards: identical over 10 runs per profile, once run id and wall-clock times are removed. **On a cluster: not met.** Three runs per variant were compared, not 10; a fourth pass made later fell inside or just outside the same ranges. Item counts differed by at most 12 items, 1.1% of the 1080; timing-derived numbers differed by more: median recovery time up to 11.7%, p95 latency up to 15.7%, longest version split up to 33%. The naive run reported 4, 4 and 5 gaps (4 in the fourth pass). Causes seen: pod restart time after power-on varies by over a second, the at-risk cut fires at a different point of the download each time, and one flip races a pod restart |
| 2. **Catches planted faults:** every fault planted in a naive example is reported; no false alarms on the resilient variant | Partly. **Simulator:** 3 profiles × 4 run settings; in all 12 naive runs the gap report names exactly the gaps an independent recount of the raw records finds (after one fix: a flip nobody could observe had been counted as tested). 9 of 12 resilient runs report nothing; 3 report "Model file not verified [low]" on 2 to 19 items, which are real wrong outputs of the simulated resilient variant (it checks the checksum only when an item starts), not false alarms. **Cluster:** `model-update` only. The naive run reported 4 or 5 gaps, all properties the naive variant has by design; the resilient run reported 1 or 2, of which fleet version spread is real (section 10). Headline counts of the six runs of the validation match a recount by hand from the raw records. Earlier scorecard versions raised two false findings on the resilient run (a broken update, an in-memory queue); both rules were corrected. There is no independent list of the example's planted faults checked one by one, and two verdicts are not earned (section 10) |
| 3. **Separates naive from resilient** on all four workloads | On model-update only, and in the simulator (11 of 12 runs differ; the 12th has no fault that separates them) |
| 4. **Reproduces known bugs:** closed upstream issues about offline or power-loss failures fail on the buggy version and pass on the fixed one | Not started |
| 5. **Finds new bugs** that maintainers confirm | Not started |

The pass bars in 1 and 2 are our own targets, not industry standards.

## 13. Gate 2 plan and Report #1

Gate 2 of the proof plan is to find 2+ real bugs in popular open-source stacks used for AI at the edge, and to publish **Harsh Edge Report #1**. Not started.

| Stack | Runs on the kind harness? |
|---|---|
| GitOps agent in pull mode (Flux or Fleet) | Yes, expected: ordinary pods |
| Model server on Kubernetes: Triton Inference Server or KServe in raw deployment mode; model repository reloads | Yes, expected. Image size and the laptop's memory are the risk |
| MQTT path from inference to a broker (Mosquitto or an EMQX bridge) | Yes, with the bridge to the collector (section 8) |
| A/B system updaters: Mender, RAUC, SWUpdate | **No.** They rewrite disk partitions and switch them in the bootloader. A kind node is a container that shares the host kernel and has no bootloader or partitions of its own. These need a VM harness (one VM per node, power cut by killing the VM), which does not exist. A VM harness would also remove the unsynced-write limit (section 15) |

None of the "yes" rows has been tried. Tests per stack: model update cut by a power cut; model file with one flipped bit; 6-hour link outage with buffered events; throttled CPU during a burst. Record each failure with the profile, seed, timeline and applied log so it reproduces, and file it upstream.

Report #1 contains, for each of the four use cases: naive vs resilient scorecards under `remote-site`, the gap report with fixes, and the re-run that proves each fix; plus the reproductions of published findings and any upstream bugs. It is the launch post and the sample of a paid Readiness Report.

## 14. Build order

One order, used by the README roadmap and by `tech-stack.md`.

| Step | Deliverable | State |
|---|---|---|
| 1 | Chaos Mesh output run on kind and corrected: site and far namespaces, far-side link faults by pod CIDR, one netem object for link quality, serial chain per node | Done |
| 2 | `model-update` example, naive and resilient | Done, with a stand-in model |
| 3 | Profile `model` section, `model_file_share_pct`, `effective_kbps`; compiler events | Done. `effective_kbps` measured for `remote-site` only |
| 4 | Collector and scorecard: record fields, per-version baseline, numbers 6 to 9, cause links, coverage | Done |
| 5 | Gap report: rule table, `report --compare` | Done |
| 6 | The CLI as controller: `run`, `baseline`, `score`. Link faults, power cuts by `docker kill`, CPU by in-place resize, model publishes and file flips, at-risk trigger, applied-faults log, namespace check | Done on kind, one cluster. Partly verified: heat throttle, Ctrl-C cleanup and several refusals are tested with a fake cluster only |
| 7 | CI: build, vet and test; server dry-run of the Chaos Mesh output; end-to-end run on demand | Partly. The unit and Chaos Mesh schema jobs pass on GitHub since 8 Dec 2026; the end-to-end job has never run |
| 8 | Reproducibility proof and a run long enough for 100% coverage | Partly. 4 passes instead of 10; the 2% target is not met on a cluster (section 12). No run with 100% coverage |
| 9 | Environment API (node agent) and a resilient example that reads it | Not built |
| 10 | Targeted bit-flip mode; injected against effective flip counts | Not built |
| 11 | `safety-camera`, `leak-detect` and `pump-health` examples with real models; MQTT bridge to the collector | Not built |
| 12 | Gate 2 runs on a GitOps agent, a model server and an MQTT path; Report #1 | Not built |

Later, in no order, none built:

- A VM harness: A/B system updaters, and power cuts that drop unsynced writes.
- K3s and clusters where a node cannot be stopped (the soft cut of section 6.4).
- An in-cluster operator, if users need runs without a laptop attached.
- GPU nodes: an accelerator cap (`nvidia-smi -pl`), `accelerator_cap_follows_cpu` and `accelerator_cap_pct` in the environment API.
- Class D beyond the rough example: a real language model behind the endpoint, an oracle per task, `model.endpoint: remote` and a partition of the endpoint only.
- File read and write errors with Chaos Mesh IOChaos. Not tried on the cluster.
- Measured `effective_kbps` for `orbit-leo` and `drone-fleet`.

## 15. Limits to state publicly

- **A missing fsync cannot be detected.** A power cut here stops every process on the node at once, without SIGTERM. It tests torn multi-step updates, half-downloaded files and lost in-memory state. It never drops data already handed to `write()`, because the kind node shares its kernel with the host VM and the page cache survives. Measured: 20 MiB written without fsync and cut in the same second was intact afterwards. No finding of the gap report claims a missing fsync, and the fsyncs in the resilient example are not proven by any test.
- `run` works on kind only, on one machine. It has been run on one cluster.
- CPU only. GPU and NPU behaviour is not modelled; hardware faults such as voltage glitches are not reproduced.
- Bit flips are single, uniformly random flips in the model file on disk. They are not real radiation or power-glitch patterns, they rarely change an output, and they do nothing until the file is loaded again (section 6.7).
- Only the far-to-site direction of the link is shaped. Uploads from the site are not rate limited.
- Link realism depends on pod MTU 1500 on both ends (section 6.2).
- For about 20 s after a node restart the CPU limit in the cgroup can differ from the one the runner set (section 6.5).
- Scorecard numbers of a cluster run are not repeatable to 2% (section 12). Treat a difference of a few items, or of 10 to 30% in a timing number, as noise until there are more runs.
- Fault times are the runner's own, good to about a second. The Kubernetes API's view of a killed node is not used and is wrong for about 50 s.
- Throughput under a CPU cap can fall somewhat more than the cap.
- Heat and power are simple models, not physics. The heat throttle has not run on the cluster.
- Accuracy changes from switching to a smaller or quantized model are measured only if the workload does it; the tool does not model them.
- Time scaling compresses the fault schedule only; inference and downloads still run at real speed.
- A profile's cut lengths of 300 s and more (`remote-site` 600 s, `drone-fleet` 300 s) cross Kubernetes' default 300 s eviction line. Behaviour there was inferred from a shorter stand-in and has not been run at full length.

## 16. Open questions

Decided since the last draft:

- **Controller as an operator, or driven from the CLI?** The CLI, for 0.2. `harshedge run` schedules client-side and writes the applied-faults log. An operator is listed under "Later".

Open:

1. Which public leak or flare dataset to use, and its licence.
2. Which Apache 2.0 detector for safety-camera (section 11), and a replacement for SH17 before any paid work.
3. Is `remote-site`'s `delay_ms: 600` meant one-way or as the round trip?
4. Should the site-to-far direction be shaped, and how, given that site pods restart?
5. How should a download step be reported so that coverage sees a cut in the middle of it (a `download` record at start as well as at the end)?
6. What should a streaming workload do with frames that fell due while the node was off, and how are they scored?
7. Should "No degraded mode" fire only on evidence that a fallback was possible, and should a reload of the same version be an update outcome at all (section 10)?
8. Is a VM harness worth building for Gate 2, or do the stacks that run on kind make the point?
9. Support Podman or systemd hosts without Kubernetes in a later version?
10. Is a GPU node (one cloud GPU or a Jetson) worth adding for Gate 2, or does CPU-only make the point?
