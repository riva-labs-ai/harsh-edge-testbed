# harshedge demo

One recorded session of harshedge against a local kind cluster: plan a fault
timeline, run the naive and the resilient variant of the model-update example
under it, score both, read the gap report and compare the two runs.

Nothing in the recording is staged. Every command shown after `$` is the
command that ran, and every number on screen came from that session. The run
files of the session are in `run/`.

## Files

| File | What it is |
|---|---|
| `harshedge-demo.gif` | The recording as a GIF: 2 min 55 s, 12 MB, 1129 x 725 |
| `harshedge-demo.cast` | The same session for asciinema (132 x 36 terminal) |
| `demo.sh` | The script that was recorded. Run it to repeat the session |
| `run/naive/report.html`, `run/resilient/report.html` | HTML report of each run: timeline of applied faults, scorecard, gap report |
| `run/compare.html` | The gap-by-gap comparison of the two runs |
| `run/report-naive.png`, `report-resilient.png`, `report-compare.png` | Screenshots of those three pages |
| `run/<run>/` | `records.jsonl` (what the collector received), `applied.json` (faults as applied, with real times), `run.json` and `report.json` (scorecard and gaps), `scorecard.txt` (the text the CLI printed) |
| `run/logs/` | Output of the steps the recording hides (deploying the pods) |
| `VALIDATION.md`, `validation/` | The validation of the whole stack, with its evidence |

## How to watch

Open `harshedge-demo.gif`, or play the cast in a terminal at least 132
columns wide:

```
asciinema play demo/harshedge-demo.cast          # about 6 minutes
asciinema play -s 2 demo/harshedge-demo.cast     # twice as fast
```

The session took 26 min 35 s of real time, most of it three seven-minute runs.
Waits are shortened: to at most 2 seconds in the cast and 1 second in the GIF,
and the GIF plays at 1.6 times speed. A caption on screen says so. Nothing
else is edited.

## What happens when

| GIF | Cast | Step |
|---|---|---|
| 0:00 | 0:00 | What the tool is |
| 0:06 | 0:11 | 1. `harshedge profiles`: the built-in profiles |
| 0:11 | 0:18 | 2. The demo profile |
| 0:17 | 0:28 | 3. `harshedge plan`: the fault timeline, 30 events on three nodes |
| 0:24 | 0:40 | 4. The cluster and its two namespaces |
| 0:31 | 0:52 | 5. The naive variant deployed, one pod per site node |
| 0:38 | 1:03 | 6. `harshedge baseline`: seven minutes without faults, then its scorecard |
| 0:48 | 1:25 | 7. `harshedge run` on the naive variant: preflight, the fault log, then the table of planned against applied times |
| 1:25 | 3:03 | 8. `harshedge run` on the resilient variant |
| 2:00 | 4:36 | 9. `harshedge score` for both runs |
| 2:04 | 4:43 | 10. `harshedge report naive resilient`: the two scorecards side by side |
| 2:15 | 5:00 | 11. The gap report of each run, with the fix and the proof number for each gap |
| 2:34 | 5:31 | 12. `harshedge report -compare`: which gaps the resilient variant closed |
| 2:46 | 5:50 | 13. Where the HTML reports are |

## The numbers of this session

| | Naive | Resilient |
|---|---|---|
| completed | 93.6% (1011 of 1080) | 100% (1080 of 1080) |
| silent errors | 155, all from a corrupted model file | 0 |
| work redone | 81 items over 2 interruptions | 0 |
| missing | 69, none lost (not reached by the end) | 0 |
| deadline misses | 184 (18.2%) | 0 |
| update outcome | 8 applied, 1 broken | 8 applied, 1 rolled back |
| outputs from a non-latest model | 1.9% | 14.2% |
| gaps found | 5 | 1 |

All 30 planned events were applied in both runs. Faults started 0.25 s
(naive) and 0.32 s (resilient) late at most, apart from the power cut that is
triggered from download progress: it fired at 28.4% and 30.6% of the download
against a planned 24.2%.

The comparison says 5 fixed, 1 regressed.

## What the numbers show, and what they do not

- **A compressed profile.** `examples/model-update/demo-profile.yaml` packs
  two model updates, a power cut during a download, a reboot, six link
  outages and ten bit flips into seven minutes on three nodes. It is not a
  model of any real site. It was built so that each planted weakness of the
  naive variant is hit at least once.
- **A synthetic model.** The "model" is a 3 MB file of pseudo-random bytes
  and "inference" is a hash of the item and a 4,096-byte slice of that file.
  A truncated file changes every output; a single flipped bit changes about
  1 output in 700. All 155 silent errors come from one node that loaded a
  half-downloaded file after the power cut (851,968 of 3,000,000 bytes).
  None comes from one of the ten bit flips. The 155 show that the tool
  detects a corrupted model file, not how often a real model would go wrong.
