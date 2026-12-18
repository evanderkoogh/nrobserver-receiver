package nrobserverreceiver

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/evanderkoogh/nrobserver-receiver/internal/nrtrace"
)

// fixture is a span as the agents sent it to the observer (captured in experiments/new-relic-agent-protocol).
type fixture struct {
	TraceID    string         `json:"trace_id"`
	Intrinsics map[string]any `json:"intrinsics"`
	User       map[string]any `json:"user_attributes"`
	Agent      map[string]any `json:"agent_attributes"`
}

func wire(m map[string]any) map[string]*nrtrace.AttributeValue {
	out := map[string]*nrtrace.AttributeValue{}
	for k, v := range m {
		switch x := v.(type) {
		case string:
			out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: x}}
		case bool:
			out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_BoolValue{BoolValue: x}}
		case float64:
			// JSON numbers: integral ones were int64 on the wire (timestamp, status codes), the rest double.
			if x == float64(int64(x)) && k != "duration" && k != "priority" && k != "parent.transportDuration" {
				out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_IntValue{IntValue: int64(x)}}
			} else {
				out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_DoubleValue{DoubleValue: x}}
			}
		}
	}
	return out
}

func load(t *testing.T, name string) []*nrtrace.Span {
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	var fs []fixture
	require.NoError(t, json.Unmarshal(b, &fs))
	var out []*nrtrace.Span
	for _, f := range fs {
		out = append(out, &nrtrace.Span{TraceId: f.TraceID, Intrinsics: wire(f.Intrinsics), UserAttributes: wire(f.User), AgentAttributes: wire(f.Agent)})
	}
	return out
}

// start runs the receiver on a free port and returns a client plus the sink.
func start(t *testing.T) (nrtrace.IngestServiceClient, *consumertest.TracesSink) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	sink := new(consumertest.TracesSink)
	cfg := createDefaultConfig().(*Config)
	cfg.Endpoint, cfg.ServiceName, cfg.FlushInterval = addr, "checkout", 50*time.Millisecond
	cfg.ServiceAttribute, cfg.TransactionWait = "service", 300*time.Millisecond
	r, err := createTraces(t.Context(), receivertest.NewNopSettings(componentType), cfg, sink)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), nil))
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return nrtrace.NewIngestServiceClient(conn), sink
}

func send(t *testing.T, c nrtrace.IngestServiceClient, spans []*nrtrace.Span, batch bool) {
	ctx := metadata.AppendToOutgoingContext(t.Context(), "agent_run_token", "run-7", "license_key", "k")
	if batch {
		st, err := c.RecordSpanBatch(ctx)
		require.NoError(t, err)
		require.NoError(t, st.Send(&nrtrace.SpanBatch{Spans: spans}))
		require.NoError(t, st.CloseSend())
		for {
			if _, err := st.Recv(); err != nil {
				return
			}
		}
	}
	st, err := c.RecordSpan(ctx)
	require.NoError(t, err)
	for _, s := range spans {
		require.NoError(t, st.Send(s))
	}
	require.NoError(t, st.CloseSend())
	for {
		if _, err := st.Recv(); err != nil {
			return
		}
	}
}

