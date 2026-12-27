# syntax=docker/dockerfile:1.7
FROM golang:1.26.4-alpine AS builder

# NOTE: build-base (gcc/musl) intentionally omitted — CGO_ENABLED=0 produces a
#       pure-Go static binary with zero C-compiler dependency.
RUN apk add --no-cache git ca-certificates tzdata

# Set working directory
WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./

# Download modules with a BuildKit cache mount.
# /go/pkg/mod persists across docker build invocations on the same host
# → no re-downloading on incremental rebuilds or CI re-runs.
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download -x

# Copy source code
COPY . .

# Optimised production build.
#
#   CGO_ENABLED=0           Pure-Go static binary; no glibc, works in scratch/alpine
#   GOOS=linux GOARCH=amd64 Explicit cross-compile target (safe even on ARM build hosts)
#   -trimpath               Strips local filesystem paths from the binary
#                           → reproducible builds + marginally smaller output
#   -ldflags="-s -w"        -s: omit symbol table  -w: omit DWARF debug info
#                           Combined effect: ~25-35% binary size reduction
#   -buildvcs=false         Skip VCS stamping → reproducible in CI, marginally faster
#   -a                      Force rebuild of all packages against the cached modules
#
# Two BuildKit cache mounts:
#   /go/pkg/mod             Reuses downloaded modules (same as above)
#   /root/.cache/go-build   Reuses compiled packages across builds
#                           → cold build ~60 s, warm rebuild ~3-8 s
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    test "$(go env GOVERSION)" = "go1.26.4" && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build \
        -a \
        -trimpath \
        -ldflags="-s -w" \
        -buildvcs=false \
        -o main .

FROM alpine:latest

# Runtime dependencies only:
#   tini            Reaps the child processes git leaves behind
#   ca-certificates TLS roots for outbound HTTPS calls
#   git             Downloads and updates NotEnoughUpdates-REPO over HTTPS
#   tzdata          Correct timezone handling in Fiber logs and Minecraft event schedules
#   zstd            Trains the Postgres store's dictionaries and recompresses its blobs at level 19
RUN apk --no-cache add ca-certificates git tini tzdata zstd

WORKDIR /app

COPY --from=builder /app/main    ./main
COPY --from=builder /app/assets  ./assets

# ── Go Runtime Tuning ─────────────────────────────────────────────────────────
#
# SKYCRYPT_MEMORY_LIMIT_GB=7
#             Go heap budget, leaving the rest of the 8 GiB for native memory,
#             stacks and buffers.
#
# GOGC=400    Collect when the heap has grown to five times what was live, instead of
#             twice. Memory is cheaper than CPU here: a profile page builds about 17%
#             faster than at 50. The memory limit above still applies, and makes Go
#             collect more often as a process gets close to it.
#
# The release is shown on the logs, traces and metrics in ClickStack. RELEASE_CHANNEL is "stable" (sky) or "beta"
# (cupcake). These change with every commit, so they come after the layers that don't.
ARG SOURCE_COMMIT=""
ARG RELEASE_VERSION=""
ARG RELEASE_CHANNEL=""
ENV SOURCE_COMMIT=$SOURCE_COMMIT \
    RELEASE_VERSION=$RELEASE_VERSION \
    RELEASE_CHANNEL=$RELEASE_CHANNEL \
    SKYCRYPT_MEMORY_LIMIT_GB=7 \
    GOGC=400

EXPOSE 8080

ENTRYPOINT ["/sbin/tini", "--"]
CMD ["./main"]
