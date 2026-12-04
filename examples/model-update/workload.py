#!/usr/bin/env python3
"""model-update example workload (class C), naive and resilient variants.

One process per simulated node. It loops:
  1. ask the far-side model server for the newest published version;
  2. if it is newer than the loaded one, download it over the link and switch;
  3. in between, run "inference" on this node's shard of a fixed item list at
     a steady pace and post one record per item to the collector.

VARIANT=naive      downloads straight over the live model file, no checksum,
                   no resume, position and unsent records in memory, loads
                   whatever is on disk at start.
VARIANT=resilient  resumable download to a second slot with stall timeouts,
                   sha256 check, smoke test, atomic switch, fallback to the
                   known-good slot, checkpointed position, records spooled on
                   disk and re-sent after outages.

Environment variables are listed in README.md. Standard library only.
"""

import hashlib
import json
import os
import signal
import sys
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import hemodel


# ---------------------------------------------------------------- settings

def _env(name, default):
    v = os.environ.get(name)
    return default if v is None or v == "" else v


class Config:
    def __init__(self):
        self.variant = _env("VARIANT", "naive").lower()
        if self.variant not in ("naive", "resilient"):
            sys.exit("VARIANT must be naive or resilient, got %r" % self.variant)
        self.run = _env("RUN_ID", "local")
        self.node = _env("NODE_NAME", "node-0")
        self.nodes = _env("NODES", self.node).split(",")
        self.collector = _env("COLLECTOR_URL", "http://127.0.0.1:8080").rstrip("/")
        self.model_url = _env("MODEL_URL", "http://127.0.0.1:8000").rstrip("/")
        self.state_dir = _env("STATE_DIR", "/var/lib/harshedge/model-update")
        self.items_total = int(_env("ITEMS_TOTAL", "1800"))
        self.interval_s = float(_env("ITEM_INTERVAL_S", "1"))
        self.deadline_ms = float(_env("DEADLINE_MS", "500"))
        self.rounds = int(_env("INFER_ROUNDS", "2000"))
        self.poll_s = float(_env("POLL_INTERVAL_S", "5"))
        self.stall_s = float(_env("STALL_TIMEOUT_S", "10"))      # resilient: no bytes for this long = stalled
        self.naive_timeout_s = float(_env("NAIVE_TIMEOUT_S", "30"))
        self.http_timeout_s = float(_env("HTTP_TIMEOUT_S", "3"))  # manifest fetch and record POST
        self.progress_port = int(_env("PROGRESS_PORT", "8081"))   # 0 = no HTTP progress endpoint
        self.items = hemodel.shard_items(self.nodes, self.node, self.items_total)


# ---------------------------------------------------------------- helpers

def now_ts():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def log(msg, **kw):
    print(json.dumps(dict({"t": now_ts(), "msg": msg}, **kw)), flush=True)


