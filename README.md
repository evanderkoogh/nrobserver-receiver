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

## Try it in two minutes (no agent needed)

You need Go 1.27 and `openssl`.

```bash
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

You need PHP 8 with `pdo_sqlite` and `curl`, plus `curl` and `tar` (the script downloads New Relic's PHP agent), and the
receiver running as above.

```bash
# the receiver, as in the quick start (certs/ and build/ exist)
build/otelcol-nrobserver --config /tmp/collector.yaml

# in another terminal:
examples/php/run.sh                                    # no licence key: a stand-in collector, nothing goes to New Relic
NEW_RELIC_LICENSE_KEY=<your key> examples/php/run.sh   # a licence key: your account; only the spans go to the receiver
```

The script picks the mode from whether `NEW_RELIC_LICENSE_KEY` is set and prints which one it chose (`FAKE_COLLECTOR=1`
forces the stand-in even with a key set). The PHP agent has to complete a handshake with a collector before it sends
anything, including the spans to the receiver, and it has no offline mode. With no key the script therefore starts
[`fake_collector.py`](examples/php/fake_collector.py), a small stand-in for **New Relic's** agent collector (not the
OpenTelemetry Collector): it answers the handshake with the minimum the agent accepts and stores nothing.

In a run with the stand-in collector (one 12 second run, PHP 8.4, agent 12.15.0.45) the Collector printed 186 spans
under `service.name` `nrobserver-php-example`, with `db.system.name` `sqlite`, `http.response.status_code` 200 and 30
error spans carrying an `exception` event. With a licence key the script reaches New Relic's real collector (a made-up key got `401 Authentication failure`), but a
run with a valid key has **not** been done.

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
| processors | `batch`, `memory_limiter`, `resource`, `attributes`, `transform` |
| exporters | `otlp_grpc`, `otlp_http`, `debug`, `file` |

No connectors, extensions or other receivers. [`examples/collector.yaml`](examples/collector.yaml) uses `memory_limiter`,
`resource` and `batch`. Add components by editing [`builder-config.yaml`](builder-config.yaml) (one `gomod:` line per
component) and running the script again. The script needs the Collector builder at exactly v0.167.0 and says so if it
finds another:

```bash
go install go.opentelemetry.io/collector/cmd/builder@v0.167.0
```

**2. Add the receiver to your own builder config.** If you already build a Collector with `ocb`, add this to the
`receivers:` list of your manifest:

```yaml
receivers:
  - gomod: github.com/evanderkoogh/nrobserver-receiver v0.0.0
    import: github.com/evanderkoogh/nrobserver-receiver
    name: nrobserverreceiver
    path: /path/to/a/checkout/of/this/repo      # until it is tagged, point at a checkout
```

then run `builder --config your-manifest.yaml`. This works: a manifest with the OTLP receiver, `nrobserver`, the batch
and `tail_sampling` processors and the debug exporter built into a 66 MB Collector that lists all of them (checked at
0.167.0). The `import:` and `name:` lines are needed: the module path ends in `nrobserver-receiver`, which is not a
valid Go package name, so the builder cannot pick one itself.

**Versions.** This repo is written and tested against Collector **0.167.0** (the current release). Use the same builder
version, and the same version for the other components, with one trap: not every module has a `v0.167.0`. Some moved
to a stable `v1.x` tag in the same release, and the builder fails with "unknown revision" if you write `v0.167.0` for
them. In this repo's [`builder-config.yaml`](builder-config.yaml) `transformprocessor` is `v1.6.0`; in the example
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

A span from a New Relic agent does not say which application sent it: the application name, host and entity ID travel
on the agent's separate connection to New Relic, which this receiver never sees. So **your application has to name
itself**, with a custom attribute called `service` on its transaction. Without it every span comes out as `unnamed`
(the `service_name` setting).

The agent puts the attribute on the transaction's entry span. The receiver reads it there, gives every span of that
process the `service.name` it holds, removes the attribute, and remembers the name by the agent's run token.

- **At least one tagged entry span per agent run is the minimum.** Until the first one arrives, a run's spans wait up to
  `transaction_wait` (5 s) and then go out under `service_name`.
- **Tag every transaction, if you can.** Then the name is known from the first request and survives an agent reconnect
  (which issues a new run token) or a receiver restart.
- **Every service in a distributed trace must tag its own entry span.** The attribute names only the service of its own
  process; a downstream service that sets nothing falls back to `service_name`.
- The agents' own configuration cannot do it: `labels` and similar settings go to New Relic's collector and never reach
  this stream.

### Add it to your application

Pick your agent. In each case the name is **your service's name**; the hooks below read it from the agent's own
`app_name` setting (`entity.name`), so you do not type it twice. That value is empty until the agent has connected, so a
process's first requests may be named by `service_name` instead.

**PHP**: no application change. Point `auto_prepend_file` in `php.ini` at
[`hooks/nr_service_prepend.php`](hooks/nr_service_prepend.php), which calls `newrelic_add_custom_parameter` before every
request. This is what [`examples/php`](examples/php) does (see its `run.sh`: `auto_prepend_file=.../nr_service_prepend.php`);
the example app itself contains no New Relic calls. `auto_prepend_file` is per directory or per FPM pool, so a host with
several applications needs it set for each.

```php
// hooks/nr_service_prepend.php, the whole hook
$md = newrelic_get_linking_metadata();
if (!empty($md['entity.name'])) { newrelic_add_custom_parameter('service', $md['entity.name']); }
```

**Python (Flask)**: load [`hooks/nr_service_hook.py`](hooks/nr_service_hook.py) in the same process as the agent, for
example `import nr_service_hook` in your entry file after the agent initialises. It wraps Flask's request dispatch and
calls `newrelic.agent.add_custom_attribute('service', ...)` for each request. Another framework needs its own wrap point
(for Django or FastAPI, wrap their request handler the same way); **only Flask was tried**, and only by importing the
module next to the agent at start-up, not through `sitecustomize` or the agent's own import hooks.

```python
# or, without the hook: one line wherever you handle a request
import newrelic.agent
newrelic.agent.add_custom_attribute("service", "checkout")
```

**Go**: one line in the middleware around your routes (the agent has no hook that runs for every transaction). Tried
inside the handlers of a test app, not in a shared middleware:

```go
txn := newrelic.FromContext(r.Context())
txn.AddAttribute("service", "checkout")
```

**Ruby, Node, Java, .NET**: each agent has a custom attribute call (`add_custom_attributes`, `addCustomAttribute`,
`NewRelic.addCustomParameter`, ...). I did not try any of them, so I cannot say the attribute lands on the entry span
there.

None of these is a great option: each is a change to how you deploy or to your code.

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
- One service per agent process (the name is cached per agent run).
- No host name, entity GUID or New Relic `app_name` on the spans: the agents do not send them on this stream.
- A run's first spans wait up to `transaction_wait` (5 s) for an entry span, then go out under `service_name`.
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
    service_attribute: service   # the custom attribute that names the service
    service_name: unnamed        # fallback
    transaction_wait: 5s         # how long a run's first spans wait for an entry span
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