func all(sink *consumertest.TracesSink) []ptrace.Span {
	var out []ptrace.Span
	for _, td := range sink.AllTraces() {
		for _, rs := range td.ResourceSpans().All() {
			for _, ss := range rs.ScopeSpans().All() {
				for _, s := range ss.Spans().All() {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func TestAgentSpansBecomeOTelSpans(t *testing.T) {
	for _, tc := range []struct {
		file  string
		batch bool // Go sends RecordSpan, Python and PHP RecordSpanBatch
	}{{"go-spans.json", false}, {"python-spans.json", true}, {"php-spans.json", true}} {
		t.Run(tc.file, func(t *testing.T) {
			c, sink := start(t)
			in := load(t, tc.file)
			send(t, c, in, tc.batch)
			require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond)
			spans := all(sink)

			// resource: configured service, the run token the agent sent
			res := sink.AllTraces()[0].ResourceSpans().At(0).Resource().Attributes()
			svc, _ := res.Get("service.name")
			require.Equal(t, "checkout", svc.Str())
			run, _ := res.Get("newrelic.agent_run_token")
			require.Equal(t, "run-7", run.Str())

			byID := map[pcommon.SpanID]ptrace.Span{}
			for _, s := range spans {
				require.False(t, s.TraceID().IsEmpty())
				require.False(t, s.SpanID().IsEmpty())
				require.True(t, s.EndTimestamp() >= s.StartTimestamp())
				require.NotZero(t, s.StartTimestamp())
				byID[s.SpanID()] = s
			}
			servers, clients := 0, 0
			for _, s := range spans {
				if p := s.ParentSpanID(); !p.IsEmpty() {
					if parent, ok := byID[p]; ok {
						require.Equal(t, parent.TraceID(), s.TraceID(), "a child shares its parent's trace")
					}
				}
				switch s.Kind() {
				case ptrace.SpanKindServer:
					servers++
					code, ok := s.Attributes().Get("http.response.status_code")
					require.True(t, ok, "entry span carries the status as the OTel name")
					require.Contains(t, []int64{200, 500}, code.Int())
					_, ok = s.Attributes().Get("http.request.method")
					require.True(t, ok)
				case ptrace.SpanKindClient:
					clients++
				}
				_, old := s.Attributes().Get("http.statusCode")
				require.False(t, old, "the New Relic name must not survive next to the OTel one")
				if v, ok := s.Attributes().Get("newrelic.category"); ok {
					require.NotContains(t, v.Str(), "string_value", "Python's double-wrapped category is unwrapped")
				}
			}
			require.Positive(t, servers)
			require.Positive(t, clients)
		})
	}
}

func TestDatabaseProductBecomesSemconvSystem(t *testing.T) {
	for _, tc := range []struct{ file, want string }{{"go-spans.json", "postgresql"}, {"python-spans.json", "sqlite"}, {"php-spans.json", "sqlite"}} {
		c, sink := start(t)
		in := load(t, tc.file)
		send(t, c, in, true)
		require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond)
		found := 0
		for _, s := range all(sink) {
			if v, ok := s.Attributes().Get("db.system.name"); ok {
				require.Equal(t, tc.want, v.Str(), tc.file)
				_, dup := s.Attributes().Get("newrelic.db.system")
				require.False(t, dup)
				found++
			}
		}
		require.Positive(t, found, tc.file)
	}
}

func TestPHPTraceIDIsPaddedLikeTheAgentsTraceparent(t *testing.T) {
	id, ok := traceID("a3b75d2d76820624")
	require.True(t, ok)
	require.Equal(t, "0000000000000000a3b75d2d76820624", id.String())
	_, ok = traceID("not-hex-not-hex-not-hex-not-hex-")
	require.False(t, ok)
}

func TestErrorSpanBecomesStatusAndExceptionEvent(t *testing.T) {
	c, sink := start(t)
	in := load(t, "python-spans.json")
	send(t, c, in, true)
	require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond)
	found := false
	for _, s := range all(sink) {
		if s.Status().Code() != ptrace.StatusCodeError {
			continue
		}
		if s.Events().Len() > 0 {
			ev := s.Events().At(0)
			typ, _ := ev.Attributes().Get("exception.type")
			msg, _ := ev.Attributes().Get("exception.message")
			require.Equal(t, "builtins:ValueError", typ.Str())
			require.Equal(t, "boom", msg.Str())
			found = true
		}
	}
	require.True(t, found, "the span that raised carries the exception event")
}

func TestSpanWithoutTraceIDIsSkippedNotFatal(t *testing.T) {
	c, sink := start(t)
	in := load(t, "go-spans.json")
	bad := &nrtrace.Span{TraceId: "zz", Intrinsics: wire(map[string]any{"guid": "0123456789abcdef", "name": "x"})}
	send(t, c, append([]*nrtrace.Span{bad}, in...), true)
	require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond)
}

// withService returns spans whose entry span carries the service attribute; childrenFirst puts the entry span last
// (Go and PHP send it after its children), the other order is Python's.
func withService(t *testing.T, file, service string, childrenFirst bool) []*nrtrace.Span {
	in := load(t, file)
	for _, s := range in {
		if _, ok := s.Intrinsics["nr.entryPoint"]; ok {
			if s.UserAttributes == nil {
				s.UserAttributes = map[string]*nrtrace.AttributeValue{}
			}
			s.UserAttributes["service"] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: service}}
		}
	}
	if !childrenFirst {
		// Python's order: each transaction's entry span first. The fixtures already hold it that way, so check it.
		seen := map[string]bool{}
		for _, s := range in {
			tx := s.Intrinsics["transactionId"].GetStringValue()
			_, entry := s.Intrinsics["nr.entryPoint"]
			require.True(t, seen[tx] || entry, "fixture has children before the entry span")
			seen[tx] = true
		}
	}
	return in
}

func serviceOf(td ptrace.Traces) string {
	v, _ := td.ResourceSpans().At(0).Resource().Attributes().Get("service.name")
	return v.Str()
}

