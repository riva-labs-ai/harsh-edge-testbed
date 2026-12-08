#!/usr/bin/env python3
"""Print reference records: the output of every item under every published
model version, computed straight from the published model files.

  expected.py --nodes a,b,c --items 1080 [--dir /models] [--rounds 2000]

One JSON record per line, in the collector's format, with run "reference".
"harshedge baseline -reference-cmd" adds them to the baseline. A fault-free
run alone only shows each item under the version that happened to be loaded
when the item came up; a faulted run shifts items in time, so the same item
may rightly be produced by another version. With these records the scorecard
can check an item whatever version produced it.

--rounds must be the INFER_ROUNDS the workload runs with. Run it where the
published files are, which is the model server pod:

  kubectl -n <far-ns> exec deploy/modelserver -c modelserver -- \
      python /app/expected.py --nodes <n1,n2,n3> --items <ITEMS_TOTAL>

Standard library only.
"""

import argparse
import json
import os
import sys
from datetime import datetime, timezone

import hemodel


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--nodes", required=True, help="comma-separated list of all site nodes (the workload's NODES)")
    ap.add_argument("--items", type=int, required=True, help="the workload's ITEMS_TOTAL")
    ap.add_argument("--rounds", type=int, default=int(os.environ.get("INFER_ROUNDS", "2000")))
    ap.add_argument("--dir", default=os.environ.get("MODEL_DIR", "/models"))
    a = ap.parse_args()
    try:
        with open(os.path.join(a.dir, "manifest.json")) as f:
            history = json.load(f)["history"]
    except (OSError, KeyError, ValueError) as e:
        sys.exit("expected.py: no usable manifest in %s: %s" % (a.dir, e))
    nodes = sorted(set(n.strip() for n in a.nodes.split(",") if n.strip()))
    ts = datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
    for entry in sorted(history, key=lambda e: hemodel.version_num(e["version"])):
        with open(os.path.join(a.dir, entry["file"]), "rb") as f:
            model = f.read()
        try:
            hemodel.infer(model, "probe", 1)
        except hemodel.ModelError:
            continue  # a broken release has no outputs to expect
        for node in nodes:
            for item in hemodel.shard_items(nodes, node, a.items):
                print(json.dumps({
                    "run": "reference", "item": item, "output_hash": hemodel.infer(model, item, a.rounds),
                    "node": node, "ts": ts, "phase": "infer",
                    "model_version": entry["version"], "model_sha256": entry["sha256"],
                }, separators=(",", ":")))


if __name__ == "__main__":
    main()
