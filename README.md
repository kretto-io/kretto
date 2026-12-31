<h1>
  <img src="icon.svg" width="40" height="40" alt="kretto"> kretto
</h1>

**A Kubernetes operator that runs Action jobs — from a queue, the HTTP API, the web console or a schedule — and delivers the outcome.**

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

A task can be submitted by an external system (Redis or the HTTP API with a Bearer token), from the web
console, or by a schedule. kretto accepts the task, runs it as a Kubernetes Job (or CronJob), enforces
per-`Action` limits, keeps the execution history and delivers the outcome: by webhook or through the poll
API. The caller — a system or a person — needs no access to the cluster: it sends a task and receives an
outcome.

## Why kretto

A platform team runs container jobs in one shared cluster — on behalf of external systems, by hand from
the web console, and on a schedule. If every system gets access to the Kubernetes API, you end up
distributing credentials, teaching systems to talk to Kubernetes directly, and losing control over how
much is running at once.

kretto provides one bounded entry point into the cluster — for systems, people and schedules:

- **Callers need no cluster access.** Tasks arrive through Redis (Streams by default, List supported), the
  HTTP API, from the web console, or on a `cron` schedule.
- **`Action` is a declarative job definition.** Image, init containers and native sidecars, resources,
  network, retries and deadlines, history TTL, webhook — one object; plus a `cron` schedule and manual
  runs.
- **Network isolation.** A `NetworkPolicy` per `Action` — opt-in in the `Action` spec.
- **Namespace-scoped.** One installation serves one namespace: `Action` objects are read from that
  namespace only, and the admission webhooks are limited to it.
- **Checked before it is queued.** An HTTP request is validated before it reaches the queue: an unknown or
  disabled `Action`, a forbidden manual run, an `id` owned by another `Action` — rejected at once with a
  code and a reason; resending the same `id` does not create a second execution.
- **Predictable load.** A pod limit per `Action` and a soft cluster-wide ceiling; when exhausted, tasks
  wait in the delayed queue; fan-out is `parallelism` and `completions`.
- **Nothing is lost.** At-least-once queues count attempts and move exhausted tasks to the dead-letter
  queue (DLQ) with a reason; DLQ records can be requeued, edited or deleted.
- **The outcome is delivered and traceable.** Webhook with retries, authentication and TLS; attempt
  history and replay of a failed delivery; if polling is easier — `GET /api/v1/executions/{id}`.
- **History in the cluster.** An `ActionExecution` with the result and a TTL — visible via
  `kubectl get actionexecution`.
- **Observability and operations.** `kretto_*` metrics, OpenTelemetry traces, alerts and a dashboard in
  the chart; leader election, API/UI credentials in a Secret.
- **Web console and contract.** The built-in web console works through the same HTTP API; the contract is
  described in OpenAPI and job definitions are Kubernetes custom resources defined by CRDs — GitOps, Helm
  charts, `krettoctl`.

Exact fields, defaults and rejection reasons live in the `Action` CRD schema and the OpenAPI spec.

## Mental model (if the FaaS vocabulary helps)

An `Action` is a "function": a container job described once. A task is an invocation: a `type` plus a
`payload`. An `ActionExecution` is the invocation record. As in FaaS, the caller does not manage
infrastructure and has no access to the cluster.

Two caveats keep the analogy honest:

- the "function" is a container Job, not uploaded code: it runs for minutes (`activeDeadlineSeconds`,
  1800 s by default), not milliseconds; the image is built and published outside kretto;
- there is no scale-to-zero and no autoscaling on the number of invocations: `parallelism`/`completions`
  are fixed in the `Action`, and `params.limit` caps pods.

The outcome of an invocation is not returned by `POST /api/v1/jobs`: the call is accepted synchronously,
and the result arrives by webhook or is polled via `GET /api/v1/executions/{id}`.

## How it works

```
  external system / web console
        │  task: Redis Streams (List supported) or POST /api/v1/jobs (HTTP: checked before it is queued)
        ▼
  worker  ── validation, limiter: Action, id, duplicates · no slot → delayed queue
        │
        ▼
  Job / CronJob  ──►  Kubernetes controllers  ──►  ActionExecution (history in the CRD, TTL)
        │
        ▼
  outcome: webhook with retries  │  GET /api/v1/executions/{id}  │  kubectl get actionexecution
```

## Quick start

Requirements: Kubernetes ≥ 1.28 (native sidecars — ≥ 1.29), Helm, Redis.

**1. Install the operator.** API/UI credentials live in a Secret; the chart only receives its name.
Redis is not part of the chart — its address and password are needed (`envRenderSecret` takes strings,
hence `--set-string`):

```bash
kubectl create namespace kretto

kubectl -n kretto create secret generic kretto-auth \
  --from-literal=bearer-token="$(openssl rand -hex 24)"

helm install kretto ./charts/kretto --namespace kretto \
  --set web.auth.secretName=kretto-auth \
  --set-string envRenderSecret.REDIS_HOST=redis-master \
  --set-string envRenderSecret.REDIS_PASSWORD='change-me'
```

The default port is 6379; for a non-standard one use `--set-string envRenderSecret.REDIS_PORT=6380`;
if Redis has no password, drop the `REDIS_PASSWORD` line. The Redis queue type defaults to Streams
(`KRETTO_TYPE_QUEUE_REDIS=stream`); set `KRETTO_TYPE_QUEUE_REDIS=list` if callers write tasks to the List
queue. Signing in to the web console additionally
requires `username` and `password-hash` (a bcrypt hash: `htpasswd` from `apache2-utils` / `httpd-tools`)
in the same Secret — the quick start only needs the Bearer token.

