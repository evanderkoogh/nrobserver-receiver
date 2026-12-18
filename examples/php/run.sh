#!/usr/bin/env bash
# Runs a PHP app with the real New Relic PHP agent and streams its spans to the nrobserver receiver.
#
# What it needs on the machine: PHP 8.x with the pdo_sqlite and curl extensions, curl, and tar. It downloads the New
# Relic PHP agent (the same tarball New Relic publishes) and starts its daemon.
#
# The agent also needs a New Relic collector to talk to. By default this talks to the real one, so set a real licence
# key. Spans do NOT go to New Relic: they go to the receiver (the trace observer host). Everything else (metrics,
# errors, logs) goes to New Relic as usual.
#
#   NEW_RELIC_LICENSE_KEY=<your key> OBSERVER_HOST=127.0.0.1 OBSERVER_PORT=4443 SSL_CERT_FILE=certs/tls.crt \
#     examples/php/run.sh
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../.." && pwd)
# FAKE_COLLECTOR=1 starts examples/php/fake_collector.py and points the agent at it, so the example runs without a New
# Relic account (and sends nothing to New Relic). Without it the agent talks to the real collector.
if [ -z "${FAKE_COLLECTOR:-}" ]; then : "${NEW_RELIC_LICENSE_KEY:?set NEW_RELIC_LICENSE_KEY to your New Relic licence key}"; fi
NEW_RELIC_LICENSE_KEY=${NEW_RELIC_LICENSE_KEY:-0123456789abcdef0123456789abcdef01234567}
OBSERVER_HOST=${OBSERVER_HOST:-127.0.0.1}
OBSERVER_PORT=${OBSERVER_PORT:-4443}
APP_NAME=${APP_NAME:-nrobserver-php-example}
VERSION=${NR_PHP_VERSION:-12.15.0.45}
work=${WORK_DIR:-$here/.work}
mkdir -p "$work"

arch=$(uname -m); case $arch in x86_64) arch=x64 ;; aarch64|arm64) arch=aarch64 ;; esac
tarball=newrelic-php5-$VERSION-linux.tar.gz
if [ ! -d "$work/newrelic-php5-$VERSION-linux" ]; then
  echo "downloading the New Relic PHP agent $VERSION"
  curl -fsSL "https://download.newrelic.com/php_agent/release/$tarball" -o "$work/$tarball"
  tar -xzf "$work/$tarball" -C "$work"
fi
nr=$work/newrelic-php5-$VERSION-linux
api=$(php -r 'echo PHP_EXTENSION_DIR;' | xargs basename)          # e.g. 20240924
zts=$(php -r 'echo PHP_ZTS ? "-zts" : "";')
ext=$nr/agent/$arch/newrelic-$api$zts.so
[ -f "$ext" ] || { echo "no agent build for PHP API $api$zts in $nr/agent/$arch"; ls "$nr/agent/$arch"; exit 1; }

fake=
daemon_args=()
collector_ini=
if [ -n "${FAKE_COLLECTOR:-}" ]; then
  [ -f "$root/certs/tls.crt" ] || "$root/scripts/make-test-cert.sh"
  mkdir -p "$work/collector"
  python3 "$here/fake_collector.py" 8443 "$root/certs/tls.crt" "$root/certs/tls.key" "$work/collector" >"$work/collector.out" 2>&1 &
  fake=$!
  collector_ini='newrelic.daemon.collector_host="localhost:8443"'
  daemon_args=(--cafile "$root/certs/tls.crt")
fi
# The daemon streams spans to the receiver itself and trusts only the system roots (and SSL_CERT_FILE). The test
# certificate is not one, so trust it for this run. With a real certificate on the receiver, leave this unset.
if [ -z "${SSL_CERT_FILE:-}" ] && [ -f "$root/certs/tls.crt" ] && [ "$OBSERVER_HOST" = 127.0.0.1 ]; then export SSL_CERT_FILE="$root/certs/tls.crt"; fi
sock=$work/nr.sock
rm -f "$sock"
"$nr/daemon/newrelic-daemon.$arch" -f --address "$sock" --logfile "$work/daemon.log" --pidfile "$work/daemon.pid" ${daemon_args[@]+"${daemon_args[@]}"} >"$work/daemon.out" 2>&1 &
daemon=$!
web=
trap 'kill $web $daemon $fake 2>/dev/null || true' EXIT
sleep 2

cat > "$work/php.ini" <<INI
extension=$ext
auto_prepend_file=$root/hooks/nr_service_prepend.php
newrelic.enabled=1
newrelic.license="$NEW_RELIC_LICENSE_KEY"
newrelic.appname="$APP_NAME"
newrelic.daemon.address="$sock"
newrelic.daemon.dont_launch=3
$collector_ini
newrelic.logfile="$work/agent.log"
newrelic.distributed_tracing_enabled=true
; every span goes to the receiver instead of New Relic's trace observer
newrelic.infinite_tracing.trace_observer.host="$OBSERVER_HOST"
newrelic.infinite_tracing.trace_observer.port=$OBSERVER_PORT
INI

PHP_CLI_SERVER_WORKERS=4 php -n -d extension=pdo -d extension=pdo_sqlite -d extension=curl -c "$work/php.ini" \
  -S 127.0.0.1:5003 -t "$here/app" >"$work/app.log" 2>&1 &
web=$!
sleep 3
echo "app on http://127.0.0.1:5003 (agent app name: $APP_NAME). Sending load for ${DURATION:-20}s; Ctrl-C to stop."
end=$((SECONDS+${DURATION:-20}))
while [ $SECONDS -lt $end ]; do
  curl -fsS http://127.0.0.1:5003/work >/dev/null || true
  curl -sS http://127.0.0.1:5003/boom >/dev/null || true
  sleep 0.3
done
echo "done. agent log: $work/agent.log  daemon log: $work/daemon.log"
