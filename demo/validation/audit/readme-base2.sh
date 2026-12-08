#!/usr/bin/env bash
set -uo pipefail
cd .
export PATH="$PWD/bin:$PATH"
source "$(dirname "$0")/deploy-fn.sh"
NODES=harshedge-worker,harshedge-worker2,harshedge-worker3
PROFILE=examples/model-update/demo-profile.yaml
deploy naive base-2
set -x
harshedge baseline --context kind-harshedge --profile $PROFILE --duration 7m \
    --node-names $NODES --selector app=model-update --run-id base-2 \
    --reference-cmd "kubectl --context kind-harshedge -n harshedge-far exec deploy/modelserver -c modelserver -- python /app/expected.py --nodes $NODES --items 1080"
echo "baseline exit=$?"
D=.harshedge/runs/naive-1
harshedge score --records $D/records.jsonl --baseline .harshedge/runs/base-2/baseline.jsonl \
    --timeline $D/timeline.json --applied $D/applied.json --out "$(dirname "$0")/naive-1-vs-base-2" > "$(dirname "$0")/score2.txt"
echo "score exit=$?"
sed -n 1,20p "$(dirname "$0")/score2.txt"
echo done
