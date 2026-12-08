#!/usr/bin/env bash
# End-to-end run of the model-update example on the kind cluster:
#
#   1. baseline   the workload with no faults (model updates only)
#   2. naive      the naive variant under the demo profile
#   3. resilient  the resilient variant under the same timeline
#   4. compare    harshedge report -compare naive resilient
#
# Each of the three runs takes the timeline's length (seven minutes) plus
# about a minute of setup and collection. Needs the cluster (make cluster-up),
# both images loaded (make images) and bin/harshedge (make build); "make e2e"
# does the last two first.
#
# Environment (defaults in brackets):
#   CLUSTER [harshedge]   SITE_NS [harshedge-site]   FAR_NS [harshedge-far]
#   PROFILE [examples/model-update/demo-profile.yaml]   DURATION [7m]
#   ITEMS_TOTAL [1080]    items of work for the whole fleet; 360 per node at
#                         one a second leaves a minute of slack in a 7m run
#   RUNS_DIR [.harshedge/runs]   LOG_DIR [$RUNS_DIR/logs]
#   STAMP [time of day]   part of every run id; a run id cannot be used twice
#   VARIANTS ["baseline naive resilient"]   run only some of them; naive and
#                         resilient need BASELINE=<baseline.jsonl> if baseline
#                         is not in the list
set -euo pipefail
cd "$(dirname "$0")/.."
CLUSTER="${CLUSTER:-harshedge}"
CTX="kind-$CLUSTER"
SITE_NS="${SITE_NS:-harshedge-site}"
FAR_NS="${FAR_NS:-harshedge-far}"
PROFILE="${PROFILE:-examples/model-update/demo-profile.yaml}"
DURATION="${DURATION:-7m}"
ITEMS_TOTAL="${ITEMS_TOTAL:-1080}"
RUNS_DIR="${RUNS_DIR:-.harshedge/runs}"
LOG_DIR="${LOG_DIR:-$RUNS_DIR/logs}"
STAMP="${STAMP:-$(date +%d%H%M%S)}"
VARIANTS="${VARIANTS:-baseline naive resilient}"
COLLECTOR_IMAGE="${COLLECTOR_IMAGE:-harshedge/collector:0.2}"
EXAMPLE_IMAGE="${EXAMPLE_IMAGE:-harshedge/model-update:0.1}"
NAME=model-update
EX=examples/model-update
H=bin/harshedge
k() { kubectl --context "$CTX" "$@"; }
say() { echo; echo "== $*"; }

mkdir -p "$RUNS_DIR" "$LOG_DIR"
[ -x "$H" ] || { echo "e2e: $H not found, run make build" >&2; exit 1; }

# The site nodes are the workers; the far side sits on the control plane.
NODES="$(k get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | sort | paste -sd, -)"
FAR_NODE="$(k get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')"
[ -n "$NODES" ] || { echo "e2e: no worker nodes in context $CTX" >&2; exit 1; }

say "namespaces and collector"
sed -e "s/harshedge-site/$SITE_NS/g" -e "s/harshedge-far/$FAR_NS/g" deploy/namespaces.yaml | k apply -f -
sed -e "s/harshedge-far/$FAR_NS/g" -e "s|harshedge/collector:0.2|$COLLECTOR_IMAGE|g" deploy/collector.yaml | k apply -f -
k -n "$FAR_NS" rollout status deploy/collector --timeout=120s

say "timeline: $PROFILE for $DURATION on $NODES"
TIMELINE="$RUNS_DIR/e2e-$STAMP-timeline.json"
"$H" plan -profile "$PROFILE" -duration "$DURATION" -node-names "$NODES" -format json > "$TIMELINE"
"$H" plan -profile "$PROFILE" -duration "$DURATION" -node-names "$NODES" | tee "$LOG_DIR/e2e-$STAMP-plan.txt"
SEED="$(sed -n 's/^ *"seed": *\([0-9]*\),*$/\1/p' "$TIMELINE" | head -n 1)"
SIZE_MB="$(sed -n 's/^ *"size_mb": *\([0-9.]*\),*$/\1/p' "$TIMELINE" | head -n 1)"
MODEL_BYTES="$(awk "BEGIN{printf \"%d\", $SIZE_MB * 1000000}")"

render() { # render <manifest> with the settings of this run
  SITE_NS="$SITE_NS" FAR_NS="$FAR_NS" FAR_NODE="$FAR_NODE" IMAGE="$EXAMPLE_IMAGE" COLLECTOR_IMAGE="$COLLECTOR_IMAGE" \
    NAME="$NAME" NODES="$NODES" ITEMS_TOTAL="$ITEMS_TOTAL" "$EX/k8s/render.sh" "$EX/k8s/$1"
}

