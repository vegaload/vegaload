---
title: "Split a test across workers"
description: "Send one load test from several machines or pods at once with `vegaload coordinate`, or split it by hand with `-segment`."
sidebar_position: 20
---

# Split a test across workers

One VegaLoad process uses every CPU core of its machine. When one machine still cannot send the load you need, split the test across several workers. The workers together send the load one process would.

There are two ways:

- **With a coordinator.** `vegaload coordinate` hands out the shares, starts every worker at once, stops them all if one fails, and judges the thresholds on the merged numbers while the run goes on. Use this one.
- **By hand.** Give each worker `-segment i/n` and `-start-at`, then combine the reports with `vegaload merge`.

## With a coordinator

Start the coordinator. It waits for its workers:

```
export VEGALOAD_COORDINATOR_TOKEN=$(openssl rand -hex 16)
vegaload coordinate -workers 3 -listen :7090 \
  -threshold "p95 < 300ms" -threshold "error_rate < 1%" -out merged.json
```

Start three workers with the same settings, on the same machine or on others. Each worker needs the same token:

```
export VEGALOAD_COORDINATOR_TOKEN=...   # the same value
vegaload run -coordinator http://coordinator-host:7090 \
  -vus 300 -duration 10m scenario.vl.js
```

Give every worker the **whole** test: 300 VUs here, not 100. The coordinator gives each worker its share:

- VUs, `-stages` targets and `-max-vus` are divided so the shares add up to the whole. 10 VUs over 3 workers is 4, 3 and 3.
- `-rate` is divided evenly. A split constant or ramping arrival-rate test needs an explicit `-max-vus` of at least the worker count. Without it, each worker would default to one VU and change the whole test's concurrency limit.
- Each worker takes every n-th row of a `-data` file and wraps within its own rows. Two workers do not draw the same row while the file lasts. The file needs at least one row per worker.

The run starts when all workers have joined, so the workers can start in any order, even before the coordinator. A worker waits up to `-join-timeout` (default 5 minutes).

Each worker sends its numbers once a second. With `-abort-on-breach`, the coordinator judges the merged numbers and stops every worker when a threshold is broken beyond recovery. At the end, each worker sends its report. The coordinator merges them the same way [`merge`](./merge-results.md) does, prints the summary, writes `-out`, `-report` and `-junit`, and exits:

| Code | Meaning |
| --- | --- |
| 0 | Every worker finished, and the thresholds passed. |
| 1 | A worker failed, did not join in time, or sent nothing for `-worker-silence` (default 15 seconds). Every other worker was stopped. |
| 2 | Bad usage. |
| 3 | The merged result broke a threshold. |

A worker that cannot reach its coordinator for 15 seconds stops sending load and exits 1. Nobody would count that load.

### What every worker must share

The coordinator compares the test each worker runs: the scenario file, the data file names and row counts, the target and the load shape. A worker that runs a different test is refused, and the run fails. Each worker's own thresholds would judge only its part of the load, so a worker does not take `-threshold`, `-thresholds`, `-abort-on-breach` or `-baseline`. Give them to `coordinate`.

The safety caps (`-cap-vus`, `-cap-rate`, `-cap-duration`) and the allowed hosts judge the whole test on each worker, not one share.

### The token and the network

The coordinator listens on loopback by default. Use `-listen :7090` to reach it from other machines. Set `VEGALOAD_COORDINATOR_TOKEN` to the same value for the coordinator and every worker. Without it, any process that can reach the coordinator can join the run. The coordinator warns when it is not set. The token is read from the environment, never a flag, so it does not show in a process list.

The workers send their numbers only to the coordinator you name with `-coordinator`. Nothing else leaves the machine.

## On Kubernetes

The Helm chart does all of this for you. Set `distributed.workers`:

```
helm install checkout ./charts/vegaload -n perf \
  --set-file scenario=./checkout.vl.js --set 'run.allowTargets={orders.shop.svc}' \
  --set run.vus=600 --set run.duration=10m --set 'run.thresholds={p95 < 300ms}' \
  --set distributed.workers=6 --wait --wait-for-jobs --timeout 30m

kubectl logs -n perf job/checkout-vegaload-1-coordinator
```

The chart adds a coordinator Job, its Service, and a Secret with a new token for each revision. The worker Job runs all 6 pods at once and spreads them over nodes when it can. It still needs no CRD and no Role. The coordinator's log has the merged summary, and its exit code is the test's verdict. See the chart's README.

## By hand

Without a coordinator, start each worker with its segment and one start time:

```
vegaload run -segment 1/3 -start-at 2026-12-01T10:00:00Z -vus 300 -duration 10m -out w1.json scenario.vl.js
vegaload run -segment 2/3 -start-at 2026-12-01T10:00:00Z -vus 300 -duration 10m -out w2.json scenario.vl.js
vegaload run -segment 3/3 -start-at 2026-12-01T10:00:00Z -vus 300 -duration 10m -out w3.json scenario.vl.js
```

Keep the machines' clocks in sync. Then merge the reports and judge them:

```
vegaload merge -threshold "p95 < 300ms" -out merged.json w1.json w2.json w3.json
```

This gives the same numbers, but there is no global abort, no check that the workers run the same test, and a failed worker does not stop the others.

## What is not in this version

- The live view shows nothing for a coordinated run. A worker does not open its own live view unless you give `-live`. Read the coordinator's summary and report.
- An arrival-rate worker starts its arrivals at the same moment as the others. At high rates this does not matter. At a few iterations per second, the arrivals of all workers come in small bursts.
- There is no MCP tool for `coordinate`. An agent can run the commands above.
