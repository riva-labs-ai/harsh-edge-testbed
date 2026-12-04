#!/usr/bin/env python3
"""Check a scored agent-loop run against what the agents really did.

  check_truth.py <run-dir> [<run-dir> ...]

A run directory of examples/agent-loop/e2e.sh (or the demo) holds the records
the collector received through Riva and the bridge, and actions-<node>.jsonl:
each agent's own log of the actions it carried out, which the scorecard never
sees. This counts both and says whether they agree. Standard library only.
"""
import collections
import datetime
import glob
import hashlib
import json
import os
import re
import sys


def epoch(ts):
    m = re.match(r"(.*?)(\.\d+)?Z$", ts)
    t = datetime.datetime.strptime(m.group(1), "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
    return t.timestamp() + float(m.group(2) or 0)


def lines(path):
    with open(path) as f:
        return [json.loads(l) for l in f if l.strip()]


ok = True
for d in sys.argv[1:]:
    records = lines(os.path.join(d, "records.jsonl"))
    base = {r["item"]: r["output_hash"] for r in lines(os.path.join(d, "baseline.jsonl"))}
    seen = set((r["item"], r["node"], round(epoch(r["ts"]), 1)) for r in records)
    acts = []
    for f in sorted(glob.glob(os.path.join(d, "actions-*.jsonl"))):
        node = os.path.basename(f)[len("actions-"):-len(".jsonl")]
        for a in lines(f):
            a["node"] = node
            acts.append(a)
    def known(a):
        return any((a["item"], a["node"], round(a["ts"] + x, 1)) in seen for x in (0, 0.1, -0.1))
    unseen = [a for a in acts if not known(a)]
    last = max(epoch(r["ts"]) for r in records)
    lost = [a for a in unseen if a["ts"] <= last]  # carried out before the last record, yet no record
    inrun = [a for a in acts if known(a)]
    count = collections.Counter(a["item"] for a in inrun)
    wrong = set(a["item"] for a in inrun if hashlib.sha256(a["action"].encode()).hexdigest()[:16] != base.get(a["item"]))
    rec_items = collections.Counter()
    for k in seen:
        rec_items[k[0]] += 1
    print(os.path.basename(d.rstrip("/")))
    print("  agents' own logs : %4d actions carried out (%d more after the records were fetched)" % (len(inrun), len(unseen) - len(lost)))
    print("  records via Riva : %4d records, %d distinct actions" % (len(records), len(seen)))
    print("  repeated actions : %4d by the logs, %d by the records" % (sum(n - 1 for n in count.values()), sum(n - 1 for n in rec_items.values())))
    print("  wrong actions    : %4d items by the logs" % len(wrong))
    print("  spans lost       : %4d" % len(lost))
    good = not lost and len(inrun) == len(seen)
    print("  -> %s" % ("the records are exactly what the agents did" if good else "MISMATCH between records and logs"))
    ok = ok and good
sys.exit(0 if ok else 1)
