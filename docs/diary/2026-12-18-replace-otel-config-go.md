# Diary: Replace otel-config-go with direct OpenTelemetry SDK setup

`/app/app.go` sets up tracing through `github.com/honeycombio/otel-config-go` v1.17.0, which was archived on 2026-12-09 and whose README now says to use the OpenTelemetry Go SDK directly. It also links `contrib/instrumentation/host` and gopsutil, which caused the Apple M6 init crash fixed in `/docs/diary/2026-12-17-fix-m1cpu-crash-apple-m6.md`, even though glue never emits metrics. The goal is to set up tracing with the SDK directly, keeping only behavior glue and its apps actually use, and to drop otel-config-go and everything it alone pulls in.

## Step 1: Research what otel-config-go does, and decide what to keep

**Author:** main

### Prompt Context

**Verbatim prompt:** Subagent-research what otel-config-go actually does.

1: Cleanup, only keep what we actually use. You can check Honeycomb through MCP for running apps, but keep that out of the diary etc.
2. Just OTEL_EXPORTER_OTLP_HEADERS=x-honeycomb-team=hcaik_… as far as I remember, I don't think I've ever set anything else
3: Still assume Honeycomb, but it should be overridable
4: Not sure, check ../app and ../c6v2 in subagents
**Interpretation:** Find out exactly what `otelconfig.ConfigureOpenTelemetry` does with glue's options, see what the apps built on glue rely on, and replace it with a lean direct-SDK setup rather than a feature-for-feature port.
**Inferred intent:** Get off an archived dependency and its transitive baggage (gopsutil, gRPC, b3, host instrumentation), while nothing the apps rely on changes.

### What I did
Three research sub-agents ran in parallel: one read the otel-config-go v1.17.0 source in the module cache, one checked how two apps built on glue use OpenTelemetry, and one looked at what running apps actually send. I then grepped the apps and glue for baggage use, since Markus remembered using it somewhere.

### Why
otel-config-go does a lot implicitly (environment parsing, propagators, resource detectors, error handling), so a replacement built only from the six options in `/app/app.go` would silently drop or change behavior. Knowing what's actually used is what lets us drop the rest deliberately.

### What worked
Reading the pinned source, not docs, gave exact precedence rules and edge cases. The findings that shape the requirements:

- The exporter is OTLP/HTTP protobuf, gzip, to `https://api.honeycomb.io/v1/traces`, with SDK default timeout and retry. `OTEL_EXPORTER_OTLP_HEADERS` reaches it as `x-honeycomb-team=...`; no `HONEYCOMB_*` variable is read anywhere.
- One batch span processor with SDK defaults. The sampler is plain `AlwaysSample`, not parent-based, so an incoming `traceparent` with sampled=0 is still sampled.
- Propagators are tracecontext plus baggage (from the `OTEL_PROPAGATORS` default).
- The resource has `service.name`, `service.version`, `service.approx_build_time`, `process.runtime.name`, `process.runtime.version`, `host.name`, and `telemetry.sdk.*` set to `otelconfig`/`1.17.0`. There's no `resource.Default()`, and the final resource is schemaless because of a semconv version conflict that otel-config-go ignores.
- It installs an error handler that only logs at `OTEL_LOG_LEVEL=debug`, so export errors are silent by default.
- The shutdown function flushes with no deadline, and calls `log.Fatalf` on error. A malformed `OTEL_*` env var also exits via `log.Fatalf`, and debug level dumps the config, API key included, to stderr.
- With metrics disabled, host instrumentation never starts, but the packages are linked.

The apps only call glue's `app.Start`, set only `OTEL_EXPORTER_OTLP_HEADERS`, and use tracers, span attributes, glue's `http.OpenTelemetry` middleware, and glue's `oteltest` package heavily in tests. They rely on `service.name` and on `service.version` being the VCS revision.

### What didn't work
Nothing failed in this step.

### What I learned
Baggage is effectively unused. The `http.OpenTelemetry` middleware already discards all baggage during extraction (`discardBaggage` in `/http/otel.go`), and no app sets baggage, so the only remaining path, app-set baggage traveling through the jobs runner's envelope (`/jobs/runner.go`), carries nothing. The jobs runner does depend on the global tracecontext propagator to carry trace context into jobs.

