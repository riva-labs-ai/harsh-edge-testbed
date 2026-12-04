# Validation of harshedge 0.2

Run on 3 December 2026 on one laptop: macOS arm64, Docker Desktop (10 CPUs,
7.7 GiB), Go 1.27.4, kind 0.33.0 (node image v1.37.0), helm 4.3.2, Chaos Mesh
2.8.9. Everything below was observed in these runs; nothing is carried over
from earlier reports. Evidence paths are relative to the repository root.
Paths in the evidence files are shortened (`$SCRATCH` is a temporary
directory that is not kept).

Result in one paragraph: the build, the tests and the simulator proofs pass.
The cluster setup works from nothing, and three end-to-end runs of the same
seed applied all 30 events with no skips. The scorecard counts repeat to
within 1.2% of the 1080 items between runs, but several timing-derived
numbers differ by more than the spec's 2% target, so reproducibility proof 1
is **not met on a cluster**. Proof 2 turned up one defect in the gap report
(fixed here) and one finding on the simulator's resilient variant that is real,
not a false alarm. Six oddities are listed at the end. A later audit pass,
on a cluster rebuilt after the fixes, is in its own section.

## Results

| # | Check | Command | Result | Evidence |
|---|---|---|---|---|
| a1 | Build | `go build ./...` | pass | `demo/validation/tests/build.log` |
| a2 | Vet | `go vet ./...` | pass | `demo/validation/tests/vet.log` |
| a3 | Tests | `go test ./... -count=1` | pass: 11 packages ok, 2 without tests, 169 passing test and subtest results, 0 failures | `demo/validation/tests/test.log` |
| a4 | Race detector | `go test -race -count=1 ./...` | pass | `demo/validation/tests/race.log` |
| a5 | Formatting | `gofmt -l .` | pass, prints nothing | `demo/validation/tests/gofmt.log` |
| a6 | Example's tests | `cd examples/model-update && python3 -m unittest test_example` | pass, 14 tests | `demo/validation/tests/pytest.log` |
| b1 | Timeline is reproducible | `harshedge plan -profile <p> -format json`, 10 times each for orbit-leo, drone-fleet, remote-site | pass: 1 distinct sha256 per profile (2343, 5395 and 937 bytes) | `demo/validation/reproducible/summary.txt` |
| b2 | Simulated scorecard is reproducible | `harshedge simulate -profile <p> -seed 42`, 10 times each | pass: with run id and wall-clock times removed, the scorecards and gap reports of the 10 runs are identical for every profile (1 distinct hash each). The record files differ only in `run`, `ts` and `received_at` | `demo/validation/reproducible/summary.txt`, `cmpsim.py` |
| c1 | 0.1 timelines unchanged | `go test ./internal/compiler -run Golden -v` (9 golden files in `internal/compiler/testdata/v01`) | pass | `demo/validation/compat/golden.log` |
| c2 | Old-style records accepted | POST of 0.1-style records to the collector built from git HEAD (0.1) and to the current one | pass: both answer 202 for a full 0.1 record and for two records of which one has no `node` and `ts`; both answer 400 for a JSON array (never accepted). Only difference: the current collector adds `"ts_missing":true` to the record it had to time-stamp itself | `demo/validation/compat/compat.log`, `compat.sh` |
| d1 | Planted faults reported (proof 2), simulator | `harshedge simulate` for 3 profiles x 4 settings (2h 1x, 6h 10x, 24h 1x, 24h 10x), seed 42; planted failures recounted from the raw records by a separate script | pass after one fix (see Fixes): in all 12 naive runs the gap report names exactly the gaps the recount finds. "No checkpoint" in 11 of 12 (the 12th, orbit-leo 2h, has no power cut and lists it as not tested); "Model file not verified" in the 3 orbit-leo runs where a flipped node sent results afterwards | `demo/validation/planted/summary.txt`, `planted.py` |
| d2 | No false alarm on resilient (proof 2), simulator | same 12 runs | 9 of 12 runs: no finding. 3 runs (orbit-leo 6h 10x, 24h 1x, 24h 10x): "Model file not verified [low]" on 2, 19 and 19 items. These are real wrong outputs, not a false alarm: the simulated resilient variant checks the checksum when an item starts, and a flip during the item gets through. The report's note says so. | same |
| d3 | Naive separated from resilient (proof 3), simulator | same 12 runs | 11 of 12 runs differ (naive has findings the resilient run lacks). orbit-leo 2h 1x: both report nothing, with 6 gaps listed as not tested | same |
| e1 | Cluster from nothing | `make cluster-down` (deleted all 4 nodes), `make cluster-up`, `make images` | pass: cluster-up took 62.8 s and ended with "Chaos Mesh 2.8.9 installed, netem available"; images built and loaded on 4 nodes. All later cluster checks ran on this cluster | `demo/validation/cluster/cluster-down.log`, `cluster-up.log`, `images.log` |
| e2 | Chaos in a namespace without the annotation selects nothing | partition between two pods in a new namespace, with and without `chaos-mesh.org/inject=enabled` | pass: without it, `Selected=False`, event "Failed to select targets: no pod is selected", 0 podnetworkchaos objects, ping 5/5. Control with the annotation: `Selected=True AllInjected=True`, ping refused; 3/3 again after deleting the object | `demo/validation/cluster/noinject.log`, `noinject.sh` |
| e3 | `harshedge run` refuses a namespace without `harshedge.io/allow=true` | `harshedge run ... -context kind-harshedge -site-namespace default` | pass: exit 1, "preflight failed, nothing was changed", no run directory, no NetworkChaos objects | `demo/validation/cluster/refuse.log` |
| e4 | Rendered workflows are valid | `harshedge plan -profile <p> -format chaos-mesh -context kind-harshedge -node-names <workers> \| kubectl apply --dry-run=server -f -` | pass for the 3 built-in profiles ("created (server dry run)"). 10, 33 and 4 NetworkChaos templates; every one has `externalTargets` | `demo/validation/cluster/wf-*.dryrun.log` |
| f1 | End to end, pass 1 | `STAMP=v1 make e2e` | pass (exit 0): baseline, naive, resilient, compare | `.harshedge/runs/e2e-v1-*` (not in git) |
| f2 | End to end, pass 2, same seed | `STAMP=v3 make e2e` | pass (exit 0) | `.harshedge/runs/e2e-v3-*` (not in git) |
| f3 | End to end, pass 3 (the recorded demo), same seed | `./demo/demo.sh --record` | pass (exit 0). Uses `run` without a baseline, then `score`, `report a b`, `report -compare` | `demo/run/` |
| f4 | Applied against planned, per fault | applied.json of the 6 faulted runs | 30 of 30 events applied in each run, 0 skipped, 0 problems. Start drift mean 0.09 to 0.11 s, largest 0.32 s (at-risk fault left out). Length drift mean 0.11 to 0.14 s, largest 0.89 s (always the first power_low). The at-risk power cut fired 2.2 to 6.6 s after its planned time, at 26.2% to 30.6% of the download against a planned 24.2% | `demo/validation/e2e/compare3-naive.md`, `compare3-resilient.md` |
| f5 | Scorecard numbers between runs (spec target: within 2%) | run.json of the 3 naive and 3 resilient runs | **target not met.** See "Run-to-run differences" | same |
| f6 | Headline numbers checked by hand | `handcheck.py`: a recount from records.jsonl, baseline.jsonl and applied.json that uses no harshedge code | pass for all 3 naive and 3 resilient runs: delivered, missing, silent-error, caught-error, redone, duplicate and late-item counts equal the scorecard's. Naive: the recount finds one update with no valid result after it (v1 on harshedge-worker3, until v2 arrived), the scorecard's one broken update. Resilient: the recount finds one (v0 on harshedge-worker3, reported by the workload with a checksum error and followed by a fresh download), which the scorecard classes as rolled back, not broken | `demo/validation/e2e/handcheck-*.txt`, `handcheck.py` |
| g1 | A partition cuts site to far, and only that | side observer: every 2 s, from inside each workload pod, ping the collector pod, ping a workload pod on another node, resolve the collector's DNS name | pass, in each of the 4 observed runs (v1 and v3; the demo run had no observer): 11 samples inside outages, 0 reached the far side, 11 of 11 reached the peer and DNS; the other nodes reached the far side in 26 of 26 samples at those times. Outside outages 1 to 6 of about 546 far pings failed per run. **Only 3 of the 6 outages were sampled**: the 1.1 s and 3.0 s ones are shorter than the sampling interval and the 6.2 s one fell inside the power cut | `demo/validation/spot/spot-v1-*.txt`, `spot-v3-*.txt`, `watch.py`, `spot.py` |
| g2 | Link quality shapes | same observer: ping RTT, and bytes over time from the workload's progress file | pass: RTT median 41.0 to 41.4 ms, p95 45.5 to 45.7 ms for a 40 ms delay with 5 ms jitter, applied one way. Against a 1000 kbit/s limit, 26 download segments measured 704 to 1004 kbit/s, 19 of them between 920 and 980. Why the slowest ones (704, 731, 792) were slow was not looked into | same |
| g3 | A power cut kills and the node returns | same observer: `docker inspect` of the node container, pod restart count | pass: node container not running in every sample inside the reboot (5 or 6) and the power cut (12), other nodes running throughout; pod restart count 0, 1, 2; pod usable again 11.7 to 13.1 s after power on | same |
| g4 | The CPU cap changes `limits.cpu` | same observer: pod spec and `cpu.max` in the container's cgroup | pass with one exception: `limits.cpu` read 250m in every sample inside every power_low interval and 500m outside. The cgroup followed (25000 against 50000) except for about 20 s after a node restart, see oddity 3 | same |
| g5 | A model-file flip changes the checksum | same observer: sha256 of the model files on the node before and after | 39 of 40 flips in the 4 observed runs: checksum changed. 1 inconclusive (v3 naive, 124.7 s): the sample before it was taken in the same 0.1 s as the flip, during a pod restart, and shows the same checksum as the sample after | same |

