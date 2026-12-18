package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
	"maragu.dev/is"
)

// TestMain sends everything that isn't for this machine through a proxy which doesn't exist, as a guard
// independent of the code under test: no test may reach Honeycomb or any other live service, even if that
// code drops the HTTP client a test gives it. Requests to loopback addresses never go through a proxy.
func TestMain(m *testing.M) {
	for key, value := range map[string]string{
		"HTTP_PROXY":  "http://127.0.0.1:1",
		"HTTPS_PROXY": "http://127.0.0.1:1",
		"http_proxy":  "",
		"https_proxy": "",
		"NO_PROXY":    "",
		"no_proxy":    "",
	} {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}

	os.Exit(m.Run())
}

func TestStart(t *testing.T) {
	t.Run("should start and stop cleanly within timeout and call callback", func(t *testing.T) {
		var called, goroutineCalled bool

		startFunc := func(ctx context.Context, log *slog.Logger, eg Goer) error {
			called = true

			// Add a goroutine that will be stopped when context is done
			eg.Go(func() error {
				goroutineCalled = true
				<-ctx.Done()
				return nil
			})

			return nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		url, _ := useLocalReceiver(t)
		err := start(ctx, slog.New(slog.DiscardHandler), "test", "abc123", "2026-08-21T09:41:00Z", startFunc, onlyTo(url))
		is.NotError(t, err)
		is.True(t, called)
		is.True(t, goroutineCalled)
	})

	t.Run("should flush spans to the exporter when stopping", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		startFunc := func(ctx context.Context, log *slog.Logger, eg Goer) error {
			_, span := otel.Tracer("test").Start(ctx, "before stopping")
			span.End()

			// Stop right away, as on a signal, before the batch is due to be exported
			cancel()
			return nil
		}

		url, received := useLocalReceiver(t)
		err := start(ctx, slog.New(slog.DiscardHandler), "test", "abc123", "2026-08-21T09:41:00Z", startFunc, onlyTo(url))
		is.NotError(t, err)

		reqs := received()
		is.Equal(t, 1, len(reqs))
		export := decodeOTLPRequest(t, reqs[0])
		is.Equal(t, "before stopping", export.ResourceSpans[0].ScopeSpans[0].Spans[0].Name)
	})

	t.Run("should return with error", func(t *testing.T) {
		expectedErr := errors.New("oh no")

		startFunc := func(ctx context.Context, log *slog.Logger, eg Goer) error {
			eg.Go(func() error {
				<-ctx.Done()
				return nil
			})

			return expectedErr
		}

		url, _ := useLocalReceiver(t)
		err := start(t.Context(), slog.New(slog.DiscardHandler), "test", "abc123", "2026-08-21T09:41:00Z", startFunc, onlyTo(url))
		is.Error(t, expectedErr, err)
	})

	t.Run("should return early with error from error group", func(t *testing.T) {
		expectedErr := errors.New("oh no")

		startFunc := func(ctx context.Context, log *slog.Logger, eg Goer) error {
			eg.Go(func() error {
				<-ctx.Done()
				return nil
			})

			eg.Go(func() error {
				return expectedErr
			})

			return nil
		}

		url, _ := useLocalReceiver(t)
		err := start(t.Context(), slog.New(slog.DiscardHandler), "test", "abc123", "2026-08-21T09:41:00Z", startFunc, onlyTo(url))
		is.Error(t, expectedErr, err)
	})

	t.Run("should return early if context already cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		startFunc := func(ctx context.Context, log *slog.Logger, eg Goer) error {
			eg.Go(func() error {
				<-ctx.Done()
				return nil
			})

			return nil
		}

		url, _ := useLocalReceiver(t)
		err := start(ctx, slog.New(slog.DiscardHandler), "test", "abc123", "2026-08-21T09:41:00Z", startFunc, onlyTo(url))
		is.NotError(t, err)
	})
}