The SDK's default global error handler prints to stderr, so keeping export errors silent needs an explicit discarding handler, not just leaving otel-config-go's out.

### What was tricky
In otel-config-go, environment variables beat code options for endpoint, protocol, service name and version, and headers, but not for `OTEL_METRICS_ENABLED`. Several quirks (an `http://` endpoint failing without `INSECURE`, duplicated endpoint paths, header values not URL-decoded) go away by letting the SDK exporter read the standard env vars itself.

### What warrants review
Decisions agreed with Markus:

- Cleanup, not parity: keep only what's used, breaking changes are fine.
- Default endpoint stays `https://api.honeycomb.io`, overridable through the standard `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. Headers come from the standard `OTEL_EXPORTER_OTLP_HEADERS`.
- Keep `AlwaysSample`, so a caller can't switch off tracing for its requests by sending sampled=0.
- Export errors stay silent, as today.
- Tracecontext propagator only; baggage dropped.
- Drop `OTEL_TRACES_ENABLED`, `OTEL_PROPAGATORS`, and the operator override of the span attribute count limit; 512 is set in code.

### Future work
None yet.

## Step 2: Replace otel-config-go with direct SDK setup, test-first

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read your brief at /private/tmp/claude-502/s/872362944713/scratchpad/handoff-otel/brief.md and work from it.
**Interpretation:** Build the replacement the brief specifies: keep its eleven "Keep" items, drop otel-config-go and everything only it pulls in, test each kept behavior, and prove each test by planting the fault it guards against.
**Inferred intent:** A lean tracing setup glue fully understands, with the old behavior apps rely on pinned by tests, and no archived dependency or gopsutil in the build.

### What I did
I ran the full suite on the untouched tree first, so the after-change run had something to compare against. The packages that fail locally without Docker or `LETTERMINT_KEY` are `email/lettermint`, `postgrestest`, `s3`, `s3test`, and `sql`. I read the SDK and exporter source in the module cache (exporter env parsing, `NewHTTPConfig` precedence, `WithResource`, `NewTracerProvider`, the default error handler) before designing anything.

Then I wrote the tests in `/app/app_test.go` and watched them fail to compile against the missing function. After that I replaced the otel-config-go call in `/app/app.go` with an unexported `setupTracing(ctx, name, version, buildTime string, exporterOpts ...otlptracehttp.Option) (func(context.Context) error, error)`. It builds:

- a resource from `resource.New` with the telemetry SDK, process runtime name and version, and host detectors, plus `service.name`, `service.version`, and `service.approx_build_time` (the comment on that last one is kept);
- an `otlptracehttp` exporter with gzip. `WithEndpointURL("https://api.honeycomb.io/v1/traces")` is added only when both `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` are blank, and the exporter reads everything else from the environment itself;
- a tracer provider with one batcher, `AlwaysSample`, and `WithRawSpanLimits` built from `NewSpanLimits()` with `AttributeCountLimit = 512`.

Then it installs a discarding error handler, the tracecontext propagator, and the provider globally, and returns `tp.Shutdown`. `start` calls it with `context.WithoutCancel(ctx)` and defers a shutdown with a fresh 10-second context, logging any error. `raiseSpanAttributeCountLimit` and its tests are gone. The variadic exporter options exist only so tests can inject HTTP clients, and no exported identifier was added.

The tests cover these cases:

- an `httptest` OTLP receiver checks the path, protobuf content type, gzip, the header from `OTEL_EXPORTER_OTLP_HEADERS`, every required resource attribute, and the schema URL;
- 300 attributes arrive with none dropped, even with both attribute-count env vars set to 64;
- `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is used as is;
- the Honeycomb default is checked through a recording transport that never touches the network;
- an incoming sampled=0 `traceparent` still yields a recording, sampled span on the same trace;
- the global propagator injects `traceparent` and no `baggage`;
- a 401 from the receiver leaves stderr empty. This test re-runs itself as a child process, and the parent asserts that the child's stderr is empty and that the child really saw a rejected export.