# deploy_workload <variant> <run-id>: a clean start. No state from an earlier
# run survives: the workload pods are deleted, their state directories on the
# nodes are removed, and the model server starts again with nothing published.
deploy_workload() {
  local variant="$1" run_id="$2" node
  k -n "$SITE_NS" delete statefulset -l "app=$NAME" --ignore-not-found --wait=true
  k -n "$SITE_NS" wait --for=delete pod -l "app=$NAME" --timeout=120s
  for node in ${NODES//,/ }; do
    docker exec "$node" rm -rf "/var/lib/harshedge/$NAME"
  done
  k -n "$FAR_NS" delete deployment modelserver --ignore-not-found --wait=true
  k -n "$FAR_NS" wait --for=delete pod -l app=modelserver --timeout=120s
  render far.yaml | k apply -f -
  k -n "$FAR_NS" rollout status deploy/modelserver --timeout=120s
  # Version 0 is the model every node starts with. The run publishes 1, 2, ...
  k -n "$FAR_NS" exec deploy/modelserver -c modelserver -- \
    python /app/publish.py --version 0 --size "$MODEL_BYTES" --seed "$SEED"
  for node in ${NODES//,/ }; do
    NODE="$node" VARIANT="$variant" RUN_ID="$run_id" render workload.yaml | k apply -f -
  done
  for node in ${NODES//,/ }; do
    k -n "$SITE_NS" rollout status "statefulset/$NAME-$node" --timeout=180s
  done
  # Wait until every node has loaded version 0, so the run starts with a
  # working fleet.
  for node in ${NODES//,/ }; do
    for _ in $(seq 1 60); do
      docker exec "$node" cat "/var/lib/harshedge/$NAME/progress.json" 2>/dev/null | grep -q '"loaded_version": *"v0"' && continue 2
      sleep 1
    done
    echo "e2e: $node did not load model v0 within 60s" >&2; exit 1
  done
}

common=(-timeline "$TIMELINE" -context "$CTX" -site-namespace "$SITE_NS" -far-namespace "$FAR_NS" -selector "app=$NAME")
BASELINE="${BASELINE:-}"
for variant in $VARIANTS; do
  id="e2e-$STAMP-$variant"
  # A run id is used once. The collector keeps the records of earlier runs,
  # and a second run under the same id would be scored together with them
  # ("harshedge run" refuses such an id in preflight, after the workload was
  # already redeployed; this stops before anything is touched).
  if [ -e "$RUNS_DIR/$id" ]; then
    echo "e2e: $RUNS_DIR/$id exists: run id $id was used before. Set another STAMP, or remove the directory and restart the collector (kubectl --context $CTX -n $FAR_NS rollout restart deploy/collector)." >&2
    exit 1
  fi
  case "$variant" in
    baseline)
      say "baseline: no faults (run $id)"
      deploy_workload naive "$id"
      "$H" baseline "${common[@]}" -run-id "$id" -out "$RUNS_DIR/$id" \
        -reference-cmd "kubectl --context $CTX -n $FAR_NS exec deploy/modelserver -c modelserver -- python /app/expected.py --nodes $NODES --items $ITEMS_TOTAL" \
        2> >(tee "$LOG_DIR/$id.log" >&2) | tee "$LOG_DIR/$id.out"
      BASELINE="$RUNS_DIR/$id/baseline.jsonl"
      ;;
    naive|resilient)
      [ -n "$BASELINE" ] || { echo "e2e: $variant needs a baseline (run baseline first or set BASELINE)" >&2; exit 1; }
      say "$variant: faults from the timeline (run $id)"
      deploy_workload "$variant" "$id"
      "$H" run "${common[@]}" -run-id "$id" -workload "$variant" -baseline "$BASELINE" -out "$RUNS_DIR/$id" \
        2> >(tee "$LOG_DIR/$id.log" >&2) | tee "$LOG_DIR/$id.out"
      ;;
    *) echo "e2e: unknown variant $variant" >&2; exit 1 ;;
  esac
  # Keep what the pods logged; the next run deletes them.
  for node in ${NODES//,/ }; do
    k -n "$SITE_NS" logs "$NAME-$node-0" -c workload --tail=-1 > "$LOG_DIR/$id-$node.pod.log" 2>&1 || true
    k -n "$SITE_NS" logs "$NAME-$node-0" -c workload --previous --tail=-1 > "$LOG_DIR/$id-$node.pod.previous.log" 2>&1 || true
  done
  k -n "$FAR_NS" logs deploy/modelserver -c modelserver --tail=-1 > "$LOG_DIR/$id-modelserver.log" 2>&1 || true
done

if [ -d "$RUNS_DIR/e2e-$STAMP-naive" ] && [ -d "$RUNS_DIR/e2e-$STAMP-resilient" ]; then
  say "compare: naive (before) against resilient (after)"
  "$H" report -compare "$RUNS_DIR/e2e-$STAMP-naive" "$RUNS_DIR/e2e-$STAMP-resilient" | tee "$LOG_DIR/e2e-$STAMP-compare.out"
fi

say "done. Run directories: $RUNS_DIR/e2e-$STAMP-*   logs: $LOG_DIR"
echo "The workload and far-side pods are left running in $SITE_NS and $FAR_NS; delete the namespaces to remove them."
