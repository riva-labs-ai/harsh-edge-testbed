#!/usr/bin/env bash
# Old-style records (the 0.1 fields only: run, item, output_hash, node, ts) against the 0.1 collector (built from git HEAD) and the current one.
cd $SCRATCH/c2
for bin in $SCRATCH/c/harshedge-old $SCRATCH/harshedge-cur; do
  name=$(basename $bin); rm -f rec-$name.jsonl
  $bin collector -listen 127.0.0.1:18081 -out rec-$name.jsonl > col-$name.log 2>&1 & pid=$!
  sleep 1
  echo "== $name"
  echo -n "one record, all 0.1 fields: "; curl -s -o /dev/null -w '%{http_code}\n' -X POST -d '{"run":"old","item":"item-1","output_hash":"abc","node":"n1","ts":"2026-01-01T00:00:00Z"}' http://127.0.0.1:18081/v1/results
  echo -n "two records, one per line, the first without node and ts: "; curl -s -o /dev/null -w '%{http_code}\n' -X POST --data-binary $'{"run":"old","item":"item-2","output_hash":"abc"}\n{"run":"old","item":"item-3","output_hash":"def","node":"n1","ts":"2026-01-01T00:00:00Z"}\n' http://127.0.0.1:18081/v1/results
  echo -n "a JSON array (never part of the contract): "; curl -s -o /dev/null -w '%{http_code}\n' -X POST -d '[{"run":"old","item":"item-4","output_hash":"abc"}]' http://127.0.0.1:18081/v1/results
  kill $pid; wait $pid 2>/dev/null
  echo "stored:"; cat rec-$name.jsonl
done