func TestGetVersionAndBuildTime(t *testing.T) {
	t.Run("should never return an empty version or build time", func(t *testing.T) {
		version, buildTime := getVersionAndBuildTime()
		is.True(t, version != "")
		is.True(t, buildTime != "")
	})
}

func TestSetupTracing(t *testing.T) {
	t.Run("should export gzip-compressed protobuf with the configured headers and resource to the endpoint from the environment", func(t *testing.T) {
		clearOTelEnv(t)
		url, received := newOTLPReceiver(t, http.StatusOK)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-honeycomb-team=hunter2")

		shutdown := setupTestTracing(t, url)

		_, span := otel.Tracer("test").Start(t.Context(), "export me")
		span.End()

		shutdown()

		reqs := received()
		is.Equal(t, 1, len(reqs))
		req := reqs[0]
		is.Equal(t, "/v1/traces", req.Path)
		is.Equal(t, "application/x-protobuf", req.Header.Get("Content-Type"))
		is.Equal(t, "gzip", req.Header.Get("Content-Encoding"))
		is.Equal(t, "hunter2", req.Header.Get("X-Honeycomb-Team"))

		export := decodeOTLPRequest(t, req)
		is.Equal(t, 1, len(export.ResourceSpans))
		resourceSpans := export.ResourceSpans[0]
		is.Equal(t, semconv.SchemaURL, resourceSpans.SchemaUrl)

		hostname, err := os.Hostname()
		is.NotError(t, err)

		attrs := map[string]string{}
		for _, kv := range resourceSpans.Resource.Attributes {
			attrs[kv.Key] = kv.Value.GetStringValue()
		}
		is.Equal(t, "test-app", attrs["service.name"])
		is.Equal(t, "abc123", attrs["service.version"])
		is.Equal(t, "2026-08-21T09:41:00Z", attrs["service.approx_build_time"])
		is.Equal(t, "go", attrs["process.runtime.name"])
		is.Equal(t, runtime.Version(), attrs["process.runtime.version"])
		is.Equal(t, hostname, attrs["host.name"])
		is.Equal(t, "opentelemetry", attrs["telemetry.sdk.name"])

		is.Equal(t, 1, len(resourceSpans.ScopeSpans))
		is.Equal(t, 1, len(resourceSpans.ScopeSpans[0].Spans))
		is.Equal(t, "export me", resourceSpans.ScopeSpans[0].Spans[0].Name)
	})

	t.Run("should keep more than the SDK default of 128 attributes on a span, whatever the environment says", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "64")
		t.Setenv("OTEL_ATTRIBUTE_COUNT_LIMIT", "64")
		url, received := newOTLPReceiver(t, http.StatusOK)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)

		shutdown := setupTestTracing(t, url)

		attrs := make([]attribute.KeyValue, 0, 300)
		for i := range 300 {
			attrs = append(attrs, attribute.Int(fmt.Sprint("attr", i), i))
		}

		_, span := otel.Tracer("test").Start(t.Context(), "wide")
		span.SetAttributes(attrs...)
		span.End()

		shutdown()

		reqs := received()
		is.Equal(t, 1, len(reqs))
		export := decodeOTLPRequest(t, reqs[0])
		spans := export.ResourceSpans[0].ScopeSpans[0].Spans
		is.Equal(t, 1, len(spans))
		is.Equal(t, 300, len(spans[0].Attributes))
		is.Equal(t, uint32(0), spans[0].DroppedAttributesCount)
	})

	t.Run("should send to the traces endpoint from the environment as is", func(t *testing.T) {
		clearOTelEnv(t)
		url, received := newOTLPReceiver(t, http.StatusOK)
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", url+"/custom/traces")

		shutdown := setupTestTracing(t, url)

		_, span := otel.Tracer("test").Start(t.Context(), "export me")
		span.End()

		shutdown()

		reqs := received()
		is.Equal(t, 1, len(reqs))
		is.Equal(t, "/custom/traces", reqs[0].Path)
	})

	t.Run("should send to Honeycomb when no endpoint is set in the environment", func(t *testing.T) {
		clearOTelEnv(t)

		// The transport answers every request itself, so nothing ever leaves the machine
		transport := &recordingTransport{}
		shutdown := setupTestTracing(t, "", otlptracehttp.WithHTTPClient(&http.Client{Transport: transport}))

		_, span := otel.Tracer("test").Start(t.Context(), "export me")
		span.End()

		shutdown()

		is.EqualSlice(t, []string{"https://api.honeycomb.io/v1/traces"}, transport.URLs())
	})

	t.Run("should sample and record a span even if the incoming trace context is not sampled", func(t *testing.T) {
		clearOTelEnv(t)
		url, _ := newOTLPReceiver(t, http.StatusOK)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)

		shutdown := setupTestTracing(t, url)
		defer shutdown()

		carrier := propagation.MapCarrier{"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00"}
		ctx := otel.GetTextMapPropagator().Extract(t.Context(), carrier)
		is.True(t, trace.SpanContextFromContext(ctx).IsValid(), "expected the incoming trace context to be extracted")
		is.True(t, !trace.SpanContextFromContext(ctx).IsSampled(), "expected the incoming trace context not to be sampled")

		_, span := otel.Tracer("test").Start(ctx, "sampled anyway")
		defer span.End()

		is.True(t, span.IsRecording(), "expected the span to be recording")
		is.True(t, span.SpanContext().IsSampled(), "expected the span to be sampled")
		is.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", span.SpanContext().TraceID().String())
	})

	t.Run("should propagate trace context but not baggage", func(t *testing.T) {
		clearOTelEnv(t)
		url, _ := newOTLPReceiver(t, http.StatusOK)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)

		shutdown := setupTestTracing(t, url)
		defer shutdown()

		member, err := baggage.NewMember("party", "glitter")
		is.NotError(t, err)
		bag, err := baggage.New(member)
		is.NotError(t, err)
		ctx := baggage.ContextWithBaggage(t.Context(), bag)

		ctx, span := otel.Tracer("test").Start(ctx, "propagate me")
		defer span.End()

		carrier := propagation.MapCarrier{}
		otel.GetTextMapPropagator().Inject(ctx, carrier)
		is.Equal(t, fmt.Sprintf("00-%v-%v-01", span.SpanContext().TraceID(), span.SpanContext().SpanID()), carrier.Get("traceparent"))
		is.Equal(t, "", carrier.Get("baggage"))
	})

	t.Run("should not write export errors to stderr", func(t *testing.T) {
		// Everything a process writes to its stderr can only be captured reliably from outside it, so this
		// test runs itself in a child process and checks everything the child writes there.
		if os.Getenv("GLUE_APP_TEST_EXPORT_ERRORS_CHILD") == "1" {
			clearOTelEnv(t)
			url, received := newOTLPReceiver(t, http.StatusUnauthorized)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)

			shutdown, err := setupTracing(t.Context(), "test-app", "abc123", "2026-08-21T09:41:00Z", onlyTo(url))
			is.NotError(t, err)

			_, span := otel.Tracer("test").Start(t.Context(), "rejected")
			span.End()

			_ = shutdown(t.Context())

			// Make sure the export was actually attempted and rejected, so there was an error to report
			is.Equal(t, 1, len(received()))
			return
		}

		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSetupTracing$/^should_not_write_export_errors_to_stderr$", "-test.count=1")
		cmd.Env = append(os.Environ(), "GLUE_APP_TEST_EXPORT_ERRORS_CHILD=1")
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		err := cmd.Run()
		is.NotError(t, err, stdout.String()+stderr.String())
		is.Equal(t, "", stderr.String())
	})
}

