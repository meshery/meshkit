package tracing

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.4.0"
	"gopkg.in/yaml.v3"
)

// Config holds the configuration parameters for tracing
type Config struct {
	// ServiceName is the name of the service being traced
	ServiceName string `yaml:"service_name" json:"serviceName"`
	// ServiceVersion is the version of the service
	ServiceVersion string `yaml:"service_version" json:"serviceVersion"`
	// Environment is the deployment environment (e.g., "production", "staging", "development")
	Environment string `yaml:"environment" json:"environment"`
	// Endpoint is the optional OTLP collector endpoint (e.g., "localhost:4317").
	// An empty endpoint disables tracing.
	Endpoint string `yaml:"endpoint" json:"endpoint"`
	// Insecure determines whether to use an insecure connection (no TLS)
	Insecure bool `yaml:"insecure" json:"insecure"`
	// Enabled explicitly controls whether tracing is active. When nil,
	// tracing is enabled only if Endpoint is set. When explicitly false,
	// tracing is always disabled regardless of Endpoint.
	Enabled *bool `yaml:"enabled" json:"enabled"`
}

func InitTracerFromYamlConfig(ctx context.Context, config string) (*sdktrace.TracerProvider, error) {
	cfg := Config{}

	err := yaml.Unmarshal([]byte(config), &cfg)

	if err != nil {
		return nil, fmt.Errorf("failed to parse tracing config: %w", err)
	}

	return InitTracer(ctx, cfg)
}

// InitTracer initializes and configures the global OpenTelemetry trace provider.
// It returns a nil provider and nil error when tracing is disabled or Endpoint
// is empty. Otherwise, it sets up the OTLP gRPC exporter, resource attributes,
// and W3C trace context propagation.
func InitTracer(ctx context.Context, cfg Config) (*sdktrace.TracerProvider, error) {

	// Tracing is a no-op if explicitly disabled, or if no endpoint is
	// configured — this is not an error, just an intentional off state.
	if (cfg.Enabled != nil && !*cfg.Enabled) || cfg.Endpoint == "" {
		return nil, nil
	}
	// Validate configuration
	if cfg.ServiceName == "" {
		return nil, fmt.Errorf("service name is required")
	}
	// Configure OTLP exporter options
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(cfg.Endpoint),
	}
	if cfg.Insecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}

	// Create OTLP gRPC exporter
	exporter, err := otlptracegrpc.New(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create OTLP exporter: %w", err)
	}

	// Create resource with service identification
	res, err := newResource(ctx, cfg)
	if err != nil {
		// Ensure exporter is properly cleaned up if resource creation fails
		_ = exporter.Shutdown(ctx)
		return nil, fmt.Errorf("failed to create resource: %w", err)
	}

	// Create tracer provider with batch span processor
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)

	// Set global tracer provider
	otel.SetTracerProvider(tp)

	// Set global propagator for W3C trace context
	// This is critical for distributed tracing across service boundaries
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp, nil
}

// newResource creates a resource with service identification attributes
func newResource(ctx context.Context, cfg Config) (*resource.Resource, error) {
	attrs := []resource.Option{
		resource.WithAttributes(
			semconv.ServiceNameKey.String(cfg.ServiceName),
		),
	}

	// Add optional service version
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, resource.WithAttributes(
			semconv.ServiceVersionKey.String(cfg.ServiceVersion),
		))
	}

	// Add optional deployment environment
	if cfg.Environment != "" {
		attrs = append(attrs, resource.WithAttributes(
			semconv.DeploymentEnvironmentKey.String(cfg.Environment),
		))
	}

	return resource.New(
		ctx,
		attrs...,
	)
}