## Run-to-run differences

Three runs per variant, same profile, seed, timeline and cluster (v1, v3 and
the recorded demo). Full tables: `demo/validation/e2e/compare3-*.md`.

| Number | Naive v1 / v3 / demo | Resilient v1 / v3 / demo |
|---|---|---|
| completed | 93.6% / 93.6% / 93.6% (1011 of 1080 each) | 99.3% / 99.7% / 100% |
| missing items | 69 / 69 / 69 | 8 / 3 / 0 (all "not reached") |
| silent errors | 156 / 156 / 155 | 0 / 0 / 0 |
| work redone | 77 / 78 / 81 | 0 / 0 / 0 |
| duplicate records | 0 / 0 / 1 | 0 / 0 / 0 |
| deadline misses | 186 / 178 / 184 | 0 / 0 / 0 |
| p95 latency, not throttled | 11528 / 10587 / 10806 ms | 12.8 / 12.9 / 13.7 ms |
| recovery time, median | 7.7 / 6.8 / 7.5 s | 5.2 / 4.9 / 4.9 s |
| update outcome | 7 applied + 1 rolled back + 1 broken / 8 + 0 + 1 / 8 + 0 + 1 | 8 applied + 1 rolled back, all three |
| non-latest outputs | 1.4% / 1.6% / 1.9% | 14.4% / 15.3% / 14.2% |
| longest version split | 13.9 / 19.4 / 20.7 s | 41.4 / 28.0 / 40.1 s |
| gaps found | 4 / 4 / 5 | 1 / 1 / 1 |

