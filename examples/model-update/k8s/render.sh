#!/bin/sh
# Fill the ${VAR} placeholders of one manifest and print it (envsubst is not
# installed everywhere, so this uses sed). Example:
#
#   NODE=harshedge-worker VARIANT=resilient ./render.sh workload.yaml | kubectl apply -f -
#
# Variables and defaults:
#   SITE_NS=model-update-site   FAR_NS=model-update-far
#   IMAGE=harshedge/model-update:0.1   COLLECTOR_IMAGE=harshedge/collector:dev
#   FAR_NODE=harshedge-control-plane
#   NODE (required for workload.yaml)   NODES=$NODE (comma separated, all site nodes)
#   VARIANT=naive   NAME=model-update (also the hostPath directory name)
#   RUN_ID=run-1   ITEMS_TOTAL=1800   CPU_LIMIT=500m   MEMORY_LIMIT=192Mi
#   RATE_KBPS=0 (far.yaml: cap each download in the server itself, for tests without link shaping)
set -eu
f=${1:?usage: render.sh <manifest.yaml>}
: "${SITE_NS:=model-update-site}" "${FAR_NS:=model-update-far}"
: "${IMAGE:=harshedge/model-update:0.1}" "${COLLECTOR_IMAGE:=harshedge/collector:dev}"
: "${FAR_NODE:=harshedge-control-plane}" "${NODE:=}" "${VARIANT:=naive}" "${NAME:=model-update}"
: "${NODES:=$NODE}" "${RUN_ID:=run-1}" "${ITEMS_TOTAL:=1800}" "${CPU_LIMIT:=500m}" "${MEMORY_LIMIT:=192Mi}" "${RATE_KBPS:=0}"
case "$f" in *workload.yaml) [ -n "$NODE" ] || { echo "render.sh: NODE is required" >&2; exit 1; } ;; esac
s=""
for v in SITE_NS FAR_NS IMAGE COLLECTOR_IMAGE FAR_NODE NODES NODE VARIANT NAME RUN_ID ITEMS_TOTAL CPU_LIMIT MEMORY_LIMIT RATE_KBPS; do
  eval "val=\$$v"
  s="$s -e s|\\\${$v}|$val|g"
done
# shellcheck disable=SC2086
sed $s "$f"
if sed $s "$f" | grep -q '\${'; then echo "render.sh: unfilled placeholder in $f" >&2; exit 1; fi
