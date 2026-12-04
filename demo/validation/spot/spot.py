#!/usr/bin/env python3
"""Fault spot checks: join the side observer's rows (watch.jsonl) with the
applied-faults log of one run. Usage: spot.py <watch.jsonl> <run-dir> [<baseline-run-dir>]"""
import json, sys, datetime, statistics, collections
rows = [json.loads(l) for l in open(sys.argv[1])]
ap = json.load(open(sys.argv[2] + "/applied.json"))
def ts(s):
    s = s.rstrip("Z"); frac = "0"
    if "." in s: s, frac = s.split(".")
    return datetime.datetime.strptime(s, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc).timestamp() + float("0." + frac)
t0 = ts(ap["started_at"]); dur = ap["duration_s"]
for r in rows: r["rt"] = r["t"] - t0
run = [r for r in rows if 0 <= r["rt"] <= dur]
by = collections.defaultdict(list)
for r in run: by[r["node"]].append(r)
flag = lambda r, f: f in (r.get("exec") or [])
print(f"run {ap['run_id']}: {len(run)} observer rows in {dur:.0f}s ({len(run)/3/dur:.2f} per node per second)\n")

print("PARTITION (link_down): site pod -> far pod ping, site-local peer ping, DNS, sampled inside the outage (0.5 s margin; the probe itself runs up to ~1 s after the row time)")
tot = collections.Counter()
for e in ap["events"]:
    if e["kind"] != "link_down": continue
    a, b = e["t_s"], e["t_s"] + e["duration_s"]
    ins = [r for r in by[e["node"]] if a + 0.5 <= r["rt"] <= b - 1.5 and r.get("exec")]
    oth = [r for n in by if n != e["node"] for r in by[n] if a + 0.5 <= r["rt"] <= b - 1.5 and r.get("exec")]
    c = collections.Counter(); 
    for r in ins:
        for f in ("FAR_OK", "FAR_FAIL", "PEER_OK", "PEER_FAIL", "DNS_OK", "DNS_FAIL"): c[f] += flag(r, f)
    o = collections.Counter()
    for r in oth:
        for f in ("FAR_OK", "FAR_FAIL"): o[f] += flag(r, f)
    tot.update(c); tot.update({"other_" + k: v for k, v in o.items()})
    print(f"  {e['node']:18s} {a:7.1f}s for {e['duration_s']:5.1f}s: samples {len(ins)}  far ok/fail {c['FAR_OK']}/{c['FAR_FAIL']}  peer ok/fail {c['PEER_OK']}/{c['PEER_FAIL']}  dns ok/fail {c['DNS_OK']}/{c['DNS_FAIL']}  | other nodes far ok/fail {o['FAR_OK']}/{o['FAR_FAIL']}")
print(f"  total inside outages: {dict(tot)}")
# outside any outage or power event on that node
def inside(node, t, kinds, pad=3):
    return any(e.get("node") == node and e["kind"] in kinds and e["t_s"] - pad <= t <= e["t_s"] + e["duration_s"] + pad for e in ap["events"])
out = collections.Counter()
for r in run:
    if r.get("exec") and not inside(r["node"], r["rt"], ("link_down",)):
        for f in ("FAR_OK", "FAR_FAIL", "PEER_OK", "PEER_FAIL", "DNS_OK", "DNS_FAIL"): out[f] += flag(r, f)
print(f"  outside outages (3 s margin): {dict(out)}\n")

print("LINK QUALITY: ping RTT site pod -> far pod while the link is up; download rate from the workload's progress file")
rtt = [float(x.split()[1]) for r in run for x in (r.get("exec") or []) if x.startswith("RTT")]
pre = [float(x.split()[1]) for r in rows if r["rt"] < -5 or r["rt"] > dur + 5 for x in (r.get("exec") or []) if x.startswith("RTT")]
q = lambda v, p: sorted(v)[min(len(v) - 1, int(p * len(v)))]
if rtt: print(f"  RTT during the run: n={len(rtt)} min {min(rtt):.3f} median {statistics.median(rtt):.3f} p95 {q(rtt,.95):.3f} max {max(rtt):.3f} ms")
for n in sorted(by):
    seg = []
    def flush():
        if len(seg) >= 3:
            b0, b1 = seg[0]["progress"]["bytes"], seg[-1]["progress"]["bytes"]
            u0, u1 = ts(seg[0]["progress"]["updated_at"]), ts(seg[-1]["progress"]["updated_at"])
            if u1 > u0 and b1 > b0:
                print(f"  {n:18s} download {seg[0]['progress']['version']} from {u0-t0:6.1f}s: {b0} -> {b1} bytes in {u1-u0:5.1f}s = {(b1-b0)*8/(u1-u0)/1000:7.1f} kbit/s")
    for r in by[n]:
        p = r.get("progress") or {}
        if p.get("state") == "downloading" and (not seg or (p["bytes"] > seg[-1]["progress"]["bytes"] and p["version"] == seg[-1]["progress"]["version"])):
            seg.append(r)
        elif p.get("state") == "downloading" and p["bytes"] == seg[-1]["progress"]["bytes"]:
            continue
        else:
            flush(); seg = [r] if p.get("state") == "downloading" else []
    flush()
