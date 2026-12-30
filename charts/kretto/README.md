# kretto Helm chart

Kubernetes operator that executes **Action** jobs for private information systems:
Redis queue → Job/CronJob → result delivery (webhook / poll API). The operator never
requires the calling system to talk to Kubernetes directly.

## Install

```bash
helm install kretto ./charts/kretto --namespace kretto --create-namespace
```

Requirements: Kubernetes ≥ 1.29 (native sidecar containers) or 1.28 with
`--feature-gates=SidecarContainers=true` on kretto; the chart declares
`kubeVersion: ">=1.28.0-0"`, so Helm rejects older clusters. CRDs come from the bundled `crds`
subchart (`crds.enabled=true`).

What gets deployed: a leader-elected Deployment (only one pod is active; the rest stay
`NotReady` and wait for the lease), Service, RBAC, the webhook TLS source (a certgen Job or a
cert-manager Certificate), the CRDs, and — optionally — ServiceMonitor, PrometheusRule and a
Grafana dashboard. The ValidatingWebhookConfiguration and MutatingWebhookConfiguration are created
by the application at startup, not by the chart.

## Key values

| Value | Default | Purpose |
|---|---|---|
| `image.registry` / `image.repository` / `image.tag` | `ghcr.io` / `kretto-io/kretto` / `v0.31.10` | image and immutable release tag |
| `leaderElection.enabled` / `.id` | `true` / `kretto-leader` | single active pod |
| `strategy.type` | `Recreate` | `RollingUpdate` hangs while the old pod holds the lease |
| `resources.limits.memory` / `.requests.memory` | `64Mi` / `16Mi` | the operator idles at ~63 MB RSS |
| `goMemLimit.enabled` / `.ratio` | `true` / `0.9` | `GOMEMLIMIT` = ratio × `resources.limits.memory` |
| `web.basePath` | `""` | sub-path the UI is served under |
| `web.auth.secretName` | `""` | existing Secret with API/UI credentials (`WEB_AUTH_SECRET_NAME`) |
| `web.auth.allowAnonymous` | `false` | demo/local only: run without credentials (`WEB_AUTH_ALLOW_ANONYMOUS`) |
| `metrics.enabled` / `.port` | `true` / `9091` | Prometheus endpoint (`METRICS_PORT`) |
| `metrics.serviceMonitor.scrapeProtocols` | `[ProtobufDelim]` | native histograms need protobuf scraping |
| `alerting.enabled` | `false` | PrometheusRule with 22 alerts |
| `grafanaDashboard.enabled` | `false` | dashboard ConfigMap picked up by the Grafana sidecar |
| `webhook.certificateSource.type` | `generate` | `generate`, `existing` or `certManager` |

