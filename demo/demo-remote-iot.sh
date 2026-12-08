#!/usr/bin/env bash
# A narrated walk through harshedge for a remote IoT site, in two parts:
#
#   1. Simulation: the built-in remote-site profile, 72 hours, a synthetic
#      workload, no cluster. Takes seconds.
#   2. A real agent on the kind cluster, under the same site's link, power and
#      heat values, traced by Riva: the agent emits OpenTelemetry spans to
#      Riva, "harshedge riva-bridge" turns them into records, harshedge scores
#      them. Naive and resilient variant, then the comparison.
#
#   ./demo/demo-remote-iot.sh            play it here (about 20 minutes: three
#                                        runs of five minutes cannot be shortened)
#   ./demo/demo-remote-iot.sh --record   record demo/remote-iot-demo.cast with
#                                        asciinema and render demo/remote-iot-demo.gif
#
# Nothing is canned: every command printed after "$" is the command that runs
# and every number comes from that run. Steps whose output is hidden say so on
# screen; their output goes to demo/run-remote-iot/logs/.
#
# Needs: the cluster (make cluster-up), the images (make images images-agent),
# bin/harshedge (make build). For --record: asciinema 3 and agg.
# Environment: CLUSTER [harshedge], STAMP [time of day], FAST=1 skips pauses,
# COLS [140] ROWS [38], GIF_SPEED [1.6] GIF_IDLE [1] FONT_SIZE [14].
set -euo pipefail
cd "$(dirname "$0")/.."

CAST=demo/remote-iot-demo.cast
GIF=demo/remote-iot-demo.gif
if [ "${1:-}" = "--record" ]; then
  command -v asciinema >/dev/null || { echo "demo: asciinema not found (brew install asciinema agg)" >&2; exit 1; }
  asciinema rec -i 2 --headless --window-size "${COLS:-140}x${ROWS:-38}" --overwrite \
    -t "harshedge: remote IoT site, simulation and a Riva-traced agent" -c "./demo/demo-remote-iot.sh" "$CAST"
  if command -v agg >/dev/null; then
    agg --idle-time-limit "${GIF_IDLE:-1}" --speed "${GIF_SPEED:-1.6}" --font-size "${FONT_SIZE:-14}" \
      --theme github-dark "$CAST" "$GIF"
  fi
  exit 0
fi

CLUSTER="${CLUSTER:-harshedge}"
CTX="kind-$CLUSTER"
SITE_NS=harshedge-site
FAR_NS=harshedge-far
EX=examples/agent-loop
PROFILE=$EX/remote-site-profile.yaml
DURATION=24h
TASKS_TOTAL=120
STAMP="${STAMP:-$(date +%H%M%S)}"
NAME=agent-loop
RUN=demo/run-remote-iot
LOGS=$RUN/logs

