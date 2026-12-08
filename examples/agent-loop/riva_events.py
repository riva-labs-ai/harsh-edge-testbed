#!/usr/bin/env python3
"""Show what Riva has stored for an agent: the spans it received over OTLP.

Run it inside the riva container of an agent pod (standard library only):

  kubectl -n <site-ns> exec -i <pod> -c riva -- python - [last] < riva_events.py

It asks Riva's own API (GET /api/events) and prints how many spans there
are, how many per tool, and the last few.
"""
import collections
import json
import sys
import time
import urllib.request

last = int(sys.argv[1]) if len(sys.argv) > 1 else 6
url = "http://127.0.0.1:8585/api/events?type_prefix=otlp:trace&hours=24&limit=100000"
events = json.load(urllib.request.urlopen(url, timeout=10))["events"]
events.sort(key=lambda e: e["id"])
print("Riva holds %d spans from agent %r" % (len(events), events[0]["agent_name"] if events else "-"))
tools = collections.Counter(e["tool_name"] for e in events)
print("by tool: " + ", ".join("%s %d" % kv for kv in sorted(tools.items())))
src = collections.Counter(e["metadata"].get("agent.plan_source", "?") for e in events)
print("plan came from: " + ", ".join("%s %d" % kv for kv in sorted(src.items())))
print()
print("%-6s %-9s %-15s %-18s %-9s %s" % ("ID", "TIME", "TOOL", "ITEM", "PLAN", "ACTION"))
for e in events[-last:]:
    m = e["metadata"]
    print("%-6d %-9s %-15s %-18s %-9s %s" % (
        e["id"], time.strftime("%H:%M:%S", time.gmtime(e["timestamp"])), e["tool_name"],
        m.get("harshedge.item", ""), m.get("agent.plan_source", ""), m.get("harshedge.action", "")[:58]))