Every other value is documented in [`values.yaml`](https://github.com/kretto-io/kretto/blob/main/charts/kretto/values.yaml)
and validated by [`values.schema.json`](https://github.com/kretto-io/kretto/blob/main/charts/kretto/values.schema.json).

Metrics use **native histograms only**: quantiles require protobuf scraping and
Prometheus ≥ 3. On a text scrape you get only `_sum`/`_count`, so the histogram-based
alert rules stay silent — that is why the alerting block has a separate
`alerting.nativeHistograms` gate.

## Memory

The operator idles at ~63 MB RSS, so `resources.limits.memory` defaults to `64Mi` and
`resources.requests.memory` to `16Mi`. `GOMEMLIMIT` is derived as
`resources.limits.memory × goMemLimit.ratio` (`64Mi × 0.9` ≈ 57.6 MiB): the Go runtime
returns memory to the OS before the container reaches its limit.

- `goMemLimit.enabled: false` does not set the env: the process then falls back to its own
  limit — 90% of the cgroup memory limit (the same value the defaults derive); a `GOMEMLIMIT`
  entry in `env` takes precedence over the derived value;
- `resources.limits.memory` must be bytes or `Ki/Mi/Gi/Ti/k/M/G/T` — anything else fails
  the render;
- typical overrides: `--set resources.limits.memory=128Mi`, `--set goMemLimit.ratio=0.9`.

## Authentication

The API and UI require credentials unless anonymous access is allowed explicitly. Credentials
live in an existing Secret; the chart only passes its name (`web.auth.secretName` →
`WEB_AUTH_SECRET_NAME`):

```bash
kubectl -n kretto create secret generic kretto-auth \
  --from-literal=username=admin \
  --from-literal=password-hash="$(htpasswd -nbBC 10 '' 'ChangeMe!' | cut -d: -f2)" \
  --from-literal=bearer-token="$(openssl rand -hex 24)"

helm install kretto ./charts/kretto -n kretto --set web.auth.secretName=kretto-auth
```

- Secret keys: `username` + `password-hash` (bcrypt) for the UI sign-in and/or
  `bearer-token` / `bearer-token-*` for API clients;
- without a source and without `web.auth.allowAnonymous: true` the process refuses to start;
- demo / local run without credentials: `--set web.auth.allowAnonymous=true`
  (`WEB_AUTH_ALLOW_ANONYMOUS=true`);
- `web.auth.secretName` and `web.auth.allowAnonymous` are mutually exclusive, and credentials in
  `envRenderSecret` fail the render — keep them in the Secret only.

## File-based settings

Some settings are accepted only as files (OTLP headers, Pyroscope basic auth, Redis TLS
material). Mount them as volumes — never via `env`, where values are visible in
`kubectl describe pod` and `/proc/1/environ`:

```yaml
extraVolumes:
  - name: observability-creds
    secret:
      secretName: kretto-observability-creds
extraVolumeMounts:
  - name: observability-creds
    mountPath: /etc/kretto/observability
    readOnly: true
env:
  - name: OTEL_EXPORTER_OTLP_HEADERS_FILE
    value: /etc/kretto/observability/otlp-headers
```

## Env-only knobs

`maxTotalPods` has no dedicated value — it is passed through `env`:

```yaml
env:
  - name: KRETTO_MAX_TOTAL_PODS
    value: "200"
```

This is a **soft** cap on pods across all Actions: new executions wait, running ones are
untouched. `0` (default) disables it. A hard capacity stop is the namespace `ResourceQuota`.

## Extras

| Value | Renders |
|---|---|
| `featureGates` | one `--feature-gates=Key=true,Key2=false` argument (known gate: `SidecarContainers`; on Kubernetes 1.28 add `featureGates.SidecarContainers=true` together with `actions.sidecarsEnabled=true`) |
| `extraArgs` | extra container arguments appended after the generated ones |
| `env` | an env list passed to the container verbatim |
| `envRenderConfigMap` | a ConfigMap `<fullname>-env-config` from a key→value map, attached with `envFrom` |
| `envRenderSecret` | a Secret `<fullname>-env` from a key→value map, attached with `envFrom` |
| `extraEnvFrom` | extra `envFrom` entries (`configMapRef`/`secretRef`) for objects created outside the release |
| `extraVolumes` / `extraVolumeMounts` | additional volumes and mounts (see "File-based settings") |
| `extraContainers` | extra containers in the operator pod (full container spec) |
| `podLabels` / `podAnnotations` | labels / annotations of the operator pod |

```yaml
featureGates:
  SidecarContainers: true     # Kubernetes 1.28 only
envRenderConfigMap:
  LOG_LEVEL: info
```

## Ingress

```yaml
ingress:
  enabled: true
  className: nginx
  hosts:
    - host: kretto.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: kretto-tls
      hosts:
        - kretto.example.com
```

For a sub-path deployment set `web.basePath` (e.g. `/kretto`) — or send `X-Forwarded-Prefix`,
which takes precedence and is validated by the same rule. The reverse proxy may rewrite the
prefix away or forward the path unchanged. With ingress-nginx:

```yaml
web:
  basePath: /kretto
ingress:
  enabled: true
  className: nginx
  annotations:
    nginx.ingress.kubernetes.io/rewrite-target: /$2
    nginx.ingress.kubernetes.io/use-regex: "true"
  hosts:
    - host: kretto.example.com
      paths:
        - path: /kretto(/|$)(.*)
          pathType: ImplementationSpecific
```

Without rewrite annotations the same sub-path works as a plain prefix route (`path: /kretto`,
`pathType: Prefix`): the server strips the base path itself.

## Observability

Metrics are served on `metrics.port` (`METRICS_PORT`); histograms are native only (see above).

- `metrics.enabled: false` — the pod gets `METRICS_PORT=""`: no `/metrics` at all, OTel
  instrumentation of Redis/tracing is disabled, and ServiceMonitor, PrometheusRule and the
  dashboard are not rendered;
- `metrics.serviceMonitor.enabled: true` — a ServiceMonitor with `scrapeProtocols: [ProtobufDelim]`
  (requires prometheus-operator and Prometheus ≥ 3; an empty list omits the field and a text scrape
  exposes only `_sum`/`_count`); `interval`, `scrapeTimeout`, `honorLabels`, labels/annotations and
  relabelings live under `metrics.serviceMonitor`;
- `alerting.enabled: true` — a PrometheusRule with 22 alerts; `alerting.nativeHistograms: true` adds
  the histogram-based rules; `alerting.labels`/`annotations`/`extraRuleGroups` tune routing and add
  groups;
- `grafanaDashboard.enabled: true` — the dashboard ConfigMap, picked up by the Grafana sidecar via
  `grafanaDashboard.labels`; the same dashboard is published in the Grafana catalog as
  [ID 26304](https://grafana.com/grafana/dashboards/26304/) (importable by ID in Grafana);
- `pprof.enabled: true` — the pprof port (`pprof.port`, 8082) for `kubectl port-forward`.

## Webhook

`webhook.port` (8443) is the admission webhook port. TLS comes from
`webhook.certificateSource.type`:

- `generate` (default) — a pre-install/pre-upgrade Job (`certgen.image`, `certgen.resources`)
  creates the Secret (`ca.crt`, `tls.crt`, `tls.key`); an existing Secret is reused on upgrade;
- `existing` — an existing Secret with `tls.crt`, `tls.key`, `ca.crt` (`existingSecretName`);
- `certManager` — a `cert-manager.io/v1` Certificate: `certManager.issuerName` is required;
  `issuerKind`, `duration`, `renewBefore`, `certificateName` are optional.

`webhook.cleanup.image` (`kretto-io/krettoctl`, the chart `appVersion` by default) and
`webhook.cleanup.resources` configure the post-delete hook described in [Uninstall](#uninstall).

## Pod placement and security

- `replicaCount` — with `leaderElection.enabled: true` only one pod is active; extra replicas stay
  `NotReady` and wait for the Lease (they still serve health/metrics and the webhook);
- `nodeSelector`, `affinity`, `tolerations`, `hostAliases` — standard pod scheduling fields;
- `podSecurityContext` / `securityContext` — pod and container security context;
- `serviceAccount.create` / `.name` / `.annotations` — the operator ServiceAccount;
- `imagePullSecrets` / `global.imagePullSecrets` and `global.registry` — pull secrets and registry
  for the operator, certgen and cleanup images;
- `terminationGracePeriodSeconds` (30) — with `Recreate` the admission downtime window is about this
  grace period plus the start of the new pod.

## Service

`service.type` (`ClusterIP`), `service.port` (8080) and `service.nodePort` (only for `NodePort`).
The metrics port joins the Service when `metrics.enabled` and `metrics.port != service.port`
(`metrics.servicePort`, `metrics.nodePort`).

## Declarative Actions

`actions.enabled: true` renders the Actions from `actions.list` (one entry per Action name, `spec`
written as is):

```yaml
actions:
  enabled: true
  list:
    report:
      spec:
        params:
          enabled: true
        spec:
          container:
            name: main
            image: registry.example/is/report:1.0.0
```

For Actions owned by a separate release use `charts/kretto-action`. Native sidecar containers need
`actions.sidecarsEnabled: true`; on Kubernetes 1.28 also `featureGates.SidecarContainers=true`.

## CRDs

CRDs come from the bundled `crds` subchart (`crds.enabled: true`). The subchart installs them from
its `crds/` directory and re-applies them on every install/upgrade/rollback with a hook Job that runs
`kubectl apply` (`registry.k8s.io/kubectl` by default: `crds.upgradeJob.enabled: true`,
`crds.upgradeJob.image`, `crds.upgradeJob.resources`). With `crds.enabled: false` neither the CRDs
nor the hook Job are rendered — the cluster must have them already.

## Uninstall

A `post-delete` hook Job runs `krettoctl cleanup` from `webhook.cleanup.image`: it removes the webhook
entries that point at this release and clears finalizers on Jobs/CronJobs labelled `owner=kretto`.
The operator creates those objects at runtime, so without this step the namespace could stay stuck in
`Terminating`. The hook clears **all** finalizers on those objects, not only kretto's own.

## More

Operational contracts (task acceptance, statuses, queue flow, webhook delivery, metrics)
live in [`docs/`](https://github.com/kretto-io/kretto/tree/main/docs). Deep-dive documents are in
Russian for now.
