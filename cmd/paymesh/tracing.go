package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/tracing"
)

// envSamplerArg is the root-span sampling ratio (0..1, default 1). Spans with a parent follow
// the parent's decision (incoming traceparent, outbox trace context).
const envSamplerArg = "PAYMESH_OTEL_TRACES_SAMPLER_ARG"

// startTracing installs the OTLP/HTTP (JSON) trace exporter when
// PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT is set (15 §15.1.3). The returned function flushes the
// queued spans and stops the exporter; call it after the HTTP server and workers stopped.
func startTracing(c *config.Config, log *slog.Logger) (func(), error) {
	if c.OTLPEndpoint == "" {
		return func() {}, nil
	}
	ratio := 1.0
	if v := strings.TrimSpace(os.Getenv(envSamplerArg)); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= 0 && f <= 1) {
			return nil, fmt.Errorf("%s: must be a number between 0 and 1, got %q", envSamplerArg, v)
		}
		ratio = f
	}
	tr, err := tracing.New(tracing.Config{
		Endpoint: c.OTLPEndpoint,
		Sampler:  tracing.ParentBasedRatio(ratio),
		Resource: []tracing.Attr{
			tracing.String("service.name", "paymesh"),
			tracing.String("service.version", version),
			tracing.String("deployment.environment", c.EnvironmentMode),
			tracing.String("paymesh.mode", c.Mode),
		},
		Logger: log,
	})
	if err != nil {
		return nil, fmt.Errorf("PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT: %w", err)
	}
	tracing.SetGlobal(tr)
	log.Info("trace export enabled (OTLP/HTTP JSON)", "sampler_ratio", ratio)
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := tr.Shutdown(ctx); err != nil {
			log.Warn("trace exporter shutdown", "error", err)
		}
		if st := tr.Stats(); st.Dropped > 0 || st.Failed > 0 {
			log.Warn("spans were lost", "dropped", st.Dropped, "failed_exports", st.Failed, "exported", st.Exported)
		}
	}, nil
}
