#!/usr/bin/env python3
"""Tests for the model-update example. Run: python3 -m unittest -v test_example
(from this directory). No cluster, no collector binary: a tiny in-process
collector stands in. Standard library only."""

import hashlib
import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import hemodel
import modelserver
import workload

HERE = os.path.dirname(os.path.abspath(__file__))


class FakeCollector:
    """Accepts POST /v1/results like the real collector and keeps the records."""

    def __init__(self):
        self.records = []
        self.up = True
        self.reject = set()  # items that make the collector refuse the whole batch, as a bad record does
        outer = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                if not outer.up:
                    self.send_response(503)
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                batch = [json.loads(l) for l in body.splitlines() if l.strip()]
                if any(r["item"] in outer.reject for r in batch):
                    self.send_response(400)
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                outer.records += batch
                self.send_response(202)
                self.send_header("Content-Length", "0")
                self.end_headers()

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.srv.daemon_threads = True
        self.url = "http://127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()


def start_modelserver(directory, rate_kbps=0):
    modelserver.MODEL_DIR = directory
    modelserver.RATE_KBPS = rate_kbps
    srv = ThreadingHTTPServer(("127.0.0.1", 0), modelserver.Handler)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, "http://127.0.0.1:%d" % srv.server_address[1]


def wait_for(cond, timeout=30, step=0.1):
    end = time.time() + timeout
    while time.time() < end:
        v = cond()
        if v:
            return v
        time.sleep(step)
    raise AssertionError("timed out waiting")


class ModelTest(unittest.TestCase):
    def test_model_bytes_depend_only_on_version_size_seed(self):
        with tempfile.TemporaryDirectory() as d:
            a = hemodel.write_model(os.path.join(d, "a"), "2", 200000, 7)
            b = hemodel.write_model(os.path.join(d, "b"), "v2", 200000, 7)
            c = hemodel.write_model(os.path.join(d, "c"), "v2", 200000, 8)
            self.assertEqual(a, b)
            self.assertNotEqual(a, c)
            self.assertEqual(os.path.getsize(os.path.join(d, "a")), 200000)
            self.assertEqual(hemodel.sha256_file(os.path.join(d, "a")), a)

    def test_truncated_or_stale_model_changes_output_without_error(self):
        with tempfile.TemporaryDirectory() as d:
            hemodel.write_model(os.path.join(d, "v1"), 1, 200000, 7)
            hemodel.write_model(os.path.join(d, "v2"), 2, 200000, 7)
            v1 = open(os.path.join(d, "v1"), "rb").read()
            v2 = open(os.path.join(d, "v2"), "rb").read()
            good = hemodel.infer(v2, "item-00003", 5)
            self.assertEqual(good, hemodel.infer(v2, "item-00003", 5))
            self.assertNotEqual(good, hemodel.infer(v2[:120000], "item-00003", 5))  # truncated
            self.assertNotEqual(good, hemodel.infer(v1, "item-00003", 5))           # stale
            flipped = bytearray(v2)
            for i in range(hemodel.HEADER_LEN, len(flipped), 1000):
                flipped[i] ^= 1
            self.assertNotEqual(good, hemodel.infer(bytes(flipped), "item-00003", 5))  # corrupted
            with self.assertRaises(hemodel.ModelError):
                hemodel.infer(v2[:100], "item-00003")

    def test_broken_release_fails_smoke_test_and_inference(self):
        with tempfile.TemporaryDirectory() as d:
            ok = hemodel.publish(d, 1, 200000, 7)
            hemodel.smoke_test(open(os.path.join(d, ok["file"]), "rb").read(), ok)
            bad = hemodel.publish(d, 2, 200000, 7, broken=True)
            data = open(os.path.join(d, bad["file"]), "rb").read()
            self.assertEqual(hashlib.sha256(data).hexdigest(), bad["sha256"])  # checksum is fine
            with self.assertRaises(hemodel.ModelError):
                hemodel.smoke_test(data, bad)
            with self.assertRaises(hemodel.ModelError):
                hemodel.infer(data, "item-00000")
            with self.assertRaises(FileExistsError):
                hemodel.publish(d, 2, 200000, 7)
            self.assertEqual([h["version"] for h in json.load(open(os.path.join(d, "manifest.json")))["history"]], ["v1", "v2"])

    def test_shards_are_disjoint_and_cover_the_list(self):
        nodes = ["w3", "w1", "w2"]
        shards = [hemodel.shard_items(nodes, n, 10) for n in nodes]
        self.assertEqual(sorted(sum(shards, [])), ["item-%05d" % i for i in range(10)])
        self.assertEqual(hemodel.shard_items(nodes, "w1", 10), ["item-00000", "item-00003", "item-00006", "item-00009"])
        with self.assertRaises(ValueError):
            hemodel.shard_items(nodes, "w9", 10)


