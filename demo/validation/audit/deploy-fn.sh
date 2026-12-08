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