def fsync_dir(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def atomic_write(path, data, durable=True):
    """Write data to path so a reader (or a restart) sees the old file or the
    new one, never a mix. durable adds fsync of the file and its directory."""
    tmp = "%s.tmp.%d.%d" % (path, os.getpid(), threading.get_ident())
    with open(tmp, "wb") as f:
        f.write(data)
        if durable:
            f.flush()
            os.fsync(f.fileno())
    os.replace(tmp, path)
    if durable:
        fsync_dir(os.path.dirname(path) or ".")


def get_manifest(cfg, timeout):
    req = urllib.request.Request(cfg.model_url + "/manifest.json", headers={"X-Harshedge-Node": cfg.node})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        m = json.load(r)
    m["version"] = hemodel.norm_version(m["version"])
    return m


def post_records(cfg, recs, timeout):
    """POST records, one per line. Raises on anything but a 2xx answer."""
    body = "\n".join(json.dumps(r, separators=(",", ":")) for r in recs).encode()
    req = urllib.request.Request(cfg.collector + "/v1/results", data=body, method="POST",
                                 headers={"Content-Type": "application/x-ndjson"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        r.read()


def make_record(cfg, item, output_hash, phase, model=None, latency_ms=None, deadline_ms=None,
                error="", degraded=False):
    """One record in the collector's format. ts is set once, here; a re-send
    carries the same item, node and ts, so the scorecard sees a repeated
    delivery and not repeated work."""
    r = {"run": cfg.run, "item": item, "output_hash": output_hash, "node": cfg.node, "ts": now_ts(), "phase": phase}
    if model:
        r["model_version"] = model["version"]
        r["model_sha256"] = model["sha256"]
    if latency_ms is not None:
        r["latency_ms"] = round(max(0.0, latency_ms), 1)
    if deadline_ms:
        r["deadline_ms"] = deadline_ms
    if error:
        r["error"] = error[:300]
    if degraded:
        r["degraded"] = True
    return r


def loaded_hash(model):
    """output_hash for an update record: the checksum of the model that is
    loaded right now, or "none" when nothing is loaded yet."""
    return model["sha256"] if model else "none"


class Progress:
    """Download progress an external runner can poll: the file
    STATE_DIR/progress.json and GET /progress on PROGRESS_PORT. This is
    instrumentation for the test runner, not workload state: neither variant
    reads it back."""

    def __init__(self, cfg):
        self.cfg = cfg
        self.path = os.path.join(cfg.state_dir, "progress.json")
        self.lock = threading.Lock()
        self.last_write = 0.0
        self.d = {"node": cfg.node, "variant": cfg.variant, "state": "starting", "version": "",
                  "bytes": 0, "size": 0, "fraction": 0.0, "attempt": 0,
                  "loaded_version": "", "loaded_sha256": "", "pos": 0, "items": len(cfg.items)}

    def update(self, force=False, **kw):
        with self.lock:
            self.d.update(kw)
            size = self.d.get("size") or 0
            self.d["fraction"] = round(self.d["bytes"] / size, 6) if size else 0.0
            self.d["updated_at"] = now_ts()
            now = time.monotonic()
            if not force and now - self.last_write < 0.25:
                return
            self.last_write = now
            data = json.dumps(self.d).encode()
        try:
            atomic_write(self.path, data, durable=False)
        except OSError:
            pass

    def snapshot(self):
        with self.lock:
            return dict(self.d)

    def serve(self):
        if not self.cfg.progress_port:
            return
        prog = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                body = b"ok\n" if self.path == "/healthz" else (json.dumps(prog.snapshot()) + "\n").encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        try:
            srv = ThreadingHTTPServer(("0.0.0.0", self.cfg.progress_port), H)
        except OSError as e:
            log("progress endpoint not started", error=str(e))
            return
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()


# ---------------------------------------------------------------- naive

class Naive:
    """Everything a first version of an updater does. One thread: while it
    downloads or waits on the network it does not run inference."""

    def __init__(self, cfg, progress):
        self.cfg = cfg
        self.progress = progress
        self.path = os.path.join(cfg.state_dir, "model.bin")  # the live file, also the download target
        self.model = None
        self.pos = 0       # position in the item list: memory only
        self.pending = []  # unsent records: memory only

    def load(self):
        # Loads whatever is there. The version is whatever the header says and
        # nothing is checked, so a half-downloaded file is "version N".
        with open(self.path, "rb") as f:
            data = f.read()
        if len(data) < hemodel.HEADER_LEN:
            raise hemodel.ModelError("model file has no header (%d bytes)" % len(data))
        # The checksum is computed only because the record contract asks for
        # it; the naive variant never compares it with anything.
        self.model = {"data": data, "version": hemodel.header_version(data),
                      "sha256": hashlib.sha256(data).hexdigest()}
        self.progress.update(force=True, loaded_version=self.model["version"], loaded_sha256=self.model["sha256"])
        log("loaded model", version=self.model["version"], bytes=len(data), sha256=self.model["sha256"])

    def emit(self, rec):
        self.pending.append(rec)

    def flush(self):
        if not self.pending:
            return
        try:
            post_records(self.cfg, self.pending, self.cfg.http_timeout_s)
            self.pending = []
        except Exception as e:  # keep them in memory and try again later
            log("send failed", error=str(e), pending=len(self.pending))

    def check_update(self):
        cfg = self.cfg
        try:
            man = get_manifest(cfg, cfg.http_timeout_s)
        except Exception:
            return
        if self.model is not None and hemodel.version_num(man["version"]) <= hemodel.version_num(self.model["version"]):
            return
        v, size = man["version"], man["size"]
        log("downloading over the live file", version=v, size=size)
        t0 = time.monotonic()
        got = 0
        self.progress.update(force=True, state="downloading", version=v, bytes=0, size=size,
                             attempt=self.progress.snapshot()["attempt"] + 1)
        try:
            req = urllib.request.Request("%s/models/%s" % (cfg.model_url, man["file"]),
                                         headers={"X-Harshedge-Node": cfg.node})
            with urllib.request.urlopen(req, timeout=cfg.naive_timeout_s) as r, open(self.path, "wb") as f:
                while True:
                    chunk = r.read(64 * 1024)
                    if not chunk:
                        break  # end of body or connection closed: taken as "done" either way
                    f.write(chunk)
                    got += len(chunk)
                    self.progress.update(bytes=got)
        except Exception as e:
            # The live file is now a partial copy. The old model is still in
            # memory, so inference goes on until the next restart.
            self.progress.update(force=True, state="failed", bytes=got)
            log("download failed, will start again from zero", version=v, bytes=got, error=str(e))
            self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "download", self.model,
                                  latency_ms=(time.monotonic() - t0) * 1000, error="download failed: %s" % e))
            return
        self.progress.update(force=True, state="switching", bytes=got)
        self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "download", self.model,
                              latency_ms=(time.monotonic() - t0) * 1000))
        t1 = time.monotonic()
        self.load()
        self.emit(make_record(cfg, "update:" + self.model["version"], self.model["sha256"], "load", self.model,
                              latency_ms=(time.monotonic() - t1) * 1000))
        self.progress.update(force=True, state="idle")

    def run(self):
        cfg = self.cfg
        if os.path.exists(self.path):
            self.load()
            self.emit(make_record(cfg, "update:" + self.model["version"], self.model["sha256"], "load", self.model))
        self.progress.update(force=True, state="idle")
        t0, k, last_poll = None, 0, -1e9
        while True:
            if time.monotonic() - last_poll >= cfg.poll_s:
                self.check_update()
                last_poll = time.monotonic()
            if self.model is None or self.pos >= len(cfg.items):
                self.flush()
                time.sleep(0.2)
                continue
            if t0 is None:
                t0 = time.monotonic()
            due = t0 + k * cfg.interval_s
            wait = due - time.monotonic()
            if wait > 0:
                time.sleep(wait)
            item = cfg.items[self.pos]
            out = hemodel.infer(self.model["data"], item, cfg.rounds)  # an unusable model crashes the process
            self.emit(make_record(cfg, item, out, "infer", self.model,
                                  latency_ms=(time.monotonic() - due) * 1000, deadline_ms=cfg.deadline_ms))
            self.pos += 1
            k += 1
            self.progress.update(pos=self.pos)
            self.flush()


