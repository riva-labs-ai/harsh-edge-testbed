# Security policy

## Reporting a vulnerability

Please do not open a public issue for a security problem. Report it privately
through GitHub: on this repository go to **Security → Report a vulnerability**
(GitHub's private vulnerability reporting). Include what is affected, how to
reproduce it, and the impact you expect.

You should get an answer within a week. Once a fix is ready we will publish an
advisory and credit you, unless you would rather not be named.

## Scope

harshedge is a test tool. It is meant to run against a disposable local kind
cluster, and it deliberately breaks things there: it kills node containers,
cuts the network and lowers CPU limits. Before changing anything it refuses
clusters, namespaces and pods not marked for it (see "What a run does" in the
README). Reports are especially welcome about:

- a way to make `harshedge run` act on a namespace, pod or node it should have
  refused, or on a kubectl context the user did not pass;
- the collector or `riva-bridge` accepting or exposing data in a way that
  matters beyond the local test cluster;
- anything in the example images or deployment files that would be unsafe if
  copied into a real cluster.

Only the latest release on `main` is supported.