// setupTestTracing with [setupTracing], and return a function which shuts it down, flushing all ended spans
// to the exporter. The exporter can only reach the receiver at the given URL, see [onlyTo], unless the given
// exporter options replace its HTTP client.
//
// It deliberately leaves the global tracer provider and propagator in place afterwards, since there is no
// way back to the unset state a process starts in. Every test which relies on the globals sets them up itself.
func setupTestTracing(t *testing.T, receiverURL string, exporterOpts ...otlptracehttp.Option) func() {
	t.Helper()

	shutdown, err := setupTracing(t.Context(), "test-app", "abc123", "2026-08-21T09:41:00Z", append([]otlptracehttp.Option{onlyTo(receiverURL)}, exporterOpts...)...)
	is.NotError(t, err)

	return func() {
		t.Helper()
		is.NotError(t, shutdown(t.Context()))
	}
}

// useLocalReceiver for everything [start] exports, so it never goes to the default destination.
// It returns the receiver's URL and a function returning the requests received so far.
func useLocalReceiver(t *testing.T) (string, func() []otlpRequest) {
	t.Helper()

	clearOTelEnv(t)
	url, received := newOTLPReceiver(t, http.StatusOK)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)
	return url, received
}

// onlyTo gives the exporter an HTTP client which refuses to send anything anywhere but the receiver at the
// given URL, so that no test, however broken the code under test, can reach Honeycomb, a collector running
// on the same machine, or any other live service. An empty URL refuses everything.
func onlyTo(receiverURL string) otlptracehttp.Option {
	host := ""
	if receiverURL != "" {
		u, err := neturl.Parse(receiverURL)
		if err != nil {
			panic(err)
		}
		host = u.Host
	}
	return otlptracehttp.WithHTTPClient(&http.Client{Transport: onlyToTransport{host: host}})
}

