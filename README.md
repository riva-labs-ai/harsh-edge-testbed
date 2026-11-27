# Harsh Edge Testbed

Test how software copes with harsh edge environments before it is deployed to one.

Teams are putting AI workloads on machines in rough places: satellites, drones, gateways at remote sites. Today they mostly find out how the software behaves under link loss, power limits, heat and data corruption after it ships. `harshedge` describes such an environment as a profile, compiles it into a reproducible schedule of faults, and scores how a workload coped.

`harshedge` is a working name.

## Status

This is version 0.1 in progress. The core runs on a laptop with no cluster. The Kubernetes parts are not built yet.

| Part | State |
|---|---|
| Profiles (`orbit-leo`, `drone-fleet`, `remote-site`) and custom profile files | Working, tested |
| Compiler: profile to deterministic fault timeline | Working, tested |
| Heat and power model | Working, tested |
| Collector: result intake over HTTP | Working, tested |
| Scorecard: five numbers, JSON and HTML report | Working, tested |
| `simulate`: synthetic workload against a timeline, no cluster | Working, tested |
| Chaos Mesh Workflow output for link outages | Generated from the Chaos Mesh 2.8 docs, not yet run on a cluster |
| Controller that plays a timeline against a cluster | Not built |
| Node agent (CPU caps, file bit flips, environment API) | Not built |
| Running real containers and scoring them end to end | Not built |

## Quick start

Needs Go 1.22 or later. There are no other dependencies.

```bash
go build -o bin/harshedge ./cmd/harshedge   # or: make build
./bin/harshedge profiles
./bin/harshedge simulate --profile orbit-leo --duration 6h
open .harshedge/runs/*/report.html
```

Example output:

```
run 20261127-020957-orbit-leo: profile orbit-leo, seed 42, 3 nodes, 21600s of environment time in a 21600s run (1x)
faults: 14 link_down, 12 power_low, 1 reboot, 8 bit_flip

                              NAIVE                      RESILIENT
completed                     82.2% (15980/19440)        86.9% (16891/19440)
work redone per interruption  1532 (1532 items / 1)      0 (0 items / 1)
recovery time                 median 1.6s, max 3846.2s   median 1.6s, max 3846.2s
silent errors                 4074 (25.5% of delivered)  1 (0% of delivered)
missing / duplicates          3460 / 1532                2549 / 0
```

These numbers come from a synthetic workload and illustrative profile values. They show what the scorecard measures. They are not a claim about any real system.

## Commands

```bash
harshedge profiles                      # list built-in profiles
harshedge plan --profile drone-fleet --duration 2h --nodes 4
harshedge plan --profile orbit-leo --duration 3h --time-scale 10x --format json
harshedge plan --profile orbit-leo --duration 3h --time-scale 10x \
    --node-names kind-worker,kind-worker2 --format chaos-mesh > outages.yaml
harshedge simulate --profile remote-site --duration 72h --workload both
harshedge report latest
harshedge collector --listen 127.0.0.1:8080 --out records.jsonl
```

`--profile` takes a built-in name or a path to your own YAML file. `--seed` overrides the profile's seed. The same profile, seed, node list and duration always give the same timeline.

## Profiles

A profile has four sections plus `time_scale` and `seed`. See `profiles/` for the three built-ins.

| Section | What it models |
|---|---|
| `link` | Connectivity. `windows` mode gives one contact window per period, such as a ground pass. `random` mode alternates up and down periods, with optional outages that hit every node at once. |
| `power` | The compute budget. A cycle lowers it for part of each period, such as an eclipse or night. Cuts remove power without warning. |
| `heat` | Temperature rises with CPU use and falls toward ambient. Above a threshold the CPU is capped until the node cools. |
| `corruption` | Bit flips in stored data and sudden reboots, as rates per node hour. |

The built-in values are illustrative defaults. They are not calibrated against flight or field data.

Profile files use a small YAML subset: nested `key: value` maps and comments. Lists and other YAML features are rejected with an error, and so are unknown fields, so a typo cannot silently turn a fault off.

## Scorecard

Five numbers per run, compared with a fault-free baseline of the same workload:

1. **Completed.** Share of baseline items delivered at least once.
2. **Work redone.** Items delivered more than once because progress was lost, per power cut or reboot.
3. **Recovery time.** From the end of a link outage, power cut or reboot to the next correct result received from that node.
4. **Silent errors.** Items delivered with an output that differs from the baseline, with no error raised.
5. **Data integrity.** Items missing and records duplicated at the collector.

## Workload contract

A workload posts one record per unit of work to the collector:

```json
{"run": "r-42", "item": "img-00317", "output_hash": "9f2c...", "node": "node-2", "ts": "2026-12-01T10:15:04Z"}
```

`POST /v1/results` accepts one record, or one per line. The collector stamps the time it received each record. A batch with a bad record is rejected whole.

## The simulated workload

`simulate` exists so the pipeline can be tried without a cluster. It models a batch job in two variants:

- **naive** keeps its position and its unsent results in memory and never checks its model file.
- **resilient** checkpoints after every item, keeps unsent results on disk and verifies the model checksum before each item. It pays a small CPU cost per item for this.

A bit flip changes outputs with an assumed probability (`--flip-hits-output-pct`, default 30). That figure is an assumption, not a measurement.

## Known limits

- The simulator is a model of a workload. It does not run your containers.
- Bit flips are random and uniform. They do not reproduce real radiation behaviour.
- Heat and power are simple models, not physics.
- Time scaling compresses the fault schedule only. A real workload still runs at real speed, so high scale factors make faults denser than reality.
- The Chaos Mesh output covers link outages only, and has not been run on a live cluster.

## Roadmap

1. Run the Chaos Mesh output on a kind cluster and fix what breaks.
2. Node agent: CPU cap through cgroup v2, heat model, file bit flips, and a local environment API (`link_up`, `next_link_window_s`, `power_budget_pct`, `temperature_c`) so workloads can plan around the schedule.
3. Controller that plays a timeline against a labelled namespace and refuses to touch any other.
4. `baseline` and `run` commands for real containers.
5. Two example workloads, each with and without checkpointing: an image inference job and an agent loop.

## Layout

```
cmd/harshedge/        CLI
profiles/             built-in profiles
internal/profile/     profile type, loading, validation
internal/compiler/    profile -> timeline
internal/model/       heat and power model
internal/collector/   result intake
internal/scorecard/   comparison and report
internal/sim/         synthetic workload, no cluster
internal/chaosmesh/   Chaos Mesh Workflow output
```

## Licence

Apache 2.0.
