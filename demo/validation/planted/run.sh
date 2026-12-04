#!/usr/bin/env bash
H=$SCRATCH/harshedge-cur
: > summary.txt
for p in orbit-leo drone-fleet remote-site; do for cfg in "2h 1" "6h 10" "24h 1" "24h 10"; do set -- $cfg; o=sim-$p-$1-$2x; $H simulate -profile $p -seed 42 -duration $1 -time-scale $2 -out $o > $o.out 2>&1 || echo "simulate failed $o"; python3 planted.py "$p $1 ${2}x" $o >> summary.txt 2>&1; done; done
