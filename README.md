# nrobserver-receiver

An OpenTelemetry Collector receiver that takes the place of New Relic's Infinite Tracing **trace observer**. A New
Relic agent (PHP, Python and Go were tested) that has its trace observer host pointed at this receiver streams **every
span** to it over gRPC, and the receiver hands them to the Collector as OpenTelemetry traces. From there any exporter
works: OTLP to Honeycomb, a tail sampler such as Refinery, or another backend.

It is a **prototype**. Read [What works and what does not](#what-works-and-what-does-not) before you rely on it.

```
New Relic agent --(HTTPS, as today)--> New Relic collector   (metrics, errors, logs, transaction events: unchanged)
       |
       +--(gRPC, all spans)--> nrobserver receiver --> Collector --> your exporters
```

Only the **spans** move. The agent keeps talking to New Relic for everything else, exactly as it does now, because
the trace observer host is a separate setting from the collector host.

## Try it (no agent needed)

You need Go 1.27.2 or newer (`go.mod` says `go 1.27.2`) and `openssl`. The build takes about a minute and a half and
writes a 70 MB binary. Run everything from the root of a checkout of this repo:

```bash
git clone https://github.com/evanderkoogh/nrobserver-receiver && cd nrobserver-receiver
go install go.opentelemetry.io/collector/cmd/builder@v0.167.0     # the Collector builder (this exact version)
scripts/build-collector.sh                                        # writes build/otelcol-nrobserver
scripts/make-test-cert.sh                                         # a self-signed cert for localhost

# in one terminal: run the Collector (the example config prints every span)
sed "s|/certs/|$PWD/certs/|; s|0.0.0.0:4443|127.0.0.1:4443|" examples/collector.yaml > /tmp/collector.yaml
build/otelcol-nrobserver --config /tmp/collector.yaml

# in another: stream recorded agent spans (a Python, a Go and a PHP transaction) to it
go run ./cmd/smoke 127.0.0.1:4443 certs/tls.crt
```

The Collector prints three traces, one per agent, with `service.name` `demo-python`, `demo-go` and `demo-php`. The
spans in `testdata/` were recorded from real agents.

## Try it with a real PHP agent

[`examples/php/`](examples/php) runs a small PHP app (a database query, a call to a second route of itself, and a route
that throws) under the real New Relic PHP agent, with its trace observer pointed at the receiver. The app has **no New
Relic calls**: the service name comes from the `auto_prepend_file` hook.

You need `php` 8 with the `pdo`, `pdo_sqlite` and `curl` extensions, plus `curl`, `tar`, `python3` (for the stand-in
collector) and `openssl` (for the test certificate). On Debian that is
`apt install php-cli php-curl php-sqlite3 python3 openssl`. The script downloads New Relic's PHP agent (about 130 MB
unpacked, into `examples/php/.work/`, which is git-ignored) and needs a build of it for your PHP's API version
(PHP 8.4 on x64 was tried; it picks the file by name, so another PHP or arm64 may find none). The receiver must be
running, as in the quick start.

```bash
# the receiver, as in the quick start (certs/ and build/ exist)
build/otelcol-nrobserver --config /tmp/collector.yaml

# in another terminal:
examples/php/run.sh                                    # no licence key: a stand-in collector, nothing goes to New Relic
NEW_RELIC_LICENSE_KEY=<your key> examples/php/run.sh   # a licence key: your account; only the spans go to the receiver
```

The script sends load for 20 seconds and stops (`DURATION=60` for longer), using ports 5003 (the app) and 8443 (the
stand-in collector). It picks the mode from whether `NEW_RELIC_LICENSE_KEY` is set and prints which one it chose
(`FAKE_COLLECTOR=1` forces the stand-in even with a key set). Other settings: `OBSERVER_HOST` and `OBSERVER_PORT` (where
the receiver is, default 127.0.0.1:4443), `APP_NAME`, `NR_PHP_VERSION` and `WORK_DIR`. Rerunning is safe: it stops any
New Relic daemon left over from an earlier run. The PHP agent has to complete a handshake with a collector before it sends
anything, including the spans to the receiver, and it has no offline mode. With no key the script therefore starts
[`fake_collector.py`](examples/php/fake_collector.py), a small stand-in for **New Relic's** agent collector (not the
OpenTelemetry Collector): it answers the handshake with the minimum the agent accepts and stores nothing.