Measured against the 2% target:

- **Counts of items** (delivered, missing, silent errors, redone, late,
  duplicates) differ between runs by at most 12 items, which is 1.11% of the
  1080 baseline items. As a share of their own size some differ by more:
  work redone 4.9%, deadline misses 4.3%.
- **Times and rates** differ by more than 2%: recovery median up to 11.7%,
  p95 latency up to 15.7%, longest version split up to 33%, non-latest share
  up to 26% (naive, 15 against 21 outputs).
- **The set of gaps** was the same four for naive in two runs; the demo run
  added a fifth, "Delivery without de-duplication [low]", from one record
  delivered twice. Resilient reported the same single gap each time.

Why they differ, as far as the data shows:

- Faults start 0.05 to 0.3 s late and the pod needs 11.7 to 13.1 s to come
  back after a power-on. Items are produced about one per second per node, so
  a second either way moves a few items across a boundary.
- The at-risk power cut is triggered from polled download progress and fired
  at 26.2% to 30.6%, so the node lost a different amount of the download each
  time.
- The flip at 48.6 s on harshedge-worker3 lands while its pod is restarting
  after the reboot. In run v1 the naive pod loaded the flipped file and
  reported that load; the scorecard counted it as a second attempt at v0 and
  called it "rolled back". In the other two runs it did not.