### Why
The brief asks for a cleanup, not a port, but every kept behavior had to be pinned, because an app would only notice a regression in Honeycomb, long after the deploy. Letting the exporter read the standard env vars itself removes otel-config-go's quirks (a duplicated endpoint path, `http://` needing `INSECURE`, header values that weren't URL-decoded) instead of reimplementing them.

### What worked
Planting each fault, one at a time against a backup of `/app/app.go`, made each test fail with a clear message:

- `NoCompression`: `Expected "gzip", but got ""`, and the attribute test fails with `gzip: invalid header`.
- `WithHeaders(map[string]string{})` in code, which beats the env var: `Expected "hunter2", but got ""`.
- `ParentBased(AlwaysSample())`: `expected the span to be recording`.
- A composite propagator with `propagation.Baggage{}`: `Expected "", but got "party=glitter"`.
- `AttributeCountLimit = 128`: `Expected "300", but got "128"`.
- Removing the 512 override, so env's 64 applies: `Expected "300", but got "64"`.
- No `otel.SetErrorHandler`: the child's stderr carried `traces export: failed to send to http://127.0.0.1:.../v1/traces: 401 Unauthorized`.
- No Honeycomb default: `Expected "https://api.honeycomb.io/v1/traces", but got "https://localhost:4318/v1/traces"`.
- The Honeycomb default applied unconditionally: the receiver, attribute, traces-endpoint, and stderr tests all saw zero requests.
- No host detector: `Expected "mini5", but got ""`.

### What didn't work
`otlptracehttp.New` failed on the existing `TestStart` subtest that passes an already-cancelled context: `error setting up tracing: error creating trace exporter: context canceled`. Setup doesn't block, so `start` now gives it `context.WithoutCancel(ctx)`.

The first planted-fault round broke the brief's no-live-calls rule. With "Honeycomb default applied unconditionally" planted, the receiver tests sent real export requests to `https://api.honeycomb.io/v1/traces`, one of them carrying the fake header `x-honeycomb-team=hunter2`. No real key was involved and Honeycomb would have rejected them, but it shouldn't have happened. Since then every test exporter has had a guarding HTTP client, and Step 3 adds a guard that doesn't depend on the code under test at all.

`golangci-lint run` flagged `SA1019: go.opentelemetry.io/otel/sdk/trace.WithSpanLimits is deprecated: Use WithRawSpanLimits instead`. I switched to `WithRawSpanLimits(NewSpanLimits())` with the count overridden. That's what the SDK docs recommend, and unlike a hand-filled `SpanLimits` literal, a limit field added later can't silently become zero ("disabled" in raw mode).

Bumping the exporter to v1.47.0 forced `otelhttp` from v0.65.0 to v0.70.0 through `grpc-gateway` v2.30.0, which renamed plain `otelhttp` spans from `GET /` to `GET` and failed five `/http` tests. I asked the lead, who first chose to stay on v1.45.0. Step 3 covers the change of plan.

### What I learned
The default global error handler prints with the standard `log` package, which holds the stderr it had at init, so swapping `os.Stderr` in a test captures nothing. Only a child process makes the check honest. A child whose `-test.run` pattern matches nothing writes `testing: warning: no tests to run` to stderr, so the empty-stderr assertion also catches a stale pattern.

Exporter code options beat env vars (`NewHTTPConfig` applies env first, then options). That's why the Honeycomb default has to be conditional instead of always set, and why a code-level `WithHeaders` would silently drop the API key.

`sdktrace.WithResource` merges `resource.Environment()` underneath the given resource. That settles the precedence question, checked with a throwaway test that set `OTEL_SERVICE_NAME=from-env-service-name` and `OTEL_RESOURCE_ATTRIBUTES=service.name=from-env-attrs,service.version=env-version,deployment.environment.name=staging,host.name=env-host`. Code wins for every key glue sets (`service.name=test-app`, `service.version=abc123`, `host.name` from the detector), and env keys glue doesn't set are added (`deployment.environment.name=staging`). This reverses otel-config-go, where env beat code.