class ServerTest(unittest.TestCase):
    def test_range_requests_publish_and_progress(self):
        with tempfile.TemporaryDirectory() as d:
            srv, url = start_modelserver(d)
            try:
                with self.assertRaises(urllib.error.HTTPError) as e:
                    urllib.request.urlopen(url + "/manifest.json")
                self.assertEqual(e.exception.code, 404)
                r = urllib.request.urlopen(urllib.request.Request(url + "/publish?version=1&size=300000&seed=5", method="POST", data=b""))
                self.assertEqual(r.status, 201)
                man = json.load(urllib.request.urlopen(url + "/manifest.json"))
                self.assertEqual((man["version"], man["size"]), ("v1", 300000))
                whole = urllib.request.urlopen(url + "/models/model-v1.bin").read()
                self.assertEqual(hashlib.sha256(whole).hexdigest(), man["sha256"])
                req = urllib.request.Request(url + "/models/model-v1.bin", headers={"Range": "bytes=100000-", "X-Harshedge-Node": "n1"})
                r = urllib.request.urlopen(req)
                self.assertEqual(r.status, 206)
                self.assertEqual(r.headers["Content-Range"], "bytes 100000-299999/300000")
                self.assertEqual(r.read(), whole[100000:])
                req = urllib.request.Request(url + "/models/model-v1.bin", headers={"Range": "bytes=10-19"})
                self.assertEqual(urllib.request.urlopen(req).read(), whole[10:20])
                with self.assertRaises(urllib.error.HTTPError) as e:
                    urllib.request.urlopen(urllib.request.Request(url + "/models/model-v1.bin", headers={"Range": "bytes=300000-"}))
                self.assertEqual(e.exception.code, 416)
                p = json.load(urllib.request.urlopen(url + "/progress"))["nodes"]["n1"]
                self.assertEqual((p["version"], p["offset"], p["fraction"], p["complete"]), ("v1", 300000, 1.0, True))
                with self.assertRaises(urllib.error.HTTPError) as e:
                    urllib.request.urlopen(urllib.request.Request(url + "/publish?version=1&size=300000", method="POST", data=b""))
                self.assertEqual(e.exception.code, 409)
            finally:
                srv.shutdown()


