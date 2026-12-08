# Contributing to Harsh Edge Testbed

Thanks for taking the time. This project is early (version 0.2), so feedback
from anyone running edge AI in rough places is the most useful contribution
of all, even without code.

## Ways to help

- **Report what you saw.** Open an issue with the profile, seed, command and
  what you expected. `harshedge` is deterministic for a given profile, seed,
  node list and duration, so that is usually enough to reproduce.
- **Share site values.** The built-in profiles use illustrative numbers. Link
  outage lengths, power budgets, temperatures or bit-flip rates measured at a
  real site, even rough ones, make the profiles worth more. Say where they come
  from and how sure you are.
- **Add an example workload.** A naive and a resilient variant of the same job,
  emitting records as in the README's "Workload contract". The specified ones
  that are not built yet are `safety-camera`, `leak-detect` and `pump-health`.
- **Add a gap rule.** A rule maps a failure pattern in the scorecard to a known
  fix and a number a re-run must improve (`internal/gaps/rules.go`). Include a
  test with a crafted scorecard that triggers it and one that does not.

## Development

Needs Go 1.22 or later; there are no other Go dependencies. The example tests
need Python 3.9 or later. Cluster work needs Docker, kind, kubectl and Helm.

```bash
make build          # bin/harshedge
make vet test       # go vet ./... and go test ./...
make test-example   # the example workloads' own tests
gofmt -l .          # must print nothing
```

On a cluster:

```bash
make cluster-up     # kind cluster "harshedge" with Chaos Mesh
make e2e            # model-update example end to end, about 25 minutes
make e2e-agent      # agent-loop example with Riva, about 20 minutes
make cluster-down
```

The compiler has golden files: a change in timeline output fails
`go test ./internal/compiler`. If the change is intended, say so in the pull
request and update the goldens in the same commit.

## Pull requests

- Keep a pull request to one change, with a description of what and why.
- Add or update tests for behaviour you change. Pull requests run `unit`
  (build, vet, tests) and `chaos-schema` (Chaos Mesh accepts the rendered
  Workflow for every built-in profile).
- If you change what a number on the scorecard means, update
  `docs/ai-workloads-spec.md` too.
- Claims in docs need evidence. Write what was run and on what, and say plainly
  when something was not run or not measured.

By contributing you agree that your contribution is licensed under the
Apache License 2.0, the licence of this project.