func TestEntrySpanAttributeNamesTheServiceOfItsWholeTransaction(t *testing.T) {
	for _, tc := range []struct {
		file          string
		childrenFirst bool
	}{{"go-spans.json", true}, {"php-spans.json", true}, {"python-spans.json", false}} {
		c, sink := start(t)
		in := withService(t, tc.file, "payments", tc.childrenFirst)
		send(t, c, in, true)
		require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond, tc.file)
		for _, td := range sink.AllTraces() {
			require.Equal(t, "payments", serviceOf(td), tc.file)
		}
		for _, s := range all(sink) {
			_, left := s.Attributes().Get("newrelic.service")
			require.False(t, left, "the service attribute moved to the resource")
		}
	}
}

func TestTransactionWithoutEntrySpanFallsBackAfterTheWait(t *testing.T) {
	c, sink := start(t)
	in := load(t, "go-spans.json")
	var children []*nrtrace.Span
	for _, s := range in {
		if _, ok := s.Intrinsics["nr.entryPoint"]; !ok {
			children = append(children, s)
		}
	}
	send(t, c, children, true)
	require.Eventually(t, func() bool { return len(all(sink)) == len(children) }, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, "checkout", serviceOf(sink.AllTraces()[0]))
}

// send the spans on a fresh stream; the same run token each time, as an agent keeps one for its life.
func sendRun(t *testing.T, c nrtrace.IngestServiceClient, run string, spans []*nrtrace.Span) {
	ctx := metadata.AppendToOutgoingContext(t.Context(), "agent_run_token", run, "license_key", "k")
	st, err := c.RecordSpanBatch(ctx)
	require.NoError(t, err)
	require.NoError(t, st.Send(&nrtrace.SpanBatch{Spans: spans}))
	require.NoError(t, st.CloseSend())
	for {
		if _, err := st.Recv(); err != nil {
			return
		}
	}
}

func spansWithoutEntry(t *testing.T, file, tx string) []*nrtrace.Span {
	var out []*nrtrace.Span
	for _, s := range load(t, file) {
		if _, ok := s.Intrinsics["nr.entryPoint"]; !ok {
			s.Intrinsics["transactionId"] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: tx}}
			out = append(out, s)
		}
	}
	return out
}

func TestRunNameFromOneTransactionNamesTheNextWithoutWaiting(t *testing.T) {
	c, sink := start(t)
	// first transaction names the run (entry span included)
	first := withService(t, "go-spans.json", "payments", true)
	sendRun(t, c, "run-A", first)
	require.Eventually(t, func() bool { return len(all(sink)) == len(first) }, 3*time.Second, 20*time.Millisecond)
	// a later transaction of the same run arrives as children only: named from the cache, long before TransactionWait
	later := spansWithoutEntry(t, "go-spans.json", "aaaaaaaaaaaaaaaa")
	start := time.Now()
	sendRun(t, c, "run-A", later)
	require.Eventually(t, func() bool { return len(all(sink)) == len(first)+len(later) }, 3*time.Second, 20*time.Millisecond)
	require.Less(t, time.Since(start), 250*time.Millisecond, "TransactionWait is 300 ms in this test")
	tds := sink.AllTraces()
	require.Equal(t, "payments", serviceOf(tds[len(tds)-1]))
}

func TestRunsKeepSeparateNamesAndUnknownRunsFallBack(t *testing.T) {
	c, sink := start(t)
	a := withService(t, "go-spans.json", "alpha", true)
	b := withService(t, "php-spans.json", "beta", true)
	sendRun(t, c, "run-A", a)
	sendRun(t, c, "run-B", b)
	require.Eventually(t, func() bool { return len(all(sink)) == len(a)+len(b) }, 3*time.Second, 20*time.Millisecond)
	// children only, run-B: beta; a run never seen: the fallback after the wait
	sendRun(t, c, "run-B", spansWithoutEntry(t, "go-spans.json", "bbbbbbbbbbbbbbbb"))
	sendRun(t, c, "run-C", spansWithoutEntry(t, "go-spans.json", "cccccccccccccccc"))
	require.Eventually(t, func() bool { return len(sink.AllTraces()) >= 4 }, 3*time.Second, 20*time.Millisecond)
	seen := map[string]int{}
	require.Eventually(t, func() bool {
		seen = map[string]int{}
		for _, td := range sink.AllTraces() {
			seen[serviceOf(td)] += td.SpanCount()
		}
		return seen["checkout"] > 0 && seen["beta"] > len(b)-1
	}, 3*time.Second, 20*time.Millisecond, "%v", seen)
	require.Equal(t, len(a), seen["alpha"])
}

