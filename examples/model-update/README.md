# model-update example (class C)

The lead example workload: a box at a remote site pulls new model versions over a thin link and switches to them. It comes in two variants, selected with `VARIANT`, so the same faults can be played against both and the scorecards compared.

**There is no real model here, and no ONNX.** A "model" is a 64-byte header plus pseudo-random bytes made from a seed. "Inference" is a hash of the item and a slice of those bytes. That is all the update path needs: a truncated, corrupted or stale file changes the output without raising an error, the way a damaged weights file does. The examples with real models (`safety-camera`, `leak-detect`, `pump-health`) come later.

Python 3.11, standard library only. One image holds the workload, the model server and the publish script.

## What each pod does

One workload pod per simulated node. Each loops:

1. Ask the far-side model server for `manifest.json` (newest version, size, sha256).
2. If that version is newer than the loaded one, download it over the link and switch.
3. In between, run inference on this node's items, one per `ITEM_INTERVAL_S`, and post one record per item to the collector.

| | naive | resilient |
|---|---|---|
| Download | Straight over the live file `model.bin`, from byte 0 every time | Ranged, resumed from the bytes already on disk, into the inactive slot (`slot-X.bin.part`) |
| Stalled link | One 30 s socket timeout, then starts again from zero at the next poll | No bytes for `STALL_TIMEOUT_S` ends the request; retries with backoff (1 s to 15 s) and resumes |
| Check | None. A connection that closes early counts as "done" | sha256 against the manifest, then a smoke test (header, three canary items) |
| Switch | Loads the file it just wrote | Rename into the inactive slot, fsync, then replace `state.json` atomically (the commit point) |
| Bad release | Loads it; inference raises and the process exits, on every start | Fails the smoke test before the switch; stays on the known-good slot, marks the version as given up, sets `degraded` |
| At start | Loads whatever `model.bin` holds; the header says which "version" it is | Verifies the active slot's sha256; if it fails, falls back to the other slot (the previous version) and downloads again |
| Position in the item list | Memory | `state.json`, written after every item |
| Unsent records | Memory | One file per record in `spool/`, deleted only after the collector accepted it; re-sent unchanged (same `item`, `node`, `ts`) |
| While downloading | Inference waits (one thread) | Inference continues (download is a background thread) |

The resilient variant runs the smoke test before the switch, so "rollback" means the new version never becomes active. The known-good slot is also the fallback when the active file is damaged on disk.

Not done in either variant: re-checking the model file while running (only at load), and reading the environment API (it does not exist yet).

## Files

| File | What it is |
|---|---|
| `workload.py` | The workload, both variants |
| `hemodel.py` | Model file format, deterministic generator, inference, smoke test, item shards, publish |
| `modelserver.py` | Far-side file server: manifest, range requests, publish endpoint, bytes-served progress |
| `publish.py` | Publish version N (asks the server, or writes a directory with `--dir`) |
| `summarize.py` | Local check of a records file against the published model files |
| `local_demo.sh` | No-cluster run that SIGKILLs the workload mid-download |
| `test_example.py` | Tests (`python3 -m unittest test_example`), including SIGKILL of real processes |
| `Dockerfile` | The image |
| `k8s/namespaces.yaml`, `far.yaml`, `collector.yaml`, `workload.yaml`, `render.sh` | Manifests with `${VAR}` placeholders and the script that fills them |

## Items and nodes

The item list is `item-00000` to `item-<ITEMS_TOTAL-1>`. `NODES` is the comma-separated list of all site nodes; it is sorted by name and item `i` belongs to node `sorted(NODES)[i % len(NODES)]`. Every pod must get the same `NODES` and `ITEMS_TOTAL`. A node works through its items in order and stops inferring when they run out (it keeps checking for updates). `node` in every record is the Kubernetes node name, from the downward API.

Output for an item is `sha256` over the item and a 4096-byte slice of the model. The slice offset depends on the item and on the model's length. `INFER_ROUNDS` repeats the hash to cost CPU, so it must be the same in the baseline and the faulted run.

`latency_ms` is measured from the item's due time (process start of inference plus `k × ITEM_INTERVAL_S`) to its output. The due times start again when the process restarts, so time spent switched off is not counted as lateness.

## Records

