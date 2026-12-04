#!/usr/bin/env python3
"""Independent recount of headline scorecard numbers from the raw files of a
run directory (records.jsonl, baseline.jsonl, applied.json). Does not import
or call harshedge. Usage: handcheck.py <run-dir>"""
import json, sys, datetime, collections
d = sys.argv[1]
def load(p): return [json.loads(l) for l in open(p) if l.strip()]
def ts(s):
    s = s.rstrip("Z"); frac = "0"
    if "." in s: s, frac = s.split(".")
    return datetime.datetime.strptime(s, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc).timestamp() + float("0." + frac)
recs, base = load(f"{d}/records.jsonl"), load(f"{d}/baseline.jsonl")
applied = json.load(open(f"{d}/applied.json"))
t0 = ts(applied["started_at"]); run_end = applied["duration_s"]
isupd = lambda r: r["item"].startswith("update:")
# expected hash per (item, model version): first non-error baseline record wins
exp, items = {}, set()
for r in base:
    if r.get("error") or isupd(r): continue
    items.add(r["item"]); exp.setdefault((r["item"], r.get("model_version")), r["output_hash"])
def verdict(r):
    if r.get("error"): return "error"
    e = exp.get((r["item"], r.get("model_version")))
    return "right" if e is not None and e == r["output_hash"] else "wrong"
work = [r for r in recs if not isupd(r)]
delivered = {r["item"] for r in work if not r.get("error")}
wrong_items = {r["item"] for r in work if verdict(r) == "wrong"}
caught = {r["item"] for r in work if r.get("error")}
prods = collections.defaultdict(set)
for r in work:
    if not r.get("error"): prods[r["item"]].add((r.get("node"), r["ts"]))
redone = sum(len(v) - 1 for v in prods.values())
dups = len([1 for r in work if not r.get("error")]) - sum(len(v) for v in prods.values())
late = set()
for r in work:
    if r.get("latency_ms", 0) > 0 and r.get("deadline_ms", 0) > 0 and r["latency_ms"] > r["deadline_ms"]: late.add(r["item"])
print(f"baseline items            {len(items)}")
print(f"delivered items           {len(delivered & items)}  ({100*len(delivered & items)/len(items):.1f}%)")
print(f"missing items             {len(items - delivered - caught)}")
print(f"silent error items        {len(wrong_items)}")
print(f"caught error items        {len(caught)}")
print(f"work redone items         {redone}")
print(f"duplicate records         {dups}")
print(f"items past their deadline {len(late)}")
# update outcomes: per node and published version
pubs = [(e["node"], int(e["params"]["version"]), e["t_s"]) for e in applied["events"] if e["kind"] == "model_published"]
nodes = sorted({r["node"] for r in recs if r.get("node")})
versions = sorted({v for _, v, _ in pubs} | {int(r["item"].split(":v")[1]) for r in recs if isupd(r)})
out = collections.Counter(); broken = []
for n in nodes:
    mine = sorted([r for r in recs if r.get("node") == n], key=lambda r: ts(r["ts"]))
    upd = [r for r in mine if isupd(r)]
    for v in versions:
        att = [r for r in upd if r["item"] == f"update:v{v}"]
        if not att: out["no attempt"] += 1; continue
        a = ts(att[-1]["ts"])
        nxt = [ts(r["ts"]) for r in upd if r["item"] != f"update:v{v}" and ts(r["ts"]) > a]
        end = min(nxt) if nxt else t0 + run_end
        valid = [r for r in mine if not isupd(r) and a <= ts(r["ts"]) <= end and verdict(r) == "right"]
        later_valid = [r for r in mine if not isupd(r) and ts(r["ts"]) >= a and verdict(r) == "right"]
        if valid: out["valid results follow"] += 1
        else:
            out["no valid result in window"] += 1
            broken.append((n, f"v{v}", round(a - t0, 1), "attempt error: " + str(att[-1].get("error")), f"valid results later in run: {len(later_valid)}"))
print(f"update attempts           {dict(out)}")
for b in broken: print("   no valid result after:", b)
kinds = collections.Counter(e["kind"] for e in applied["events"])
print(f"applied faults            {dict(kinds)}; skipped {len(applied.get('skipped') or [])}")