func TestRunCacheExpiresAndStaysBounded(t *testing.T) {
	now := time.Now()
	c := newRunCache(time.Minute, 3)
	c.set("a", "A", now)
	_, ok := c.get("a", now.Add(30*time.Second))
	require.True(t, ok)
	_, ok = c.get("a", now.Add(2*time.Minute))
	require.False(t, ok, "expired after the TTL")
	for i, k := range []string{"w", "x", "y", "z"} {
		c.set(k, k, now.Add(time.Duration(i)*time.Second))
	}
	require.LessOrEqual(t, len(c.m), 3)
	_, ok = c.get("w", now.Add(5*time.Second))
	require.False(t, ok, "the least recently used run went first")
	_, ok = c.get("z", now.Add(5*time.Second))
	require.True(t, ok)
	require.NotEqual(t, runKey("k1", "run"), runKey("k2", "run"), "two accounts with one token stay apart")
}

func TestEntrySpanWithoutTheAttributeUsesTheRunsName(t *testing.T) {
	c, sink := start(t)
	// one transaction names the run
	named := withService(t, "go-spans.json", "payments", true)
	sendRun(t, c, "run-A", named)
	require.Eventually(t, func() bool { return len(all(sink)) == len(named) }, 3*time.Second, 20*time.Millisecond)
	// a later transaction of the same run whose entry span has no service attribute (an endpoint the app did not tag)
	untagged := load(t, "go-spans.json")
	for _, s := range untagged {
		s.Intrinsics["transactionId"] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: "dddddddddddddddd"}}
	}
	sendRun(t, c, "run-A", untagged)
	require.Eventually(t, func() bool { return len(all(sink)) == len(named)+len(untagged) }, 3*time.Second, 20*time.Millisecond)
	tds := sink.AllTraces()
	require.Equal(t, "payments", serviceOf(tds[len(tds)-1]))

	// a run that never had a tagged entry span stays on the fallback and does not poison the cache
	sendRun(t, c, "run-B", untagged)
	require.Eventually(t, func() bool { return len(all(sink)) == len(named)+2*len(untagged) }, 3*time.Second, 20*time.Millisecond)
	tds = sink.AllTraces()
	require.Equal(t, "checkout", serviceOf(tds[len(tds)-1]))
	sendRun(t, c, "run-B", spansWithoutEntry(t, "go-spans.json", "eeeeeeeeeeeeeeee"))
	require.Eventually(t, func() bool { return len(all(sink)) > len(named)+2*len(untagged) }, 3*time.Second, 20*time.Millisecond)
	tds = sink.AllTraces()
	require.Equal(t, "checkout", serviceOf(tds[len(tds)-1]), "the fallback was not cached as the run's name")
}

func tagAllSpans(spans []*nrtrace.Span, service string) {
	for _, s := range spans {
		if s.UserAttributes == nil {
			s.UserAttributes = map[string]*nrtrace.AttributeValue{}
		}
		s.UserAttributes["service"] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: service}}
	}
}

func TestTheFirstServiceNameOfARunWinsAndLaterOnesAreIgnored(t *testing.T) {
	c, sink := start(t)
	first := load(t, "go-spans.json")
	tagAllSpans(first, "payments")
	sendRun(t, c, "run-A", first)
	require.Eventually(t, func() bool { return len(all(sink)) == len(first) }, 3*time.Second, 20*time.Millisecond)

	// the same run later reports a different name: ignored
	later := load(t, "go-spans.json")
	for _, s := range later {
		s.Intrinsics["transactionId"] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_StringValue{StringValue: "ffffffffffffffff"}}
	}
	tagAllSpans(later, "billing")
	sendRun(t, c, "run-A", later)
	require.Eventually(t, func() bool { return len(all(sink)) == len(first)+len(later) }, 3*time.Second, 20*time.Millisecond)
	for _, td := range sink.AllTraces() {
		require.Equal(t, "payments", serviceOf(td))
	}
}

func TestTheAttributeOnAnySpanNamesTheRunNotOnlyTheEntrySpan(t *testing.T) {
	c, sink := start(t)
	in := load(t, "go-spans.json")
	// only a child span (the datastore span) carries the name; the entry span has none
	for _, s := range in {
		if _, entry := s.Intrinsics["nr.entryPoint"]; !entry {
			tagAllSpans([]*nrtrace.Span{s}, "inventory")
			break
		}
	}
	sendRun(t, c, "run-B", in)
	require.Eventually(t, func() bool { return len(all(sink)) == len(in) }, 3*time.Second, 20*time.Millisecond)
	for _, td := range sink.AllTraces() {
		require.Equal(t, "inventory", serviceOf(td))
	}
}