Sent to `COLLECTOR_URL/v1/results`, one JSON object per line. Every record has `run`, `item`, `output_hash`, `node`, `ts`, `phase`, and, when a model is loaded, `model_version` and `model_sha256` (the sha256 of the bytes actually loaded). The naive variant computes that sha256 only to report it.

| Record | `item` | `phase` | `output_hash` | Other fields |
|---|---|---|---|---|
| One per item | `item-NNNNN` | `infer` | inference output, or `error` with `error` set | `latency_ms`, `deadline_ms`, `degraded` |
| Model loaded (at every start, and after every switch) | `update:<version loaded>` | `load` | sha256 of the model loaded | `latency_ms` after a switch |
| Download finished | `update:<new version>` | `download` | sha256 of the model still loaded (`none` if nothing is) | `latency_ms` = download time (resilient: since the first attempt, across restarts) |
| Download interrupted | `update:<new version>` | `download` | as above | `error`; resilient sends one per interruption, not one per retry |
| Checksum or smoke test failed (resilient) | `update:<new version>` | `download` or `load` | sha256 of the model it stayed on | `error`, `degraded` |
| Active model damaged at start (resilient) | `update:<damaged version>` | `load` | sha256 of the fallback model | `error`, `degraded` |

The last `update:<v>` record of a node tells the outcome: no `error` and `output_hash` equal to the published sha256 means applied.

`degraded` is true on resilient records while it knowingly runs on an older model (the newest release failed, or it fell back to the other slot).

## Environment variables

Workload (`workload.py`):

| Variable | Default | Meaning |
|---|---|---|
| `VARIANT` | `naive` | `naive` or `resilient` |
| `RUN_ID` | `local` | `run` in every record |
| `NODE_NAME` | `node-0` | `node` in every record; the manifests set it from `spec.nodeName` |
| `NODES` | `$NODE_NAME` | All site nodes, comma separated |
| `ITEMS_TOTAL` | `1800` | Length of the whole item list |
| `COLLECTOR_URL` | `http://127.0.0.1:8080` | Collector base URL |
| `MODEL_URL` | `http://127.0.0.1:8000` | Model server base URL |
| `STATE_DIR` | `/var/lib/harshedge/model-update` | Model files, state, spool, `progress.json` |
| `ITEM_INTERVAL_S` | `1` | Pace of inference |
| `DEADLINE_MS` | `500` | `deadline_ms` on item records |
| `INFER_ROUNDS` | `2000` | CPU work per item |
| `POLL_INTERVAL_S` | `5` | How often the manifest is checked |
| `STALL_TIMEOUT_S` | `10` | Resilient: a download with no bytes for this long is stalled |
| `NAIVE_TIMEOUT_S` | `30` | Naive: socket timeout of its download |
| `HTTP_TIMEOUT_S` | `3` | Manifest fetch and record POST |
| `PROGRESS_PORT` | `8081` | HTTP progress endpoint; `0` turns it off |

Model server (`modelserver.py`): `LISTEN` (default `0.0.0.0:8000`), `MODEL_DIR` (default `/models`), `RATE_KBPS` (default `0`; caps each download inside the server, for tests without link shaping).

Ports: model server 8000, collector 8080, workload progress 8081.

Paths in `STATE_DIR`: naive uses `model.bin`; resilient uses `state.json`, `slot-a.bin`, `slot-b.bin`, `slot-X.bin.part`, `slot-X.bin.part.json`, `spool/`, `spool-rejected/`; both write `progress.json`.

## Publishing a version

The bytes of `model-vN.bin` depend only on version, size and seed, so a baseline run and a faulted run that publish with the same arguments get the same checksums.

```sh
# inside the cluster (the model server pod has publish.py and MODEL_URL set)
kubectl --context kind-harshedge -n $FAR_NS exec deploy/modelserver -c modelserver -- \
  python /app/publish.py --version 2 --size 20971520 --seed 22

# or over HTTP from anything that can reach the server
curl -X POST 'http://modelserver:8000/publish?version=2&size=20971520&seed=22'

# a release that cannot run (passes the checksum, fails the smoke test)
... publish.py --version 3 --size 20971520 --seed 33 --broken
```

