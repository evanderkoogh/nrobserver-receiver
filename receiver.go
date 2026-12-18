package nrobserverreceiver

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/evanderkoogh/nrobserver-receiver/internal/nrtrace"
)

// Metadata keys the agents send on the stream (same in the Go, Python, PHP and Java agents).
const (
	runTokenKey = "agent_run_token"
	licenseKey  = "license_key"
)

type observer struct {
	nrtrace.UnimplementedIngestServiceServer
	set  receiver.Settings
	cfg  *Config
	next consumer.Traces
	srv  *grpc.Server
	wg   sync.WaitGroup
	runs *runCache
}

func newReceiver(set receiver.Settings, cfg *Config, next consumer.Traces) *observer {
	return &observer{set: set, cfg: cfg, next: next, runs: newRunCache(cfg.RunTTL, cfg.MaxRuns)}
}

func (o *observer) Start(ctx context.Context, _ component.Host) error {
	var opts []grpc.ServerOption
	if o.cfg.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(o.cfg.CertFile, o.cfg.KeyFile)
		if err != nil {
			return err
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})))
	}
	o.srv = grpc.NewServer(opts...)
	nrtrace.RegisterIngestServiceServer(o.srv, o)
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.cfg.Endpoint)
	if err != nil {
		return err
	}
	o.wg.Go(func() {
		if err := o.srv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			o.set.Logger.Error("observer server stopped", zap.Error(err))
		}
	})
	return nil
}

func (o *observer) Shutdown(context.Context) error {
	if o.srv != nil {
		o.srv.GracefulStop()
	}
	o.wg.Wait()
	return nil
}

// RecordSpan: one span per message.
func (o *observer) RecordSpan(stream grpc.BidiStreamingServer[nrtrace.Span, nrtrace.RecordStatus]) error {
	return o.serve(stream.Context(), stream, func() ([]*nrtrace.Span, error) {
		s, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		return []*nrtrace.Span{s}, nil
	})
}

// RecordSpanBatch: many spans per message.
func (o *observer) RecordSpanBatch(stream grpc.BidiStreamingServer[nrtrace.SpanBatch, nrtrace.RecordStatus]) error {
	return o.serve(stream.Context(), stream, func() ([]*nrtrace.Span, error) {
		b, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		return b.GetSpans(), nil
	})
}

type sender interface {
	Send(*nrtrace.RecordStatus) error
}

// pending holds the spans of one transaction until its run has a name, i.e. until a span carrying the service
// attribute arrives. That is usually the entry span, which the Go and PHP agents send after its children.
type pending struct {
	spans []*nrtrace.Span
	since time.Time
}

