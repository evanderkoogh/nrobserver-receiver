#!/usr/bin/env bash
# Sends a few spans of a recorded Python, Go and PHP agent transaction to a running receiver (no New Relic agent
# needed) and prints what the Collector's debug exporter shows. Needs: the Collector running with examples/collector.yaml
# (cert and key paths adjusted), and Go. Usage: scripts/smoke.sh [host:port] [ca.crt]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
go run ./cmd/smoke "${1:-127.0.0.1:4443}" "${2:-}"
