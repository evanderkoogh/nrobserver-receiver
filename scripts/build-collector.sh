#!/usr/bin/env bash
# Builds the Collector this repo ships (the nrobserver receiver plus the processors and exporters in
# builder-config.yaml) for this machine: scripts/build-collector.sh [arch]
# Needs the Collector builder v0.167.0: go install go.opentelemetry.io/collector/cmd/builder@v0.167.0
# (another version builds a different Collector than builder-config.yaml and go.mod are written for).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
PATH="$(go env GOBIN):$(go env GOPATH)/bin:$PATH"
v=$(builder version 2>&1 | grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)
if [ "$v" != "v0.167.0" ]; then
  echo "the Collector builder is '${v:-not installed}'; this repo needs v0.167.0:" >&2
  echo "  go install go.opentelemetry.io/collector/cmd/builder@v0.167.0" >&2
  exit 1
fi
builder --config builder-config.yaml --skip-compilation
(cd build && CGO_ENABLED=0 GOOS="$(go env GOOS)" GOARCH="${1:-$(go env GOARCH)}" go build -trimpath -o otelcol-nrobserver .)