It prints the version, file, size, sha256 and `published_at`. Publishing an existing version again is refused (HTTP 409). The published files live in an emptyDir of the model server pod, so they last as long as that pod.

## Reading "fraction downloaded" for a node

Three ways. The first is the one to trigger faults from (design decision D6).

1. **File on the node (exact, works while the link is down).**
   ```sh
   docker exec <node> cat /var/lib/harshedge/<NAME>/progress.json
   ```
   Fields: `state` (`starting`, `idle`, `downloading`, `stalled`, `verifying`, `switching`, `failed`), `version` (the version being downloaded), `bytes`, `size`, `fraction` (= bytes written to disk / size, 0 to 1), `loaded_version`, `loaded_sha256`, `pos`, `updated_at`. Rewritten at most every 0.25 s during a download.
   Read `fraction` only when `version` is the version you published; before the workload has noticed the new version the file still describes the previous download or has `version: ""`. After a power cut the file is stale until the process is back: check `updated_at`.
2. **HTTP on the workload pod:** `GET http://<pod>:8081/progress` returns the same object (for example through `kubectl port-forward`). Not reachable while the node is off.
3. **Far side:** `GET http://modelserver:8000/progress` returns `nodes.<node name>` with `version`, `offset`, `size`, `fraction`, `requests`, `restarts_from_zero`, `complete`. This counts bytes the server has handed to its kernel, so it runs ahead of the node by whatever sits in socket buffers and the shaping queue (observed: 0.441 on the server against 0.4375 on disk at the moment of a node kill, 8 MiB file at 2000 kbit/s). It stays readable while the node is off. The key is the `X-Harshedge-Node` header, so two workload pods on one node share an entry.

`progress.json` is instrumentation for the runner. Neither variant reads it back.

## Run it without a cluster

```sh
python3 -m unittest test_example          # about 30 s
./local_demo.sh naive                     # about 70 s each; needs Go for the collector,
./local_demo.sh resilient                 # or HARSHEDGE=/path/to/harshedge
```

`local_demo.sh` starts the collector and a rate-capped model server, publishes v1 (1 MiB), runs the workload, publishes v2 (4 MiB at 2000 kbit/s), sends SIGKILL when `progress.json` reaches 0.5, starts the workload again and prints the records with `summarize.py`.

Observed on 3 Dec 2026 (macOS, Python 3.9; the tests also pass on Python 3.11 in the image):

| | naive | resilient |
|---|---|---|
| File left by the kill | `model.bin`, 2,097,152 of 4,194,304 bytes | `slot-a.bin` (v1, intact) and `slot-b.bin.part`, 2,097,152 bytes |
| After restart | Loads the half file as "v2" (sha256 `90a8e871…`, published `61b8fd84…`), sees nothing newer, never downloads again | Loads v1, resumes with a range request (2 requests, 0 from zero), verifies, switches 8 s later |
| `update:v2` load record | `output_hash` does not match the published sha256, no `error` | matches |
| Item records after restart | 36 of 36 wrong, no `error`, labelled `model_version: v2` | 26 of 26 right on v2 |
| Items produced twice | 10 (starts again at its first item) | 0 |

## Run it on the kind cluster

```sh
docker build -t harshedge/model-update:0.1 examples/model-update
kind load docker-image harshedge/model-update:0.1 --name harshedge

cd examples/model-update/k8s
export SITE_NS=mu-site FAR_NS=mu-far NODES=harshedge-worker,harshedge-worker2 RUN_ID=run-1 VARIANT=resilient
k() { kubectl --context kind-harshedge "$@"; }
./render.sh namespaces.yaml | k apply -f -
./render.sh far.yaml        | k apply -f -
./render.sh collector.yaml  | k apply -f -      # needs COLLECTOR_IMAGE, see below
k -n $FAR_NS exec deploy/modelserver -c modelserver -- python /app/publish.py --version 1 --size 20971520 --seed 11
for n in harshedge-worker harshedge-worker2; do NODE=$n ./render.sh workload.yaml | k apply -f -; done
```

`render.sh` lists its variables and defaults at the top. What the manifests do:

