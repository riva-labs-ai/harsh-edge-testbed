#!/usr/bin/env bash
# Chaos Mesh safety check: a NetworkChaos in a namespace without the
# annotation chaos-mesh.org/inject=enabled selects nothing; the same object
# created after the annotation is added cuts the traffic (the control).
k() { kubectl --context kind-harshedge "$@"; }
st() { k -n ve-noinject get networkchaos ve-partition -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}{"\n"}'; }
k apply -f $SCRATCH/e/noinject.yaml
k -n ve-noinject wait --for=condition=Ready pod/a pod/b --timeout=90s
B=$(k -n ve-noinject get pod b -o jsonpath='{.status.podIP}')
echo "--- 1. namespace WITHOUT the annotation: $(k get ns ve-noinject -o jsonpath='{.metadata.annotations}')"
k apply -f $SCRATCH/e/noinject-chaos.yaml; sleep 8
echo "conditions: $(st)"
k -n ve-noinject get events --field-selector involvedObject.name=ve-partition -o custom-columns=R:.reason,M:.message --no-headers | sort -u
echo "podnetworkchaos objects in the namespace: $(k -n ve-noinject get podnetworkchaos --no-headers 2>/dev/null | wc -l)"
k -n ve-noinject exec a -- ping -c 5 -W 1 $B | tail -2
k -n ve-noinject delete networkchaos ve-partition --wait=true
echo "--- 2. control: annotate the namespace, create the same object again"
k annotate ns ve-noinject chaos-mesh.org/inject=enabled
k apply -f $SCRATCH/e/noinject-chaos.yaml; sleep 8
echo "conditions: $(st)"
k -n ve-noinject exec a -- ping -c 5 -W 1 $B | tail -2
k -n ve-noinject delete networkchaos ve-partition --wait=true; sleep 3
echo "--- 3. after deleting the object"
k -n ve-noinject exec a -- ping -c 3 -W 1 $B | tail -2
k delete ns ve-noinject --wait=true
