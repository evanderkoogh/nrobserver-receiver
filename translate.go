package nrobserverreceiver

import (
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/evanderkoogh/nrobserver-receiver/internal/nrtrace"
)

// Names New Relic agents put on spans, and where each goes. Decision 0001: a name is OTel-native only when its
// values and semantics match what native OTel instrumentation produces; every other New Relic attribute keeps
// its own name under the prefix, so a difference is visible.
//
// Matching, verified against the captured payloads (Python, Go, PHP agents) and the semconv definitions:
//
//	http.statusCode   int, the response status        == http.response.status_code
//	request.method    string, the HTTP method          == http.request.method
//	http.url          string, full URL of a call       == url.full
//	http.method       string, method of a call         == http.request.method
//	db.statement      string, the query text == db.query.text. The test apps used placeholders, so whether the
//	                  agents redact literal values in span statements was not checked
//	error.class/error.message                          == exception.type / exception.message (as an event)
var renamed = map[string]string{
	"http.statusCode": "http.response.status_code",
	"request.method":  "http.request.method",
	"http.method":     "http.request.method",
	"http.url":        "url.full",
	"db.statement":    "db.query.text",
	"db.collection":   "db.collection.name",
	"db.operation":    "db.operation.name",
	"db.instance":     "db.namespace",
	"server.address":  "server.address",
}

// dbSystem maps the product names New Relic agents use (Go `DatastoreProduct`, the Python and PHP agents' database
// product) to the semconv v1.43.0 `db.system.name` value for the same product. Products with no semconv value
// (Aerospike, Neptune, Riak, Snowflake, Solr, Tarantool, VoltDB) are not listed and keep their name under the prefix.
var dbSystem = map[string]string{
	"Cassandra": "cassandra", "CouchDB": "couchdb", "Derby": "derby", "DynamoDB": "aws.dynamodb",
	"Elasticsearch": "elasticsearch", "Firebird": "firebirdsql", "IBMDB2": "ibm.db2", "Informix": "ibm.informix",
	"Memcached": "memcached", "MongoDB": "mongodb", "MSSQL": "microsoft.sql_server", "MySQL": "mysql",
	"Oracle": "oracle.db", "Postgres": "postgresql", "Redis": "redis", "SQLite": "sqlite",
}

// dropped: duplicates of something already on the span, or New Relic bookkeeping with no value outside New Relic.
var dropped = map[string]bool{
	"type": true, "traceId": true, "guid": true, "parentId": true, "transactionId": true, "timestamp": true, "duration": true,
	"name": true, "span.kind": true, "category": true, "sampled": true, "priority": true, "nr.entryPoint": true,
	"error.class": true, "error.message": true, "error.expected": true, "db.system": true,
}

func attrValue(v *nrtrace.AttributeValue) (any, bool) {
	switch x := v.GetValue().(type) {
	case *nrtrace.AttributeValue_StringValue:
		return x.StringValue, true
	case *nrtrace.AttributeValue_BoolValue:
		return x.BoolValue, true
	case *nrtrace.AttributeValue_IntValue:
		return x.IntValue, true
	case *nrtrace.AttributeValue_DoubleValue:
		return x.DoubleValue, true
	}
	return nil, false
}

func put(m pcommon.Map, k string, v any) {
	switch x := v.(type) {
	case string:
		m.PutStr(k, x)
	case bool:
		m.PutBool(k, x)
	case int64:
		m.PutInt(k, x)
	case float64:
		m.PutDouble(k, x)
	}
}

// traceID turns a New Relic trace id into 16 bytes. Python and Go send 32 hex characters; the PHP agent sends 16
// for traces it started and left-pads them to 32 only in the traceparent header, so pad here the same way.
func traceID(s string) (pcommon.TraceID, bool) {
	if len(s) < 32 {
		s = strings.Repeat("0", 32-len(s)) + s
	}
	var id pcommon.TraceID
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return id, false
	}
	copy(id[:], b)
	return id, true
}

func spanID(s string) pcommon.SpanID {
	var id pcommon.SpanID
	if b, err := hex.DecodeString(s); err == nil && len(b) == 8 {
		copy(id[:], b)
	}
	return id
}

// The Python agent copies spans with values that are already AttributeValue messages and wraps them in str() a
// second time, so `category` on http and datastore spans arrives as the text `string_value: "http"\n`.
var pyWrapped = regexp.MustCompile(`^string_value: "(.*)"\s*$`)

func agentOrEmpty(in *nrtrace.Span, k string) (string, bool) {
	if v, ok := in.GetAgentAttributes()[k]; ok {
		return v.GetStringValue(), true
	}
	return "", false
}