What to expect: roughly 15 spans a second under `service.name` `nrobserver-php-example` (a 20 second run gave 320 spans,
PHP 8.4, agent 12.15.0.45), with `db.system.name` `sqlite`, `http.response.status_code` 200, and error spans from the
route that throws, each carrying an `exception` event. With a licence key the script reaches New Relic's real collector (a made-up key got `401 Authentication failure`), but a
run with a valid key has **not** been done.

If no spans arrive, read `examples/php/.work/daemon.log`: it is the only place a connection or certificate error shows
up (for example `x509: certificate signed by unknown authority`). `examples/php/.work/agent.log` has the agent's side.

The PHP daemon dials the receiver itself and trusts only the system certificate store, so for the self-signed test
certificate the script sets `SSL_CERT_FILE` to `certs/tls.crt` (checked: without it the daemon cannot connect and no
spans arrive). With a real certificate on the receiver, nothing needs setting.

## Build your own Collector

The receiver is compiled into a Collector, so it cannot be dropped into an existing binary. Two ways to get one that
has it.

**1. Use this repo's build** (the quick start). `scripts/build-collector.sh` writes `build/otelcol-nrobserver`
(about 71 MB, Collector 0.167.0). It contains the `nrobserver` receiver and:

| | |
|---|---|
| processors | `memory_limiter`, `resource`, `attributes`, `transform`, `batch` (deprecated) |
| exporters | `otlp_grpc`, `otlp_http`, `debug`, `file` |

The `batch` processor is deprecated in 0.167.0 and logs a warning on start if a pipeline uses it. Batch in the exporter
instead (`sending_queue: batch: {}` on `otlp_http`, as the commented block in the example config shows); the processor is
left in the build only for pipelines that still need it.

No connectors, extensions or other receivers. [`examples/collector.yaml`](examples/collector.yaml) uses `memory_limiter`
and `resource`. Add components by editing [`builder-config.yaml`](builder-config.yaml) (one `gomod:` line per
component) and running the script again. The script needs the Collector builder at exactly v0.167.0 and says so if it
finds another:

```bash
go install go.opentelemetry.io/collector/cmd/builder@v0.167.0
```

**2. Add the receiver to your own builder config.** If you already build a Collector with `ocb`, add the first entry
under `receivers:` in your manifest. A complete, working manifest looks like this (builder v0.167.0):

```yaml
dist:
  name: my-collector
  output_path: ./_build
  version: 0.167.0

receivers:
  - gomod: github.com/evanderkoogh/nrobserver-receiver v0.0.0
    import: github.com/evanderkoogh/nrobserver-receiver
    name: nrobserverreceiver
    path: /path/to/a/checkout/of/this/repo      # until it is tagged, point at a checkout
  - gomod: go.opentelemetry.io/collector/receiver/otlpreceiver v1.73.0

processors:
  - gomod: github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor v0.167.0

exporters:
  - gomod: go.opentelemetry.io/collector/exporter/debugexporter v0.167.0
  - gomod: go.opentelemetry.io/collector/exporter/otlphttpexporter v0.167.0
```

then `builder --config your-manifest.yaml`, then `cd _build && go build -o my-collector .`. That manifest builds a
67 MB Collector that lists `nrobserver` and `otlp` under receivers, `tail_sampling`, `debug` and `otlp_http`. The `import:` and `name:` lines are needed: the module path ends in `nrobserver-receiver`, which is not a
valid Go package name, so the builder cannot pick one itself.

