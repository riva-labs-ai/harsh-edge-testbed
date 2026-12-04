#!/usr/bin/env bash
# A narrated walk through harshedge, as someone evaluating it would use it:
# plan a fault timeline, run the naive and the resilient variant of the
# model-update example against it on a kind cluster, score both, read the gap
# report and compare the two runs.
#
#   ./demo/demo.sh            play it in this terminal (about 27 minutes: three
#                             runs of seven minutes each cannot be shortened)
#   ./demo/demo.sh --record   record it with asciinema to
#                             demo/harshedge-demo.cast and render
#                             demo/harshedge-demo.gif with agg
#
# Nothing here is canned. Every command printed after "$" is the command that
# runs, and every number on screen comes from that run. Steps whose output is
# hidden (deploying the example's pods) say so on screen; their output goes to
# demo/run/logs/.
#
# Needs: the cluster (make cluster-up), both images (make images),
# bin/harshedge (make build). For --record: asciinema 3 and agg.
#
# Environment (defaults in brackets):
#   CLUSTER [harshedge]   STAMP [time of day]  part of the run ids; a run id
#                         cannot be used twice against the same collector
#   FAST [unset]          set to 1 to skip the pauses (for a dry test)
#   COLS [132] ROWS [36]  terminal size of the recording
#   GIF_SPEED [1.6] GIF_IDLE [1] FONT_SIZE [14]  how the GIF is rendered
set -euo pipefail
cd "$(dirname "$0")/.."

CAST=demo/harshedge-demo.cast
GIF=demo/harshedge-demo.gif
if [ "${1:-}" = "--record" ]; then
  command -v asciinema >/dev/null || { echo "demo: asciinema not found (brew install asciinema agg)" >&2; exit 1; }
  # Idle time is capped at two seconds: the long waits of a run are cut, the
  # pauses for reading are not (see pause below).
  asciinema rec -i 2 --headless --window-size "${COLS:-132}x${ROWS:-36}" --overwrite \
    -t "harshedge: model-update example under the demo profile" -c "./demo/demo.sh" "$CAST"
  if command -v agg >/dev/null; then
    agg --idle-time-limit "${GIF_IDLE:-1}" --speed "${GIF_SPEED:-1.6}" --font-size "${FONT_SIZE:-14}" \
      --theme github-dark "$CAST" "$GIF"
  else
    echo "demo: agg not found, no GIF rendered" >&2
  fi
  exit 0
fi

CLUSTER="${CLUSTER:-harshedge}"
CTX="kind-$CLUSTER"
SITE_NS=harshedge-site
FAR_NS=harshedge-far
PROFILE=examples/model-update/demo-profile.yaml
DURATION=7m
ITEMS_TOTAL=1080
STAMP="${STAMP:-$(date +%H%M%S)}"
COLLECTOR_IMAGE="${COLLECTOR_IMAGE:-harshedge/collector:0.2}"
EXAMPLE_IMAGE="${EXAMPLE_IMAGE:-harshedge/model-update:0.1}"
NAME=model-update
EX=examples/model-update
RUN=demo/run
LOGS=$RUN/logs

[ -x bin/harshedge ] || { echo "demo: bin/harshedge not found, run make build" >&2; exit 1; }
export PATH="$PWD/bin:$PATH"
k() { kubectl --context "$CTX" "$@"; }

bold=$'\033[1m'; dim=$'\033[2m'; cyan=$'\033[1;36m'; off=$'\033[0m'