# ---------------------------------------------------------------- resilient

class Resilient:
    """Survives SIGKILL at any instant. Files under STATE_DIR:

      state.json        position in the item list, which slot is active, what
                        each slot holds, versions given up on. Replaced
                        atomically; this rename is the commit point of a switch.
      slot-a.bin        the two model slots; the inactive one keeps the
      slot-b.bin        previous version as the known-good copy.
      slot-X.bin.part   download in progress (resumed after a restart)
      slot-X.bin.part.json  which version the .part belongs to
      spool/            one file per unsent record
    """

    VERIFY_TRIES = 3

    def __init__(self, cfg, progress):
        self.cfg = cfg
        self.progress = progress
        self.dir = cfg.state_dir
        self.spool = os.path.join(self.dir, "spool")
        self.state_path = os.path.join(self.dir, "state.json")
        self.lock = threading.RLock()
        self.stop = threading.Event()
        self.model = None
        self.degraded = False  # true while knowingly running on an older or fallback model
        self.verify_fails = {}
        self.state = {"pos": 0, "active": "", "slots": {}, "bad": []}

    # -- state and spool

    def slot_path(self, slot):
        return os.path.join(self.dir, "slot-%s.bin" % slot)

    def save_state(self):
        with self.lock:
            atomic_write(self.state_path, json.dumps(self.state).encode())

    def emit(self, rec):
        """Put a record in the spool. It is on disk before this returns."""
        name = "%020d-%s.json" % (time.time_ns(), rec["item"].replace(":", "_"))
        atomic_write(os.path.join(self.spool, name), json.dumps(rec, separators=(",", ":")).encode())

    def set_aside(self, name, why):
        """Move a spool file the collector will never take out of the way, so
        it cannot block the records behind it. It is kept for inspection."""
        os.makedirs(os.path.join(self.dir, "spool-rejected"), exist_ok=True)
        os.replace(os.path.join(self.spool, name), os.path.join(self.dir, "spool-rejected", name))
        log(why, file=name)

    def send_once(self):
        """Send the oldest spooled records (up to 100). Returns "sent" when
        the collector took at least one or a bad file was set aside, "empty"
        when the spool holds nothing, and "retry" when nothing got through.
        A file is deleted only after the collector accepted its record, so a
        crash between the two re-sends the record unchanged (at least once
        delivery). A record the collector rejects (HTTP 400) or a spool file
        that cannot be read is set aside, never left to block the rest."""
        cfg = self.cfg
        with self.lock:  # never list between a spool write and its checkpoint
            listed = sorted(n for n in os.listdir(self.spool) if n.endswith(".json"))[:100]
        if not listed:
            return "empty"
        names, recs, moved = [], [], False
        for n in listed:
            try:
                with open(os.path.join(self.spool, n)) as f:
                    rec = json.load(f)
            except (OSError, ValueError):
                self.set_aside(n, "unreadable spool file set aside")
                moved = True
                continue
            names.append(n)
            recs.append(rec)
        if not names:
            return "sent"
        try:
            post_records(cfg, recs, cfg.http_timeout_s)
        except urllib.error.HTTPError as e:
            if e.code != 400:
                return "sent" if moved else "retry"
            # One bad record rejects the whole batch: send them singly and
            # set aside each one the collector refuses.
            for n, r in zip(names, recs):
                try:
                    post_records(cfg, [r], cfg.http_timeout_s)
                    os.remove(os.path.join(self.spool, n))
                except urllib.error.HTTPError as e1:
                    if e1.code != 400:
                        break
                    self.set_aside(n, "record rejected by collector")
                except Exception:
                    break
                moved = True
            return "sent" if moved else "retry"
        except Exception:
            return "sent" if moved else "retry"
        for n in names:
            os.remove(os.path.join(self.spool, n))
        return "sent"

    def sender(self):
        """Send spooled records oldest first until told to stop."""
        backoff = 1.0
        while not self.stop.is_set():
            try:
                outcome = self.send_once()
            except Exception as e:  # the sender must outlive anything
                log("sender error", error=repr(e))
                outcome = "retry"
            if outcome == "empty":
                self.stop.wait(0.3)
            elif outcome == "retry":
                self.stop.wait(backoff)
                backoff = min(backoff * 2, 10)
            else:
                backoff = 1.0

    # -- loading

    def read_slot(self, slot):
        """Return the model in slot if its bytes match the checksum recorded
        when it was installed, else None."""
        meta = self.state["slots"].get(slot)
        if not meta:
            return None
        try:
            with open(self.slot_path(slot), "rb") as f:
                data = f.read()
        except OSError:
            return None
        if hashlib.sha256(data).hexdigest() != meta["sha256"]:
            return None
        return {"data": data, "version": meta["version"], "sha256": meta["sha256"], "slot": slot}

    def startup(self):
        os.makedirs(self.spool, exist_ok=True)
        for d in (self.dir, self.spool):  # leftovers of writes cut short
            for n in os.listdir(d):
                if ".tmp." in n:
                    os.remove(os.path.join(d, n))
        try:
            with open(self.state_path) as f:
                self.state.update(json.load(f))
        except FileNotFoundError:
            pass
        active = self.state["active"]
        other = "b" if active == "a" else "a"
        if active:
            m = self.read_slot(active)
            if m is None:
                # The active model does not match its checksum. Fall back to
                # the previous version if that one is intact.
                bad_version = self.state["slots"].get(active, {}).get("version", "?")
                m = self.read_slot(other)
                self.state["slots"].pop(active, None)
                self.state["active"] = other if m else ""
                self.save_state()
                self.degraded = m is not None
                log("active model failed its checksum", version=bad_version, fallback=m["version"] if m else None)
                self.emit(make_record(self.cfg, "update:" + bad_version, loaded_hash(m), "load", m,
                                      error="model file failed its checksum at load; " +
                                      ("rolled back to %s" % m["version"] if m else "no intact copy, downloading again"),
                                      degraded=self.degraded))
            self.model = m
        if self.model:
            log("loaded model", version=self.model["version"], slot=self.model["slot"], sha256=self.model["sha256"])
            self.emit(make_record(self.cfg, "update:" + self.model["version"], self.model["sha256"], "load",
                                  self.model, degraded=self.degraded))
            self.progress.update(loaded_version=self.model["version"], loaded_sha256=self.model["sha256"])
        # If the last run was cut after spooling an item's record but before
        # the checkpoint, the record is still in the spool: do not redo it.
        items, pos = self.cfg.items, self.state["pos"]
        if pos < len(items) and any(n.endswith("-%s.json" % items[pos]) for n in os.listdir(self.spool)):
            self.state["pos"] = pos + 1
            self.save_state()
        self.progress.update(force=True, state="idle", pos=self.state["pos"])

    # -- updating

    def updater(self):
        cfg = self.cfg
        while not self.stop.is_set():
            try:
                man = get_manifest(cfg, cfg.http_timeout_s)
            except Exception:
                self.stop.wait(cfg.poll_s)
                continue
            v = man["version"]
            cur = self.model
            if v in self.state["bad"]:
                self.degraded = True  # the newest version is one we gave up on
            elif cur is None or hemodel.version_num(v) > hemodel.version_num(cur["version"]):
                try:
                    self.attempt(man)
                except Exception as e:  # never let the updater die
                    log("update attempt failed", version=v, error=repr(e))
            self.stop.wait(cfg.poll_s)

    def give_up(self, version):
        with self.lock:
            if version not in self.state["bad"]:
                self.state["bad"].append(version)
            self.save_state()
        self.degraded = self.model is not None

    def attempt(self, man):
        cfg = self.cfg
        v, size, sha = man["version"], man["size"], man["sha256"]
        target = "b" if self.state["active"] == "a" else "a"
        final = self.slot_path(target)
        part, meta_path = final + ".part", final + ".part.json"

        # A .part from an earlier process is resumed only for the same file.
        meta = None
        try:
            with open(meta_path) as f:
                meta = json.load(f)
        except (OSError, ValueError):
            pass
        if not meta or (meta.get("version"), meta.get("sha256"), meta.get("size")) != (v, sha, size):
            if os.path.exists(part):
                os.remove(part)
            meta = {"version": v, "sha256": sha, "size": size, "started_at": time.time()}
            atomic_write(meta_path, json.dumps(meta).encode())
        self.progress.update(force=True, state="downloading", version=v, size=size,
                             bytes=os.path.getsize(part) if os.path.exists(part) else 0,
                             attempt=self.progress.snapshot()["attempt"] + 1)

        if not self.download(man, part):
            return  # stopped, or the manifest moved on
        elapsed_ms = (time.time() - meta["started_at"]) * 1000

        # Verify before anything else looks at the file.
        self.progress.update(force=True, state="verifying")
        got = hemodel.sha256_file(part)
        if got != sha:
            os.remove(part)
            os.remove(meta_path)
            n = self.verify_fails[v] = self.verify_fails.get(v, 0) + 1
            log("downloaded file failed its checksum", version=v, tries=n)
            if n >= self.VERIFY_TRIES:
                self.give_up(v)
            self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "download", self.model,
                                  latency_ms=elapsed_ms, error="downloaded file failed its checksum (try %d)" % n,
                                  degraded=self.degraded))
            self.progress.update(force=True, state="failed")
            return
        self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "download", self.model,
                              latency_ms=elapsed_ms, degraded=self.degraded))

        # Smoke test the new model before it becomes the active one.
        t1 = time.monotonic()
        with open(part, "rb") as f:
            data = f.read()
        try:
            hemodel.smoke_test(data, man)
        except hemodel.ModelError as e:
            os.remove(part)
            os.remove(meta_path)
            self.give_up(v)
            log("new model failed the smoke test, staying on known-good", version=v, error=str(e))
            self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "load", self.model,
                                  latency_ms=(time.monotonic() - t1) * 1000,
                                  error="smoke test failed: %s; rolled back to %s" % (
                                      e, self.model["version"] if self.model else "nothing"),
                                  degraded=self.degraded))
            self.progress.update(force=True, state="failed")
            return

        # Switch. The .part was fsynced by download(); rename it into the
        # inactive slot, then commit by replacing state.json. A cut before the
        # commit leaves the old slot active and untouched.
        self.progress.update(force=True, state="switching")
        os.replace(part, final)
        fsync_dir(self.dir)
        new = {"data": data, "version": v, "sha256": sha, "slot": target}
        with self.lock:
            self.state["slots"][target] = {"version": v, "sha256": sha, "size": size}
            self.state["active"] = target
            self.save_state()
            self.model = new
            self.degraded = False
        try:
            os.remove(meta_path)
        except OSError:
            pass
        log("switched model", version=v, slot=target, sha256=sha)
        self.emit(make_record(cfg, "update:" + v, sha, "load", new, latency_ms=(time.monotonic() - t1) * 1000))
        self.progress.update(force=True, state="idle", loaded_version=v, loaded_sha256=sha)

    def download(self, man, part):
        """Fetch man's file into part, resuming from the bytes already there.
        Returns True when part holds size bytes and is fsynced; False when the
        process is stopping or a different version was published meanwhile."""
        cfg = self.cfg
        v, size = man["version"], man["size"]
        url = "%s/models/%s" % (cfg.model_url, man["file"])
        backoff, stalled, t_start = 1.0, False, time.monotonic()
        while not self.stop.is_set():
            have = os.path.getsize(part) if os.path.exists(part) else 0
            if have > size:
                os.remove(part)
                have = 0
            if have == size:
                with open(part, "rb") as f:
                    os.fsync(f.fileno())
                return True
            err = None
            try:
                headers = {"X-Harshedge-Node": cfg.node}
                if have:
                    headers["Range"] = "bytes=%d-" % have
                # The timeout applies to each socket read, so a link that goes
                # quiet for STALL_TIMEOUT_S ends the request instead of hanging.
                with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=cfg.stall_s) as r:
                    mode = "ab"
                    if have and (r.status != 206 or not (r.headers.get("Content-Range") or "").startswith("bytes %d-" % have)):
                        mode, have = "wb", 0  # server ignored the range: start over
                    with open(part, mode) as f:
                        while not self.stop.is_set():
                            chunk = r.read(64 * 1024)
                            if not chunk:
                                break
                            f.write(chunk)
                            have += len(chunk)
                            self.progress.update(bytes=have, state="downloading")
                            if stalled:
                                stalled, backoff = False, 1.0
                                log("download resumed", version=v, bytes=have)
                if have < size and not self.stop.is_set():
                    err = "connection closed at %d of %d bytes" % (have, size)
            except urllib.error.HTTPError as e:
                err = "HTTP %d" % e.code
            except Exception as e:
                err = str(e) or type(e).__name__
            if err is None:
                continue
            if not stalled:
                # One record per interruption, not one per retry.
                stalled = True
                log("download interrupted, will resume", version=v, bytes=have, error=err)
                self.emit(make_record(cfg, "update:" + v, loaded_hash(self.model), "download", self.model,
                                      latency_ms=(time.monotonic() - t_start) * 1000,
                                      error="download interrupted at %d of %d bytes: %s; will resume" % (have, size, err),
                                      degraded=self.degraded))
                self.progress.update(force=True, state="stalled", bytes=have)
            self.stop.wait(backoff)
            backoff = min(backoff * 2, 15)
            try:  # a newer version may have been published during the outage
                if get_manifest(cfg, cfg.http_timeout_s)["sha256"] != man["sha256"]:
                    return False
            except Exception:
                pass
        return False

    # -- inference

    def run(self):
        cfg = self.cfg
        self.startup()
        threading.Thread(target=self.sender, daemon=True).start()
        threading.Thread(target=self.updater, daemon=True).start()
        items = cfg.items
        t0, k = None, 0
        while not self.stop.is_set():
            model = self.model
            pos = self.state["pos"]
            if model is None or pos >= len(items):
                self.stop.wait(0.2)
                continue
            if t0 is None:
                t0 = time.monotonic()
            due = t0 + k * cfg.interval_s
            wait = due - time.monotonic()
            if wait > 0 and self.stop.wait(wait):
                break
            model = self.model  # may have been switched while waiting
            item = items[pos]
            try:
                out, err = hemodel.infer(model["data"], item, cfg.rounds), ""
            except hemodel.ModelError as e:
                out, err = "error", str(e)
            rec = make_record(cfg, item, out, "infer", model, latency_ms=(time.monotonic() - due) * 1000,
                              deadline_ms=cfg.deadline_ms, error=err, degraded=self.degraded)
            with self.lock:  # record first, then the checkpoint, as one step for the sender
                self.emit(rec)
                self.state["pos"] = pos + 1
                self.save_state()
            k += 1
            self.progress.update(pos=pos + 1)


# ---------------------------------------------------------------- main

def main():
    cfg = Config()
    os.makedirs(cfg.state_dir, exist_ok=True)
    progress = Progress(cfg)
    progress.serve()
    log("starting", variant=cfg.variant, node=cfg.node, run=cfg.run, items=len(cfg.items),
        state_dir=cfg.state_dir, model_url=cfg.model_url, collector=cfg.collector)
    if cfg.variant == "naive":
        signal.signal(signal.SIGTERM, lambda *a: os._exit(0))
        Naive(cfg, progress).run()
    else:
        w = Resilient(cfg, progress)
        signal.signal(signal.SIGTERM, lambda *a: w.stop.set())
        signal.signal(signal.SIGINT, lambda *a: w.stop.set())
        w.run()


if __name__ == "__main__":
    main()
