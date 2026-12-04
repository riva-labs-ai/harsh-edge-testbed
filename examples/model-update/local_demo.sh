#!/usr/bin/env bash
# Run the example without a cluster and SIGKILL the workload mid-download.
#
#   ./local_demo.sh naive      [workdir]
#   ./local_demo.sh resilient  [workdir]
#
# Starts a throwaway collector and the model server (rate capped, because
# there is no shaped link here), publishes v1, lets the workload run, publishes
# v2, waits until the workload reports KILL_AT of the download, kills it with
# SIGKILL, starts it again and prints what the collector received.
#
# Needs python3 and either Go (to run the collector from the repo) or
# HARSHEDGE=/path/to/harshedge.
set -euo pipefail

VARIANT=${1:?usage: local_demo.sh naive|resilient [workdir]}
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../.." && pwd)
WORK=${2:-$(mktemp -d)}
PY=${PYTHON:-python3}
CPORT=${CPORT:-18080}; MPORT=${MPORT:-18000}; PPORT=${PPORT:-18081}
V1_SIZE=${V1_SIZE:-1048576}; V2_SIZE=${V2_SIZE:-4194304}
RATE_KBPS=${RATE_KBPS:-2000}; KILL_AT=${KILL_AT:-0.5}
AFTER_S=${AFTER_S:-35}   # how long to let the restarted workload run
export INFER_ROUNDS=${INFER_ROUNDS:-2000}

mkdir -p "$WORK/models" "$WORK/state"
rm -f "$WORK/records.jsonl"
pids=()
cleanup() { for p in "${pids[@]}"; do kill -9 "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

if [ -n "${HARSHEDGE:-}" ]; then
  "$HARSHEDGE" collector -listen 127.0.0.1:$CPORT -out "$WORK/records.jsonl" 2>"$WORK/collector.log" &
else
  (cd "$REPO" && go build -o "$WORK/harshedge" ./cmd/harshedge)
  "$WORK/harshedge" collector -listen 127.0.0.1:$CPORT -out "$WORK/records.jsonl" 2>"$WORK/collector.log" &
fi
pids+=($!)
LISTEN=127.0.0.1:$MPORT MODEL_DIR="$WORK/models" RATE_KBPS=$RATE_KBPS "$PY" "$HERE/modelserver.py" 2>"$WORK/modelserver.log" &
pids+=($!)
sleep 1

start_workload() {
  VARIANT=$VARIANT RUN_ID=local-$VARIANT NODE_NAME=node-a NODES=node-a,node-b ITEMS_TOTAL=240 \
  COLLECTOR_URL=http://127.0.0.1:$CPORT MODEL_URL=http://127.0.0.1:$MPORT STATE_DIR="$WORK/state" \
  PROGRESS_PORT=$PPORT POLL_INTERVAL_S=2 STALL_TIMEOUT_S=5 \
    "$PY" "$HERE/workload.py" >>"$WORK/workload.log" 2>&1 &
  WPID=$!
}
fraction() { "$PY" -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["fraction"] if d["version"]==sys.argv[2] else 0)' "$WORK/state/progress.json" "$1" 2>/dev/null || echo 0; }

echo "== publish v1 ($V1_SIZE bytes), start the $VARIANT workload"
"$PY" "$HERE/publish.py" --url http://127.0.0.1:$MPORT --version 1 --size $V1_SIZE --seed 11
start_workload
sleep 12

echo "== publish v2 ($V2_SIZE bytes at $RATE_KBPS kbit/s), wait for fraction >= $KILL_AT"
"$PY" "$HERE/publish.py" --url http://127.0.0.1:$MPORT --version 2 --size $V2_SIZE --seed 22
while :; do
  f=$(fraction v2)
  if "$PY" -c "import sys; sys.exit(0 if float('$f') >= float('$KILL_AT') else 1)"; then break; fi
  sleep 0.2
done
kill -9 $WPID
echo "== SIGKILL at fraction $f ($(date -u +%H:%M:%S)); files left behind:"
ls -l "$WORK/state" | sed 's/^/   /'
wait $WPID 2>/dev/null || true
sleep 3

echo "== start the workload again, let it run ${AFTER_S}s"
start_workload
pids+=($WPID)
sleep "$AFTER_S"
echo "== server-side view (GET /progress on the model server)"
"$PY" -c 'import urllib.request,sys; print(urllib.request.urlopen(sys.argv[1]).read().decode().strip())' http://127.0.0.1:$MPORT/progress
echo "== workload-side view (STATE_DIR/progress.json)"
cat "$WORK/state/progress.json"; echo
if kill -0 $WPID 2>/dev/null; then echo "== workload process is alive"; else echo "== workload process is NOT running (it exited)"; tail -3 "$WORK/workload.log"; fi
echo "== what the collector received"
"$PY" "$HERE/summarize.py" --records "$WORK/records.jsonl" --models "$WORK/models" --run local-$VARIANT
echo "== workdir: $WORK"
