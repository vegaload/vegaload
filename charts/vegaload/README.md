# VegaLoad Helm chart

Runs one VegaLoad load test as a Kubernetes Job, or across several worker pods.
The chart creates a Job (and a ConfigMap when you give a scenario file). With
`distributed.workers`, it also creates a coordinator Job, a headless Service
for the workers and a token Secret. It creates no CRD, no Role and no cluster-wide object, so a user
with access to one namespace can install it.

**Image.** The chart pulls `ghcr.io/vegaload/vegaload`, tagged with the
chart's `appVersion` (the VegaLoad version, without the `v`). The image is
published from release v0.5.0 on, for `linux/amd64` and `linux/arm64`. If your
cluster cannot reach ghcr.io, or you want an earlier version, build the image
from the repository's `Dockerfile`, push it to your own registry, and add
`--set image.repository=<your registry>/vegaload --set image.tag=<tag>`.

```
# Protocol-direct: just a target
helm install smoke ./charts/vegaload -n perf \
  --set run.target=http://orders.shop.svc:8080/health --set run.protocol=http1 \
  --set run.vus=5 --set run.duration=30s \
  --set 'run.thresholds={p95 < 300ms,error_rate < 1%}' \
  --wait --wait-for-jobs --timeout 15m

# Or a scenario file
helm install checkout ./charts/vegaload -n perf \
  --set-file scenario=./checkout.vl.js \
  --set 'run.allowTargets={orders.shop.svc}' --set run.vus=10 --set run.duration=1m

kubectl logs -n perf job/smoke-vegaload-1
```

`--wait --wait-for-jobs` makes `helm install` wait for the run and return an
error when it fails. Without it, `helm install` returns at once and you watch
the Job.

## Split the test across pods

One pod uses every core of its node. When that is not enough, set
`distributed.workers`:

```
helm install checkout ./charts/vegaload -n perf \
  --set-file scenario=./checkout.vl.js --set 'run.allowTargets={orders.shop.svc}' \
  --set run.vus=600 --set run.duration=10m --set 'run.thresholds={p95 < 300ms}' \
  --set distributed.workers=6 --wait --wait-for-jobs --timeout 30m

kubectl logs -n perf job/checkout-vegaload-1-coordinator
```

Give `run` the whole test. For a split constant or ramping arrival-rate
test, set `run.maxVUs` to at least `distributed.workers`; the chart rejects a
smaller or default value. The chart runs:

- an indexed worker Job with all its pods at once
  (`vegaload run -segment env:JOB_COMPLETION_INDEX/6 -paused ...`), spread over
  nodes when the cluster can (`distributed.spreadWorkers`). Each worker takes
  its share from its pod index (here 100 VUs each), sets itself up, and waits
  paused. The workers get no thresholds of their own.
- a headless Service, which gives every worker pod a stable name
  (`<job>-<index>.<service>`). Pods are found before they are ready, so the
  pods can start in any order.
- a coordinator Job (`vegaload coordinate`), given every worker's address. It
  waits until every worker is ready, starts them all at the same moment,
  judges `run.thresholds` (and `run.abortOnBreach`) on the merged numbers, and
  prints the merged summary. Its exit code is the test's verdict. It keeps
  nothing the workers do not have, so if its pod is killed the Job starts it
  again and it picks up the run (up to 3 times). A verdict (exit 1, 2 or 3) is
  not retried.
- a Secret with a new random token for each revision, read by both as
  `VEGALOAD_CONTROL_TOKEN`.

A worker that fails fails the worker Job, and the coordinator stops the others
and fails too. A worker that restarts has lost its share of the load, so the
run fails. `helm upgrade` while a distributed test runs removes that
revision's Service and Secret, so the coordinator can no longer reach the
workers and the run fails; the Jobs and their logs stay. See [Split a test across workers](../../website/docs/guides/split-a-test.md).

## Run it again

`helm upgrade` with the same or new values starts a new Job (the Job name ends
with the revision number). Each Job is marked `helm.sh/resource-policy: keep`,
so Helm does not delete the old one. The old Job and its logs stay until
`ttlSecondsAfterFinished` ends (24 hours by default). Each revision also gets
its own scenario ConfigMap, so an upgrade does not change the scenario of an
earlier run.

`helm uninstall` does not delete the Jobs either. They are removed by the same
24-hour limit once they finish, and by `activeDeadlineSeconds` if one never
finishes. To remove one at once, run `kubectl delete job <name>`.

## Pass and fail

A broken threshold makes `vegaload run` exit with code 3. The Job then fails.
The summary, with the failed thresholds, is in the pod log.

## Values

See `values.yaml`; every value has a comment. The main ones:

| Value | Meaning |
|---|---|
| `run.target`, `run.protocol` | What to load test (protocol-direct mode). |
| `scenario` (use `--set-file`) | A scenario file, instead of a target. Set one or the other. |
| `run.vus`, `run.duration`, `run.executor`, `run.stages`, `run.rate`, `run.maxVUs` | Load shape. They are the flags of `vegaload run`. |
| `run.thresholds` | Pass or fail rules. With workers, the coordinator judges them on the merged numbers. |
| `run.abortOnBreach` | Stop the run as soon as a threshold is broken beyond recovery. |
| `distributed.workers` | 0 (the default) runs the test in one pod. N splits it across N paused worker pods with a coordinator. |
| `distributed.port`, `distributed.readyTimeout` | The workers' control port, and how long the coordinator waits for every worker to be ready. |
| `distributed.startDelay`, `distributed.hold` | How far ahead the shared start is set, and how long a worker stays up after its run for the coordinator to read the report. |
| `distributed.spreadWorkers`, `distributed.coordinatorResources` | Spread workers over nodes; the coordinator's own resources. |
| `run.allowTargets` | Extra hosts the run may call. The target's own host is allowed for you. |
| `image.repository`, `image.tag` | The VegaLoad image. The tag defaults to the chart's `appVersion`. |
| `resources`, `nodeSelector`, `tolerations`, `affinity` | Where and how the pod runs. |

## Safety

Writing `run.target` is the permission to load test that host, so it is passed
as `-allow-target`. Any other host a scenario calls must be in
`run.allowTargets`. The pod runs as a non-root user, with a read-only root file
system and all capabilities dropped. A pod `fsGroup` makes the `/tmp` volume
writable for that user, which is where the audit log goes.

Python scenarios need Python in the image, and the default image has none. Use
your own image with `image.repository`.

## Without Helm

[`examples/k8s/job.yaml`](../../examples/k8s/job.yaml) is the same Job as plain
YAML for `kubectl apply`.

## Tests

`./charts/vegaload/test.sh` renders the chart with different values and checks
the result. It needs only `helm`. CI runs it.
