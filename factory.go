// Package nrobserverreceiver is a Collector receiver for the New Relic Infinite Tracing trace observer protocol:
// agents (PHP, Python, Go, ...) set their trace observer host to this receiver and stream every span to it over gRPC.
package nrobserverreceiver

import (
	"context"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
)

const typeStr = "nrobserver"

var componentType = component.MustNewType(typeStr)

func NewFactory() receiver.Factory {
	return receiver.NewFactory(componentType, createDefaultConfig, receiver.WithTraces(createTraces, component.StabilityLevelDevelopment))
}

func createDefaultConfig() component.Config {
	return &Config{Endpoint: "0.0.0.0:4443", Prefix: "newrelic.", FlushInterval: time.Second, MaxBatch: 1000, TransactionWait: 5 * time.Second, RunTTL: time.Hour, MaxRuns: 10000}
}

func createTraces(_ context.Context, set receiver.Settings, cfg component.Config, next consumer.Traces) (receiver.Traces, error) {
	return newReceiver(set, cfg.(*Config), next), nil
}
