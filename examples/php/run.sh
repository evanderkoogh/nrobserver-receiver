#!/usr/bin/env bash
# Runs a PHP app with the real New Relic PHP agent and streams its spans to the nrobserver receiver.
#
# What it needs on the machine: PHP 8.x with the pdo_sqlite and curl extensions, curl, and tar. It downloads the New
# Relic PHP agent (the same tarball New Relic publishes) and starts its daemon.
#
# The agent needs a New Relic collector to talk to before it sends anything. Spans never go to New Relic: they go to the
# receiver (the trace observer host). In the real mode everything else (metrics, errors, logs) goes to New Relic as usual.
#
#   examples/php/run.sh                                  # no New Relic account: stand-in collector
#   NEW_RELIC_LICENSE_KEY=<your key> examples/php/run.sh # your account: real collector, spans to the receiver
# OBSERVER_HOST and OBSERVER_PORT (default 127.0.0.1:4443) say where the receiver is.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../.." && pwd)
# Two modes, chosen by whether a licence key is set:
#   NEW_RELIC_LICENSE_KEY set     the agent talks to New Relic's real collector as usual; only its spans go to the receiver.
#   NEW_RELIC_LICENSE_KEY unset   no New Relic account needed: a stand-in collector (fake_collector.py) answers the agent's
#                                 handshake, and nothing is sent to New Relic.
# FAKE_COLLECTOR=1 forces the stand-in even when a key is set.
if [ -n "${FAKE_COLLECTOR:-}" ] || [ -z "${NEW_RELIC_LICENSE_KEY:-}" ]; then
  FAKE_COLLECTOR=1
  NEW_RELIC_LICENSE_KEY=0123456789abcdef0123456789abcdef01234567   # a placeholder; the stand-in accepts any key
  echo "mode: stand-in New Relic collector (no licence key set); nothing is sent to New Relic"
else
  FAKE_COLLECTOR=
  echo "mode: real New Relic collector (licence key set); only spans go to the receiver"
fi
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
api=$(php -r 'echo PHP_EXTENSION_DIR;' | xargs basename)          # e.g. 20240924 (Debian names it by API number)
case $api in 20[0-9][0-9][0-9][0-9][0-9][0-9]) ;; *) echo "PHP's extension directory is '$api', not an API number like 20240924; set NR_EXT=/path/to/newrelic-<api>.so" >&2; [ -n "${NR_EXT:-}" ] || exit 1 ;; esac
zts=$(php -r 'echo PHP_ZTS ? "-zts" : "";')
ext=${NR_EXT:-$nr/agent/$arch/newrelic-$api$zts.so}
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
# A daemon from an earlier run (for example one that was Ctrl-C'd) would hold the socket and ignore this run's agent.
if [ -S "$sock" ] && pgrep -f "newrelic-daemon.*$sock" >/dev/null 2>&1; then
  echo "a New Relic daemon from an earlier run is still using $sock; stopping it" >&2
  pkill -9 -f "newrelic-daemon.*$sock" || true
  sleep 1
fi
rm -f "$sock"
"$nr/daemon/newrelic-daemon.$arch" -f --address "$sock" --logfile "$work/daemon.log" --pidfile "$work/daemon.pid" ${daemon_args[@]+"${daemon_args[@]}"} >"$work/daemon.out" 2>&1 &
daemon=$!
web=
# The New Relic daemon ignores SIGTERM, so stop it with SIGKILL: a daemon left over from this run would still hold
# the socket the next run deletes, and the next run would send nothing.
cleanup() {
  kill $web $fake 2>/dev/null || true
  kill -9 $daemon 2>/dev/null || true
}
trap cleanup EXIT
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

# The server runs with -n (no system ini), so load the extensions the app needs. Where PHP has one built in, loading it
# again would fail, so only the missing ones are named.
exts=()
for e in pdo pdo_sqlite curl; do php -n -r "exit(extension_loaded('$e') ? 0 : 1);" || exts+=(-d "extension=$e"); done
PHP_CLI_SERVER_WORKERS=4 php -n ${exts[@]+"${exts[@]}"} -c "$work/php.ini" \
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