- **One short run of each variant.** Both gap reports carry "Run too short to
  trust" (coverage 66.7%): the download step is not counted as hit by a power
  cut, because the workload reports a download only when it completes.
- **Numbers move between runs.** Three more passes with the same seed gave the
  same item counts to within about 1% of the 1080 items, but timing-derived
  numbers moved by more than that, and the naive run reported 4 gaps in those
  passes and 5 here (one record was delivered twice in this session). See
  `VALIDATION.md`, "Run-to-run differences".
- **"No degraded mode: fixed" is not earned.** Neither variant switches to a
  smaller model under a CPU cap, which is the fix that gap names. Latency is
  measured from each item's due time. The naive variant falls behind its
  schedule (median 9.5 ms, but p95 16 s), and items it produces late during
  low power are counted against this gap. The resilient variant stays on
  schedule under the same cap (p95 13 ms), so the count drops to 0.
- **The one regression is real.** The resilient variant keeps serving the old
  model while it downloads the new one, so 14.2% of its outputs come from a
  model that is no longer the latest (1.9% for the naive variant).
- **Power cuts on kind are process kills.** `docker kill` on a node container
  stops every process at once but cannot drop data already handed to
  `write()`. A missing fsync is therefore not detectable here.
- **A laptop cluster.** One control plane and three workers in Docker. Link
  faults are enforced on the far side (collector and model server on the
  control-plane node); site-local traffic, DNS and kubelet probes stay up by
  design.

## Recording it again

Needs docker, kind, helm, kubectl and Go; for the recording also asciinema 3
and agg (`brew install asciinema agg`).

```
make cluster-up      # kind cluster "harshedge" with Chaos Mesh, about a minute
make build images    # the CLI, and both images loaded into the cluster
./demo/demo.sh             # play it in this terminal, about 27 minutes
./demo/demo.sh --record    # record demo/harshedge-demo.cast and render the GIF
```

`demo.sh` removes `demo/run/` and writes it again. A run id cannot be used
twice against the same collector; the script takes the time of day as part of
the id (`STAMP=...` to choose one). `FAST=1` skips the reading pauses. The GIF
settings are `GIF_SPEED` (1.6), `GIF_IDLE` (1) and `FONT_SIZE` (14); the
terminal size is `COLS` x `ROWS` (132 x 36).

The screenshots were made with headless Chrome:

```
chrome --headless=new --hide-scrollbars --window-size=1280,2900 \
  --screenshot=demo/run/report-naive.png file://$PWD/demo/run/naive/report.html
```

## Second demo: a remote IoT site, with Riva

| File | What it is |
|---|---|
| `remote-iot-demo.mp4`, `remote-iot-demo.gif` | The recorded session, 2 min 52 s |
| `remote-iot-demo.cast` | The same for asciinema: `asciinema play demo/remote-iot-demo.cast` |
| `demo-remote-iot.sh` | The script; `./demo/demo-remote-iot.sh --record` records it again (about 20 minutes) |
| `run-remote-iot/` | Run files of the recorded session: `sim/` (reports only; its 233,280-item record and baseline files were removed), `baseline/`, `naive/`, `resilient/`, each with `report.html`; `resilient/compare.html`; the agents' own action logs (`actions-<node>.jsonl`); hidden-step logs in `logs/` |

It has two parts:

1. **Simulation.** The built-in `remote-site` profile for 72 hours against the synthetic batch workload, no cluster. Naive 39.5% completed, resilient 100%.
2. **A real agent traced by Riva.** The `agent-loop` example on the kind cluster under `examples/agent-loop/remote-site-profile.yaml`: the remote-site link, power and heat values, 24 hours played in 5 minutes. Each pod holds the agent, Riva 0.5.0 and `harshedge riva-bridge`. The video shows the fault log, Riva's own view of the spans (asked through Riva's API inside the pod), the bridge forwarding them, both scorecards, the gap report, the comparison, and a check of the records against the agents' own action logs.

Recorded on 4 Dec 2026. Results of the recorded run:

| | naive | resilient |
|---|---|---|
| Completed | 84.7% (305 of 360 actions) | 100% |
| Work redone (actions repeated) | 197 | 0 |
| Silent errors (wrong actions) | 30: 21 while the link was down, 3 while throttled, 6 other | 0 |
| Gaps | No checkpoint; acts on stale input while the link is down | none |
| Records against the agents' logs | 502 = 502, no span lost | 360 = 360, no span lost |

What it does not show: time is compressed 288 times while the agent runs at real speed, so faults are far denser than at a real site; the model endpoint is a stub that returns a fixed plan per task, not a language model; the site values are illustrative, not field data. The fault-free baseline and the deployments are hidden steps, said so on screen. Waits are capped at 2 seconds in the recording; each cluster run took five minutes.
