# kretto — production image. The UI is built inside the image.
#
# The cache is split into two layers: UI dependencies (`npm ci`) and Go dependencies (`go mod download`)
# live apart from the sources, so a code change re-downloads neither.

# Both build stages run on $BUILDPLATFORM and cross-compile for $TARGETOS/$TARGETARCH: a
# multi-platform buildx build must not emulate the Go compiler under QEMU.

# ---- UI ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM node:24.21.0-alpine3.24 AS ui-builder

WORKDIR /ui

# Manifests first: the dependency layer is reused as long as the lock file is unchanged.
COPY web/static/package.json web/static/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web/static/ ./
RUN npm run build

# ---- Go ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS go-builder

# Defaults keep the version fields "unset" instead of empty when the build passes no --build-arg.
ARG CI_COMMIT_TAG=unset
ARG GIT_COMMIT=unset
ARG BUILD_TIME=unset
ARG BUILD_TAGS=""
# Set by buildx; empty on a plain single-platform build and resolved to the host platform below.
ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# The UI is embedded via //go:embed static/dist — the built dist is copied over the context.
COPY --from=ui-builder /ui/dist/ web/static/dist/

# -trimpath removes build paths from the binary (reproducibility); -s -w strips the symbol table and
# DWARF. Profiling (pprof/Pyroscope) keeps working: function names come from pclntab.
# GOOS/GOARCH come from the buildx target platform; a plain build falls back to the host.
RUN CGO_ENABLED=0 GOOS="${TARGETOS:-$(go env GOOS)}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" go build \
    -trimpath \
    -buildvcs=false \
    -tags "${BUILD_TAGS}" \
    -ldflags="-s -w \
              -X 'github.com/kretto-io/kretto/version.Release=${CI_COMMIT_TAG}' \
              -X 'github.com/kretto-io/kretto/version.Commit=${GIT_COMMIT}' \
              -X 'github.com/kretto-io/kretto/version.BuildTime=${BUILD_TIME}'" \
    -o kretto \
    .

# ---- Runtime ----------------------------------------------------------------------
FROM alpine:3.24

# ca-certificates are needed for outgoing TLS: Redis, OTLP, webhook receivers, Pyroscope.
RUN apk --no-cache add ca-certificates && \
    addgroup -S appgroup && adduser -S appuser -G appgroup

WORKDIR /app

COPY --from=go-builder /app/kretto ./kretto

USER appuser

ENTRYPOINT ["/app/kretto"]
