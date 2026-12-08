#!/usr/bin/env bash
# End-to-end run of the agent-loop example on the kind cluster:
#
#   1. baseline   the agent with no faults
#   2. naive      the naive agent under the demo profile
#   3. resilient  the resilient agent under the same timeline
#   4. compare    harshedge report -compare naive resilient
#
# Each run takes the timeline's length (five minutes) plus about a minute.
# Needs the cluster (make cluster-up), bin/harshedge (make build) and the
# images (make images images-agent); "make e2e-agent" does the last two first.
#
# Environment (defaults in brackets):
#   CLUSTER [harshedge]   SITE_NS [harshedge-site]   FAR_NS [harshedge-far]
#   PROFILE [examples/agent-loop/demo-profile.yaml]   DURATION [5m]
#   TASKS_TOTAL [180]   tasks for the whole fleet, three actions each, one
#                       action a second: 60 tasks a node take about 200 s
#   RUNS_DIR [.harshedge/runs]   LOG_DIR [$RUNS_DIR/logs]
#   STAMP [time of day]   part of every run id; a run id cannot be used twice
set -euo pipefail
cd "$(dirname "$0")/../.."
CLUSTER="${CLUSTER:-harshedge}"
CTX="kind-$CLUSTER"
SITE_NS="${SITE_NS:-harshedge-site}"
FAR_NS="${FAR_NS:-harshedge-far}"
PROFILE="${PROFILE:-examples/agent-loop/demo-profile.yaml}"
DURATION="${DURATION:-5m}"
TASKS_TOTAL="${TASKS_TOTAL:-180}"
RUNS_DIR="${RUNS_DIR:-.harshedge/runs}"
LOG_DIR="${LOG_DIR:-$RUNS_DIR/logs}"
STAMP="${STAMP:-$(date +%d%H%M%S)}"
COLLECTOR_IMAGE="${COLLECTOR_IMAGE:-harshedge/collector:0.2}"
AGENT_IMAGE="${AGENT_IMAGE:-harshedge/agent-loop:0.1}"
RIVA_IMAGE="${RIVA_IMAGE:-harshedge/riva:0.5.0}"
NAME=agent-loop
EX=examples/agent-loop
H=bin/harshedge
k() { kubectl --context "$CTX" "$@"; }
say() { echo; echo "== $*"; }

mkdir -p "$RUNS_DIR" "$LOG_DIR"
[ -x "$H" ] || { echo "e2e: $H not found, run make build" >&2; exit 1; }
NODES="$(k get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | sort | paste -sd, -)"
FAR_NODE="$(k get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')"
[ -n "$NODES" ] || { echo "e2e: no worker nodes in context $CTX" >&2; exit 1; }

say "namespaces, collector and model endpoint"
sed -e "s/harshedge-site/$SITE_NS/g" -e "s/harshedge-far/$FAR_NS/g" deploy/namespaces.yaml | k apply -f -
sed -e "s/harshedge-far/$FAR_NS/g" -e "s|harshedge/collector:0.2|$COLLECTOR_IMAGE|g" deploy/collector.yaml | k apply -f -
# The collector image keeps its tag when it is rebuilt, so an unchanged
# Deployment would go on running the old binary; the bridge needs a collector
# that knows ?dedup=1. A restart also empties its record file.
k -n "$FAR_NS" rollout restart deploy/collector
k -n "$FAR_NS" rollout status deploy/collector --timeout=120s
# Another example's workload on the same nodes would be hit by the same faults.
k -n "$SITE_NS" delete statefulset -l 'app!='"$NAME" --ignore-not-found --wait=true

