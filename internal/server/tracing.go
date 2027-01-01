package server

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
)

// defaultTraceFlushLimit is the time that Shutdown gives the last export. The grace period of the Helm chart contains it.
const defaultTraceFlushLimit = 5 * time.Second

// newTracerProvider returns nil when no OTLP endpoint is set, because the exporter would then use localhost.
// The SDK reads the other OTEL_ variables itself.
func newTracerProvider(ctx context.Context, logger *zap.Logger) (*sdktrace.TracerProvider, error) {
	enabled := false
	for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"} {
		value := strings.TrimSpace(os.Getenv(key))
		if value == "" {
			continue
		}
		// With another value, the SDK uses localhost or HTTPS. The error leaves the value out, because it can hold a password.
		endpoint, err := url.Parse(value)
		if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Hostname() == "" {
			return nil, fmt.Errorf("%s is not an http or https URL with a host", key)
		}
		enabled = true
	}
	if !enabled {
		return nil, nil
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Warn("OpenTelemetry error", zap.Error(err))
	}))
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create the trace exporter: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		logger.Warn("The traces have no host name as service.instance.id", zap.Error(err))
	}
	// NewTracerProvider lets these attributes win over the environment, so the environment comes last here.
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", "llm-proxy"), attribute.String("service.instance.id", host)),
		resource.WithFromEnv())
	if err != nil {
		logger.Warn("OTEL_RESOURCE_ATTRIBUTES is not completely valid", zap.Error(err))
	}
	logger.Info("Trace export enabled")
	return sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res)), nil
}

// flushTraces sends the waiting spans. It has its own limit, because the HTTP shutdown can use up the time of its context.
func (s *Server) flushTraces() {
	if s.tracerProvider == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.traceFlushLimit)
	defer cancel()
	if err := s.tracerProvider.Shutdown(ctx); err != nil {
		s.logger.Warn("Failed to send the last traces", zap.Error(err))
	}
}
