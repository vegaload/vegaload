---
title: "Split a test across workers"
description: "Send one load test from several machines or pods at once with paused workers and `vegaload coordinate`, or split it by hand with `-segment`."
sidebar_position: 20
---

# Split a test across workers

One VegaLoad process uses every CPU core of its machine. When one machine still cannot send the load you need, split the test across several workers. The workers together send the load one process would.

There are two ways:

- **With a coordinator.** Start each worker paused with `-segment i/n -paused`. `vegaload coordinate` waits until every worker is ready, starts them all at the same moment, stops them all if one fails, and judges the thresholds on the merged numbers while the run goes on. Use this one.
- **By hand.** Give each worker `-segment i/n` and `-start-at`, then combine the reports with `vegaload merge`.

## With a coordinator

Each worker knows its own share and waits behind a small control API. The coordinator finds the workers, so it does not matter which starts first. Start the workers with the **whole** test and their segment, on the same machine or on others. They all need the same token:

```
export VEGALOAD_CONTROL_TOKEN=$(openssl rand -hex 16)
vegaload run -segment 1/3 -paused -control :7091 -vus 300 -duration 10m scenario.vl.js   # on machine 1
vegaload run -segment 2/3 -paused -control :7091 -vus 300 -duration 10m scenario.vl.js   # on machine 2
vegaload run -segment 3/3 -paused -control :7091 -vus 300 -duration 10m scenario.vl.js   # on machine 3
```

Then start the coordinator, with the address of every worker:

```
vegaload coordinate -worker http://machine1:7091 -worker http://machine2:7091 -worker http://machine3:7091 \
  -threshold "p95 < 300ms" -threshold "error_rate < 1%" -out merged.json
```

Give every worker the **whole** test: 300 VUs here, not 100. Each worker divides it by its segment:

- VUs, `-stages` targets and `-max-vus` are divided so the shares add up to the whole. 10 VUs over 3 workers is 4, 3 and 3.
- `-rate` is divided evenly. A split constant or ramping arrival-rate test needs an explicit `-max-vus` of at least the worker count. Without it, each worker would default to one VU and change the whole test's concurrency limit.
- Each worker takes every n-th row of a `-data` file and wraps within its own rows. Two workers do not draw the same row while the file lasts. The file needs at least one row per worker.

### How the run is driven

The workers hold the state, and the coordinator holds none that matters:

1. Each worker sets itself up, applies its segment and waits `-paused`. It never calls the coordinator, so it can start before or after it. A worker gives up after `-start-timeout` (default 10 minutes).
2. The coordinator polls every worker until all are ready. It refuses a worker that runs another test, a different VegaLoad version, or a segment already taken. It waits up to `-ready-timeout` (default 5 minutes).
3. It tells every worker to start at one moment, `-start-delay` (default 3 seconds) ahead. It corrects for each worker's clock, so workers whose clocks differ still start together.
4. Every second it reads each worker's numbers. With `-abort-on-breach`, it judges the merged numbers and stops every worker when a threshold is broken beyond recovery.
5. At the end it reads each worker's report, merges them the same way [`merge`](./merge-results.md) does, prints the summary, writes `-out`, `-report` and `-junit`, and lets the workers exit. A worker also exits by itself `-hold` (default 5 minutes) after its run.

| Code | Meaning |
| --- | --- |
| 0 | Every worker finished, and the thresholds passed. |
| 1 | A worker failed, restarted, was not ready in time, or could not be reached for `-worker-silence` (default 15 seconds). Every other worker was stopped. |
| 2 | Bad usage. |
| 3 | The merged result broke a threshold. |
| 130 | Interrupted with Ctrl-C. Every worker was stopped. |
| 143 | Ended by SIGTERM. The workers were left running (see below). |

### If the coordinator restarts

Run `vegaload coordinate` again with the same workers. It reads each worker's state: a run already started is picked up where it is, and a run that was half started is finished so every worker starts together. On SIGTERM (a drained Kubernetes node, an eviction) the coordinator leaves the workers running and exits 143, so its replacement can take over. Ctrl-C is a person ending the test, so it stops every worker. A run that was ended as failed stays failed: a replacement does not turn it into a pass.

### If a worker restarts

A worker that restarts during the run has lost its part of the load, so the merged numbers would be wrong. The coordinator sees its new process, fails the run with exit 1, and stops the others. A worker that restarts before the start comes back paused with the same segment, and the coordinator simply waits for it.

### What every worker must share

The coordinator compares the test each worker runs: the scenario file, the data file names and row counts, the target and the load shape. A worker that runs a different test is refused, and the run fails. Each worker's own thresholds would judge only its part of the load, so a worker does not take `-threshold`, `-thresholds`, `-abort-on-breach` or `-baseline`. Give them to `coordinate`.

The safety caps (`-cap-vus`, `-cap-rate`, `-cap-duration`) and the allowed hosts judge the whole test on each worker, not one share.

### The token and the network

A worker's control API listens on `-control` (default `:7091`). Set `VEGALOAD_CONTROL_TOKEN` to the same value for the coordinator and every worker. Without it, any process that can reach a worker can start and stop it, and the worker warns. The token is read from the environment, never a flag, so it does not show in a process list. There is no TLS in the API: use a trusted network or a TLS proxy.

The coordinator talks only to the workers you name with `-worker`. Nothing else leaves the machine.

## On Kubernetes

The Helm chart does all of this for you. Set `distributed.workers`:

```
helm install checkout ./charts/vegaload -n perf \
  --set-file scenario=./checkout.vl.js --set 'run.allowTargets={orders.shop.svc}' \
  --set run.vus=600 --set run.duration=10m --set 'run.thresholds={p95 < 300ms}' \
  --set distributed.workers=6 --wait --wait-for-jobs --timeout 30m

kubectl logs -n perf job/checkout-vegaload-1-coordinator
```

The chart adds an indexed worker Job, a headless Service that gives each worker pod a stable name, a coordinator Job, and a Secret with a new token for each revision. Each worker takes its segment from its pod index (`-segment env:JOB_COMPLETION_INDEX/6`), and the coordinator is given every worker's address. The pods can start in any order. The coordinator Job is started again if its pod is killed (it picks up the run), but a verdict (exit 1, 2 or 3) is not retried. It still needs no CRD and no Role. The coordinator's log has the merged summary, and its exit code is the test's verdict. See the chart's README.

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
- There is one coordinator for a run. It holds nothing a worker does not, so a replacement takes over, but there is no second one at the same time.
- An arrival-rate worker starts its arrivals at the same moment as the others. At high rates this does not matter. At a few iterations per second, the arrivals of all workers come in small bursts.
- There is no MCP tool for `coordinate`. An agent can run the commands above.