**2. Describe an Action** — the `Action` custom resource (`kretto.io/v1alpha1`): what to run and where to
deliver the outcome. The token for the webhook receiver lives in a separate Secret:

```bash
kubectl -n kretto create secret generic report-webhook \
  --from-literal=token="$(openssl rand -hex 16)"
```

```yaml
apiVersion: kretto.io/v1alpha1
kind: Action
metadata:
  name: report
spec:
  params:
    enabled: true
    limit: 10                    # pod limit, parallelism-aware
    ttlExecutions:
      maxItems: 100
      maxAge: 168h               # 7 days
    completion:
      webhook:
        url: https://system.example.com/kretto/callback
        method: POST
        headers:
          X-Request-Source: kretto
        auth:
          bearerToken:
            tokenSecretRef: { name: report-webhook, key: token }
        retryPolicy:
          maxAttempts: 10
          initialBackoff: 1s
          maxBackoff: 5m
  spec:
    container:
      name: main
      image: registry.example/report:v1.0.0
```

The webhook receives one request per execution — on the final result (`Succeeded`, `Failed`,
`FailedDeadline`):

```json
{"id":"task-1","actionName":"report","executionName":"task-1","status":"Succeeded",
 "startTime":"2026-12-22T09:50:00Z","duration":"42s","reason":"","completionTime":"2026-12-22T09:50:42Z"}
```

**3. Submit a task and collect the outcome:**

```bash
export TOKEN=$(kubectl -n kretto get secret kretto-auth -o jsonpath='{.data.bearer-token}' | base64 -d)

kubectl -n kretto port-forward svc/kretto 8080:8080 &

curl -sS -X POST http://localhost:8080/api/v1/jobs \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"task-1","type":"report","user_id":"is-1","meta":{},"payload":{}}'
# 201 {"id":"task-1","type":"report","status":"queued","duplicate":false,"message":"Job successfully added to queue"}

curl -sS -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/executions/task-1
```

Polling `GET /api/v1/executions/{id}` always works; it is what you need when no webhook is configured —
with a receiver, the outcome arrives there and the `ActionExecution` keeps its delivery state.
For a local demo without credentials: `--set web.auth.allowAnonymous=true`.

## What kretto is not

- **Not a workflow engine.** One task is one Job (or one CronJob run); there are no DAG steps, artifacts
  or dependencies between tasks. Fan-out is `parallelism` + `completions` within a single Job.
- **Not a scheduler.** kretto does not choose nodes, does not preempt and does not share quotas between
  tenants: it accepts a task and bounds how many pods an `Action` may occupy.
- **Not CI/CD and not an event bus.** The caller contract is a task and an outcome; job definitions live
  in `Action`, not in the calling system.
- **Not a FaaS/serverless platform.** No scale-to-zero, no autoscaling on invocations, no code upload.
- **Not a Go library.** kretto is a service and a CLI (`krettoctl`), installed as a Helm chart and a
  container image: the Go packages under this module path are the service implementation, not a
  supported importable API.

## Where kretto fits

**kretto is a Kubernetes-native job execution service:** queue, HTTP, web console and schedule →
Job/CronJob → webhook or poll API.

kretto sits between the calling systems and the cluster and replaces nothing: pod placement stays with
kube-scheduler and cluster-autoscaler, multi-step pipelines belong to workflow engines, quotas between
tenants belong to quota schedulers.

**kretto is a fit if:**

- a job is submitted from a queue, the HTTP API, the web console or a schedule, and the outcome comes back
  by webhook or poll API — with no Kubernetes access for the system or the person;
- several systems share one cluster and you need per-`Action` pod limits, a DLQ with reasons and
  guaranteed outcome delivery;
- you need the history: what ran, how it ended, where and how it was delivered.

**kretto is not for you if:**

- you need pipelines with dependencies and artifacts — that is a workflow engine;
- you need quotas or fair sharing between tenants — that is a quota scheduler;
- you need cluster-wide scope — kretto works in one namespace.

## HTTP API and web console

The HTTP API is described in OpenAPI 3.0.3 (`api/openapi/openapi.yaml`); the same API serves the built-in
web console:

- create a one-off task, view Job details, suspend, resume, delete;
- run a CronJob now;
- view queues: the main one (read-only), the delayed one (delete) and the DLQ (edit, delete, requeue);
- view an `ActionExecution` and replay a failed webhook delivery;
- view `Action` objects (read-only), the configuration and the debug pages (limiter, kubernetes).

An `Action` cannot be created from the web console — it is a custom resource: GitOps, Helm or `kubectl`.

## MCP

For LLM agents there is a separate [kretto-mcp](https://github.com/kretto-io/kretto-mcp) server: it
talks to the same HTTP API with a bearer token and exposes jobs, executions, cronjobs and Actions as
MCP tools (`stdio` or Streamable HTTP), read-only by default. Install it from its container image or
Helm chart — the agent never gets cluster credentials.

## Project status

- `kretto.io/v1alpha1` is **unstable**: breaking changes are possible between releases.
- Metrics use the `kretto_*` prefix. Histograms are **native only**: quantiles need protobuf scraping and
  Prometheus ≥ 3; a text scrape exposes only `_sum`/`_count`.

## Contributing

Issues and pull requests are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Apache License 2.0 — see [LICENSE](LICENSE). Copyright 2026 Konstantin S.

The name and the logo are covered by the [trademark policy](TRADEMARK).