print()

print("POWER CUT / REBOOT: docker inspect .State.Running of the node container, pod restart count")
for e in ap["events"]:
    if e["kind"] not in ("power_cut", "reboot"): continue
    a, b = e["t_s"], e["t_s"] + e["duration_s"]
    nr = by[e["node"]]
    ins = [r for r in nr if a + 0.3 <= r["rt"] <= b - 0.3]
    before = [r for r in nr if r["rt"] < a and r.get("restarts") is not None]
    after = [r for r in nr if r["rt"] > b]
    back = next((r for r in after if r.get("running") == "true"), None)
    ready = next((r for r in after if r.get("ready") and r.get("exec_rc") == 0 and (r.get("restarts") or 0) > (before[-1]["restarts"] if before else 0)), None)
    oth = [r for n in by if n != e["node"] for r in by[n] if a <= r["rt"] <= b]
    print(f"  {e['kind']:9s} {e['node']} at {a:.1f}s for {e['duration_s']:.1f}s: samples inside {len(ins)}, container not running in {sum(r['running']=='false' for r in ins)}; other nodes running in {sum(r['running']=='true' for r in oth)}/{len(oth)}; "
          f"container running again at {back['rt']:.1f}s; pod restarts {before[-1]['restarts'] if before else '?'} -> {ready['restarts'] if ready else '?'}, pod answering exec again at {ready['rt'] if ready else float('nan'):.1f}s ({(ready['rt']-b) if ready else float('nan'):.1f}s after power on)")
print()

print("CPU CAP (power_low): pod spec limits.cpu and the container's cgroup cpu.max, sampled inside the interval")
okc = collections.Counter()
for e in ap["events"]:
    if e["kind"] != "power_low": continue
    a, b = e["t_s"], e["t_s"] + e["duration_s"]
    ins = [r for r in by[e["node"]] if a + 1 <= r["rt"] <= b - 1 and r.get("running") == "true"]
    spec = collections.Counter(r.get("spec_cpu") for r in ins)
    cg = collections.Counter((r.get("exec") or ["no exec"])[0] if r.get("exec") else "no exec" for r in ins)
    print(f"  {e['node']:18s} {a:6.1f}s for {e['duration_s']:.1f}s at {e['params']['budget_pct']}%: spec {dict(spec)}  cgroup cpu.max {dict(cg)}")
normal = [r for r in run if r.get("exec") and not inside(r["node"], r["rt"], ("power_low",), pad=2)]
print(f"  outside power_low (2 s margin): spec {dict(collections.Counter(r.get('spec_cpu') for r in normal))}  cgroup cpu.max {dict(collections.Counter(r['exec'][0] for r in normal))}\n")

print("MODEL FILE FLIP: sha256 (first 16 hex) of the files on the node, last sample before and first after each flip")
for e in ap["events"]:
    if e["kind"] != "model_file_flip": continue
    nr = [r for r in by[e["node"]] if r.get("sums")]
    b4 = [r for r in nr if r["rt"] < e["t_s"]]; af = [r for r in nr if r["rt"] > e["t_s"]]
    if not b4 or not af: print(f"  {e['node']} at {e['t_s']:.1f}s: no sample on one side"); continue
    x, y = b4[-1], af[0]
    ch = [f for f in x["sums"] if f in y["sums"] and x["sums"][f] != y["sums"][f]]
    dl = (x.get("progress") or {}).get("state") == "downloading" or (y.get("progress") or {}).get("state") == "downloading"
    print(f"  {e['node']:18s} {e['t_s']:6.1f}s byte {e['params'].get('byte_offset')} bit {e['params'].get('bit')} of {e['params'].get('file_size')}: before ({x['rt']:.1f}s) {x['sums']} after ({y['rt']:.1f}s) {y['sums']} -> changed: {ch or 'none'}{'  (a download was writing the file at the time)' if dl else ''}")
