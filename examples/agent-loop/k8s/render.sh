#!/bin/sh
# Fill the ${VAR} placeholders of one manifest and print it.
#   NODE=harshedge-worker VARIANT=resilient ./render.sh workload.yaml | kubectl apply -f -
# Variables and defaults:
#   SITE_NS=harshedge-site   FAR_NS=harshedge-far   FAR_NODE=harshedge-control-plane
#   IMAGE=harshedge/agent-loop:0.1   RIVA_IMAGE=harshedge/riva:0.5.0
#   COLLECTOR_IMAGE=harshedge/collector:0.2
#   NODE (required for workload.yaml)   NODES=$NODE (comma separated, all site nodes)
#   VARIANT=naive   NAME=agent-loop   RUN_ID=run-1
#   TASKS_TOTAL=180   STEP_S=1.0   SEED=0
set -eu
f=${1:?usage: render.sh <manifest.yaml>}
: "${SITE_NS:=harshedge-site}" "${FAR_NS:=harshedge-far}" "${FAR_NODE:=harshedge-control-plane}"
: "${IMAGE:=harshedge/agent-loop:0.1}" "${RIVA_IMAGE:=harshedge/riva:0.5.0}" "${COLLECTOR_IMAGE:=harshedge/collector:0.2}"
: "${NODE:=}" "${VARIANT:=naive}" "${NAME:=agent-loop}" "${NODES:=$NODE}" "${RUN_ID:=run-1}"
: "${TASKS_TOTAL:=180}" "${STEP_S:=1.0}" "${SEED:=0}"
case "$f" in *workload.yaml) [ -n "$NODE" ] || { echo "render.sh: NODE is required" >&2; exit 1; } ;; esac
s=""
for v in SITE_NS FAR_NS FAR_NODE IMAGE RIVA_IMAGE COLLECTOR_IMAGE NODES NODE VARIANT NAME RUN_ID TASKS_TOTAL STEP_S SEED; do
  eval "val=\$$v"
  s="$s -e s|\\\${$v}|$val|g"
done
# shellcheck disable=SC2086
sed $s "$f"
if sed $s "$f" | grep -q '\${'; then echo "render.sh: unfilled placeholder in $f" >&2; exit 1; fi
