# Changelog

## 0.2 (unreleased)

AI workloads on a real cluster.

- `harshedge run` and `baseline` play a fault timeline against a kind cluster:
  link outages and link quality through Chaos Mesh, power cuts as
  `docker kill` / `docker start` of a node, CPU budget by in-place pod resize,
  model updates, faults timed on download progress, model-file bit flips.
  Preflight checks and an applied-faults log.
- Scorecard for AI workloads: work redone versus duplicate deliveries, caught
  versus silent errors, wrong answers by cause (`model_corrupted`,
  `stale_model`, `during_throttle`, `during_link_down`), deadlines, update
  outcome, fleet version spread, cause links, coverage.
- Gap report with nine rules, and `report --compare` to prove a fix.
- `riva-bridge`: turns an agent's OpenTelemetry spans stored in Riva into
  records.
- Example workloads `model-update` and `agent-loop`, each naive and resilient.
- Two recorded demos, a validation report, and CI (unit tests and a Chaos Mesh
  schema check on kind).

## 0.1

- Profiles, deterministic fault timeline compiler, heat and power model,
  simulated workload, collector and scorecard.
