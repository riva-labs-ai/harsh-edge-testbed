#!/usr/bin/env python3
"""Publish model version N: create model-vN.bin from a seed and a size and make
it the newest version in the manifest.

  publish.py --version 2 --size 20971520 --seed 7              # ask a running server
  publish.py --version 2 --size 20971520 --seed 7 --dir /models  # write the directory itself
  publish.py --version 3 --size 20971520 --seed 9 --broken     # a release that cannot run

Without --dir it POSTs to --url (default $MODEL_URL or http://127.0.0.1:8000),
which is what to use inside the model server pod. The file's bytes depend only
on version, size and seed, so a baseline run and a faulted run that publish
with the same arguments get the same checksums.
"""

import argparse
import json
import os
import sys
import urllib.error
import urllib.request

import hemodel


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--version", required=True, help="version number, 2 or v2")
    ap.add_argument("--size", type=int, required=True, help="file size in bytes")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--broken", action="store_true", help="publish a model that fails the smoke test")
    ap.add_argument("--dir", help="write this directory instead of asking a server")
    ap.add_argument("--url", default=os.environ.get("MODEL_URL", "http://127.0.0.1:8000"))
    a = ap.parse_args()
    if a.dir:
        try:
            m = hemodel.publish(a.dir, a.version, a.size, a.seed, a.broken)
        except (FileExistsError, ValueError) as e:
            sys.exit("publish failed: %s" % e)
    else:
        url = "%s/publish?version=%s&size=%d&seed=%d&broken=%d" % (
            a.url.rstrip("/"), a.version, a.size, a.seed, 1 if a.broken else 0)
        try:
            with urllib.request.urlopen(urllib.request.Request(url, method="POST", data=b""), timeout=300) as r:
                m = json.load(r)
        except urllib.error.HTTPError as e:
            sys.exit("publish failed: HTTP %d %s" % (e.code, e.read().decode(errors="replace").strip()))
        except OSError as e:
            sys.exit("publish failed: %s" % e)
    print(json.dumps({k: m[k] for k in ("version", "file", "size", "sha256", "published_at")}))


if __name__ == "__main__":
    main()
