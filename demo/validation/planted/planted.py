#!/usr/bin/env python3
"""Planted-fault proof on the simulator. For each run directory: recount the
planted failures of each variant from the raw records and the applied-fault
list (no harshedge code), and set them against the gap report.
Usage: planted.py <label> <run-dir>"""
import json, sys, collections, datetime
label, d = sys.argv[1], sys.argv[2]
rep = json.load(open(f"{d}/report.json"))
base = json.load(open(f"{d}/baseline.json"))
if isinstance(base, dict) and "items" in base: base = base["items"]
p = lambda s: datetime.datetime.strptime(s[:19], "%Y-%m-%dT%H:%M:%S")
t0 = p(json.load(open(f"{d}/run.json"))["start"]) if "start" in json.load(open(f"{d}/run.json")) else None
bad = 0
for v in ("naive", "resilient"):
    recs = [json.loads(l) for l in open(f"{d}/{v}.records.jsonl")]
    ap = json.load(open(f"{d}/{v}.applied.json")); ev = ap if isinstance(ap, list) else ap["events"]
    start = t0 or min(p(r["ts"]) for r in recs)
    sha = collections.Counter(r.get("model_sha256") for r in recs).most_common(1)[0][0]
    prods = collections.defaultdict(set); wrong = set(); wrong_badsha = set(); caught = set()
    last = {}
    for r in recs:
        t = (p(r["ts"]) - start).total_seconds(); last[r["node"]] = max(last.get(r["node"], -1), t)
        if r.get("error"): caught.add(r["item"]); continue
        prods[r["item"]].add((r["node"], r["ts"]))
        if base.get(r["item"]) != r["output_hash"]:
            wrong.add(r["item"])
            if r.get("model_sha256") != sha: wrong_badsha.add(r["item"])
    redone = sum(len(s) - 1 for s in prods.values())
    kinds = collections.Counter(e["kind"] for e in ev)
    cuts = kinds["power_cut"] + kinds["reboot"]
    flips = [e for e in ev if e["kind"] == "model_file_flip"]
    seen = sum(1 for e in flips if last.get(e["node"], -1) > e["t_s"])
    g = next(x for x in rep["gaps"] if x["workload"] == v)
    found = {f["id"]: f["affected"] for f in g.get("findings") or []}
    unt = {u["id"]: u["reason"] for u in g.get("untested") or []}
    exp = {}
    if cuts and redone: exp["no_checkpoint"] = redone
    if wrong_badsha: exp["model_not_verified"] = len(wrong_badsha)
    missed = sorted(set(exp) - set(found)); extra = sorted(set(found) - set(exp))
    ok = not missed and not extra
    # a flip nobody could see must be listed as not tested
    blind = bool(flips) and seen == 0 or (kinds["bit_flip"] and not flips)
    if blind and "model_not_verified" not in unt and "model_not_verified" not in found: ok = False
    bad += not ok
    print(f"{label:24s} {v:9s} power cuts+reboots {cuts:2d}  redone {redone:4d} | model flips {len(flips)} (followed by a record: {seen})  wrong outputs from a changed model {len(wrong_badsha):3d}  other wrong {len(wrong - wrong_badsha)}  caught {len(caught)} | counted by hand {exp} | gap report {found} | not tested {sorted(unt)} | {'AGREE' if ok else 'DISAGREE missed=%s extra=%s' % (missed, extra)}")
sys.exit(bad)
