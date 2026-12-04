#!/usr/bin/env python3
"""Far-side stub of a model endpoint for the agent-loop example.

  GET /plan?task=task-0007   -> {"task": ..., "actions": [{"tool": ..., "args": {...}}, ...]}
  GET /healthz

It stands in for a remote LLM that turns a task into tool calls. The plan is
a fixed function of SEED and the task id, so a fault-free run and a faulted
run can be compared action by action. It is not a language model and makes no
claim about one; the example is about what an agent does when this endpoint
cannot be reached. Standard library only.
"""

import hashlib
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

SEED = os.environ.get("SEED", "0")
STEPS = int(os.environ.get("STEPS", "3"))
TOOLS = ["set_valve", "set_pump_speed", "open_ticket", "ack_alarm", "log_reading"]


def plan(task):
    actions = []
    for step in range(STEPS):
        h = hashlib.sha256(("%s|%s|%d" % (SEED, task, step)).encode()).digest()
        actions.append({"tool": TOOLS[h[0] % len(TOOLS)], "args": {"target": "unit-%02d" % (h[1] % 20), "value": h[2] % 100}})
    return actions


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        u = urlparse(self.path)
        if u.path == "/healthz":
            return self._send(200, {"ok": True})
        if u.path == "/plan":
            task = parse_qs(u.query).get("task", [""])[0]
            if not task:
                return self._send(400, {"error": "task is required"})
            return self._send(200, {"task": task, "actions": plan(task)})
        self._send(404, {"error": "not found"})

    def _send(self, code, obj):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


if __name__ == "__main__":
    host, port = os.environ.get("LISTEN", "0.0.0.0:8000").rsplit(":", 1)
    ThreadingHTTPServer((host, int(port)), Handler).serve_forever()
