# VegaLoad Helm chart

Runs one VegaLoad load test as a Kubernetes Job, or across several worker pods.
The chart creates a Job (and a ConfigMap when you give a scenario file). With
`distributed.workers`, it also creates a coordinator Job, its Service and a
token Secret. It creates no CRD, no Role and no cluster-wide object, so a user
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

- a coordinator Job (`vegaload coordinate`) and a Service in front of it. The
  coordinator gives each worker its share (here 100 VUs each), starts every
  worker at once, judges `run.thresholds` (and `run.abortOnBreach`) on the
  merged numbers, and prints the merged summary. Its exit code is the test's
  verdict.
- a worker Job with all its pods at once (`vegaload run -coordinator ...`),
  spread over nodes when the cluster can (`distributed.spreadWorkers`). The
  workers get no thresholds of their own.
- a Secret with a new random token for each revision, read by both as
  `VEGALOAD_COORDINATOR_TOKEN`.

A worker that fails fails the worker Job, and the coordinator stops the others
and fails too. A worker that cannot reach the coordinator for 15 seconds stops
sending load. `helm upgrade` while a distributed test runs removes that
revision's Service and Secret, so the running workers stop; the Jobs and their
logs stay. See [Split a test across workers](../../website/docs/guides/split-a-test.md).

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
| `distributed.workers` | 0 (the default) runs the test in one pod. N splits it across N worker pods with a coordinator. |
| `distributed.port`, `distributed.joinTimeout` | The coordinator's port, and how long to wait for every worker to start. |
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
