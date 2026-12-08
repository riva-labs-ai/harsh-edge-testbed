# Harsh Edge Testbed: tech stack

Updated 3 Dec 2026. What is used, what is still planned, and why. "Today" means in the repo and tested. "Run on kind" means it was also run on the one kind cluster described below. Everything else is a plan and can change. Step numbers are the build order in section 14 of `ai-workloads-spec.md`.

## Principles

- Reuse proven tools for faults and clusters. Build only what is new: profiles, the timeline compiler, the runner, the scorecard and the gap report.
- Everything runs on a laptop first (kind, CPU only). A GPU or real edge board is optional.
- The CLI has zero third-party Go dependencies. Cluster code shells out to `kubectl` and `docker` instead of importing client libraries.
- Same profile and seed, same plan. What was really applied is recorded, and scoring uses the record.

## Layer 1: Simulate

| Part | Choice | State | Why |
|---|---|---|---|
| CLI, compiler, models | Go, standard library only (`go.mod` says 1.22; compiles with 1.22.12, tested with 1.27.4 only) | Today | Single static binary; the same binary is the collector image |
| Profiles | Small YAML subset parsed by `internal/miniyaml`, unknown fields rejected | Today | A typo cannot silently turn a fault off |
| Local cluster | kind, one control plane and three workers (`deploy/kind-config.yaml`) | Run on kind (step 1) | Runs on a laptop and in CI |
| Topology | Two namespaces: site (workload pods, one per worker) and far (collector, model server, on the control plane). Both labelled `harshedge.io/allow=true` and annotated `chaos-mesh.org/inject=enabled` | Run on kind (step 1) | "Link" is site to far only; the far side never restarts |
| Link outages | Chaos Mesh `NetworkChaos`, action `partition`, enforced on the far pods against the site node's pod CIDR (`externalTargets`) | Run on kind (steps 1, 6) | A site pod recreated mid-outage stays cut. An untargeted partition also cut DNS and probes and got pods restarted |
| Link quality while up | One `NetworkChaos` per site node, action `netem`, with `delay`, `loss` and `rate` in kbit | Run on kind (steps 1, 6) | Separate delay and bandwidth objects on one target: only one took effect, both reported injected |
| Scheduling | The CLI (`harshedge run`) applies every fault from its own clock and writes `applied.json`. `plan --format chaos-mesh` also renders a Workflow of the link faults: a serial chain per node | CLI: run on kind (step 6). Workflow: run once on two nodes | Parallel branches drifted up to 27 s and skipped outages; client-side start drift was under 2 s |
| Power cut, reboot | `docker kill` of the kind node container, wait, `docker start` | Run on kind (step 6) | Cordon and pod deletion gave zero downtime or a SIGTERM; only killing the node stopped everything at once |
| Power budget, heat throttling | In-place resize of the pod's CPU limit through `pods/resize`; percent of the limit in the manifest; rounded up to 10m | Power budget: run on kind; the cgroup lagged about 20 s behind after a node restart. Heat: unit-tested only (step 6) | Needs no agent; hand-written `cpu.max` values were reset by ordinary events |
| Model-file bit flip | The runner flips one random bit, with `docker exec` on the node, in the file named by the `harshedge.io/model-path` annotation | Run on kind (step 6). Targeted mode not built (step 10) | Aimed at the model, not random memory |
| Model update at risk | Fault triggered when the download fraction the workload reports (`harshedge.io/progress-path`) reaches the planned one | Run on kind (step 6) | A download's progress cannot be predicted from a rate |
| Safety | Acts only on namespaces labelled `harshedge.io/allow=true`; `-context` must be given; writes on a node only below `/var/lib/harshedge/` | Today; the namespace refusal was seen on the cluster | Cannot be pointed at production by accident |
| Node agent | Go DaemonSet serving the environment API over local HTTP. It no longer needs to cap CPU or flip bits | Not built (step 9) | Workloads need the predictable part of the schedule |
| Edge cluster | K3s | Later | What remote sites run. Needs another power-cut mechanism |
| Controller as an operator | kubebuilder, `EnvironmentProfile` and `Run` resources | Later, only if users need runs without a laptop attached | Decided: the CLI is the controller for 0.2 |
| VM harness | One VM per node | Later | A/B system updaters, and power cuts that drop unsynced writes |
| File faults | Chaos Mesh `IOChaos` for read and write errors | Later. Not tried on the cluster | Do not rebuild it |
| Accelerator cap | `nvidia-smi -pl` on GPU nodes | Later | No GPU in the default path |

## What must be on the machine

Installed and used on this Mac (macOS arm64) on 3 Dec 2026:

| Tool | Version | Needed for | Checked |
|---|---|---|---|
| Go | 1.27.4 | Building and testing the CLI | `go build ./...`, `go vet ./...` and `go test ./...` pass, on the Mac, 3 Dec 2026 |
| Docker Desktop | Engine 29.10.1, 10 CPUs, 7.75 GiB VM | Any cluster run | Used for every run |
| kind | 0.33.0 | The cluster | Cluster created; node image `kindest/node:v1.37.0` (Kubernetes 1.37.0, containerd 2.3.4, kernel 7.0.14-linuxkit) |
| kubectl | 1.36.1 | Everything the runner does on the cluster | Used for every run |
| Helm | 4.3.2 | Installing Chaos Mesh | Chart `chaos-mesh-2.8.9` installed and upgraded |
| Chaos Mesh | 2.8.9 | Link faults | Installed with `deploy/chaos-mesh-values.yaml` |

Host Python is not needed. The example workload runs Python 3.11 inside its image. `make test-example` and `examples/model-update/local_demo.sh` are optional and use the host's `python3` (3.9.6 here, standard library only).

Kubernetes must be 1.33 or later for in-place pod resize; only 1.37.0 was tried.

Things that had to be right, each found by a failed run:

- Chaos Mesh on kind needs `chaosDaemon.runtime=containerd` and the socket `/run/containerd/containerd.sock`.
- With `enableFilterNamespace=true`, a namespace without `chaos-mesh.org/inject=enabled` makes a chaos object a silent no-op.
- The chaos-daemon must also run on the control-plane node, where the far pods are, and the controller must not sit on a site node. The stock chart does neither.
- netem and tbf are built into the Docker Desktop kernel; no module needs loading. `deploy/cluster-up.sh` checks netem on every node.
- **Pod MTU 1500.** kind's pod network has MTU 65535, which makes packet loss nearly harmless and breaks a rate limit with a small burst. Every pod on the link sets its own MTU in an init container. See section 6.2 of the spec.

Memory, measured with `docker stats`:

| | Memory |
|---|---|
| Four kind nodes, idle, Chaos Mesh installed | about 1.96 GiB (control plane 1.18 GiB, workers 230 to 300 MiB each) |
| Four kind nodes after the end-to-end runs, workload and far pods still running | about 2.7 GiB (control plane 1.75 GiB) |
| Docker VM total | 7.75 GiB |
| `MemAvailable` in the VM | 5.16 GiB idle, 4.3 GiB after the runs, with an unrelated container of about 480 MiB on the same VM |

So the demo fits a default Docker Desktop with about 4 GiB to spare. It has not been tried with less than 7.75 GiB. `deploy/cluster-up.sh` and `deploy/cluster-down.sh` were written from the commands that built the first cluster by hand, and then run from nothing on this Mac, twice: `make cluster-down`, `make cluster-up` (63 s and 69 s), then `make images` and `make e2e` (23.5 minutes). They have not been run on Linux.

## Layer 2: Diagnose

