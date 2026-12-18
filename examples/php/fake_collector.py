#!/usr/bin/env python3
"""A stand-in for New Relic's agent collector, for trying the receiver without a New Relic account. It answers the
handshake the PHP agent needs (preconnect, connect) with the minimum, accepts every data call and writes each request
to <outdir>. It is NOT New Relic: nothing is stored or analysed.

Usage: fake_collector.py <port> <certfile> <keyfile> <outdir>
Each request is written to <outdir>/<seq>-<method>.json with the query string,
selected headers and the decoded JSON body. Replies are the minimum the agents accept.
"""
import os, gzip, http.server, json, ssl, sys, zlib, pathlib, itertools, threading

port, certfile, keyfile, outdir = int(sys.argv[1]), sys.argv[2], sys.argv[3], pathlib.Path(sys.argv[4])
outdir.mkdir(parents=True, exist_ok=True)
seq = itertools.count(1)
lock = threading.Lock()

CONNECT_REPLY = {
    "agent_run_id": "capture-run-1",
    "entity_guid": "MTIzNDU2fEFQTXxBUFBMSUNBVElPTnwx",
    "messages": [{"level": "INFO", "message": "capture server"}],
    "data_report_period": 60,
    "collect_traces": True, "collect_errors": True, "collect_error_events": True,
    "collect_analytics_events": True, "collect_custom_events": True, "collect_span_events": True,
    "sampling_target": int(os.environ.get("SAMPLING_TARGET", 10)), "sampling_target_period_in_seconds": 60,
    "max_payload_size_in_bytes": 1000000,
    "event_harvest_config": {"report_period_ms": 60000, "harvest_limits": {
        "analytic_event_data": 10000, "custom_event_data": 30000, "error_event_data": 100,
        "span_event_data": int(os.environ.get("SPAN_LIMIT", 2000)), "log_event_data": 10000}},
    "span_event_harvest_config": {"report_period_ms": 60000, "harvest_limit": int(os.environ.get("SPAN_LIMIT", 2000))},
    "apdex_t": 0.5,
    "transaction_tracer.enabled": True, "transaction_tracer.record_sql": "obfuscated",
    "slow_sql.enabled": True, "error_collector.enabled": True,
    "distributed_tracing.enabled": True, "span_events.enabled": True,
    "browser_key": "", "js_agent_loader": "", "application_id": "1",
    "trusted_account_ids": [1], "trusted_account_key": "1", "account_id": "1",
    "primary_application_id": "1",
    "url_rules": [], "metric_name_rules": [], "transaction_name_rules": [], "transaction_segment_terms": [],
}

def decode(body, enc):
    if enc == "gzip":
        body = gzip.decompress(body)
    elif enc == "deflate":
        body = zlib.decompress(body)
    return body.decode("utf-8", "replace")

class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def _handle(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        path, _, qs = self.path.partition("?")
        q = dict(p.split("=", 1) for p in qs.split("&") if "=" in p)
        method = q.get("method", "unknown")
        text = decode(raw, self.headers.get("Content-Encoding", "")) if raw else ""
        try: body = json.loads(text) if text else None
        except Exception: body = text
        with lock:
            i = next(seq)
        rec = {"path": path, "query": {k: ("<redacted>" if k == "license_key" else v) for k, v in q.items()},
               "headers": {k: v for k, v in self.headers.items() if k.lower() in ("content-encoding", "content-type", "user-agent", "x-license-key", "x-run-token", "accept-encoding", "x-newrelic-agent-run-id")},
               "body": body}
        (outdir / f"{i:03d}-{method}.json").write_text(json.dumps(rec, indent=1))
        if method == "preconnect":
            # Go agents use redirect_host verbatim (host:port); the others append the configured port.
            rh = os.environ.get("REDIRECT_HOST", "localhost")
            host = f"{rh}:{port}" if "NewRelic-Go" in self.headers.get("User-Agent", "") else rh
            ret = {"redirect_host": host}  # a present-but-empty security_policies makes the Go agent refuse to connect
        elif method == "connect":
            ret = CONNECT_REPLY
        elif method in ("agent_settings",):
            ret = []
        else:
            ret = None
        out = json.dumps({"return_value": ret}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)
    do_POST = do_GET = do_PUT = _handle

srv = http.server.ThreadingHTTPServer((os.environ.get("BIND", "127.0.0.1"), port), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(certfile, keyfile)
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
print("listening", port, flush=True)
srv.serve_forever()
