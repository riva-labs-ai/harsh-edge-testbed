#!/usr/bin/env bash
# Creates the local test cluster: kind (one control plane, three workers) and
# Chaos Mesh, then checks the kernel has the qdiscs link shaping needs.
# Safe to run again: it keeps an existing cluster and upgrades Chaos Mesh.
#
# Needs docker, kind, helm, kubectl. Docker Desktop with about 8 GiB is enough.
#
# MTU prerequisite. kind's pod network has MTU 65535. With segments that
# large, packet loss hits about 45 times fewer bytes than on a real link, and
# a rate limit with a small burst drops every packet. Loss and throughput are
# only realistic when BOTH ends of the link use MTU 1500. This setup does not
# change the cluster network; every pod on the link sets it for itself with an
# init container (NET_ADMIN, "ip link set dev eth0 mtu 1500"), which runs
# again after each node restart. See deploy/collector.yaml and the example's
# k8s/far.yaml and k8s/workload.yaml. A workload of your own needs the same.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
CLUSTER="${CLUSTER:-harshedge}"
CTX="kind-$CLUSTER"
CHAOS_MESH_VERSION="${CHAOS_MESH_VERSION:-2.8.9}"
k() { kubectl --context "$CTX" "$@"; }

for tool in docker kind helm kubectl; do
  command -v "$tool" >/dev/null || { echo "cluster-up: $tool not found" >&2; exit 1; }
done

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind create cluster --name "$CLUSTER" --config "$HERE/kind-config.yaml" --wait 180s
fi
k wait --for=condition=Ready nodes --all --timeout=180s

# Chaos Mesh: containerd runtime, namespace filter on, controller and a
# chaos-daemon on the control plane (see chaos-mesh-values.yaml for why).
helm repo add chaos-mesh https://charts.chaos-mesh.org >/dev/null 2>&1 || true
helm repo update chaos-mesh >/dev/null
helm upgrade --install chaos-mesh chaos-mesh/chaos-mesh --kube-context "$CTX" \
  --version "$CHAOS_MESH_VERSION" -n chaos-mesh --create-namespace \
  -f "$HERE/chaos-mesh-values.yaml" --wait --timeout 8m
k -n chaos-mesh rollout status deploy/chaos-controller-manager --timeout=300s
k -n chaos-mesh rollout status ds/chaos-daemon --timeout=300s
# A running controller pod is not yet a serving webhook: the first chaos
# object can be refused with "failed calling webhook ... connection refused"
# for some seconds after the pods are up (seen in CI). Wait until a server
# dry-run of a harmless NetworkChaos goes through.
echo "waiting for the Chaos Mesh webhooks"
probe='{"apiVersion":"chaos-mesh.org/v1alpha1","kind":"NetworkChaos","metadata":{"name":"webhook-probe","namespace":"default"},"spec":{"action":"delay","mode":"all","selector":{"namespaces":["default"]},"delay":{"latency":"1ms"},"duration":"1s"}}'
ok=""
for _ in $(seq 1 60); do
  if echo "$probe" | k apply --dry-run=server -f - >/dev/null 2>&1; then ok=1; break; fi
  sleep 2
done
[ -n "$ok" ] || { echo "cluster-up: the Chaos Mesh webhooks did not answer within 2 minutes" >&2; echo "$probe" | k apply --dry-run=server -f - >&2 || true; exit 1; }

# Link shaping needs the netem qdisc in the node kernel.
for node in $(kind get nodes --name "$CLUSTER"); do
  docker exec "$node" sh -c 'tc qdisc add dev lo root netem delay 1ms && tc qdisc del dev lo root' \
    || { echo "cluster-up: netem is not usable on $node" >&2; exit 1; }
done
echo "cluster $CLUSTER is up (context $CTX), Chaos Mesh $CHAOS_MESH_VERSION installed, netem available"
