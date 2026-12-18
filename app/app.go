package app

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"golang.org/x/sync/errgroup"
	"maragu.dev/env"
	"maragu.dev/errors"

	"maragu.dev/glue/log"
)

// Goer is just the executing part of [errgroup.Group].
type Goer interface {
	Go(func() error)
}

// StartFunc is given to [Start] and should not block, instead starting components with the given error group.
type StartFunc = func(ctx context.Context, log *slog.Logger, eg Goer) error

// Start sets up the main application context, the [slog.Logger], an [errgroup.Group], and OpenTelemetry tracing, and calls the given callback.
// The callback function should start up all necessary components of the app using the error group, and not block on anything itself in the main goroutine.
func Start(startCallback StartFunc) {
	// Catch SIGTERM and SIGINT from the terminal, so we can do clean shutdowns.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// This loads from .env in development and /run/secrets/env when run in a container through Docker compose.
	// We ignore errors because neither may exist.
	_ = env.Load(".env")
	_ = env.Load("/run/secrets/env")

	// Create a new default log that is injected into all parts of the application.
	// It uses the slog package from stdlib, which is a leveled, structured logger.
	// We can output plain text or JSON as needed.
	log := log.NewLogger(log.NewLoggerOptions{
		JSON:   env.GetBoolOrDefault("LOG_JSON", true),
		Level:  log.StringToLevel(env.GetStringOrDefault("LOG_LEVEL", "info")),
		NoTime: env.GetBoolOrDefault("LOG_NO_TIME", false),
	})

	name := env.GetStringOrDefault("APP_NAME", "App")
	version, buildTime := getVersionAndBuildTime()
	log.InfoContext(ctx, "Starting app", "name", name, "version", version)

	// We call the callback so it can return errors and we can handle it just here.
	// Also makes it easier to test starting the app if needed, because tests don't handle os.Exit well.
	if err := start(ctx, log, name, version, buildTime, startCallback); err != nil {
		log.ErrorContext(ctx, "Error starting app", "name", name, "error", err)
		os.Exit(1)
	}

	log.InfoContext(ctx, "Stopped app", "name", name)
}

// start the app with tracing set up by [setupTracing], to which the exporter options are passed on.
func start(ctx context.Context, log *slog.Logger, name, version, buildTime string, startCallback StartFunc, exporterOpts ...otlptracehttp.Option) error {
	// Setting up tracing doesn't block, and [otlptracehttp.New] fails on a cancelled context,
	// so a stop signal arriving early doesn't make it fail
	shutdownTracing, err := setupTracing(context.WithoutCancel(ctx), name, version, buildTime, exporterOpts...)
	if err != nil {
		return errors.Wrap(err, "error setting up tracing")
	}
	defer func() {
		// The app context may be cancelled by now, so flushing remaining spans gets a context of its own
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		if err := shutdownTracing(ctx); err != nil {
			log.ErrorContext(ctx, "Error shutting down tracing", "error", err)
		}
	}()

	// An error group is used to start and wait for multiple goroutines that can each fail with an error.
	eg, ctx := errgroup.WithContext(ctx)

	if err := startCallback(ctx, log, eg); err != nil {
		return err
	}

	// Wait for the context to be done, which happens when the user sends a SIGTERM or SIGINT signal.
	<-ctx.Done()
	log.InfoContext(ctx, "Stopping app", "name", name)

	return eg.Wait()
}

// setupTracing with a tracer provider which samples every span and batches them to an OTLP/HTTP exporter,
// and install it globally along with the W3C trace context propagator and an error handler which
// discards errors. It returns a function which shuts down the tracer provider, flushing remaining spans.
//
// Spans go to Honeycomb unless OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set,
// which the exporter reads itself, along with headers such as the Honeycomb API key from
// OTEL_EXPORTER_OTLP_HEADERS. The exporter options are applied last, after everything set up here.
func setupTracing(ctx context.Context, name, version, buildTime string, exporterOpts ...otlptracehttp.Option) (func(context.Context) error, error) {
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithProcessRuntimeName(),
		resource.WithProcessRuntimeVersion(),
		resource.WithHost(),
		resource.WithAttributes(
			semconv.ServiceName(name),
			semconv.ServiceVersion(version),
			// service.approx_build_time is the vcs.time build setting, which is the commit timestamp rather than
			// the build timestamp: read it as "the code is at least this old", never as "this binary was built then".
			attribute.String("service.approx_build_time", buildTime),
		),
	)
	if err != nil {
		return nil, errors.Wrap(err, "error creating resource")
	}

	opts := []otlptracehttp.Option{otlptracehttp.WithCompression(otlptracehttp.GzipCompression)}
	// A blank value counts as unset
	if strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) == "" && strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) == "" {
		opts = append(opts, otlptracehttp.WithEndpointURL("https://api.honeycomb.io/v1/traces"))
	}
	opts = append(opts, exporterOpts...)

	exporter, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		return nil, errors.Wrap(err, "error creating trace exporter")
	}

	// The SDK default of 128 attributes per span is a low ceiling for wide events. Set after reading the
	// environment, the 512 holds whatever the environment says, while the other limits keep the SDK's
	// defaults and environment variables.
	spanLimits := sdktrace.NewSpanLimits()
	spanLimits.AttributeCountLimit = 512

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		// Not parent-based, so a span is sampled even when the incoming trace context says it isn't
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithRawSpanLimits(spanLimits),
	)

	// Every error OpenTelemetry reports from here on, such as a failed export, is deliberately discarded
	// instead of printed to stderr. The handler and propagator go in before the tracer provider, so
	// nothing starts spans while the old ones are still in place.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	otel.SetTracerProvider(tp)

	return tp.Shutdown, nil
}

// getVersionAndBuildTime from the VCS information stamped into the build info.
// The version is the VCS revision and the build time is its commit timestamp in RFC 3339 format.
// Both need VCS metadata in the build context, so they are stamped together, and both fall back to
// "unknown" when the binary carries no such stamp.
func getVersionAndBuildTime() (string, string) {
	version, buildTime := "unknown", "unknown"

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version, buildTime
	}

	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			version = setting.Value
		case "vcs.time":
			buildTime = setting.Value
		}
	}

	return version, buildTime
}
