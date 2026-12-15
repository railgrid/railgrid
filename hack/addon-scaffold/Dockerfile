# syntax=docker/dockerfile:1
#
# The add-on: one static binary. The image runs `addon run`, which installs
# the add-on's API into its workspace every time it starts and then serves it,
# so a new image is a new version of the API. The CRDs it installs and the
# pages it serves (portal/dist, built in the first stage) are embedded in the
# binary; the image carries nothing else.

FROM --platform=$BUILDPLATFORM docker.io/library/node:22-bookworm-slim AS portal

WORKDIR /portal
COPY portal/package.json portal/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY portal/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:{{GO_IMAGE_VERSION}} AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /workspace
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
COPY --from=portal /portal/dist/ ./portal/dist/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /addon .

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /addon /addon
# The verbs kcp forwards (PORT) and the metrics (RAILGRID_METRICS_LISTEN).
ENV PORT=8080
EXPOSE 8080 9090
# Numeric: the platform runs it with runAsNonRoot, which a named user
# cannot be checked against.
USER 65532:65532
# The binary is the entrypoint and `run` only the default command, so the
# railgrid operator can run `init` and `serve` as the container's args.
ENTRYPOINT ["/addon"]
CMD ["run"]