- Run v3's baseline had 6 late items (0 in the other two baselines). Tests and
  simulations were running on the host at the time.

## Audit pass, after the fixes

Made later the same day, after the fixes below and with the final binary.
Evidence: `demo/validation/audit/`.

| # | Check | Command | Result |
|---|---|---|---|
| h1 | Final gate | `go build ./... && go vet ./... && go test ./... -count=1`, `gofmt -l .`, `make test-example` | pass: 11 packages ok, `gofmt` prints nothing, 14 Python tests ok in 33 s |
| h2 | Go 1.22, the version `go.mod` names | `GOTOOLCHAIN=go1.22.12 go build ./...` and `go vet ./...` | pass. `go test` could not be run with 1.22.12 on this macOS: its test binaries are refused by the loader ("missing LC_UUID load command"), which is a toolchain and OS matter. So the tests are run with 1.27.4 only |
| h3 | README quick start, from a shell with an empty environment | `make build`, `harshedge profiles`, `simulate --profile orbit-leo --duration 6h`, `report latest` | pass, exit 0 each; the output equals the README's except for the run id |
| h4 | README "On a cluster" block, from nothing | `make cluster-down`, `make cluster-up`, `STAMP=audit make e2e` | pass, exit 0 each: 3 s, 69 s, 23.5 min. This is a fourth same-seed pass, and the first on a cluster built after the fixes |
| h5 | README commands without a cluster | `plan` (table and json), `simulate --profile remote-site --duration 72h --workload both`, `report latest`, `collector` with a POST of one record, of two lines, of a bad batch (400, nothing stored) and a GET | pass |
| h6 | README commands on the cluster, as written, each after a fresh deployment | `run --dry-run`, `baseline --run-id base-1`, `run --run-id naive-1 --baseline ...`, `score`, `plan --format chaos-mesh` (then `kubectl apply --dry-run=server`), `report A B`, `report --compare A B` | pass, exit 0 each. One documentation defect found, see below |

The fourth pass (h4) against the three above:

| Number | Naive | Resilient |
|---|---|---|
| completed | 93.6% (1011 of 1080) | 99.7% |
| silent errors | 155 | 0 |
| work redone | 77 | 0 |
| deadline misses | 177 | 0 |
| recovery time, median | 7.5 s | 5.0 s |
| update outcome | 7 applied + 1 rolled back + 1 broken | 8 applied + 1 rolled back |
| non-latest outputs | 1.3% | 13.8% |
| gaps found | 4 | 1 |
| events applied | 30 of 30, 0 skipped | 30 of 30, 0 skipped |
| start drift, at-risk fault left out | mean 0.12 s, largest 0.52 s | mean 0.12 s, largest 0.25 s |
| at-risk power cut | at 26.2% of the download, 6.8 s after its planned time | at 26.2%, 2.6 s after |

Comparison: 4 fixed, 1 regressed. Deadline misses (177), the naive non-latest
share (1.3%), the resilient one (13.8%), the largest start drift (0.52 s) and
the largest length drift (1.21 s) fall just outside the ranges of the three
earlier passes; everything else falls inside them. The naive "rolled back"
of oddity 2 appeared again, here and in run `naive-1` of h6: in both, 35
records carry the checksum of a flipped v0 file and all 35 outputs equal the
baseline's.

Found in h6:

- **The README's `baseline` command had no `-reference-cmd`.** The baseline
  then knows each item only under the model version the baseline run produced
  it with. Scoring run `naive-1` against that baseline gave 172 silent errors
  (155 `model_corrupted`, 17 `stale_model`), 151 unverified items and 5 gaps.
  Scoring the same records against a baseline made with the reference command
  (`base-2`) gave 155 silent errors, all `model_corrupted`, and no unverified
  item. The README now shows the command with `-reference-cmd` and says why.
  `deploy/e2e.sh` and `demo/demo.sh` always passed it.
