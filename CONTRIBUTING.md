# Contributing to kretto

Contributions are welcome: bug reports, documentation fixes, chart changes and
code. This file describes how to build and test the project and what a pull
request is expected to contain.

## Before you start

- **Bug or a small fix** — open a pull request, or an issue first if the
  behaviour needs a decision.
- **New feature or a breaking change** — open an issue first: kretto has a
  deliberately narrow scope (see "What kretto is not" in the README), and a
  change can affect the CRDs and the HTTP API contract.
- **Security vulnerability** — do not open an issue; follow
  [SECURITY.md](SECURITY.md).

Issues and pull requests are in English. Keep discussions technical and
respectful.

## Development setup

Requirements: Go (the version in `go.mod`), Node.js >= 24 for the web console,
Helm. Optional: Docker for integration tests and image builds.

```bash
make help            # list all targets
make build           # build the web console and the application binary
make test            # web console build + UI tests + Go tests
make build-krettoctl
```

The Go binary embeds the built web console (`//go:embed static/dist`), so a
clean checkout must build the UI first — `make build` and `make test` do it for
you. Useful targets:

| Target | What it does |
|---|---|
| `make test-go` | Go tests only (`make test-go V=1` for `-v`) |
| `make test-ui` | frontend tests only (`vitest`) |
| `make test-integration` | Redis integration tests (`-tags integration`, needs Docker) |
| `make openapi-check` | checks that `api/openapi/openapi.yaml` matches the HTTP API code |
| `make openapi` | regenerates the OpenAPI specification |
| `make chart-check` | `helm lint`, renders both charts, checks CRD sync |
| `make chart-unittest` | Helm unit tests (needs the `helm-unittest` plugin) |
| `make generate-all` | deepcopy, CRD manifests and webhooks from the Go types |
| `make chart-crds` | syncs generated CRDs into the chart |

Checks to run before a pull request:

```bash
gofmt -l .          # must print nothing
go vet ./...
go test ./... -count=1
make openapi-check  # when the HTTP API changed
make chart-check    # when the charts or CRDs changed
make chart-unittest # when the charts changed
```

For changes in `web/static`: `npm ci`, `npm run lint` (`tsc --noEmit`),
`npm run test`, `npm run build`.

When a change touches an `Action` or `ActionExecution` Go type, run
`make generate-all` and `make chart-crds` so the generated files and the chart
CRDs stay in sync.

## Tests

- a bug fix comes with a regression test that fails without the fix;
- a new option, verdict or rejection reason is covered by a test, not by code
  only;
- tests live next to the package they test and run without a cluster; the
  integration tests are marked with the `integration` build tag and need
  Docker.

## Pull requests

- one topic per pull request; keep the diff focused;
- a clear title — pull requests become the release notes — and a description
  of what changed and why;
- update the README, the OpenAPI specification, the CRDs or the chart when the
  change affects them;
- the checks above, `make openapi-check` and the chart checks must pass; CI
  runs the same checks.

## Sign-off (DCO)

There is no CLA. Every commit must be signed off:

```bash
git commit -s
```

`Signed-off-by` confirms that you wrote the change or have the right to submit
it. Contributions are accepted under the Apache License 2.0 — the license of
this repository ([LICENSE](LICENSE)); Apache-2.0 section 5 covers contributions
submitted under the same terms.