type onlyToTransport struct {
	host string
}

func (rt onlyToTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.host == "" || req.URL.Host != rt.host {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("refusing to send to %v from a test", req.URL)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// clearOTelEnv variables, so the environment running the tests can't leak into them.
// The SDK counts an empty value as unset.
func clearOTelEnv(t *testing.T) {
	t.Helper()

	for _, kv := range os.Environ() {
		if key, _, _ := strings.Cut(kv, "="); strings.HasPrefix(key, "OTEL_") {
			t.Setenv(key, "")
		}
	}
}

// otlpRequest is what [newOTLPReceiver] records about a request it received.
type otlpRequest struct {
	Path   string
	Header http.Header
	Body   []byte
}

// newOTLPReceiver starts an OTLP/HTTP receiver which answers every request with the given status code.
// It returns the receiver's URL and a function returning the requests received so far.
func newOTLPReceiver(t *testing.T, status int) (string, func() []otlpRequest) {
	t.Helper()

	var lock sync.Mutex
	var reqs []otlpRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		lock.Lock()
		reqs = append(reqs, otlpRequest{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
		lock.Unlock()

		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)

	return srv.URL, func() []otlpRequest {
		lock.Lock()
		defer lock.Unlock()
		return slices.Clone(reqs)
	}
}

// decodeOTLPRequest body, which must be gzip-compressed protobuf.
func decodeOTLPRequest(t *testing.T, req otlpRequest) *collectortrace.ExportTraceServiceRequest {
	t.Helper()

	r, err := gzip.NewReader(bytes.NewReader(req.Body))
	is.NotError(t, err)
	body, err := io.ReadAll(r)
	is.NotError(t, err)

	var export collectortrace.ExportTraceServiceRequest
	is.NotError(t, proto.Unmarshal(body, &export))
	return &export
}

// recordingTransport is an [http.RoundTripper] which records request URLs and answers every request with
// an empty OTLP success response, without ever touching the network.
type recordingTransport struct {
	lock sync.Mutex
	urls []string
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
	}

	rt.lock.Lock()
	rt.urls = append(rt.urls, req.URL.String())
	rt.lock.Unlock()

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/x-protobuf"}},
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Request:    req,
	}, nil
}

// URLs requested so far.
func (rt *recordingTransport) URLs() []string {
	rt.lock.Lock()
	defer rt.lock.Unlock()
	return slices.Clone(rt.urls)
}