### What was tricky
Global state. `setupTracing` installs process-wide globals, and the first tracer provider in a process can't be put back, so the tests don't restore them; every test that relies on them sets them up itself. Telling apart what the SDK does natively from what glue must do: the batch processor still honours `OTEL_BSP_*`, the other span limits still honour their env vars, and the exporter still honours `OTEL_EXPORTER_OTLP_TIMEOUT`, certificates, and the like. Those are all "SDK defaults", which the brief allows.

### What warrants review
- `/app/app.go` `setupTracing`: the blank-means-unset check mirrors the exporter's own trimming. A non-blank but unparseable endpoint value makes glue skip the Honeycomb default while the exporter ignores the value and falls back to `localhost:4318`, so spans vanish silently. That's an operator error, left as is.
- A failing resource detector, such as `os.Hostname` failing, makes `start` return an error and the app exit. otel-config-go did the same, since it returned `resource.New`'s error too.
- `google.golang.org/grpc` is still linked. `otlptracehttp/internal/otlpconfig` and `go.opentelemetry.io/proto/otlp/collector/trace/v1` import it, at every exporter version, so it can't go while glue uses `otlptracehttp`. Everything else on the brief's drop list is gone from `go list -deps ./...`.
- Malformed `OTEL_EXPORTER_OTLP_*` env values are still reported once, at setup, by the SDK's internal logger on stderr. That's the SDK's own diagnostics, not export errors, and since v1.48.0 it redacts credentials.

### Future work
Captured in Step 3.

## Step 3: Bump to the newest OpenTelemetry modules, and self-review

**Author:** builder

### Prompt Context

**Verbatim prompt:** Lead here, change of plan from Markus: bump to the newest versions after all. Bring all go.opentelemetry.io modules glue requires (otel, sdk, trace, otlptrace, otlptracehttp, otelhttp, and the rest of that family) to their newest released versions (check with go list -m -u), plus whatever MVS forces along. Update the /http tests for the new otelhttp span names. Read the otelhttp changelog from v0.65.0 to the newest and check whether anything else changes in what glue middleware records (span names, attributes, semconv keys), and record each behavior change in the diary under What warrants review. If something beyond test expectations breaks, or a change looks like it hurts consumers, stop and ask. Then carry on with the rest of the brief.
**Interpretation:** Move every go.opentelemetry.io module glue requires to its newest release, fix what that breaks, find out exactly what changes in what glue's HTTP middleware records, and finish the brief: verification, review, diary, and commit.
**Inferred intent:** One upgrade that brings glue up to date with OpenTelemetry, with every consumer-visible change written down instead of discovered later in Honeycomb.

### What I did
`go list -m -u all` showed the newest releases. I ran `go get` for `otel`, `otel/sdk`, `otel/trace`, `otel/metric`, and `otel/log` at v1.48.0, `otlptrace` and `otlptracehttp` at v1.48.0, `otelhttp` at v0.73.0, `proto/otlp` at v1.12.0, and `auto/sdk` at v1.2.2, then `go mod tidy`. MVS also moved `grpc` to v1.85.0, `protobuf` to v1.36.12, `grpc-gateway` to v2.34.0, `genproto` and `httpsnoop`, and swapped `cenkalti/backoff/v5` for `v7`. `contrib/detectors/gcp` still has a newer version, but it's only in the graph through grpc and isn't required by glue.

The SDK at v1.48.0 uses semconv v1.45.0, so `/app` imports `semconv/v1.45.0` and the resource's schema URL is `https://opentelemetry.io/schemas/1.45.0`. Planting `WithSchemaURL(".../1.43.0")` fails setup with `conflicting Schema URL`, and the schema URL assertion pins it. Glue's other packages (`http`, `s3`, `sql`, `email/*`, `oteltest`) still import `semconv/v1.43.0` for span attributes. That doesn't conflict, because span attributes carry no schema URL, but see Future work.

To see what glue's middleware records, I put a throwaway probe test (since deleted) on a chi mux with `http.OpenTelemetry`. It recorded every attribute, name, kind, status, link, and event for four requests: a GET with route, query, user agent, `X-Forwarded-For`, and a sampled `traceparent`; a POST answering 500; an unmatched GET; and the non-standard method `WEIRD`. I ran it before and after the bump and diffed the output. I also read the otelhttp changelog from v0.66.0 to v0.73.0, and the otel-go v1.48.0 changelog.