- **A baseline against pods deployed under another run id runs its full
  length before it fails.** Done by accident (a helper script skipped the
  deployment): preflight passed, the two publishes failed with "already
  published", and after 7.5 minutes the command ended with "no baseline was
  written: the collector holds no records of run "base-2" ...", exit 1.
  Nothing was scored wrongly, but preflight cannot see the mismatch.

## Fixes made during validation

1. **A model-file flip nobody could observe was counted as tested.**
   `harshedge simulate -profile orbit-leo` (2h, seed 42): the naive node's
   model file is flipped at 6336 s, but its link is down from 3186 s to the
   end, so no result reaches the collector. The gap report said "No gaps
   found" and did not list "Model file not verified" under "not tested". Fix:
   the scorecard now counts flips followed by a record from the flipped node
   (`model_file_flips.applied`, `.with_output_after`), and the rule lists the
   gap as not tested when that count is 0, or when bit flips were applied but
   none changed a model file. Files: `internal/scorecard/scorecard.go`,
   `internal/gaps/rules.go`. Tests: `TestModelFlipsWithOutputAfter`,
   `TestModelFlipWithNoOutputAfterIsUntested`. Scorecards written before the
   change are judged as before.
2. **`harshedge report <run-a> <run-b> [...]`** prints several scorecards side
   by side with the gap report of each (`reportSideBySide` in
   `cmd/harshedge/main.go`, test `TestReportSeveralRuns`). The demo needed it:
   two cluster runs are two run directories, and `report` took only one.

Runs v1 and v3 were scored by the binary from before fix 1; the demo run by
the binary with it. Fix 1 adds a field and does not change any other number.

## Oddities, not fixed

1. **"No degraded mode: FIXED" in the comparison is not earned.** Neither
   variant switches to a smaller model under a CPU cap. Latency is measured
   from each item's due time; the naive variant runs behind its schedule
   (demo run: median 9.5 ms, p95 16 s) and the items it produces late during
   low power are counted against this gap. The resilient variant stays on
   schedule under the same cap (p95 13 ms). The rule sees late items under a
   cap go from 87-91 to 0 and calls the gap fixed.
2. **"Rolled back" on a naive run** (run v1, and again in the audit pass): see above. The naive variant
   cannot roll back; the label comes from the rule's "anything else" case.
3. **The CPU cap lags after a node restart.** When a node comes back from a
   reboot or power cut, the container's cgroup keeps the limit the pod was
   created with or last had for about 20 s, whatever `limits.cpu` says. Seen
   in run v3 resilient on harshedge-worker3: uncapped from 56.6 s to 78.7 s
   inside a power_low interval, and capped from 129 s to 149 s after the
   interval had ended at 107.0 s. applied.json records the times of the
   resize calls, not of the cgroup.
4. **Both faulted runs are "too short to trust"** (coverage 66.7%): the
   download step is never credited with a link outage or a power cut, although
   the run cuts power in the middle of a download. The workload reports
   "download" only when one completes.
5. **The naive gap count is not stable** (4, 4, 5), see above.
6. **The cause-link list stops at 100 of about 450**, so the examples under
   each gap are the earliest problems only. The report says so.

## Not done or not verified

- Proof 1 on a cluster with 10 runs: 3 runs were made, not 10.
- Proofs 2 and 3 on a cluster: one example (model-update) only, and there is
  no independent list of its planted faults beyond the four gaps the naive
  variant has by design. The simulator matrix above is the stricter check.
- Heat throttle on the cluster: the demo profile has heat off. Not exercised.
- Ctrl-C or SIGHUP during a live run, a failing `docker kill`, a failing
  partition delete: not triggered on the cluster (unit tests only).
- Overlapping partitions on one node.
- Three of the six link outages per run were not sampled by the observer (g1).
- `make cluster-up` from nothing was done twice: at the start, and once more
  in the audit pass after the code fixes. Never on Linux or another machine.
- A missing fsync cannot be detected on kind, by design (a killed node
  container keeps data already handed to write()).
- The effective link rates of orbit-leo and drone-fleet are still unmeasured.
