#!/usr/bin/env python3
"""Far-side model file server for the model-update example.

  GET  /manifest.json          newest published version (version, file, size, sha256)
  GET  /models/<file>          the model file; honours "Range: bytes=N-" and "bytes=N-M"
  POST /publish?version=2&size=20971520&seed=7[&broken=1]
                               create model-v2.bin from the seed and make it newest
  GET  /progress               per node: bytes this server has handed to the kernel
  GET  /healthz

Environment:
  LISTEN      address to listen on            (default 0.0.0.0:8000)
  MODEL_DIR   directory served and published  (default /models)
  RATE_KBPS   cap on each download in kbit/s, for tests without a shaped link
              (default 0 = no cap; on the cluster the link shaping does this)

A workload names itself with the request header X-Harshedge-Node; without it
the client address is used as the key in /progress.

Standard library only.
"""

import json
import os
import re
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

import hemodel

MODEL_DIR = os.environ.get("MODEL_DIR", "/models")
RATE_KBPS = float(os.environ.get("RATE_KBPS", "0") or 0)
CHUNK = 16 * 1024

_lock = threading.Lock()
_progress = {}  # node -> dict
_publish_lock = threading.Lock()


def _now():
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime()) + ".%03dZ" % int(time.time() * 1000 % 1000)


def parse_range(value, size):
    """(start, end_inclusive) for a single bytes range, None for no/unsupported
    range, or 'bad' when the range cannot be satisfied."""
    if not value:
        return None
    m = re.match(r"^bytes=(\d*)-(\d*)$", value.strip())
    if not m or (m.group(1) == "" and m.group(2) == ""):
        return None
    if m.group(1) == "":  # suffix: last N bytes
        n = int(m.group(2))
        if n == 0:
            return "bad"
        return max(0, size - n), size - 1
    start = int(m.group(1))
    end = int(m.group(2)) if m.group(2) else size - 1
    if start >= size or end < start:
        return "bad"
    return start, min(end, size - 1)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "harshedge-modelserver/0.1"

    def log_message(self, fmt, *args):
        sys.stderr.write("%s %s %s\n" % (_now(), self.client_address[0], fmt % args))

    def _send(self, code, body, ctype="application/json"):
        if isinstance(body, (dict, list)):
            body = (json.dumps(body, indent=1) + "\n").encode()
        elif isinstance(body, str):
            body = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        path = urlparse(self.path).path
        if path == "/healthz":
            return self._send(200, "ok\n", "text/plain")
        if path == "/progress":
            with _lock:
                snap = {k: dict(v) for k, v in _progress.items()}
            return self._send(200, {"nodes": snap})
        if path == "/manifest.json":
            try:
                with open(os.path.join(MODEL_DIR, "manifest.json"), "rb") as f:
                    return self._send(200, f.read())
            except FileNotFoundError:
                return self._send(404, {"error": "nothing published yet"})
        m = re.match(r"^/models/(model-v\d+\.bin)$", path)
        if m:
            return self._serve_model(m.group(1))
        self._send(404, {"error": "not found"})

    def _serve_model(self, name):
        fpath = os.path.join(MODEL_DIR, name)
        try:
            f = open(fpath, "rb")
        except FileNotFoundError:
            return self._send(404, {"error": "no such model"})
        with f:
            size = os.fstat(f.fileno()).st_size
            rng = parse_range(self.headers.get("Range"), size)
            if rng == "bad":
                self.send_response(416)
                self.send_header("Content-Range", "bytes */%d" % size)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            start, end = (0, size - 1) if rng is None else rng
            self.send_response(200 if rng is None else 206)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Accept-Ranges", "bytes")
            self.send_header("Content-Length", str(end - start + 1))
            if rng is not None:
                self.send_header("Content-Range", "bytes %d-%d/%d" % (start, end, size))
            self.end_headers()
            if self.command == "HEAD":
                return
            node = self.headers.get("X-Harshedge-Node") or self.client_address[0]
            version = name[len("model-"):-len(".bin")]
            with _lock:
                p = _progress.get(node)
                if not p or p.get("version") != version:
                    p = {"version": version, "size": size, "requests": 0, "restarts_from_zero": 0}
                    _progress[node] = p
                p["requests"] += 1
                if start == 0 and p["requests"] > 1:
                    p["restarts_from_zero"] += 1
                p.update(offset=start, fraction=round(start / size, 6), complete=False,
                         client=self.client_address[0], updated_at=_now())
            f.seek(start)
            left, pos = end - start + 1, start
            t0, sent = time.monotonic(), 0
            while left > 0:
                buf = f.read(min(CHUNK, left))
                if not buf:
                    break
                try:
                    self.wfile.write(buf)
                except OSError:
                    break  # client went away; the next request shows up as a new range
                left -= len(buf)
                pos += len(buf)
                sent += len(buf)
                with _lock:
                    p.update(offset=pos, fraction=round(pos / size, 6),
                             complete=(pos >= size), updated_at=_now())
                if RATE_KBPS > 0:
                    ahead = sent * 8 / (RATE_KBPS * 1000) - (time.monotonic() - t0)
                    if ahead > 0:
                        time.sleep(ahead)
            if left > 0:
                self.close_connection = True

    def do_POST(self):
        u = urlparse(self.path)
        n = int(self.headers.get("Content-Length") or 0)
        if n:
            self.rfile.read(n)
        if u.path != "/publish":
            return self._send(404, {"error": "not found"})
        q = parse_qs(u.query)
        try:
            version = q["version"][0]
            size = int(q["size"][0])
            seed = int(q.get("seed", ["1"])[0])
            broken = q.get("broken", ["0"])[0] in ("1", "true", "yes")
            with _publish_lock:
                manifest = hemodel.publish(MODEL_DIR, version, size, seed, broken)
        except FileExistsError as e:
            return self._send(409, {"error": str(e)})
        except (KeyError, ValueError) as e:
            return self._send(400, {"error": "need version=<n>&size=<bytes>[&seed=<n>][&broken=1]: %s" % e})
        sys.stderr.write("%s published %s size=%d sha256=%s\n" % (_now(), manifest["version"], size, manifest["sha256"]))
        self._send(201, manifest)


def main():
    listen = os.environ.get("LISTEN", "0.0.0.0:8000")
    host, _, port = listen.rpartition(":")
    os.makedirs(MODEL_DIR, exist_ok=True)
    srv = ThreadingHTTPServer((host or "0.0.0.0", int(port)), Handler)
    srv.daemon_threads = True
    sys.stderr.write("modelserver listening on %s, serving %s, rate cap %s kbit/s\n" % (listen, MODEL_DIR, RATE_KBPS or "none"))
    srv.serve_forever()


if __name__ == "__main__":
    main()
