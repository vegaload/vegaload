# Distributed VegaLoad POC handover

- Date: 2026-12-09
- Branch: `POC`
- Base: `f11ea42`

## Status

The POC adds coordinated and manual distributed load runs, plus Helm support for running them as Kubernetes Jobs. The code, unit and in-process integration tests, and chart rendering checks are present.

This is not yet validated on a real Kubernetes cluster. Product positioning also needs approval before the comparison and Harness RT messaging is merged.

## What is delivered

- `vegaload coordinate -workers N` assigns one segment to each worker, releases all workers after the last join, receives per-second snapshots, merges final reports, judges global thresholds, and can stop every worker on a breach or failure.
- `vegaload run -coordinator URL` runs a worker. The shared token comes only from `VEGALOAD_COORDINATOR_TOKEN`.
- `vegaload run -segment i/n -start-at TIME` splits a test manually. Existing `vegaload merge` combines the reports.
- Fixed-VU, ramp, step, constant-arrival-rate, and ramping-arrival-rate shapes are split across workers.
- Scenario and protocol-direct data sets are partitioned across workers.
- The Helm chart creates a coordinator Job, Service, token Secret, and parallel worker Job when `distributed.workers` is set. It adds no CRD, Role, or cluster-wide object.
- The CLI reference, distributed-run guide, README, chart documentation, comparison pages, and Harness RT positioning text are updated.

## Design

- `internal/segment` owns count, rate, and data-row split math. It does not import the engine.
- `internal/coord` owns the HTTP/JSON coordinator protocol. Reports remain opaque JSON in this package.
- `cmd/vegaload/distributed.go` applies segments to run settings and implements the worker side.
- `cmd/vegaload/coordinate.go` merges reports and applies the same threshold and abort logic as a normal run.
- The core engine is unchanged. A worker communicates only with the coordinator address explicitly supplied by the user.
- The coordinator listens on loopback by default. The token is never a command-line flag.

## Correctness constraints

- A split constant or ramping arrival-rate test requires an explicit `-max-vus` of at least the worker count. Otherwise each worker would default to one VU and increase the whole test's concurrency limit.
- Every data file must contain at least one row per worker. Each worker reads its own every-N-th rows and wraps within that partition, including when the row count is not divisible by the worker count.
- `-segment 1/1` is the whole, unsplit test and retains normal threshold and baseline flags.
- Worker-level thresholds, abort-on-breach, and baselines are refused for actual split runs. These gates belong on the coordinator or merged report.
- The test fingerprint covers the shape, target, scenario bytes, and data file names and row counts. It does not hash data file contents.

## Review follow-ups resolved

- Added regression coverage for the arrival-rate default concurrency change and now reject ambiguous split configurations in both the CLI and Helm chart.
- Corrected data partitioning so wrapping cannot move a worker into another worker's rows; added non-divisible and insufficient-row coverage.
- Restored threshold and baseline support for the unsplit `-segment 1/1` edge case.

## Verification

| Check | Result |
| --- | --- |
| `go test -race ./internal/segment ./internal/inputs ./internal/coord ./cmd/vegaload` | Passed. |
| `./charts/vegaload/test.sh` | Passed all 54 checks. |
| `go test ./...` | All packages passed except `internal/protocol/ftp`. `TestDataHost_ControlIgnoresTheAnnouncedAddress` timed out after one second. Earlier investigation reproduced this failure on clean `main`; this change does not touch the FTP driver. |
| `gofmt -d` on changed Go files | No differences. |
| `git diff --check` and `git diff --cached --check` | No whitespace errors. |
| Real Kubernetes run | Not performed. An earlier local k3s attempt was blocked by node disk pressure; no shared cluster was used. |

The in-process integration tests cover coordinated starts, merged reports and verdicts, global abort, worker failure, join timeout, load-shape splitting, and data partitioning. Chart tests render and inspect resources; they do not prove Kubernetes runtime behavior.

## Run locally

```bash
export VEGALOAD_COORDINATOR_TOKEN="$(openssl rand -hex 16)"
vegaload coordinate -workers 3 -listen :7090 \
  -threshold "p95 < 300ms" -out merged.json
```

Run this on each worker with the same token and whole-test settings:

```bash
vegaload run -coordinator http://coordinator-host:7090 \
  -target http://orders.internal:8080/widgets -protocol http1 \
  -vus 300 -duration 10m
```

For a split arrival-rate test, also pass an explicit value such as `-max-vus 30` when using three workers.

## Run on Kubernetes

```bash
helm install checkout ./charts/vegaload -n perf \
  --set-file scenario=./checkout.vl.js \
  --set 'run.allowTargets={orders.shop.svc}' \
  --set run.vus=600 --set run.duration=10m \
  --set 'run.thresholds={p95 < 300ms}' \
  --set distributed.workers=6 \
  --wait --wait-for-jobs --timeout 30m
```

Read the merged result from the coordinator Job log. The coordinator's exit code is the test verdict.

## Known limits

- No real cluster run has validated Service discovery, token injection, pod startup, Job exit codes, or global abort in Kubernetes.
- There is no combined live view for a coordinated run.
- Arrival-rate workers start together, so low-rate arrivals can burst at the same instants.
- There is no MCP tool for `coordinate`; agents can use the CLI commands directly.
- The coordinator does not provide TLS itself. Use an appropriate trusted network or TLS proxy.
- The open-source distributed-run capability changes the documented reason to move to Harness RT. Product approval is still needed for that positioning.

## Next steps

1. Run a real three-worker test on a disposable or local cluster with free disk. Verify a passing run, threshold exit 3, worker-failure exit 1, token refusal, and coordinator log output.
2. Review and approve the open-source versus Harness RT product positioning.
3. Use the `POC` branch for handoff. Open a pull request after the remaining validation is understood and accepted.
4. Treat combined live view, arrival staggering, MCP support, and coordinator TLS as separate follow-up work unless they become release requirements.

## Key files

- `cmd/vegaload/coordinate.go`
- `cmd/vegaload/distributed.go`
- `cmd/vegaload/distributed_test.go`
- `internal/coord/coord.go`
- `internal/coord/client.go`
- `internal/segment/segment.go`
- `internal/inputs/inputs.go`
- `charts/vegaload/templates/coordinator.yaml`
- `charts/vegaload/templates/_helpers.tpl`
- `website/docs/guides/split-a-test.md`