| Part | Choice | State |
|---|---|---|
| Result intake | `harshedge collector`, HTTP `POST /v1/results`, JSON lines on disk; `GET /v1/records?run=` to read them back. On the cluster it is a far-side pod (`deploy/collector.yaml`) | Today; run on kind |
| Record | `run, item, output_hash, node, ts`, plus `model_version, model_sha256, phase, latency_ms, deadline_ms, error, degraded` | Today (step 4) |
| Baseline | Expected hash per item and model version, published checksum per version, node and order per item | Today (step 4) |
| Scorecard | Nine numbers vs a fault-free baseline, JSON and HTML. Work redone and duplicate deliveries are separate; missing is split into lost and not reached | Today (step 4) |
| Fault source | The applied-faults log of the run, not the plan | Today (step 6) |
| Cause links | Each bad item gets a cause decided by evidence (checksum, version, CPU cap) and, as context, the latest fault on its node | Today (step 4) |
| Coverage | Share of workload steps (`phase`) hit by a link outage and by a power cut or reboot | Today (step 4) |
| MQTT path | A far-side bridge that posts one collector record per message | Not built (step 11) |
| Agent traces | [Riva](https://github.com/riva-labs-ai/riva) 0.5.0 from PyPI, one per agent pod. The agent pushes one OTLP span per action to Riva; `harshedge riva-bridge` (`internal/rivabridge`) reads them from Riva's `/api/events` and posts them to the collector as records | Today, run on kind with the `agent-loop` example |

## Layer 3: Fix

| Part | Choice | State |
|---|---|---|
| Gap rules | A table in Go (`internal/gaps`), nine rules: scorecard signature, gap, known fix, proof metric | Today (step 5) |
| Report | `report.html` and `report.json`; `harshedge report --compare` for before and after, `compare.html` and `compare.json` | Today (step 5) |
| Wording | Rules decide the findings. An LLM may be used later to rewrite the summary only | Later, optional |

## Example workloads (`examples/`)

| Part | Choice | State | Why |
|---|---|---|---|
| `model-update` | Python 3.11, standard library only. A stand-in model (header plus pseudo-random bytes); inference is a hash. Two slots, checksum, smoke test, atomic switch, resume, disk spool in the resilient variant | Built, run on kind (step 2) | The update path needs a file that can be torn, not a real network |
| Model distribution | A plain HTTP file server in the far namespace with range requests and a SHA-256 manifest | Built (step 2) | Simple, shows resume and checksum clearly |
| Images | One Dockerfile per example and one for the collector, built on the host and loaded into kind (`make images`) | Built | No registry needed |
| Language for the other three | Python 3.11 | Not built (step 11) | What AI teams ship |
| Inference | ONNX Runtime, CPU provider, fixed thread count | Not built (step 11) | Deterministic outputs for hashing, no GPU needed |
| Models | Small ONNX models under a permissive licence: a nano-size detector for safety-camera, a MobileNet-class classifier for leak-detect, a small autoencoder for pump-health | Not chosen | Fit on a laptop. The Ultralytics detectors are AGPL-3.0 and are not an option for an Apache 2.0 image; YOLOX, NanoDet and RT-DETR are Apache 2.0 candidates. Check code, weights and training data before one ships |
| Messaging | Eclipse Mosquitto, MQTT QoS 0 (naive) and QoS 1 (resilient), bridged to the collector | Not built (step 11) | Common at industrial sites |
| Data | SH17 (CC BY-NC-SA 4.0, demo only), MIMII (CC BY-SA 4.0), a leak dataset to be chosen | Not used yet | Public and checkable |

## Stacks under test (Gate 2)

Step 12, not started. On the kind harness: Flux or Fleet in pull mode, Triton Inference Server or KServe raw deployment, Mosquitto or an EMQX bridge. Not possible on kind: the A/B system updaters (Mender, RAUC, SWUpdate), which rewrite partitions and need a VM harness. These are test targets, not dependencies.

## Build, test, release

| Part | Choice | State |
|---|---|---|
| Build | `make build` (`go build -o bin/harshedge ./cmd/harshedge`) | Today |
| Unit tests | `make test`, `make vet`; `make test-example` for the example's Python tests | Today. The runner is tested against a fake cluster and a fake clock |
| Cluster | `make cluster-up`, `make images`, `make cluster-down` | Run from nothing on the Mac. Not run on Linux |
| End-to-end test | `make e2e`: baseline, naive and resilient runs of model-update under the demo profile, then compare. About 25 minutes | Run on the laptop, several times |
| Reproducibility proof | 10 runs each of naive and resilient, scorecard numbers within 2% | Partly (step 8): 4 passes made, target not met. See `demo/VALIDATION.md` |
| Demo | `demo/demo.sh`, recorded with asciinema and rendered with agg | Recorded once (`demo/`) |
| CI | `.github/workflows/ci.yml`: build, vet and test on push and pull request; a kind job that installs Chaos Mesh and runs `kubectl apply --dry-run=server` on the Workflow of each built-in profile; the end-to-end run on manual dispatch only | `unit` and `chaos-schema` pass on GitHub since 8 Dec 2026 (after raising the runner's inotify limits, without which the Chaos Mesh controller exits with "too many open files"); `e2e` never run (step 7) |
| Packaging | Static binary; manifests and scripts in `deploy/`; Helm later | Partly |
| Licence | Apache 2.0 | Today |

The CI schema check uses a server dry-run because a client dry-run checks nothing: of 12 deliberately broken Workflows the server rejected 9 and the client accepted all 12. The three the server missed (an unparseable duration, a chaos template without a deadline, a namespace without the inject annotation) are covered by unit tests of the renderer.

## Not used, and why

- **A custom network emulator.** Chaos Mesh and netem already do it.
- **A node agent for CPU caps and bit flips.** In-place resize and `docker exec` do both from the CLI.
- **Kubernetes client libraries.** `kubectl` and `docker` are on the machine anyway and keep the binary dependency-free.
- **A physics model of heat, power or radiation.** Two-parameter models are enough to test software behaviour, and the limits are stated publicly.
- **GPUs in the default path.** They would stop the laptop quick start.
- **An LLM in the findings path.** Findings must be reproducible from the run.
