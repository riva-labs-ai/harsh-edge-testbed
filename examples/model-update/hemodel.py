"""Shared pieces of the model-update example: the model file format, the
deterministic model generator, "inference", and the item shards.

There is no real model here. A "model" is a 64-byte header followed by
pseudo-random bytes made from a seed, and "inference" is a hash of a slice of
those bytes chosen by the item. That is enough for the update path: a
truncated, corrupted or stale file changes the output without raising an
error, exactly like a damaged weights file would.

Standard library only. Works on Python 3.9 and later.
"""

import hashlib
import json
import os
import struct

MAGIC = b"HEMODEL1"         # a model that runs
BROKEN_MAGIC = b"HEBROKEN"  # a published model that cannot run (a bad release)
HEADER_LEN = 64
SLICE_LEN = 4096            # bytes of the model one inference reads
MIN_SIZE = 64 * 1024        # smallest model publish accepts
GEN_CHUNK = 1 << 20
CANARY_ITEMS = ("canary-0", "canary-1", "canary-2")
CANARY_ROUNDS = 1


class ModelError(Exception):
    """The model bytes cannot be used at all (too short, or not a model)."""


def norm_version(v):
    """'2', 'v2' and 'V2' all become 'v2'."""
    s = str(v).strip().lower().lstrip("v")
    return "v%d" % int(s)


def version_num(v):
    """Numeric part of a version; raises ValueError if there is none."""
    return int(str(v).strip().lower().lstrip("v"))


def header(version, payload_len, seed, broken=False):
    """64 bytes: magic(8) version(16, NUL padded) payload_len(u64) seed(u64) zeros."""
    magic = BROKEN_MAGIC if broken else MAGIC
    ver = norm_version(version).encode("ascii")[:16].ljust(16, b"\0")
    h = magic + ver + struct.pack(">QQ", payload_len, seed & 0xFFFFFFFFFFFFFFFF)
    return h.ljust(HEADER_LEN, b"\0")


def header_version(data):
    """Version string from the header, with no validation at all."""
    return bytes(data[8:24]).rstrip(b"\0").decode("ascii", "replace")


def header_payload_len(data):
    return struct.unpack(">Q", bytes(data[24:32]))[0]


def write_model(path, version, size, seed, broken=False):
    """Create the model file for (version, size, seed) and return its sha256.

    The bytes depend only on the three arguments (and on broken), so the same
    publish call gives the same file on any machine. Written to a temporary
    name and renamed, so a reader never sees a partial file.
    """
    if size < MIN_SIZE:
        raise ValueError("size must be at least %d bytes" % MIN_SIZE)
    version = norm_version(version)
    payload_len = size - HEADER_LEN
    sha = hashlib.sha256()
    tmp = path + ".tmp"
    with open(tmp, "wb") as f:
        h = header(version, payload_len, seed, broken)
        f.write(h)
        sha.update(h)
        left, i = payload_len, 0
        while left > 0:
            n = min(GEN_CHUNK, left)
            block = hashlib.shake_256(("%d:%s:%d" % (seed, version, i)).encode()).digest(n)
            f.write(block)
            sha.update(block)
            left -= n
            i += 1
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)
    return sha.hexdigest()


def sha256_file(path):
    sha = hashlib.sha256()
    with open(path, "rb") as f:
        while True:
            b = f.read(1 << 20)
            if not b:
                break
            sha.update(b)
    return sha.hexdigest()


def infer(model, item, rounds=1):
    """"Inference": a hash of the item and a slice of the model.

    The slice offset depends on the item and on the model length, so a
    truncated file reads a different slice and gives a different answer
    without any error. rounds only adds CPU work (the slice is hashed again
    each round), so a CPU cap makes an item slower.

    Raises ModelError only when the bytes cannot be used at all: shorter than
    one header plus one slice, or the magic is not a runnable model.
    """
    n = len(model)
    if n < HEADER_LEN + SLICE_LEN:
        raise ModelError("model too short to run (%d bytes)" % n)
    if bytes(model[:8]) != MAGIC:
        raise ModelError("not a runnable model (magic %r)" % bytes(model[:8]))
    key = hashlib.sha256(item.encode()).digest()
    off = HEADER_LEN + int.from_bytes(key[:8], "big") % (n - HEADER_LEN - SLICE_LEN + 1)
    sl = bytes(model[off:off + SLICE_LEN])
    d = hashlib.sha256(key + sl).digest()
    for _ in range(max(0, rounds - 1)):
        d = hashlib.sha256(d + sl).digest()
    return d.hex()


def canary_outputs(model):
    """Expected outputs for the smoke-test items; {} if the model cannot run."""
    try:
        return {it: infer(model, it, CANARY_ROUNDS) for it in CANARY_ITEMS}
    except ModelError:
        return {}


def smoke_test(model, manifest):
    """Raise ModelError unless the model looks like the manifest's version and
    answers the canary items the way the publisher recorded."""
    if len(model) < HEADER_LEN + SLICE_LEN:
        raise ModelError("model too short to run (%d bytes)" % len(model))
    if header_version(model) != manifest["version"]:
        raise ModelError("header says %r, manifest says %r" % (header_version(model), manifest["version"]))
    if header_payload_len(model) != len(model) - HEADER_LEN:
        raise ModelError("payload length in header does not match the file")
    want = manifest.get("canary") or {}
    for it in CANARY_ITEMS:
        got = infer(model, it, CANARY_ROUNDS)  # raises for a model that cannot run
        if it in want and want[it] != got:
            raise ModelError("canary %s gave a different output" % it)


def shard_items(nodes, node, total):
    """Items of the fixed list that belong to node.

    The list is item-00000 .. item-<total-1>. nodes is sorted by name; item i
    belongs to nodes[i % len(nodes)]. Every node computes the same split from
    the same NODES and ITEMS_TOTAL, with no coordination.
    """
    nodes = sorted(set(n.strip() for n in nodes if n.strip()))
    if node not in nodes:
        raise ValueError("node %r is not in NODES %r" % (node, nodes))
    k = nodes.index(node)
    return ["item-%05d" % i for i in range(total) if i % len(nodes) == k]


def publish(directory, version, size, seed, broken=False, now=None):
    """Create model-<version>.bin in directory and make it the newest version
    in manifest.json. Returns the manifest. Refuses to replace a published file."""
    import datetime
    version = norm_version(version)
    name = "model-%s.bin" % version
    path = os.path.join(directory, name)
    if os.path.exists(path):
        raise FileExistsError("%s is already published" % name)
    os.makedirs(directory, exist_ok=True)
    sha = write_model(path, version, size, seed, broken)
    with open(path, "rb") as f:
        canary = canary_outputs(f.read())
    now = now or datetime.datetime.now(datetime.timezone.utc)
    entry = {
        "version": version, "file": name, "size": size, "sha256": sha, "seed": seed,
        "published_at": now.isoformat(timespec="milliseconds").replace("+00:00", "Z"),
    }
    mpath = os.path.join(directory, "manifest.json")
    history = []
    if os.path.exists(mpath):
        with open(mpath) as f:
            history = json.load(f).get("history", [])
    history.append(dict(entry))
    manifest = dict(entry, canary=canary, history=history)
    tmp = mpath + ".tmp"
    with open(tmp, "w") as f:
        json.dump(manifest, f, indent=1)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, mpath)
    return manifest
