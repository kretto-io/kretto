# kretto-action

Helm chart that deploys an `Action` CR (`kretto.io/v1alpha1`) from a calling system's repository.
The infrastructure — CRDs, validating/mutating webhooks, leader election — comes from the
`charts/kretto` release and must already be running.

## Requirements

- `kretto` is installed (CRDs + webhooks).
- The release namespace equals the operator namespace (`KRETTO_NAMESPACE`): webhooks are scoped by
  `NamespaceSelector`, and Actions are read from that namespace only.
- Install this chart as a **separate release after** the operator: the webhook uses
  `failurePolicy=Fail`, so an Action cannot be applied while no operator pod holds the lease.
- `job.sidecars` needs Kubernetes ≥ 1.29, or 1.28 with `--feature-gates=SidecarContainers=true`
  on kretto. Sidecars require an explicit `job.sidecarsEnabled=true` and the chart refuses to
  render on Kubernetes < 1.28; the chart declares `kubeVersion: ">=1.28.0-0"`.

## Install and upgrade

```bash
helm upgrade --install report ./charts/kretto-action \
  --namespace kretto \
  -f ./charts/kretto-action/values.yaml \
  --set-string job.container.image.tag="${CI_COMMIT_TAG}" \
  --atomic --timeout 2m

kubectl -n kretto get action report
kubectl -n kretto get action report -o jsonpath='{.spec.spec.container.image}{"\n"}'
```

`CI_COMMIT_TAG` must be a versioned tag (`v1.2.3`/`1.2.3`); otherwise pass
`job.container.image.digest=sha256:<64 hex>`. A short commit SHA is rejected by both the schema
and the template helper.

An Action that already exists (created by hand or by an older chart version) needs
`--take-ownership` (Helm ≥ 3.17) or manual `meta.helm.sh/release-name` /
`meta.helm.sh/release-namespace` annotations plus the `app.kubernetes.io/managed-by: Helm` label.

## Values

The structure mirrors `ActionSpec`:

| Values block | CRD field |
|---|---|
| `name` | `metadata.name` — DNS-1123 label ≤63 (see "Action name") |
| `params` | `spec.params` — `enabled`, `limit`, `manualRun`, `extractFields`, `ttlExecutions`, `completion.webhook` |
| `cron` | `spec.cron` — `schedule`, `timeZone`, `concurrencyPolicy` |
| `job` | `spec.spec` — `container`, `initContainers`, `sidecars` (+ `sidecarsEnabled`), volumes, resources, network, ServiceAccount, `networkPolicy` |