[ -x bin/harshedge ] || { echo "demo: bin/harshedge not found, run make build" >&2; exit 1; }
export PATH="$PWD/bin:$PATH"
k() { kubectl --context "$CTX" "$@"; }
bold=$'\033[1m'; cyan=$'\033[1;36m'; off=$'\033[0m'
pause() {
  [ -n "${FAST:-}" ] && return 0
  local i
  for ((i = 0; i < $1; i++)); do printf '\033[0m'; sleep 1; done
}
say() {
  echo
  local line
  for line in "$@"; do echo "${cyan}# ${line}${off}"; done
  pause $(($# + 1))
}
run() {
  echo "${bold}\$ $1${off}"
  pause 1
  eval "$1"
}
hidden() {
  local log="$1" rc; shift
  set +e
  (set -e; "$@") >>"$LOGS/$log" 2>&1
  rc=$?
  set -e
  [ "$rc" -eq 0 ] || { echo "demo: a hidden step failed, see $LOGS/$log" >&2; exit 1; }
}

rm -rf "$RUN"
mkdir -p "$LOGS"
NODES="$(k get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | sort | paste -sd, -)"
FAR_NODE="$(k get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')"
[ -n "$NODES" ] || { echo "demo: no worker nodes in context $CTX (make cluster-up)" >&2; exit 1; }
FIRST="${NODES%%,*}"
POD="$NAME-$FIRST-0"

render() {
  SITE_NS="$SITE_NS" FAR_NS="$FAR_NS" FAR_NODE="$FAR_NODE" NAME="$NAME" NODES="$NODES" TASKS_TOTAL="$TASKS_TOTAL" SEED="$SEED" \
    "$EX/k8s/render.sh" "$EX/k8s/$1"
}
far_side() {
  sed -e "s/harshedge-site/$SITE_NS/g" -e "s/harshedge-far/$FAR_NS/g" deploy/namespaces.yaml | k apply -f -
  sed -e "s/harshedge-far/$FAR_NS/g" deploy/collector.yaml | k apply -f -
  k -n "$FAR_NS" rollout restart deploy/collector
  k -n "$FAR_NS" rollout status deploy/collector --timeout=120s
  k -n "$SITE_NS" delete statefulset -l 'app!='"$NAME" --ignore-not-found --wait=true
  render far.yaml | k apply -f -
  k -n "$FAR_NS" rollout status deploy/endpoint --timeout=120s
}
deploy_workload() { # <variant> <run-id>: a clean start, no state from an earlier run
  local variant="$1" run_id="$2" node
  k -n "$SITE_NS" delete statefulset -l "app=$NAME" --ignore-not-found --wait=true
  k -n "$SITE_NS" wait --for=delete pod -l "app=$NAME" --timeout=120s
  for node in ${NODES//,/ }; do docker exec "$node" rm -rf "/var/lib/harshedge/$NAME"; done
  for node in ${NODES//,/ }; do NODE="$node" VARIANT="$variant" RUN_ID="$run_id" render workload.yaml | k apply -f -; done
  for node in ${NODES//,/ }; do k -n "$SITE_NS" rollout status "statefulset/$NAME-$node" --timeout=180s; done
}
keep_truth() { # <run-dir>: each agent's own action log and the pod logs
  local node c
  for node in ${NODES//,/ }; do
    docker exec "$node" cat "/var/lib/harshedge/$NAME/agent/actions.jsonl" > "$1/actions-$node.jsonl" 2>/dev/null || true
    for c in agent riva bridge; do k -n "$SITE_NS" logs "$NAME-$node-0" -c "$c" --tail=-1 > "$LOGS/$(basename "$1")-$node.$c.log" 2>&1 || true; done
  done
}

clear
echo "${cyan}harshedge: how does edge AI behave at a remote IoT site?${off}"
echo "${cyan}Part 1 simulates the site. Part 2 runs a real agent under it, traced by Riva.${off}"
echo "${cyan}(Recording: waits are shortened. The three cluster runs took five minutes each.)${off}"
pause 5

say "The built-in profiles. remote-site is an IoT gateway at a remote industrial site."
run "harshedge profiles"
pause 3
say "What the profile says: a satellite backhaul that drops for an hour at a time," \
    "brownouts, a solar day, a hot enclosure. Illustrative values, not field data."
run "sed -n '6,13p;19,33p' profiles/remote-site.yaml"
pause 6

say "PART 1: SIMULATION. 72 hours of that site against a synthetic batch workload," \
    "naive and resilient. No cluster, no containers; it takes a few seconds."
run "harshedge simulate --profile remote-site --duration 72h --out $RUN/sim | sed -n '1,24p'"
pause 10
say "The naive variant keeps its place in memory: 19 power cuts and reboots cost it" \
    "most of the job. That is a model of a workload. Part 2 uses a real one."

say "PART 2: A REAL AGENT, TRACED BY RIVA. The same site values, 24 hours played in" \
    "5 minutes (time scale 288). The agent runs at real speed, so faults are far" \
    "denser than at a real site: a one-hour outage lasts 12.5 seconds here."
run "harshedge plan --profile $PROFILE --duration $DURATION --node-names $NODES"
pause 8
TIMELINE=$RUN/timeline.json
harshedge plan -profile "$PROFILE" -duration "$DURATION" -node-names "$NODES" -format json > "$TIMELINE"
SEED="$(sed -n 's/^ *"seed": *\([0-9]*\),*$/\1/p' "$TIMELINE" | head -n 1)"

say "The agent works through a task list. For each task it asks a model endpoint on" \
    "the far side of the link for a plan, then carries out three actions." \
    "(The endpoint is a stub that returns a fixed plan per task, not a language model.)" \
    "The agent knows nothing about harshedge: it only sends OpenTelemetry spans to Riva."
echo "(hidden: far side and a fault-free baseline run, about 6 minutes; output in $LOGS)"
hidden setup.log far_side
BASE_ID="iot-$STAMP-baseline"
hidden baseline.log deploy_workload naive "$BASE_ID"
common="-timeline $TIMELINE -context $CTX -site-namespace $SITE_NS -far-namespace $FAR_NS -selector app=$NAME"
hidden baseline.log harshedge baseline $common -run-id "$BASE_ID" -out "$RUN/baseline"
BASELINE=$RUN/baseline/baseline.jsonl
echo "baseline: $(wc -l < "$BASELINE" | tr -d ' ') actions recorded with no faults"
pause 3

NAIVE_ID="iot-$STAMP-naive"
echo "(hidden: deploying the naive agent, one pod per site node)"
hidden naive.log deploy_workload naive "$NAIVE_ID"
say "One pod per site node. Each holds the agent, Riva, and the bridge to harshedge."
run "kubectl --context $CTX -n $SITE_NS get pods -o wide | cut -c1-110"
run "kubectl --context $CTX -n $SITE_NS get pod $POD -o jsonpath='{range .spec.containers[*]}{.name}{\"  \"}{.image}{\"\\n\"}{end}'"
pause 5

say "Run the naive agent under the site's faults. harshedge cuts the link, kills and" \
    "restarts nodes, and lowers the CPU limit, at the times of the plan."
run "harshedge run $common --run-id $NAIVE_ID --workload naive --baseline $BASELINE --out $RUN/naive 2>&1 | sed -n '/preflight/,/^GAP REPORT/p' | sed '\$d' | cut -c1-138"
keep_truth "$RUN/naive"
pause 8

say "What Riva saw. This asks Riva's own API inside the pod: every action the agent" \
    "took arrived as a span. 'cached' means the agent acted on an old plan because" \
    "the endpoint could not be reached."
run "kubectl --context $CTX -n $SITE_NS exec -i $POD -c riva -- python - 8 < $EX/riva_events.py"
pause 8
say "The bridge reads those spans from Riva and posts them to the harshedge collector."
run "kubectl --context $CTX -n $SITE_NS logs $POD -c bridge | grep -v refused | tail -n 6 | cut -c1-138"
pause 5

RES_ID="iot-$STAMP-resilient"
echo
echo "(hidden: deploying the resilient agent)"
hidden resilient.log deploy_workload resilient "$RES_ID"
say "The resilient agent: journals every action, waits when it has no plan."
run "harshedge run $common --run-id $RES_ID --workload resilient --baseline $BASELINE --out $RUN/resilient 2>&1 | sed -n '/^run /,/^GAP REPORT/p' | sed '\$d' | cut -c1-138 | head -n 30"
keep_truth "$RUN/resilient"
pause 5
run "kubectl --context $CTX -n $SITE_NS exec -i $POD -c riva -- python - 3 < $EX/riva_events.py"
pause 6

say "Both runs side by side, then what to fix."
run "harshedge report $RUN/naive $RUN/resilient | cut -c1-138 | grep -v '^   note:' | sed -n '1,46p'"
pause 12
say "Before and after: does the resilient agent close the gaps?"
run "harshedge report --compare $RUN/naive $RUN/resilient | grep -v '^comparison:'"
pause 8

say "Can the numbers be trusted? Each agent also keeps its own log of what it did," \
    "which harshedge never reads. Compare it with the records that came through Riva."
run "python3 $EX/check_truth.py $RUN/naive $RUN/resilient"
pause 10

say "HTML reports: $RUN/naive/report.html, $RUN/resilient/report.html," \
    "$RUN/resilient/compare.html and $RUN/sim/report.html." \
    "Limits: compressed time, a stub endpoint, illustrative site values."
pause 4