I updated the five `/http` tests to expect `GET`, and fixed the comment in `/http/otel.go` explaining why glue's formatter is needed, whose premise had gone stale.

Then I ran the `fabrik:code-review` panel and addressed its findings.

### Why
The change of plan came from Markus. The probe is the only way to be sure what consumers will see. The changelog says what changed, the probe shows what changed for glue's exact configuration.

### What worked
The before/after probe diff was exactly one line: for a request with method `WEIRD`, `http.request.method` went from `GET` to `_OTHER`. Span names, kinds, statuses, links, events, and all other attributes are identical. All earlier planted faults still fail their tests on the new versions.

The review fixes were proven the same way:

- Shutdown with the cancelled app context instead of `context.WithoutCancel`: `TestStart/should_flush_spans_to_the_exporter_when_stopping` fails with `Expected "1", but got "0"`.
- Shutdown never called: the same test fails.
- An extra `WithEndpointURL("http://127.0.0.1:4318/v1/traces")`: the exact-host guard refuses it and the receiver test fails.
- `setupTracing` dropping the test's exporter options, with the proxy temporarily pointed at a local listener: the listener logged `CONNECT api.honeycomb.io:443 HTTP/1.1`. So the exporter's own transport went to the dead-end proxy and nowhere else, and the test failed after the exporter's 10-second retry bound.

### What didn't work
The bump failed five `/http` tests, all with the same message, for example `auth_test.go:760: no ended span named GET /, recorded [GET]`. They are the three `TestMiddlewareErrors/*_should_keep_the_error_description_under_an_otelhttp_handler` subtests and the two `TestMiddlewareTelemetryComposition/*_should_record_on_the_span_of_a_plain_otelhttp_handler` subtests. Only test expectations needed changing. Glue's own middleware names its spans with its own formatter.

The first wait on the review CLIs was moved to the background by the harness when the lead's message arrived. Their output files were empty when I first looked, but they finished normally later.

### What I learned
otelhttp v0.69.0 made its default span-name formatter follow HTTP semconv ("{method} {route}", or "{method}" alone, with "HTTP" for unknown methods) instead of returning the operation name passed to `NewHandler`. The formatter still runs a second time after the handler when `http.Request.Pattern` is set and no route was captured, and chi sets `Pattern`. Glue's own `spanName` still uses the raw method, so `WEIRD /things/{id}` stays the span name even though the attribute now says `_OTHER`.

otlptracehttp v1.48.0 retries transient network failures (connection refused, EOF, timeouts) within its 10-second timeout. Its new diagnostics for recovered retries use the internal logger at Debug level, which the default logger doesn't print, so export errors stay silent.

### What was tricky
Making "tests never reach a live service" hold even when the code under test is broken. The guarding HTTP client only works if the code passes it on, so `TestMain` now points `HTTP_PROXY`/`HTTPS_PROXY` at `127.0.0.1:1` and clears `NO_PROXY`. The exporter's own transport uses `http.ProxyFromEnvironment`, which never proxies loopback, so local receivers work and anything else dead-ends. On top of that, the test client is restricted to the exact receiver host and port, which also keeps a developer's local collector on `:4318` out of reach.

### What warrants review
Behavior changes from the bump, for glue's middleware and consumers:

