# syntax=docker/dockerfile:1
#
# servonet device plugin — exposes /dev/accel (RK3588 NPU) and /dev/dvb
# (DVB adapters) to Kubernetes pods as schedulable extended resources
# (servonet/accel, servonet/dvb) so workloads can drop privileged: true.
#
# Built by .github/workflows/device-plugin.yaml on GitHub's native arm64
# runner (the servonet nodes are linux/arm64).
#
# See main.go for the protocol details and containers/device-plugin/README.md
# for usage.

ARG GO_VERSION=1.27
ARG BASE=alpine:3.25

# ---- build ------------------------------------------------------------------
FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/device-plugin .

# ---- runtime ----------------------------------------------------------------
# No shell utilities needed; alpine kept only for debugging ergonomics.
FROM ${BASE}
COPY --from=build /out/device-plugin /device-plugin
ENTRYPOINT ["/device-plugin"]