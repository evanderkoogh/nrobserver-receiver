// Command smoke streams recorded New Relic agent spans (testdata/*.json) to a running nrobserver receiver over gRPC,
// the way an agent with a trace observer host would. It shows the receiver works without installing an agent.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/evanderkoogh/nrobserver-receiver/internal/nrtrace"
)

type span struct {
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
			if x == float64(int64(x)) && k != "duration" && k != "priority" && k != "parent.transportDuration" {
				out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_IntValue{IntValue: int64(x)}}
			} else {
				out[k] = &nrtrace.AttributeValue{Value: &nrtrace.AttributeValue_DoubleValue{DoubleValue: x}}
			}
		}
	}
	return out
}

func main() {
	addr, ca := "127.0.0.1:4443", ""
	if len(os.Args) > 1 && os.Args[1] != "" {
		addr = os.Args[1]
	}
	if len(os.Args) > 2 {
		ca = os.Args[2]
	}
	creds := insecure.NewCredentials()
	if ca != "" {
		pem, err := os.ReadFile(ca)
		must(err)
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(pem)
		creds = credentials.NewTLS(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
	must(err)
	defer conn.Close()
	client := nrtrace.NewIngestServiceClient(conn)

	for _, f := range []string{"python", "go", "php"} {
		b, err := os.ReadFile("testdata/" + f + "-spans.json")
		must(err)
		var in []span
		must(json.Unmarshal(b, &in))
		var spans []*nrtrace.Span
		for _, s := range in {
			// What an application's hook does: name the service on the entry span.
			if _, entry := s.Intrinsics["nr.entryPoint"]; entry {
				if s.User == nil {
					s.User = map[string]any{}
				}
				s.User["service"] = "demo-" + f
			}
			spans = append(spans, &nrtrace.Span{TraceId: s.TraceID, Intrinsics: wire(s.Intrinsics), UserAttributes: wire(s.User), AgentAttributes: wire(s.Agent)})
		}
		ctx := metadata.AppendToOutgoingContext(context.Background(), "agent_run_token", "demo-run-"+f, "license_key", "demo")
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		stream, err := client.RecordSpanBatch(ctx)
		must(err)
		must(stream.Send(&nrtrace.SpanBatch{Spans: spans}))
		must(stream.CloseSend())
		for {
			if _, err := stream.Recv(); err != nil {
				break
			}
		}
		cancel()
		fmt.Printf("sent %d spans of a recorded %s agent transaction as service demo-%s\n", len(spans), f, f)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
