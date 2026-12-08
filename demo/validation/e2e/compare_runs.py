#!/usr/bin/env python3
"""Compare runs of the same timeline: applied-vs-planned drift per fault and
the scorecard numbers. Usage: compare_runs.py <variant> <run-dir> <run-dir> [...]"""
import json, sys
variant, dirs = sys.argv[1], sys.argv[2:]
ap = [json.load(open(f"{d}/applied.json")) for d in dirs]
cards = [json.load(open(f"{d}/run.json")) for d in dirs]
def card(rf):
    cs = rf.get("scorecards") or rf.get("cards")
    return cs[0]
cs = [card(c) for c in cards]
print(f"## {variant}: applied against planned, per fault ({', '.join(a['run_id'] for a in ap)})")
print("| event | node | planned t | " + " | ".join(f"start drift {a['run_id'].split('-')[1]}" for a in ap) + " | planned for | " + " | ".join(f"length drift {a['run_id'].split('-')[1]}" for a in ap) + " |")
print("|---|---|---|" + "---|" * (2 * len(ap) + 1))
key = lambda e: (e["kind"], e.get("node", ""), round(e["params"]["planned_t_s"], 3))
maps = [{key(e): e for e in a["events"]} for a in ap]
seen = set()
stats = [[] for _ in ap]; dstats = [[] for _ in ap]
for e in sorted(ap[0]["events"], key=lambda e: e["params"]["planned_t_s"]):
    k = key(e)
    if e["kind"] == "model_published" and (e["kind"], k[2]) in seen: continue
    seen.add((e["kind"], k[2]))
    row = [e["kind"] + (" (at-risk)" if e["params"].get("at_risk") and e["kind"] != "model_published" else ""), e.get("node", "") if e["kind"] != "model_published" else "all", f"{k[2]:.3f}"]
    sd, dd = [], []
    for i, m in enumerate(maps):
        x = m.get(k)
        if x is None: sd.append("missing"); dd.append("missing"); continue
        s = x["t_s"] - x["params"]["planned_t_s"]; l = x["duration_s"] - x["params"]["planned_duration_s"]
        sd.append(f"{s:+.3f}"); dd.append(f"{l:+.3f}" if x["params"]["planned_duration_s"] else "-")
        if not (x["params"].get("at_risk") and x["kind"] != "model_published"): stats[i].append(abs(s))
        if x["params"]["planned_duration_s"]: dstats[i].append(abs(l))
    print("| " + " | ".join(row + sd + [f"{e['params']['planned_duration_s']:.3f}"] + dd) + " |")
for i, a in enumerate(ap):
    print(f"\n{a['run_id']}: {len(a['events'])} events applied, {len(a.get('skipped') or [])} skipped, {len(a.get('problems') or [])} problems; start drift (at-risk fault left out) mean {sum(stats[i])/len(stats[i]):.3f}s max {max(stats[i]):.3f}s; length drift mean {sum(dstats[i])/len(dstats[i]):.3f}s max {max(dstats[i]):.3f}s")
print(f"\n## {variant}: scorecard numbers")
def flat(o, pre=""):
    out = {}
    for k, v in o.items():
        if k in ("cause_links", "run_id", "outcomes", "phases", "versions"): continue
        if isinstance(v, dict): out.update(flat(v, pre + k + "."))
        elif isinstance(v, (int, float)) and not isinstance(v, bool): out[pre + k] = v
    return out
fl = [flat(c) for c in cs]
print("| number | " + " | ".join(a["run_id"] for a in ap) + " | spread | spread as % of largest | spread as % of baseline items |")
print("|---|" + "---|" * (len(ap) + 3))
n = cs[0].get("baseline_items") or 1
for k in fl[0]:
    vals = [f.get(k) for f in fl]
    if any(v is None for v in vals): continue
    sp = max(vals) - min(vals); big = max(abs(v) for v in vals)
    pct = f"{100*sp/big:.1f}%" if big else "0%"
    is_count = all(float(v).is_integer() for v in vals) and not k.endswith("_pct") and not k.endswith("_s") and "latency" not in k
    print(f"| {k} | " + " | ".join(f"{v:g}" for v in vals) + f" | {sp:g} | {pct} | {(f'{100*sp/n:.2f}%' if is_count else '')} |")
