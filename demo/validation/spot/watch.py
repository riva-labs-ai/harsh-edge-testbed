#!/usr/bin/env python3
"""Side observer for a harshedge run: every ~2 s, per site node, records
whether the node container runs, the pod's CPU limit (spec and cgroup),
checksums of the model files on the node, download progress, and whether the
site pod can reach the far side, a site-local peer and DNS. Read-only."""
import json, subprocess, sys, time, os, threading
out, stop = sys.argv[1], sys.argv[2]
CTX, SITE, FAR = "kind-harshedge", "harshedge-site", "harshedge-far"
NODES = ["harshedge-worker", "harshedge-worker2", "harshedge-worker3"]
def sh(cmd, timeout=6):
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
        return p.returncode, p.stdout.strip(), p.stderr.strip()[:200]
    except subprocess.TimeoutExpired:
        return -9, "", "timeout"
def kj(ns):
    rc, o, e = sh(["kubectl", "--context", CTX, "-n", ns, "get", "pods", "-o", "json"])
    try: return json.loads(o)["items"] if rc == 0 else []
    except Exception: return []
f = open(out, "a")
lock = threading.Lock()
while not os.path.exists(stop):
    t0 = time.time()
    site, far = kj(SITE), kj(FAR)
    farip = next((p["status"].get("podIP") for p in far if p["metadata"]["labels"].get("app") == "collector"), None)
    bynode = {p["spec"].get("nodeName"): p for p in site}
    def one(node):
        row = {"t": time.time(), "node": node}
        rc, o, e = sh(["docker", "inspect", "-f", "{{.State.Running}}", node])
        row["running"] = o
        p = bynode.get(node)
        if p:
            c = p["spec"]["containers"][0]
            row["pod"] = p["metadata"]["name"]; row["pod_ip"] = p["status"].get("podIP")
            row["spec_cpu"] = c["resources"].get("limits", {}).get("cpu")
            cs = (p["status"].get("containerStatuses") or [{}])[0]
            row["status_cpu"] = (cs.get("resources") or {}).get("limits", {}).get("cpu")
            row["restarts"] = cs.get("restartCount"); row["ready"] = cs.get("ready")
        if o == "true":
            rc, o2, e = sh(["docker", "exec", node, "sh", "-c", "cd /var/lib/harshedge/model-update 2>/dev/null && { sha256sum *.bin 2>/dev/null; echo ---; cat progress.json 2>/dev/null; }"])
            a, _, b = o2.partition("---")
            row["sums"] = {l.split()[1]: l.split()[0][:16] for l in a.strip().splitlines() if len(l.split()) == 2}
            try: row["progress"] = json.loads(b)
            except Exception: row["progress_raw"] = b.strip()[:200]
            peer = next((q["status"].get("podIP") for n, q in bynode.items() if n != node and q["status"].get("podIP") and q["status"].get("phase") == "Running"), None)
            if p and p["status"].get("phase") == "Running":
                script = ("cat /sys/fs/cgroup/cpu.max; "
                          f"ping -c1 -W1 {farip} >/dev/null 2>&1 && echo FAR_OK || echo FAR_FAIL; "
                          f"ping -c1 -W1 {peer} >/dev/null 2>&1 && echo PEER_OK || echo PEER_FAIL; "
                          f"getent hosts collector.{FAR}.svc.cluster.local >/dev/null 2>&1 && echo DNS_OK || echo DNS_FAIL; "
                          f"ping -c1 -W1 {farip} 2>/dev/null | sed -n 's/.*time=\\([0-9.]*\\).*/RTT \\1/p'")
                rc, o3, e3 = sh(["kubectl", "--context", CTX, "-n", SITE, "exec", p["metadata"]["name"], "-c", "workload", "--", "sh", "-c", script], timeout=8)
                row["exec_rc"] = rc; row["exec"] = o3.splitlines(); row["exec_err"] = e3
                row["far_ip"], row["peer_ip"] = farip, peer
        with lock:
            f.write(json.dumps(row) + "\n"); f.flush()
    ths = [threading.Thread(target=one, args=(n,)) for n in NODES]
    [t.start() for t in ths]; [t.join() for t in ths]
    time.sleep(max(0.2, 2.0 - (time.time() - t0)))
