#!/usr/bin/env bash
# Build the prototype Collector for this machine: scripts/build-collector.sh [arch]
# Needs ocb v0.162.0 (go install go.opentelemetry.io/collector/cmd/builder@v0.162.0).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
PATH="$(go env GOBIN):$(go env GOPATH)/bin:$PATH"
builder --config builder-config.yaml --skip-compilation
(cd build && CGO_ENABLED=0 GOOS="$(go env GOOS)" GOARCH="${1:-$(go env GOARCH)}" go build -trimpath -o otelcol-nrobserver .)
