# Security Policy

## Supported versions

Security fixes are provided for the latest released minor version only
(`v0.31.x` at the time of writing). Older releases do not receive fixes.

## Reporting a vulnerability

Do not open a public issue for a vulnerability.

Report it privately through GitHub: open the Security tab of this repository
and choose "Report a vulnerability" (GitHub Private vulnerability reporting).
Reports stay visible to the maintainer only until a fix is published.

Please include:

- the affected version (release tag or image tag);
- what an attacker can do and which permissions the attacker needs;
- reproduction steps or a proof of concept, if you have one.

## Scope

kretto accepts a task, runs it as a Kubernetes Job and delivers the outcome.
In scope:

- the operator, controllers and admission webhooks;
- the HTTP API and the web console, including authentication, authorization
  and request validation;
- the queue, retry, dead-letter and webhook delivery code;
- the Helm charts (`charts/kretto`, `charts/kretto-action`) and the CRDs.

Out of scope:

- a cluster, node or namespace that is already compromised, and a user who
  already has cluster-admin or broad RBAC permissions;
- the images an `Action` runs: they are built and owned by the `Action`
  author;
- third-party dependencies without a real impact on kretto — report them
  upstream and link the report.

Examples of in-scope issues: a caller with a Bearer token acting on an
`Action` it is not allowed to use; a web console user reaching another
`Action`; a task that bypasses the per-`Action` pod limit or the admission
webhooks; a webhook delivery that leaks a secret.

## What to expect

This is a single-maintainer project: reports are handled on a best-effort
basis, without an SLA and without a guaranteed fix timeline. If the report is
confirmed, a fix is prepared and released, and the reporter is credited in the
release notes unless they prefer otherwise. Reports remain private until the
fix is published.
