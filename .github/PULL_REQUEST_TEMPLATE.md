## What this PR does and why

<!-- What changed and why. Link the issue; use "Fixes #123" so it closes on merge. -->

## Special notes for the reviewer

<!-- Anything non-obvious: trade-offs, follow-ups, expected no-op behaviour. -->

## Checklist

- [ ] Tests cover the change (a regression test for a bug fix)
- [ ] `gofmt -l .` and `go vet ./...` are clean
- [ ] `go test ./... -count=1` passes
- [ ] `make openapi-check` passes (when the HTTP API changed)
- [ ] `make chart-check` and `make chart-unittest` pass (when the charts or CRDs changed)
- [ ] `make generate-all` and `make chart-crds` were run (when the Go API types changed)
- [ ] Commits are signed off (`git commit -s`) — see `CONTRIBUTING.md`