**Versions.** This repo is written and tested against Collector **0.167.0** (the current release). Use the same builder
version, and the same version for the other components, with one trap: not every module has a `v0.167.0`. Some moved
to a stable `v1.x` tag in the same release, and the builder fails with "unknown revision" if you write `v0.167.0` for
them. In this repo's [`builder-config.yaml`](builder-config.yaml) `transformprocessor` is `v1.6.0`; in the manifest
above `otlpreceiver` is `v1.73.0`. The versions each component should use are in the
[contrib manifest](https://github.com/open-telemetry/opentelemetry-collector-releases/blob/main/distributions/otelcol-contrib/manifest.yaml)
for the same release. Building the receiver into a different Collector version is **untested**.

**Starting from the contrib distribution.** The usual route is that manifest with the receiver added as above, but this
is **untested**. It has about 250 components, so it needs a lot of memory to compile (a 4 CPU machine ran out), and its
`obi` component needs a source download step that only the releases repository has, so remove that line. A smaller
manifest that lists only the components you use, as in the example above, builds fine.

## Point a New Relic agent at it

Set the agent's trace observer host and port to the receiver. Leave everything else as it is.

| Agent | Setting |
|---|---|
| PHP | `newrelic.infinite_tracing.trace_observer.host` and `.port` in php.ini (also needs `newrelic.distributed_tracing_enabled=true`) |
| Python | `infinite_tracing.trace_observer_host` and `_port` in newrelic.ini (needs `pip install newrelic[infinite-tracing]`, the `grpc` package, or the agent silently falls back to normal sampling) |
| Go | `cfg.InfiniteTracing.TraceObserver.Host` and `.Port` |

The agents dial the observer over **TLS** with the **system certificate store**, so give the receiver a certificate for
the host name they use that those hosts trust (a real CA, or add yours to the host's trust store; for Go and the PHP
daemon `SSL_CERT_FILE` works, for Python `GRPC_DEFAULT_SSL_ROOTS_FILE_PATH`). Go skips TLS for the host `localhost`.

With the observer set, the agent builds and sends a span for **every** transaction, not only the ones its own sampler
would keep, including spans it marked `sampled=false`, and it stops sending spans to New Relic's collector. So New
Relic itself no longer receives spans from that agent, unless you forward them (below).

## Naming the service

A span from a New Relic agent does not say which application sent it, so **your application has to name itself**, with
a custom attribute called `service` (the `service_attribute` setting) on a span. Without it every span comes out as
`unnamed` (the `service_name` setting).

**How the receiver uses it.** It takes the **first** `service` value it sees on any span of an agent run, uses that as
the `service.name` for every span of the run, and ignores later values. It removes the attribute from the span. A run
is one agent process, identified by the agent's run token, so a process has one service name.

**Where to set it.** Set it somewhere that is sent frequently, such as middleware that runs on every HTTP request, so the
name arrives with the first spans. Until a run's first tagged span arrives, its spans are held for up to
`transaction_wait` (5 s) and then sent under `service_name`. A name set only on a rarely used code path leaves a run
unnamed until that path runs, and an agent reconnect (which starts a new run) or a receiver restart starts the wait
again. Every service in a distributed trace must set its own, since a name applies to its own process only.

### Add it to your application

In each case use your service's name. The PHP and Python hooks below read it from the agent's own `app_name`
(`entity.name`), so you do not type it twice; that value is empty until the agent has connected, so a process's first
requests may be named by `service_name` instead.

**PHP**: no application change. Point `auto_prepend_file` in `php.ini` at
[`hooks/nr_service_prepend.php`](hooks/nr_service_prepend.php), which runs before every request. This is what
[`examples/php`](examples/php) does; the example app itself has no New Relic calls. `auto_prepend_file` is per directory
or per FPM pool, so a host with several applications needs it set for each.

```php
$md = newrelic_get_linking_metadata();
if (!empty($md['entity.name'])) { newrelic_add_custom_parameter('service', $md['entity.name']); }
```

**Python**: in middleware or a request hook:

```python
import newrelic.agent
newrelic.agent.add_custom_attribute("service", "checkout")
```

[`hooks/nr_service_hook.py`](hooks/nr_service_hook.py) does this for Flask by wrapping its request dispatch, loaded next
to the agent.

**Go**: in middleware around your routes:

```go
newrelic.FromContext(r.Context()).AddAttribute("service", "checkout")
```

**Ruby, Node, Java, .NET**: each agent has a custom attribute call (`add_custom_attributes`, `addCustomAttribute`,
`NewRelic.addCustomParameter`, ...). Use it the same way.

The agents' own configuration cannot do this: `labels` and similar settings go to New Relic's collector and never reach
this stream.

## What it produces

Names are OpenTelemetry's only where the values match what native OpenTelemetry instrumentation would produce;
everything else keeps New Relic's name under a `newrelic.` prefix, so a difference is visible.

| New Relic | OpenTelemetry |
|---|---|
| `http.statusCode`, `request.method`, `http.url`, `http.method` | `http.response.status_code`, `http.request.method`, `url.full` |
| `db.statement`, `db.collection`, `db.operation`, `db.instance` | `db.query.text`, `db.collection.name`, `db.operation.name`, `db.namespace` |
| database product (`Postgres`, `SQLite`, `MySQL`, ...) | `db.system.name` (`postgresql`, `sqlite`, `mysql`, ...) from an exact table |
| `error.class`, `error.message` | status `ERROR` and an `exception` event |
| entry span | kind `SERVER` (the wire has no server kind); `http` and `datastore` spans: `CLIENT` |
| trace, span and parent ids | as sent; the PHP agent's 16-character trace ids are zero-padded to 32 |
| span name | **as New Relic names it** (`Function/__main__:work`, `WebTransaction/Uri/index.php`), not `GET /route` |
| `sampled`, `priority`, `transaction.name`, everything else | `newrelic.<name>` |

## What works and what does not

**Tested** (one short run each, 2026-12-16, against a stand-in for New Relic's collector, not New Relic): the PHP
12.15, Python 14.4 and Go 3.46 agents, each running a small web app for about 15 seconds (145 spans from PHP,
240 from Go, 1,591 from Python). Every span arrived, with its parent links intact, under the service its application
named. `testdata/` holds one recorded transaction per agent (26, 4 and 5 spans); the unit tests and the smoke command
use those.

**Not tested**
- Against a real New Relic account, or New Relic's own trace observer. How the real observer answers a bad licence key,
  or what it requires of a span, is unknown. The receiver answers every message with a `RecordStatus` and never returns
  `UNIMPLEMENTED` (an agent would then switch its observer off for good).
- Java, Node, Ruby and .NET agents. They use the same protocol, but none was run.
- Load. An agent drops spans when its queue fills (about 10,000, or 100,000 for the PHP daemon), so a slow receiver
  loses spans rather than slowing the application.
- Forwarding to New Relic as well. Spans that reach this receiver do not reach New Relic, so New Relic's trace views
  lose them for those services. Metrics, errors and logs are unaffected.

**Limits**
- One service per agent process: the first name wins (see above).
- No host name, entity GUID or New Relic `app_name` on the spans: the agents do not send them on this stream.
- A run's first spans wait up to `transaction_wait` (5 s) for a span that carries the service name, then go out under `service_name`.
- The agent may need the terms of your New Relic agreement checked: the PHP agent's own documentation describes
  overriding its collector host as something to do on New Relic support's instruction. The trace observer host is a
  documented, separate setting.

## Configuration

```yaml
receivers:
  nrobserver:
    endpoint: 0.0.0.0:4443
    cert_file: /certs/tls.crt
    key_file: /certs/tls.key
    service_attribute: service   # the custom attribute that names the service; the first value per run wins
    service_name: unnamed        # fallback
    transaction_wait: 5s         # how long a run's first spans wait for a tagged span
    run_ttl: 1h                  # how long a run's service name is remembered after its last span
    max_runs: 10000              # bound on remembered runs, least recently used first
    prefix: newrelic.            # prefix for New Relic fields with no OpenTelemetry equivalent
```

## Layout

| Path | |
|---|---|
| `receiver.go`, `runcache.go`, `config.go`, `factory.go` | the receiver and its per-run service-name cache |
| `translate.go` | New Relic span to OpenTelemetry span |
| `internal/nrtrace/` | the trace observer gRPC service, generated from `v1.proto` (copied from `newrelic/go-agent`, Apache-2.0) |
| `testdata/` | spans recorded from real PHP, Python and Go agents |
| `cmd/smoke/` | streams the recorded spans to a running receiver |
| `examples/php/` | a PHP app, a script that runs it under the real PHP agent, and a stand-in New Relic collector |
| `hooks/` | per-request hooks that name the service |

`go test ./...` runs the unit tests, which use the recorded spans.

## Licence

Apache-2.0. `internal/nrtrace/v1.proto` is copied from New Relic's `go-agent` repository (Apache-2.0).
