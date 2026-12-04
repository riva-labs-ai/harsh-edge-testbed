#!/usr/bin/env python3
"""Summarise a collector records file for one model-update run, checking every
inference output against the published model files themselves.

  summarize.py --records records.jsonl --models <model dir> [--run <run id>] [--rounds 2000]

This is a local check for the example, not the scorecard: it needs the model
directory, which the scorecard does not have (it compares with a baseline run).
"""

import argparse
import collections
import json
import os

import hemodel


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--records", required=True)
    ap.add_argument("--models", required=True)
    ap.add_argument("--run", default="")
    ap.add_argument("--rounds", type=int, default=int(os.environ.get("INFER_ROUNDS", "2000")))
    a = ap.parse_args()

    with open(os.path.join(a.models, "manifest.json")) as f:
        history = json.load(f)["history"]
    published = {h["version"]: h for h in history}
    models = {}
    for v, h in published.items():
        with open(os.path.join(a.models, h["file"]), "rb") as f:
            models[v] = f.read()
    latest = max(published, key=hemodel.version_num)

    recs = []
    with open(a.records) as f:
        for line in f:
            if line.strip():
                r = json.loads(line)
                if not a.run or r.get("run") == a.run:
                    recs.append(r)

    print("run %s: %d records, published %s" % (a.run or "(all)", len(recs), ", ".join(
        "%s sha256=%s.." % (v, published[v]["sha256"][:12]) for v in sorted(published, key=hemodel.version_num))))

    print("update records, in the order the collector received them:")
    for r in recs:
        if r["item"].startswith("update:"):
            v = r["item"][len("update:"):]
            want = published.get(v, {}).get("sha256")
            if r.get("error"):
                verdict = "error reported"
            elif r.get("phase") == "download":
                verdict = "download finished, not switched yet"
            elif r["output_hash"] == want:
                verdict = "matches published %s" % v
            else:
                verdict = "DOES NOT MATCH published %s" % v
            print("  %s %-10s phase=%-8s loaded=%s sha=%s..  %s%s" % (
                r["ts"], r["item"], r.get("phase", ""), r.get("model_version", "-"), r["output_hash"][:12], verdict,
                ("  [" + r["error"] + "]") if r.get("error") else ""))

    infer = [r for r in recs if not r["item"].startswith("update:")]
    seen = collections.Counter()     # (item, ts): deliveries
    productions = collections.defaultdict(set)
    groups = collections.Counter()
    late = 0
    for r in infer:
        key = (r["item"], r["ts"])
        seen[key] += 1
        if seen[key] > 1:
            continue
        productions[r["item"]].add(r["ts"])
        v = r.get("model_version", "")
        if r.get("error"):
            verdict = "caught error"
        elif v in models and r["output_hash"] == hemodel.infer(models[v], r["item"], a.rounds):
            verdict = "right" if v == latest else "right for %s" % v
        else:
            verdict = "WRONG (silent)"
        sha_ok = "file ok" if published.get(v, {}).get("sha256") == r.get("model_sha256") else "FILE CHECKSUM DIFFERS"
        groups[(v, sha_ok, verdict)] += 1
        if r.get("deadline_ms") and r.get("latency_ms", 0) > r["deadline_ms"]:
            late += 1
    print("inference records: %d items, %d productions, %d repeated deliveries, %d produced more than once, %d past deadline" % (
        len(productions), sum(len(s) for s in productions.values()), sum(c - 1 for c in seen.values()),
        sum(1 for s in productions.values() if len(s) > 1), late))
    for (v, sha_ok, verdict), n in sorted(groups.items()):
        print("  model_version=%-4s %-22s %-16s %d" % (v, sha_ok, verdict, n))
    if productions:
        names = sorted(productions)
        print("  items %s .. %s" % (names[0], names[-1]))

if __name__ == "__main__":
    main()