- **`http.request.method` for non-standard methods** is now `_OTHER` instead of `GET` on glue's server spans, with `http.request.method_original` still recorded (probe diff). This is semconv-correct, and Honeycomb queries filtering on `http.request.method = GET` no longer catch odd methods.
- **Default span names of plain `otelhttp.NewHandler`** follow semconv (otelhttp v0.69.0, #8871): `GET` or `GET /route` instead of the operation string. Glue's middleware sets its own names and is unaffected. An app wrapping handlers in `otelhttp.NewHandler` directly would see renamed spans.
- **Client spans from `otelhttp.NewTransport`** are named after the method alone (`GET`), and non-standard methods use `HTTP`, instead of `HTTP GET` (v0.73.0, #10332). `NewTransport` now returns `http.RoundTripper`, since the exported `Transport` type is gone (#9955). Glue doesn't use either. Apps that do would need span-name filters and type declarations updated.
- **otelhttp metrics:** body-size metrics are opt-in, `url.scheme` on client metrics is opt-in, `server.address`/`server.port` on server metrics come from `WithServerName`, `http.route` was added to metrics, and server `Labeler` attributes no longer leak into client metrics (v0.68.0 to v0.73.0). Glue sets no meter provider, so glue itself emits no metrics. An app that installs one would see these.
- **`WithMessageEvents`** events no longer carry `http.read_bytes`/`http.wrote_bytes` (v0.72.0). Glue doesn't enable message events.
- **otelhttp semconv** moved from v1.39.0 to v1.45.0. The probe found no other attribute key changes in what glue records.
- **Exporter v1.48.0:** it retries transient network failures, an `http`/`https` endpoint scheme now beats `OTEL_EXPORTER_OTLP_INSECURE`, link trace state is exported, and credentials are redacted from env-parsing diagnostics (GHSA-g3pw-h497-xqr9). Strings that aren't valid UTF-8 no longer fail a whole export (GHSA-49pp-h3pg-v763).
- **Resource schema URL** is now `https://opentelemetry.io/schemas/1.45.0`. Under otel-config-go the resource was schemaless.

Review findings and what I did. The panel was Claude (fable, sub-agent), OpenAI gpt-6.3-astra at xhigh (codex), and Gemini (agy, configured default model), all on the v1.45.0 snapshot of the change:

- *Consensus, 3 of 3:* tests could reach Honeycomb if `setupTracing` dropped the test's exporter options, and `TestStart` had no guard at all. Fixed with the `TestMain` proxy guard, `start` passing exporter options on so `TestStart` gets the exact-host guard, and every guarded test pinned to its receiver's host and port.
- *Consensus, 2 of 3:* nothing tested that `start` flushes on stop. Added `TestStart/should_flush_spans_to_the_exporter_when_stopping`. The shutdown error log itself isn't asserted, since triggering a shutdown error needs a 10-second hang.
- *Consensus, 3 of 3:* `clearOTelEnv` cleared only six variables. It now clears every `OTEL_*` variable present.
- *Targeted check, comments:* test comments that leaned on SDK internals (the default handler's logger, the delegating provider) were reworded to the observable constraint. The "exporter counts a blank value as unset" comment became "A blank value counts as unset". The span-limit comment no longer mentions "main spans" (a convention of other glue packages) and now says correctly that the other limits keep their env vars. The sampler comment no longer talks about callers.
- *Promoted, verified:* codex noted that the guard allowed any loopback port, so a regression to the exporter's `localhost:4318` fallback could feed a developer's local collector. Verified in the code and fixed by the exact-host guard.
- Also changed: the shutdown comment says the app context *may* be cancelled, since the callback-error path doesn't cancel it. The error handler and propagator are now installed before the tracer provider.
- Dropped: agy's claim that a non-matching child `-test.run` passes silently (false: it writes `testing: warning: no tests to run` to stderr, verified), agy's claim that `OTEL_RESOURCE_ATTRIBUTES` isn't read (false: `WithResource` merges it), and five other single-reviewer minor items.

How to validate: `go test -count=1 -shuffle on ./app/ ./http/ ./jobs/ ./oteltest/ ./otel/`, and `go list -deps ./... | grep -E 'otel-config-go|gopsutil|purego|otlptracegrpc|otlpmetric|propagators/(b3|ot)|instrumentation/(host|runtime)'` should print nothing.

### Future work
- Glue's own packages (`http`, `s3`, `sql`, `email/*`, `oteltest`) still import `semconv/v1.43.0`. Moving them to v1.45.0 means reading its `MIGRATION.md` for key changes, which is a change of its own.
- Glue's `spanName` in `/http/otel.go` uses the raw request method, so a client sending arbitrary methods creates arbitrary span names, and the name disagrees with `http.request.method=_OTHER`. Semconv uses `HTTP` for unknown methods. This predates the change, and fixing it renames spans, so it needs a decision.
