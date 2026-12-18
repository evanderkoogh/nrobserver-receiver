package nrobserverreceiver

import (
	"errors"
	"time"
)

// Config for the New Relic trace observer receiver.
type Config struct {
	// Endpoint is the host:port the agents' trace observer setting points at.
	Endpoint string `mapstructure:"endpoint"`
	// TLS: the agents dial the observer with TLS and system roots, so a certificate they trust is needed.
	// Leave both empty for plaintext (only for hosts where an agent allows it, e.g. Go with host "localhost").
	CertFile string `mapstructure:"cert_file"`
	KeyFile  string `mapstructure:"key_file"`
	// ServiceAttribute is the name of the custom attribute the application sets on a span to name its service (the agent
	// API call that adds a custom attribute: PHP newrelic_add_custom_parameter, Python add_custom_attribute, Go
	// Transaction.AddAttribute). The receiver takes the first value it sees on any span of an agent run, uses it as the
	// service.name of every span of the run, ignores later values, and drops the attribute from the span. The observer
	// stream names no application by itself.
	ServiceAttribute string `mapstructure:"service_attribute"`
	// ServiceName is the service.name for spans of a run that has not carried ServiceAttribute within TransactionWait.
	ServiceName string `mapstructure:"service_name"`
	// RunTTL is how long a run's service name is kept after the run last sent a span. A run (agent process) keeps one
	// agent_run_token for its life, so one name per run is remembered and later spans need no waiting.
	RunTTL time.Duration `mapstructure:"run_ttl"`
	// MaxRuns bounds the cache; the least recently used run goes first.
	MaxRuns int `mapstructure:"max_runs"`
	// TransactionWait is how long the spans of a transaction wait, while their run has no name yet, for a span that
	// carries ServiceAttribute (in Go and PHP the entry span arrives after its children). After that they go out under
	// ServiceName.
	TransactionWait time.Duration `mapstructure:"transaction_wait"`
	// Prefix for New Relic fields with no verified OTel equivalent (decision 0001).
	Prefix string `mapstructure:"prefix"`
	// FlushInterval is the longest a span waits before the batch goes to the next consumer.
	FlushInterval time.Duration `mapstructure:"flush_interval"`
	// MaxBatch is the span count that flushes a batch early.
	MaxBatch int `mapstructure:"max_batch"`
}

func (c *Config) Validate() error {
	if c.Endpoint == "" {
		return errors.New("endpoint is required")
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return errors.New("cert_file and key_file go together")
	}
	if c.ServiceName == "" {
		return errors.New("service_name is required (the fallback when a transaction does not name its service)")
	}
	return nil
}