// serve reads spans until the stream ends, groups them by transaction, converts them in batches per service, and
// answers with RecordStatus{messages_seen} (the agents only log it).
func (o *observer) serve(ctx context.Context, out sender, recv func() ([]*nrtrace.Span, error)) error {
	md, _ := metadata.FromIncomingContext(ctx)
	run := first(md, runTokenKey)
	// The licence key is not forwarded; it only keeps two accounts' runs apart in the cache.
	key := runKey(first(md, licenseKey), run)

	held := map[string]*pending{}
	batches := map[string]*spanSink{} // by service
	var order []string
	var seen uint64

	add := func(service string, s *nrtrace.Span) {
		sink, ok := batches[service]
		if !ok {
			sink = newSpanSink(ptrace.NewTraces(), o.cfg, service, run)
			batches[service] = sink
			order = append(order, service)
		}
		if !sink.add(s) {
			o.set.Logger.Debug("span skipped: no usable trace id")
		}
	}
	flush := func() {
		for _, service := range order {
			sink := batches[service]
			if sink.count == 0 {
				continue
			}
			if err := o.next.ConsumeTraces(ctx, sink.traces); err != nil {
				o.set.Logger.Warn("next consumer refused spans", zap.Int("spans", sink.count), zap.Error(err))
			}
		}
		batches, order = map[string]*spanSink{}, nil
	}
	count := func() int {
		n := 0
		for _, sink := range batches {
			n += sink.count
		}
		return n
	}
	// release sends a transaction's held spans under one service.
	release := func(tx, service string) {
		for _, s := range held[tx].spans {
			add(service, s)
		}
		delete(held, tx)
	}
	// A transaction whose run is still unnamed after TransactionWait goes out under the fallback.
	expire := func(now time.Time, all bool) {
		for tx, p := range held {
			if all || now.Sub(p.since) >= o.cfg.TransactionWait {
				name, ok := o.runs.get(key, now)
				if !ok {
					name = o.cfg.ServiceName
				}
				release(tx, name)
			}
		}
	}

	timer := time.NewTicker(o.cfg.FlushInterval)
	defer timer.Stop()
	type msg struct {
		spans []*nrtrace.Span
		err   error
	}
	in := make(chan msg)
	go func() {
		for {
			s, err := recv()
			select {
			case in <- msg{s, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case m := <-in:
			if m.err != nil {
				expire(time.Now(), true)
				flush()
				if errors.Is(m.err, io.EOF) {
					return nil
				}
				return m.err
			}
			seen++
			for _, s := range m.spans {
				tx := strIntrinsic(s.GetIntrinsics(), "transactionId")
				now := time.Now()
				// The first span of a run that carries the service attribute, on any span, names the run. Later
				// values are ignored: one name per run.
				if name := serviceFromSpan(s, o.cfg.ServiceAttribute); name != "" {
					if _, known := o.runs.get(key, now); !known {
						o.runs.set(key, name, now)
					}
				}
				name, named := o.runs.get(key, now)
				if tx == "" {
					if !named {
						name = o.cfg.ServiceName
					}
					add(name, s)
					continue
				}
				if named {
					// The run's name is known: this span, and any of its transaction held earlier, go out now.
					if h, ok := held[tx]; ok {
						h.spans = append(h.spans, s)
						release(tx, name)
					} else {
						add(name, s)
					}
					continue
				}
				// Not named yet: hold the transaction's spans until a span with the attribute arrives (the entry
				// span arrives last in Go and PHP), or transaction_wait passes.
				if h, ok := held[tx]; ok {
					h.spans = append(h.spans, s)
				} else {
					held[tx] = &pending{spans: []*nrtrace.Span{s}, since: now}
				}
			}
			if count() >= o.cfg.MaxBatch {
				flush()
			}
			if err := out.Send(&nrtrace.RecordStatus{MessagesSeen: seen}); err != nil {
				return err
			}
		case <-timer.C:
			expire(time.Now(), false)
			flush()
		case <-ctx.Done():
			expire(time.Now(), true)
			flush()
			return ctx.Err()
		}
	}
}

func first(md metadata.MD, k string) string {
	if v := md.Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}

type spanSink struct {
	traces ptrace.Traces
	ss     ptrace.SpanSlice
	count  int
	cfg    *Config
}

func newSpanSink(t ptrace.Traces, cfg *Config, service, run string) *spanSink {
	rs := t.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", service)
	if run != "" {
		rs.Resource().Attributes().PutStr(cfg.Prefix+"agent_run_token", run)
	}
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("github.com/evanderkoogh/nrobserver-receiver")
	return &spanSink{traces: t, ss: ss.Spans(), cfg: cfg}
}

func (s *spanSink) add(in *nrtrace.Span) bool {
	sp := ptrace.NewSpan() // filled aside so a span with no usable trace id never enters the batch
	if !fill(sp, in, s.cfg.Prefix, s.cfg.ServiceAttribute) {
		return false
	}
	sp.MoveTo(s.ss.AppendEmpty())
	s.count++
	return true
}

// serviceFromSpan reads the service attribute from a span. The agent puts a custom attribute in user_attributes
// (Python, PHP, Go checked); an agent attribute of the same name is accepted too.
func serviceFromSpan(s *nrtrace.Span, attr string) string {
	if attr == "" {
		return ""
	}
	if v, ok := s.GetUserAttributes()[attr]; ok {
		return v.GetStringValue()
	}
	if v, ok := s.GetAgentAttributes()[attr]; ok {
		return v.GetStringValue()
	}
	return ""
}