Every value is documented in [`values.yaml`](https://github.com/kretto-io/kretto/blob/main/charts/kretto-action/values.yaml)
and validated by [`values.schema.json`](https://github.com/kretto-io/kretto/blob/main/charts/kretto-action/values.schema.json).

An empty block or field is not written to the object, so CRD and webhook defaults keep working.
GitOps-relevant defaults (`container.name`, `imagePullPolicy`, TTL, `activeDeadlineSeconds`,
`backoffLimit`, `parallelism`, `ttlSecondsAfterFinished`, `concurrencyPolicy`) are written
explicitly so the live object never drifts from git.

### Pod count (`parallelism`, `completions`)

`job.parallelism` (1..100, default 1) is how many pods the Job runs at once;
`job.completions` (1..100, default `null`) is how many must succeed. With `completions: null` the
value is derived when the Job is created (`completions = parallelism` when `parallelism > 1`,
otherwise `1`) — this removes the trap of setting `parallelism: 5` and getting a single pod.
Only the non-indexed fan-out is supported; every pod receives the same payload.

### Action name

`name` is a contract with the operator, not just with Helm: the same value becomes the `job_type`
label on Jobs/CronJobs/pods and appears in `NetworkPolicy` selectors, and a label value is limited
to 63 characters. Hence DNS-1123 label only: lowercase `a-z0-9`, dashes inside, 1..63 characters,
no dots.

The rule is enforced in three places and cannot be bypassed: `values.schema.json` (`pattern` +
`maxLength: 63`, rejected on `helm template`/`helm upgrade`), the operator's admission webhook
(`failurePolicy=Fail`, so `kubectl apply` without Helm is rejected too) and `krettoctl import`.
There is no backward compatibility: renaming an Action creates a new one, already queued tasks do
not follow, and the `ActionExecution` history stays with the old name.

### Image

Assembled from parts: `<registry>/<repository>[:<tag>][@<digest>]`.

- at least one of `tag`/`digest` is required — otherwise Kubernetes would pull `latest`, so the
  chart fails instead;
- `tag` is versioned: `v1.2.3`, `r1.2.3` or `1.2.3` (`-rc.1`, `+build.5` allowed);
  `latest`/`main`/`stable` are rejected by the schema and by the template helper (which also
  covers `--skip-schema-validation`);
- with both set the manifest gets `repo:tag@sha256:...` — kubelet pulls by digest, the tag stays
  for readability;
- `registry` is validated by the schema (the placeholder is `registry.example` — replace it with
  your platform allowlist).

`params.limit` counts **pods**: an execution takes as many slots as declared in `parallelism`, so
with `parallelism: 1` it equals the number of concurrent executions. `0` means no limit; the
platform-wide pod ceiling is `KRETTO_MAX_TOTAL_PODS` in the operator chart.

## Ownership

- Never manage the same Action here and in `charts/kretto` (`.Values.actions.list`) — two owners
  will overwrite each other.
- `helm uninstall` deletes the Action, and CronJob/Job objects go with it. Add
  `helm.sh/resource-policy: keep` when that is not wanted.
- `helm template | kubectl apply` creates an object outside any release: fine for GitOps, not
  removable by `helm uninstall`.

## GitOps (optional)

Plain `helm upgrade --install` is the primary mode; a GitOps controller is not required. The chart
uses no Helm hooks, no `lookup` and creates nothing through Jobs — it only renders an `Action`.

- **Argo CD:** a separate `Application` with `path: charts/kretto-action`, ordered after `kretto`
  (a `sync-wave` or a health check works). For a per-Action wave use
  `annotations: {argocd.argoproj.io/sync-wave: "10"}`. The chart does not set Argo tracking
  annotations — Argo adds them; keep the Helm release name equal to the Application name, or
  configure `application.instanceLabelKey`.
- **Flux:** a `HelmRelease` with `dependsOn` on the operator release.
- **Images:** use a digest in production and keep the tag versioned.

## RBAC for deploying

Helm 3 stores the release as a Secret in the release namespace
(`sh.helm.release.v1.<release>.v<rev>`), so permissions on `secrets` are needed next to those on
`actions`:

```yaml
rules:
- apiGroups: ["kretto.io"]
  resources: ["actions"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: [""]
  resources: ["secrets"]
  verbs: ["get", "list", "create", "update", "patch", "delete"]
```

If access to namespace Secrets is not acceptable (the operator keeps its own there), use
`helm template` + `kubectl apply` with a Role limited to `actions`, or a GitOps controller.
`delete` is needed by `helm rollback`/`uninstall`.

## Behaviour

- A new image applies to **subsequent** tasks; running Jobs keep the old one.
- With `cron` set, the controller updates `cronjob-<name>` within seconds.
- `container.name = main-container`, `imagePullPolicy`, the TTL and the main Job limits are set
  explicitly by the chart; other defaults (for example `networkPolicy`) come from the CRD/webhook —
  in GitOps set such fields in values explicitly.

## Checks

```bash
helm lint --strict ./charts/kretto-action
helm template report ./charts/kretto-action --namespace kretto
make chart-check     # lints and renders both charts of the repository
make chart-unittest  # helm-unittest suites of both charts (helm-unittest plugin required)
```