say "timeline: $PROFILE for $DURATION on $NODES"
TIMELINE="$RUNS_DIR/agent-$STAMP-timeline.json"
"$H" plan -profile "$PROFILE" -duration "$DURATION" -node-names "$NODES" -format json > "$TIMELINE"
"$H" plan -profile "$PROFILE" -duration "$DURATION" -node-names "$NODES" | tee "$LOG_DIR/agent-$STAMP-plan.txt"
SEED="$(sed -n 's/^ *"seed": *\([0-9]*\),*$/\1/p' "$TIMELINE" | head -n 1)"

render() {
  SITE_NS="$SITE_NS" FAR_NS="$FAR_NS" FAR_NODE="$FAR_NODE" IMAGE="$AGENT_IMAGE" RIVA_IMAGE="$RIVA_IMAGE" \
    COLLECTOR_IMAGE="$COLLECTOR_IMAGE" NAME="$NAME" NODES="$NODES" TASKS_TOTAL="$TASKS_TOTAL" SEED="$SEED" \
    "$EX/k8s/render.sh" "$EX/k8s/$1"
}
render far.yaml | k apply -f -
k -n "$FAR_NS" rollout status deploy/endpoint --timeout=120s

# deploy_workload <variant> <run-id>: a clean start. The pods are deleted and
# their state on the nodes (action log, Riva's database, the bridge's cursor)
# is removed.
deploy_workload() {
  local variant="$1" run_id="$2" node
  k -n "$SITE_NS" delete statefulset -l "app=$NAME" --ignore-not-found --wait=true
  k -n "$SITE_NS" wait --for=delete pod -l "app=$NAME" --timeout=120s
  for node in ${NODES//,/ }; do docker exec "$node" rm -rf "/var/lib/harshedge/$NAME"; done
  for node in ${NODES//,/ }; do
    NODE="$node" VARIANT="$variant" RUN_ID="$run_id" render workload.yaml | k apply -f -
  done
  for node in ${NODES//,/ }; do
    k -n "$SITE_NS" rollout status "statefulset/$NAME-$node" --timeout=180s
  done
}

common=(-timeline "$TIMELINE" -context "$CTX" -site-namespace "$SITE_NS" -far-namespace "$FAR_NS" -selector "app=$NAME")
for variant in baseline naive resilient; do
  id="agent-$STAMP-$variant"
  [ ! -e "$RUNS_DIR/$id" ] || { echo "e2e: run id $id was used before; set another STAMP" >&2; exit 1; }
  if [ "$variant" = baseline ]; then
    say "baseline: no faults (run $id)"
    deploy_workload naive "$id"
    "$H" baseline "${common[@]}" -run-id "$id" -out "$RUNS_DIR/$id" 2> >(tee "$LOG_DIR/$id.log" >&2) | tee "$LOG_DIR/$id.out"
    BASELINE="$RUNS_DIR/$id/baseline.jsonl"
  else
    say "$variant: faults from the timeline (run $id)"
    deploy_workload "$variant" "$id"
    "$H" run "${common[@]}" -run-id "$id" -workload "$variant" -baseline "$BASELINE" -out "$RUNS_DIR/$id" \
      2> >(tee "$LOG_DIR/$id.log" >&2) | tee "$LOG_DIR/$id.out"
  fi
  # Keep the logs and the ground truth (the action log of every node).
  for node in ${NODES//,/ }; do
    for c in agent riva bridge; do
      k -n "$SITE_NS" logs "$NAME-$node-0" -c "$c" --tail=-1 > "$LOG_DIR/$id-$node.$c.log" 2>&1 || true
    done
    docker exec "$node" cat "/var/lib/harshedge/$NAME/agent/actions.jsonl" > "$RUNS_DIR/$id/actions-$node.jsonl" 2>/dev/null || true
  done
done

say "compare: naive (before) against resilient (after)"
"$H" report -compare "$RUNS_DIR/agent-$STAMP-naive" "$RUNS_DIR/agent-$STAMP-resilient" | tee "$LOG_DIR/agent-$STAMP-compare.out"
say "done. Run directories: $RUNS_DIR/agent-$STAMP-*   logs: $LOG_DIR"