- **Two namespaces**, both with `chaos-mesh.org/inject: enabled` and `harshedge.io/allow: "true"`.
- **Far side** (`modelserver`, `collector`): labelled `harshedge.io/role: far`, pinned to `FAR_NODE` (default `harshedge-control-plane`) with a toleration for the control-plane taint only.
- **Site side**: one StatefulSet with one replica per node, named `<NAME>-<NODE>` (pod `<NAME>-<NODE>-0`), pinned with `nodeSelector: kubernetes.io/hostname`, state on hostPath `/var/lib/harshedge/<NAME>`, CPU limit `CPU_LIMIT` (default 500m, the baseline for budget percent) and a 50m request, no tolerations. The container is named `workload` and is container 0, so a resize patch goes to `/spec/containers/0/resources/limits/cpu`.
- **MTU 1500**: an init container (same image, `NET_ADMIN`) runs `ip link set dev eth0 mtu 1500` in the workload pod and in the model server pod. It ran again after a node kill and start (MTU read back as 1500 in both site pods). The collector pod has no init container (the throwaway image has no `ip`), so its eth0 stays at kind's default.
- The workload reaches the far side by Service name, so it survives the pod IP changes that follow a power cut.

To run both variants on the same node, give them different `NAME`s (different hostPath directories), as the smoke test did.

**Collector image.** The repo has no collector image yet. The smoke test used a throwaway one: `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o harshedge ./cmd/harshedge`, a Dockerfile with `FROM scratch`, `COPY harshedge /harshedge`, tagged `harshedge/collector:dev` and loaded with `kind load`. Being `FROM scratch` it has no `cat` or `tar`, so the records were read from the node: `docker exec harshedge-control-plane sh -c 'cat $(find /var/lib/kubelet/pods -name records.jsonl)'`. A base image with a shell would make that a plain `kubectl exec`.

### Smoke test on the cluster, 3 Dec 2026

Namespaces `example-site` / `example-far`, one naive and one resilient pod on `harshedge-worker3` (`NAME=mu-naive`, `NAME=mu-resilient`), far pods on the control plane, model server capped with `RATE_KBPS=2000`, no Chaos Mesh objects. v1 was 1 MiB, v2 8 MiB. One power cut by hand: `docker kill harshedge-worker3` when both `progress.json` files showed at least 0.4, `docker start` 30 s later.

| | naive | resilient |
|---|---|---|
| On disk after power-on | `model.bin`, 3,866,624 of 8,388,608 bytes | `slot-a.bin` (v1), `slot-b.bin.part` 3,670,016 bytes |
| Process restarted | 08:31:25 UTC, about 4 s after `docker start` | same |
| Loaded at restart | the partial file as "v2", sha256 `15923867…` (published `5bd8610b…`) | v1 |
| v2 | never downloaded again | resumed about 10 s after restart (when the pod network was back), switched at 08:31:54 |
| Item records | 128 wrong with no `error` (all after the cut), 30 items produced twice | 178 items, all right (74 on v1, 104 on v2), none twice, none repeated |
| Past deadline | 4, right after restart (the naive loop waited about 10 s on a record POST that failed in DNS lookup) | 0 |

Both namespaces and the hostPath directories were removed afterwards.

## Limits

- Not run yet against Chaos Mesh link faults, a shaped link, CPU resize or the `harshedge run` runner. Resume was exercised by process kills and a node kill. The stall timeout was exercised once by hand, by freezing the model server process (SIGSTOP) for 14 s mid-download with `STALL_TIMEOUT_S=4`: one `download` error record, resumed with a range request, verified and switched. It has not been tried against a partition.
- `docker kill` of a kind node cannot lose data already passed to `write()`, so the fsyncs in the resilient variant are not proven by any test here, and a missing fsync would not be detected (design decision D7).
- A naive process that crashes on a broken release goes into CrashLoopBackOff on the cluster; that was tested as a plain process only.
- The resilient variant gives up on a version after a failed smoke test or three failed checksums and does not try it again until a newer version is published.
- If the resilient process is cut between renaming a finished download into the slot and committing `state.json` (a window of milliseconds), it downloads that version again from zero. Not observed, not tested.
- Coverage of `phase: download` relies on the download records' `latency_ms`; a download that is cut and never finishes produces no download record from the naive variant (its memory is gone).
- Published model files are held in memory by the workload (two copies during a resilient switch); the default memory limit of 192Mi suits models up to a few tens of MiB.