# pause <seconds>: time to read. It writes an invisible escape code every
# second, so the recorder's idle cap does not cut it short.
pause() {
  [ -n "${FAST:-}" ] && return 0
  local i
  for ((i = 0; i < $1; i++)); do printf '\033[0m'; sleep 1; done
}
# say <line>...: a caption.
say() {
  echo
  local line
  for line in "$@"; do echo "${cyan}# ${line}${off}"; done
  pause $(($# + 1))
}
# run <command>: print the command, then run exactly that text.
run() {
  echo "${bold}\$ $1${off}"
  pause 1
  eval "$1"
}
# hidden <log> <command>...: a step whose output is not shown.
hidden() {
  local log="$1" rc; shift
  # Not written as "cmd || fail": inside such a list the shell would not stop
  # at the first failing command of the step.
  set +e
  (set -e; "$@") >>"$LOGS/$log" 2>&1
  rc=$?
  set -e
  [ "$rc" -eq 0 ] || { echo "demo: a hidden step failed, see $LOGS/$log" >&2; exit 1; }
}

rm -rf "$RUN"
mkdir -p "$LOGS" "$RUN/baseline" "$RUN/naive" "$RUN/resilient"

NODES="$(k get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | sort | paste -sd, -)"
FAR_NODE="$(k get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')"
[ -n "$NODES" ] || { echo "demo: no worker nodes in context $CTX (make cluster-up)" >&2; exit 1; }

render() { # render <manifest> with the settings of this run
  SITE_NS="$SITE_NS" FAR_NS="$FAR_NS" FAR_NODE="$FAR_NODE" IMAGE="$EXAMPLE_IMAGE" COLLECTOR_IMAGE="$COLLECTOR_IMAGE" \
    NAME="$NAME" NODES="$NODES" ITEMS_TOTAL="$ITEMS_TOTAL" "$EX/k8s/render.sh" "$EX/k8s/$1"
}
# deploy_workload <variant> <run-id>: the same clean start deploy/e2e.sh
# makes. The old pods and their state on the nodes are removed, the model
# server starts again with only version 0 published, and one pod per site node
# is started and waited for until it has loaded version 0.
deploy_workload() {
  local variant="$1" run_id="$2" node
  k -n "$SITE_NS" delete statefulset -l "app=$NAME" --ignore-not-found --wait=true
  k -n "$SITE_NS" wait --for=delete pod -l "app=$NAME" --timeout=120s
  for node in ${NODES//,/ }; do docker exec "$node" rm -rf "/var/lib/harshedge/$NAME"; done
  k -n "$FAR_NS" delete deployment modelserver --ignore-not-found --wait=true
  k -n "$FAR_NS" wait --for=delete pod -l app=modelserver --timeout=120s
  render far.yaml | k apply -f -
  k -n "$FAR_NS" rollout status deploy/modelserver --timeout=120s
  k -n "$FAR_NS" exec deploy/modelserver -c modelserver -- \
    python /app/publish.py --version 0 --size "$MODEL_BYTES" --seed "$SEED"
  for node in ${NODES//,/ }; do
    NODE="$node" VARIANT="$variant" RUN_ID="$run_id" render workload.yaml | k apply -f -
  done
  for node in ${NODES//,/ }; do k -n "$SITE_NS" rollout status "statefulset/$NAME-$node" --timeout=180s; done
  for node in ${NODES//,/ }; do
    for _ in $(seq 1 60); do
      docker exec "$node" cat "/var/lib/harshedge/$NAME/progress.json" 2>/dev/null | grep -q '"loaded_version": *"v0"' && continue 2
      sleep 1
    done
    echo "$node did not load model v0 within 60s"; return 1
  done
}
setup_far() {
  sed -e "s/harshedge-site/$SITE_NS/g" -e "s/harshedge-far/$FAR_NS/g" deploy/namespaces.yaml | k apply -f -
  sed -e "s/harshedge-far/$FAR_NS/g" -e "s|harshedge/collector:0.2|$COLLECTOR_IMAGE|g" deploy/collector.yaml | k apply -f -
  k -n "$FAR_NS" rollout status deploy/collector --timeout=120s
}
PODS="kubectl --context $CTX -n $SITE_NS get pods -L harshedge.io/variant"

clear 2>/dev/null || true
say "harshedge tests software against the conditions of a harsh edge site: links that" \
    "drop, power cuts, low power, reboots and bit flips. It plays a reproducible fault" \
    "timeline against a real workload on Kubernetes, scores the result against a" \
    "fault-free run, and names the resilience gaps it found, with the fix for each."
say "This recording is one real session on a laptop (kind, 1 control plane + 3 workers)." \
    "Waits longer than 2 seconds are shortened in the recording; nothing else is edited."
pause 3

say "1. The built-in environment profiles."
run "harshedge profiles"
pause 4

say "2. The profile of this demo. It is compressed: seven minutes hold what a real" \
    "   site sees over days. It is not a model of a real site."
run "grep -v '^ *#' $PROFILE | sed 's/  *#.*//'"
pause 6

say "3. Compile it into a fault timeline for the three worker nodes." \
    "   Same profile and seed give the same timeline, byte for byte."
run "harshedge plan -profile $PROFILE -duration $DURATION -node-names $NODES"
pause 6
run "harshedge plan -profile $PROFILE -duration $DURATION -node-names $NODES -format json > $RUN/timeline.json"
SEED="$(sed -n 's/^ *"seed": *\([0-9]*\),*$/\1/p' "$RUN/timeline.json" | head -n 1)"
SIZE_MB="$(sed -n 's/^ *"size_mb": *\([0-9.]*\),*$/\1/p' "$RUN/timeline.json" | head -n 1)"
MODEL_BYTES="$(awk "BEGIN{printf \"%d\", $SIZE_MB * 1000000}")"

say "4. The cluster. The workers are the simulated site nodes. The control plane is" \
    "   the far end of the link: collector, model server, Chaos Mesh controller."
run "kubectl --context $CTX get nodes"
pause 3
hidden setup.log setup_far
run "kubectl --context $CTX get namespaces $SITE_NS $FAR_NS --show-labels"
pause 4

TL="-timeline $RUN/timeline.json -context $CTX -selector app=$NAME"

say "5. The workload is the model-update example: each node works through a list of" \
    "   items with a model file and takes model updates over the link. It comes in" \
    "   two variants, naive and resilient. First the naive one, one pod per site node." \
    "   (Deploying it is kubectl apply of $EX/k8s; that output is hidden.)"
hidden deploy-baseline.log deploy_workload naive "demo-$STAMP-baseline"
run "$PODS"
pause 4

say "6. Baseline: the same seven minutes with the two model updates and no faults." \
    "   Its records are what a correct run looks like. The scorecard goes to a file."
run "harshedge baseline $TL \\
    -run-id demo-$STAMP-baseline -out $RUN/baseline \\
    -reference-cmd 'kubectl --context $CTX -n $FAR_NS exec deploy/modelserver -c modelserver -- python /app/expected.py --nodes $NODES --items $ITEMS_TOTAL' \\
    > $RUN/baseline/scorecard.txt"
run "sed -n '1,/^coverage/p' $RUN/baseline/scorecard.txt"
pause 6

say "7. Now the faults. harshedge run plays the timeline from this terminal:" \
    "   link outages (Chaos Mesh, on the far side), power cuts and reboots (the node" \
    "   container is killed), low power (the pod's CPU limit is resized), bit flips in" \
    "   the model file, and a power cut triggered when a download is part-way through." \
    "   The naive variant first. Watch the fault log; the table after it compares the" \
    "   planned times with the times the faults were really applied."
hidden deploy-naive.log deploy_workload naive "demo-$STAMP-naive"
run "$PODS"
pause 2
run "harshedge run $TL \\
    -run-id demo-$STAMP-naive -workload naive -out $RUN/naive"
pause 6

say "8. The same timeline against the resilient variant: it checkpoints, spools" \
    "   results to disk, verifies the model file and updates into a second slot."
hidden deploy-resilient.log deploy_workload resilient "demo-$STAMP-resilient"
run "$PODS"
pause 2
run "harshedge run $TL \\
    -run-id demo-$STAMP-resilient -workload resilient -out $RUN/resilient \\
    > $RUN/resilient/drift.txt"
run "tail -n 4 $RUN/resilient/drift.txt"
pause 5

say "9. Score both runs against the baseline, using the log of faults as applied" \
    "   (applied.json), not the plan."
for v in naive resilient; do
  run "harshedge score -records $RUN/$v/records.jsonl -applied $RUN/$v/applied.json \\
    -baseline $RUN/baseline/baseline.jsonl -timeline $RUN/timeline.json \\
    -workload $v -out $RUN/$v > $RUN/$v/scorecard.txt"
done
pause 2

say "10. The two scorecards side by side."
run "harshedge report $RUN/naive $RUN/resilient | sed -n '1,/^coverage/p'"
pause 14

say "11. The gap report of the naive run: each gap, its fix, and the number a re-run" \
    "    must show. (Filtered to those lines; the evidence is in scorecard.txt.)"
run "grep -E '^[0-9]+\\. |^ +(fix|proof):|gaps? found|too short' $RUN/naive/scorecard.txt | fold -s -w 128"
pause 14

say "    And of the resilient run."
run "grep -E '^[0-9]+\\. |^ +(fix|proof):|gaps? found|too short' $RUN/resilient/scorecard.txt | fold -s -w 128"
pause 10

say "12. Did the fixes work? Compare the two runs gap by gap: naive is the run" \
    "    before the fixes, resilient the run after."
run "harshedge report -compare -out $RUN/compare.html $RUN/naive $RUN/resilient | fold -s -w 128"
pause 14

say "13. Each run has an HTML report with the timeline, the scorecard and the gaps."
run "ls $RUN/naive/report.html $RUN/resilient/report.html $RUN/compare.html"
say "That is the loop: simulate, diagnose, fix, re-run. Limits of this demo are in" \
    "demo/README.md: a compressed profile, a synthetic model, one short run."
pause 4
echo