func strIntrinsic(in map[string]*nrtrace.AttributeValue, k string) string {
	v, ok := in[k]
	if !ok {
		return ""
	}
	s := v.GetStringValue()
	if m := pyWrapped.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

// category/entry-point to span kind. The wire has no server kind: the entry span of a transaction is the server span.
func kind(in map[string]*nrtrace.AttributeValue) ptrace.SpanKind {
	if v, ok := in["nr.entryPoint"]; ok && v.GetBoolValue() {
		return ptrace.SpanKindServer
	}
	switch strIntrinsic(in, "span.kind") {
	case "client":
		return ptrace.SpanKindClient
	case "server":
		return ptrace.SpanKindServer
	case "producer":
		return ptrace.SpanKindProducer
	case "consumer":
		return ptrace.SpanKindConsumer
	}
	return ptrace.SpanKindInternal
}

// fill writes one New Relic span onto an OTel span. It returns false when the span has no usable trace id.
func fill(s ptrace.Span, in *nrtrace.Span, prefix, serviceAttr string) bool {
	in2 := in.GetIntrinsics()
	tid, ok := traceID(in.GetTraceId())
	if !ok {
		return false
	}
	s.SetTraceID(tid)
	s.SetSpanID(spanID(strIntrinsic(in2, "guid")))
	if p := strIntrinsic(in2, "parentId"); p != "" {
		s.SetParentSpanID(spanID(p))
	}
	s.SetKind(kind(in2))
	s.SetName(strIntrinsic(in2, "name"))
	var start time.Time
	if v, ok := in2["timestamp"]; ok { // integer milliseconds since the epoch
		start = time.UnixMilli(v.GetIntValue())
	}
	var dur time.Duration
	if v, ok := in2["duration"]; ok { // double seconds
		dur = time.Duration(v.GetDoubleValue() * float64(time.Second))
	}
	s.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	s.SetEndTimestamp(pcommon.NewTimestampFromTime(start.Add(dur)))

	attrs := s.Attributes()
	// New Relic's own fields that carry meaning outside New Relic, under the prefix.
	if v, ok := in2["sampled"]; ok {
		attrs.PutBool(prefix+"sampled", v.GetBoolValue())
	}
	if v, ok := in2["priority"]; ok {
		attrs.PutDouble(prefix+"priority", v.GetDoubleValue())
	}
	if t := strIntrinsic(in2, "transaction.name"); t != "" {
		attrs.PutStr(prefix+"transaction.name", t)
	}
	if t := strIntrinsic(in2, "transactionId"); t != "" {
		attrs.PutStr(prefix+"transaction.id", t)
	}
	if c := strIntrinsic(in2, "category"); c != "" {
		attrs.PutStr(prefix+"category", c)
	}
	if c := strIntrinsic(in2, "component"); c != "" {
		attrs.PutStr(prefix+"component", c)
	}
	for i, m := range []map[string]*nrtrace.AttributeValue{in.GetAgentAttributes(), in.GetUserAttributes()} {
		for k, v := range m {
			val, ok := attrValue(v)
			if !ok || dropped[k] || (serviceAttr != "" && k == serviceAttr) {
				continue // the service attribute went to the resource
			}
			if i == 1 { // an application's own attribute: keep its name (decision 0001 applies to New Relic's names only)
				put(attrs, k, val)
				continue
			}
			if nk, ok := renamed[k]; ok && nk != "" {
				put(attrs, nk, val)
			} else {
				put(attrs, prefix+k, val)
			}
		}
	}
	// db.system.name: Python and PHP send the product in `component` (and Python `db.system` too); Go only in `component`.
	if strIntrinsic(in2, "category") == "datastore" {
		product := strIntrinsic(in2, "component")
		if v, ok := agentOrEmpty(in, "db.system"); ok {
			product = v
		}
		if name, ok := dbSystem[product]; ok {
			attrs.PutStr("db.system.name", name)
		} else if product != "" {
			attrs.PutStr(prefix+"db.system", product)
		}
	}
	// Errors: the agent puts error.* on the span that raised. Status error plus the exception event OTel instrumentation emits.
	agent := in.GetAgentAttributes()
	if cls, ok := agent["error.class"]; ok {
		msg := agent["error.message"].GetStringValue()
		s.Status().SetCode(ptrace.StatusCodeError)
		s.Status().SetMessage(msg)
		ev := s.Events().AppendEmpty()
		ev.SetName("exception")
		ev.SetTimestamp(s.EndTimestamp())
		ev.Attributes().PutStr("exception.type", cls.GetStringValue())
		ev.Attributes().PutStr("exception.message", msg)
	} else if code := agent["http.statusCode"].GetIntValue(); kind(in2) == ptrace.SpanKindServer && code >= 500 {
		s.Status().SetCode(ptrace.StatusCodeError)
	}
	return true
}
