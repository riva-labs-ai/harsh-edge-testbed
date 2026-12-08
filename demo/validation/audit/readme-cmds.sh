#!/usr/bin/env bash
# Runs the README "Commands" cluster block as written, with a fresh deployment
# before baseline and before run (the README says each run needs one).
set -uo pipefail
cd .
export PATH="$PWD/bin:$PATH"
CTX=kind-harshedge; EX=examples/model-update; NAME=model-update
k() { kubectl --context $CTX "$@"; }
deploy() { # variant run-id
  k -n harshedge-site delete statefulset -l app=$NAME --ignore-not-found --wait=true >/dev/null
  k -n harshedge-site wait --for=delete pod -l app=$NAME --timeout=120s >/dev/null
  for n in ${NODES//,/ }; do docker exec $n rm -rf /var/lib/harshedge/$NAME; done
  k -n harshedge-far delete deployment modelserver --ignore-not-found --wait=true >/dev/null
  k -n harshedge-far wait --for=delete pod -l app=modelserver --timeout=120s >/dev/null
  R() { SITE_NS=harshedge-site FAR_NS=harshedge-far FAR_NODE=harshedge-control-plane IMAGE=harshedge/model-update:0.1 COLLECTOR_IMAGE=harshedge/collector:0.2 NAME=$NAME NODES=$NODES ITEMS_TOTAL=1080 "$@"; }
  R $EX/k8s/render.sh $EX/k8s/far.yaml | k apply -f - >/dev/null
  k -n harshedge-far rollout status deploy/modelserver --timeout=120s >/dev/null
  k -n harshedge-far exec deploy/modelserver -c modelserver -- python /app/publish.py --version 0 --size 3000000 --seed 20 >/dev/null
  for n in ${NODES//,/ }; do NODE=$n VARIANT=$1 RUN_ID=$2 R $EX/k8s/render.sh $EX/k8s/workload.yaml | k apply -f - >/dev/null; done
  for n in ${NODES//,/ }; do k -n harshedge-site rollout status statefulset/$NAME-$n --timeout=180s >/dev/null; done
  for n in ${NODES//,/ }; do for _ in $(seq 1 60); do docker exec $n cat /var/lib/harshedge/$NAME/progress.json 2>/dev/null | grep -q '"loaded_version": *"v0"' && continue 2; sleep 1; done; echo "deploy: $n did not load v0"; exit 1; done
  echo "deployed $1 as $2"
}
ID=${ID:-1}
set -x
NODES=harshedge-worker,harshedge-worker2,harshedge-worker3
PROFILE=examples/model-update/demo-profile.yaml
{ set +x; } 2>/dev/null; deploy naive base-$ID; set -x
harshedge run --dry-run --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update
echo "dry-run exit=$?"
harshedge baseline --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update --run-id base-$ID
echo "baseline exit=$?"
{ set +x; } 2>/dev/null; deploy naive naive-$ID; set -x
harshedge run --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update --run-id naive-$ID \
    --workload naive --baseline .harshedge/runs/base-$ID/baseline.jsonl
echo "run exit=$?"
D=.harshedge/runs/naive-$ID
harshedge score --records $D/records.jsonl --baseline .harshedge/runs/base-$ID/baseline.jsonl \
    --timeline $D/timeline.json --applied $D/applied.json | head -20
echo "score exit=${PIPESTATUS[0]}"
harshedge plan --profile remote-site --duration 3h --time-scale 10x \
    --node-names $NODES --context kind-harshedge --format chaos-mesh > link.yaml
echo "plan chaos-mesh exit=$?"
kubectl --context kind-harshedge apply --dry-run=server -f link.yaml; echo "server dry-run exit=$?"
wc -l link.yaml; rm -f link.yaml
harshedge report .harshedge/runs/base-$ID .harshedge/runs/naive-$ID | head -24; echo "report A B exit=${PIPESTATUS[0]}"
harshedge report --compare .harshedge/runs/base-$ID .harshedge/runs/naive-$ID | head -12; echo "compare exit=${PIPESTATUS[0]}"
