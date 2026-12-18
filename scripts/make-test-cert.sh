#!/usr/bin/env bash
# Writes a self-signed certificate for localhost and 127.0.0.1 to certs/ (tls.crt, tls.key). For trying the receiver
# on one machine only; agents on other hosts need a certificate they trust (see the README).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
mkdir -p certs
openssl req -x509 -newkey rsa:2048 -nodes -keyout certs/tls.key -out certs/tls.crt -days 30 -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" 2>/dev/null
echo "wrote certs/tls.crt and certs/tls.key"
