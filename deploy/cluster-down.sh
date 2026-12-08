#!/usr/bin/env bash
# Deletes the local test cluster and everything in it.
set -euo pipefail
CLUSTER="${CLUSTER:-harshedge}"
kind delete cluster --name "$CLUSTER"
