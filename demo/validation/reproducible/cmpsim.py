import json,hashlib,sys
S=sys.argv[1]; pre=sys.argv[2]
def strip(o):
    if isinstance(o,dict):
        return {k:strip(v) for k,v in o.items() if k not in("id","run_id","run","started","start","generated")}
    if isinstance(o,list): return [strip(x) for x in o]
    return o
for p in ["orbit-leo","drone-fleet","remote-site"]:
    hs={}; 
    for i in range(1,11):
        d=json.load(open(f"{S}/{pre}-{p}-{i}/report.json"))
        hs.setdefault(hashlib.sha256(json.dumps(strip(d),sort_keys=True).encode()).hexdigest()[:12],[]).append(i)
    rec={hashlib.sha256(open(f"{S}/{pre}-{p}-{i}/{v}.records.jsonl","rb").read()).hexdigest()[:12] for i in range(1,11) for v in("naive",)}
    print(p,"distinct scorecards+gaps (ids/times stripped):",len(hs),hs, "distinct naive record files:",len(rec))
    sc=d["scorecards"]; g=d["gaps"]
    for i,c in enumerate(sc if isinstance(sc,list) else sc.values()):
        print("   ",c.get("workload"),{k:c.get(k) for k in("completed","expected","silent_errors","caught_errors","missing","work_redone","duplicates","faults")})
    for r in (g if isinstance(g,list) else g.values()):
        print("    gaps",r.get("workload"),[(f["id"],f.get("severity"),f.get("affected")) for f in (r.get("findings") or [])])