class WorkloadKillTest(unittest.TestCase):
    """Start the real workload process, SIGKILL it at about half of a rate
    capped download, start it again and look at what reached the collector."""

    def run_variant(self, variant):
        d = tempfile.mkdtemp()
        models, state = os.path.join(d, "models"), os.path.join(d, "state")
        srv, murl = start_modelserver(models, rate_kbps=4000)
        col = FakeCollector()
        env = dict(os.environ, VARIANT=variant, RUN_ID="t", NODE_NAME="n1", NODES="n1", ITEMS_TOTAL="1000",
                   ITEM_INTERVAL_S="0.1", INFER_ROUNDS="10", COLLECTOR_URL=col.url, MODEL_URL=murl,
                   STATE_DIR=state, PROGRESS_PORT="0", POLL_INTERVAL_S="0.5", STALL_TIMEOUT_S="3")

        def start():
            return subprocess.Popen([sys.executable, os.path.join(HERE, "workload.py")], env=env,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

        def progress():
            try:
                with open(os.path.join(state, "progress.json")) as f:
                    return json.load(f)
            except (OSError, ValueError):
                return {}

        v1 = hemodel.publish(models, 1, 200000, 1)
        p = start()
        try:
            wait_for(lambda: len([r for r in col.records if r["item"].startswith("item-")]) >= 5)
            v2 = hemodel.publish(models, 2, 2000000, 2)  # 4 s at 4000 kbit/s
            wait_for(lambda: progress().get("version") == "v2" and progress().get("fraction", 0) >= 0.5)
            p.send_signal(signal.SIGKILL)
            p.wait()
            before = len(col.records)
            p = start()
            wait_for(lambda: len([r for r in col.records[before:] if r["item"].startswith("item-")]) >= 60, timeout=40)
        finally:
            p.kill()
            p.wait()
            srv.shutdown()
        return v1, v2, models, col.records

    def check(self, recs, models, rounds=10):
        data = {}
        for v in ("v1", "v2"):
            with open(os.path.join(models, "model-%s.bin" % v), "rb") as f:
                data[v] = f.read()
        wrong = [r for r in recs if r["item"].startswith("item-") and
                 r["output_hash"] != hemodel.infer(data[r["model_version"]], r["item"], rounds)]
        # Work redone = the same item produced at two different times. The
        # same (item, ts) arriving twice is a repeated delivery, which the
        # resilient variant is allowed (at least once).
        made = set((r["item"], r["ts"]) for r in recs if r["item"].startswith("item-"))
        return wrong, len(made) - len(set(i for i, _ in made))

    def test_naive_loads_the_torn_file_and_answers_wrongly(self):
        v1, v2, models, recs = self.run_variant("naive")
        wrong, redone = self.check(recs, models)
        self.assertTrue(wrong, "naive should give silent wrong answers after the kill")
        self.assertTrue(all(r["model_version"] == "v2" and r["model_sha256"] != v2["sha256"] and "error" not in r for r in wrong))
        self.assertGreater(redone, 0, "naive starts its item list again")
        loads = [r for r in recs if r["item"] == "update:v2" and r.get("phase") == "load"]
        self.assertTrue(loads and loads[-1]["output_hash"] != v2["sha256"])

    def test_resilient_resumes_verifies_and_keeps_its_place(self):
        v1, v2, models, recs = self.run_variant("resilient")
        wrong, redone = self.check(recs, models)
        self.assertEqual(wrong, [])
        self.assertEqual(redone, 0)
        loads = [r for r in recs if r["item"] == "update:v2" and r.get("phase") == "load"]
        self.assertEqual([(r["output_hash"], r.get("error")) for r in loads], [(v2["sha256"], None)])
        self.assertTrue(any(r.get("model_version") == "v2" for r in recs if r["item"].startswith("item-")))
        # resumed, not restarted: the server saw a second request that did not start at byte 0
        p = modelserver._progress["n1"]
        self.assertEqual((p["requests"], p["restarts_from_zero"], p["complete"]), (2, 0, True))


class WorkloadPathsTest(unittest.TestCase):
    """The other update paths: a release that cannot run, a model file damaged
    on disk, and a collector that is unreachable for a while."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.models, self.state = os.path.join(self.d, "models"), os.path.join(self.d, "state")
        self.srv, murl = start_modelserver(self.models)
        self.col = FakeCollector()
        self.env = dict(os.environ, RUN_ID="t", NODE_NAME="n1", NODES="n1", ITEMS_TOTAL="1000",
                        ITEM_INTERVAL_S="0.1", INFER_ROUNDS="10", COLLECTOR_URL=self.col.url, MODEL_URL=murl,
                        STATE_DIR=self.state, PROGRESS_PORT="0", POLL_INTERVAL_S="0.3", HTTP_TIMEOUT_S="2")
        self.procs = []

    def tearDown(self):
        for p in self.procs:
            p.kill()
            p.wait()
        self.srv.shutdown()

    def start(self, variant):
        p = subprocess.Popen([sys.executable, os.path.join(HERE, "workload.py")], env=dict(self.env, VARIANT=variant),
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.procs.append(p)
        return p

    def items(self, since=0):
        return [r for r in self.col.records[since:] if r["item"].startswith("item-")]

    def test_broken_release_resilient_stays_on_known_good(self):
        v1 = hemodel.publish(self.models, 1, 200000, 1)
        self.start("resilient")
        wait_for(lambda: len(self.items()) >= 3)
        hemodel.publish(self.models, 2, 200000, 2, broken=True)
        rec = wait_for(lambda: [r for r in self.col.records if r["item"] == "update:v2" and r.get("phase") == "load"])[0]
        self.assertIn("smoke test failed", rec["error"])
        self.assertEqual((rec["output_hash"], rec["model_version"]), (v1["sha256"], "v1"))
        n = len(self.col.records)
        wait_for(lambda: len(self.items(n)) >= 10)
        later = self.items(n)
        self.assertTrue(all(r["model_version"] == "v1" and r.get("degraded") and "error" not in r for r in later[2:]))
        # it does not download the bad version over and over
        self.assertEqual(modelserver._progress["n1"]["requests"], 1)

    def test_broken_release_naive_crashes(self):
        hemodel.publish(self.models, 1, 200000, 1)
        p = self.start("naive")
        wait_for(lambda: len(self.items()) >= 3)
        hemodel.publish(self.models, 2, 200000, 2, broken=True)
        wait_for(lambda: p.poll() is not None)
        self.assertNotEqual(p.returncode, 0)
        # and it does not come back: the broken file is the live file now
        p2 = self.start("naive")
        wait_for(lambda: p2.poll() is not None)
        self.assertNotEqual(p2.returncode, 0)

    def test_resilient_falls_back_when_active_slot_is_damaged(self):
        v1 = hemodel.publish(self.models, 1, 200000, 1)
        p = self.start("resilient")
        wait_for(lambda: len(self.items()) >= 3)
        v2 = hemodel.publish(self.models, 2, 200000, 2)
        wait_for(lambda: any(r.get("model_version") == "v2" for r in self.items()))
        p.kill()
        p.wait()
        self.srv.shutdown()  # far side unreachable: only local copies can help
        with open(os.path.join(self.state, "state.json")) as f:
            active = json.load(f)["active"]
        with open(os.path.join(self.state, "slot-%s.bin" % active), "r+b") as f:
            f.seek(100000)
            b = f.read(1)
            f.seek(100000)
            f.write(bytes([b[0] ^ 1]))  # one flipped bit
        n = len(self.col.records)
        self.start("resilient")
        wait_for(lambda: len(self.items(n)) >= 5)
        errs = [r for r in self.col.records[n:] if r.get("error")]
        self.assertEqual(len(errs), 1)
        self.assertEqual((errs[0]["item"], errs[0]["phase"], errs[0]["output_hash"]), ("update:v2", "load", v1["sha256"]))
        # Records made after the restart (earlier ones may still arrive from the spool).
        after = [r for r in self.items(n) if r["ts"] > errs[0]["ts"]]
        self.assertGreaterEqual(len(after), 3)
        self.assertTrue(all(r["model_version"] == "v1" and r["model_sha256"] == v1["sha256"] and r.get("degraded")
                            for r in after))

    def test_resilient_spools_through_a_collector_outage(self):
        hemodel.publish(self.models, 1, 200000, 1)
        p = self.start("resilient")
        wait_for(lambda: len(self.items()) >= 3)
        self.col.up = False
        time.sleep(2)
        n = len(self.col.records)
        spooled = len(os.listdir(os.path.join(self.state, "spool")))
        self.assertGreater(spooled, 5)
        p.kill()  # and a SIGKILL while the spool is full
        p.wait()
        self.col.up = True
        self.start("resilient")
        wait_for(lambda: len(self.items(n)) >= spooled + 5)
        made = set((r["item"], r["ts"]) for r in self.items())
        names = sorted(set(i for i, _ in made))
        self.assertEqual(len(made), len(names), "no item produced twice")
        self.assertEqual(names, ["item-%05d" % i for i in range(len(names))], "no item skipped")


class SpoolSenderTest(unittest.TestCase):
    """The resilient variant's spool sender, on its own."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.col = FakeCollector()
        self.addCleanup(self.col.srv.shutdown)
        env = {"VARIANT": "resilient", "STATE_DIR": self.tmp.name, "COLLECTOR_URL": self.col.url, "ITEMS_TOTAL": "10", "HTTP_TIMEOUT_S": "2"}
        old = {k: os.environ.get(k) for k in env}
        os.environ.update(env)
        try:
            self.w = workload.Resilient(workload.Config(), None)
        finally:
            for k, v in old.items():
                if v is None:
                    del os.environ[k]
                else:
                    os.environ[k] = v
        os.makedirs(self.w.spool)

    def spooled(self):
        return sorted(os.listdir(self.w.spool))

    def drain(self):
        for _ in range(20):
            if self.w.send_once() == "empty":
                return
        self.fail("the spool did not drain: %s" % self.spooled())

    def test_rejected_record_does_not_block_the_ones_behind_it(self):
        self.col.reject = {"bad"}
        for item in ["bad", "good-0", "good-1", "bad", "good-2"]:
            self.w.emit({"item": item, "output_hash": "h"})
        self.drain()
        self.assertEqual([r["item"] for r in self.col.records], ["good-0", "good-1", "good-2"])
        self.assertEqual(self.spooled(), [])
        self.assertEqual(len(os.listdir(os.path.join(self.tmp.name, "spool-rejected"))), 2)

    def test_unreadable_spool_file_is_set_aside(self):
        self.w.emit({"item": "good-0", "output_hash": "h"})
        with open(os.path.join(self.w.spool, "00000000000000000001-torn.json"), "w") as f:
            f.write('{"item": "to')  # cut short
        self.w.emit({"item": "good-1", "output_hash": "h"})
        self.drain()
        self.assertEqual(sorted(r["item"] for r in self.col.records), ["good-0", "good-1"])
        self.assertEqual(os.listdir(os.path.join(self.tmp.name, "spool-rejected")), ["00000000000000000001-torn.json"])

    def test_collector_outage_keeps_everything(self):
        self.col.up = False
        self.w.emit({"item": "good-0", "output_hash": "h"})
        self.assertEqual(self.w.send_once(), "retry")
        self.assertEqual(len(self.spooled()), 1)
        self.col.up = True
        self.drain()
        self.assertEqual([r["item"] for r in self.col.records], ["good-0"])


if __name__ == "__main__":
    unittest.main()
