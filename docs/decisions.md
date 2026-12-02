# Project Decisions

This document records significant architectural and design decisions made throughout the project's development.

## 2026-08-10: The `postmark` sender guards header structure but does not validate email addresses

While fixing display-name quoting per RFC 5322 (issue #180, PR #182), review found that the email address itself also reaches the `To`/`From`/`ReplyTo` headers verbatim, so a hostile address could smuggle a second recipient or split the header. We had to decide how much the sender should check.

Alternatives considered:

- Full validation with `model.EmailAddress.IsValid()`: rejects all known attack payloads, but also rejects working addresses such as `a@localhost`, internationalised domain names, and address literals — a behaviour change with real breakage risk for consumers.
- Narrow structural guard: reject only characters that can restructure the header (`<`, `>`, `,`, C0 controls, DEL). Everything else passes through as given.

Decision: the narrow guard, and reject rather than sanitise. `createNameAndEmail` returns an error for a structurally dangerous address (`NewSender` panics on a bad configured address, matching the existing fail-fast-on-bad-config pattern), because silently rewriting an address risks delivering to a different mailbox than the caller asked for. The sender deliberately makes no claim about address validity or deliverability — that remains the application's concern. A consequence is mild over-rejection: RFC 5321-legal quoted local parts like `"very,unusual"@example.com` are refused, accepted as the price of one simple rule instead of two.

## 2026-08-24: A client's trace context and baggage never become this service's own

Honeycomb showed every `POST /mcp` server span in production parented to a trace we never see: the client sent `traceparent`, `otelhttp` extracted it, and our main spans dangled off a missing root. One client even grouped two MCP calls and a token refresh under a single trace ID of its own choosing (issue #197). A client outside our control was deciding both the grouping and the sampling of our telemetry.

Alternatives considered:

- Stop configuring propagators globally: kills outbound injection and the enqueue-time trace context the `jobs` queue carries, so a job would no longer join the request's trace. Far too broad.
- `otelhttp.WithPublicEndpointFn` answering true for every request: the literal "every server span is a root" reading. But `trace.WithNewRoot` severs *any* parent in the context, and `otelhttp` links only a parent which is remote, so a span started above the middleware in the same process — another copy of this middleware, a consumer's own tracing middleware, an in-process `ServeHTTP` — would be dropped with nothing recording that it existed.
- Answering true only when the extracted span context is remote.

Decision: the last one. `OpenTelemetry` passes `otelhttp.WithPublicEndpointFn(func(r *http.Request) bool { return trace.SpanContextFromContext(r.Context()).IsRemote() })`, unconditional in the sense that matters — there is no option to turn it off, since no client is trusted enough to parent our spans. A request which brought trace context gets a trace root of its own plus a span link to the remote context, which keeps the correlation available without granting control. A request whose context already holds a local span keeps that span as its parent, because that parent is this process's own and severing it would lose a real connection for nothing.

`otelhttp` v0.65.0 has no plain `WithPublicEndpoint()` any more, only the function form, so the predicate was the available shape regardless.

Baggage is the same problem wearing different clothes, and gets a blunter answer. It is client-controlled key-value state which rides the context into handlers, out through anything the propagator is injected into, and into the job envelopes the queue persists, so a client which sets it writes into places it has no business reaching.

The precise alternative was to discard only the baggage the request carried, preserving any the context already held so that an in-process `ServeHTTP` kept its own. It distinguishes baggage by when it entered the context rather than where it came from, which leaves a hole — tracing above the middleware which extracts baggage itself defeats the discard — and it is machinery for a use nothing has.

Decision: discard all of it. `OpenTelemetry` hands `otelhttp.WithPropagators` a `discardBaggage`, which delegates extraction to the global propagator and then returns the context with no baggage at all. No baggage crosses the HTTP layer, whatever its source, and no hole is left where one source slips through. Because the discard happens during extraction rather than below it, the baggage is gone before the server span starts, so a sampler or span processor does not see it either. `Inject` and `Fields` delegate to the global propagator, since `discardBaggage` has to satisfy `propagation.TextMapPropagator` whole; only extraction changes. Outbound propagation and the queue's enqueue-time trace context go through the global propagator directly and are untouched.

Baggage set while handling a request still propagates from there, but that is a consequence rather than a supported feature. Carrying baggage through the HTTP layer would be a deliberate change to make when something actually needs it.

## 2026-08-26: `oteltest` installs a switchable stand-in, rather than pinning the global OTel defaults once

`oteltest.NewSpanRecorder` set the global `TracerProvider` for a test and restored `otel.GetTracerProvider()`'s prior value in cleanup. That "save, then restore" pattern is unsafe against `go.opentelemetry.io/otel`'s actual global state: its defaults for both the tracer provider and the text map propagator are placeholders that, once any concrete value is ever set, wire their delegate to it permanently for the life of the process. If a helper's "previous" ever turned out to be that raw placeholder (i.e. the helper ran first in a test binary), restoring it would not undo the installation; it would leave the placeholder permanently forwarding to whatever the helper had installed.

We had already hit this for the propagator (`http/otel_test.go`'s `usePropagators`, from the issue-197 work): no shutdown mechanism exists to neutralize a leaked propagator, so that helper always left a known-inert composite behind in cleanup rather than trying to restore "previous". A follow-up review of `oteltest.NewSpanRecorder` found the identical pattern for the tracer provider, unfixed.

A first attempt fixed this by pinning: an unexported `pinGlobals`, a `sync.OnceFunc` that unconditionally installed an inert stand-in (a no-op tracer provider, an empty composite propagator) as the very first `otel.SetTracerProvider`/`otel.SetTextMapPropagator` call in the process, before any helper ever saved "previous". A second-opinion review (external, via the `codex` CLI) found this itself broke valid library usage in two ways CLAUDE.md's "design for correctness across all valid uses of the public API" rule exists to catch: (1) a consumer who configures a real provider or propagator before the first `oteltest` helper runs (in their own `TestMain`, for instance) had it silently destroyed, since the pin overwrote it unconditionally and "restore previous" then restored the pin's own inert value instead of the consumer's; (2) a `trace.Tracer` obtained via `otel.Tracer(name)` and cached before the first helper call — exactly what `jobs.WithTracing` in this same module does at construction time — binds permanently, by the SDK's one-time delegate-wiring, to whatever the pin installed (an inert no-op), so that tracer's spans silently stopped reaching any later `NewSpanRecorder`. The pin traded one invisible hazard for two others.

Alternatives considered:

- Keep the simple pin, since it fixed the originally reported leak: rejected, because it introduced its own silent-breakage modes for valid consumer usage, which is worse than the bug it fixed for a library with unknown, uncontrolled callers.
- Detect "already configured" and skip pinning in that case, but keep a flat no-op/noop-provider swap otherwise: rejected on its own, because it only fixes the "don't destroy a pre-configured value" half (finding 1) — a tracer cached before the first helper call in an otherwise-untouched process would still bind permanently to the flat no-op, since nothing about a plain pinned value can retarget a reference that already resolved against it.
- A "switchable" stand-in: install a small delegating `trace.TracerProvider`/`propagation.TextMapPropagator` that this package owns, once, as literally the only value it ever passes to `otel.SetTracerProvider`/`otel.SetTextMapPropagator`; have every helper swap the stand-in's internal target field instead of calling those functions again. Chosen.

Decision: `oteltest` now has `switchableTracerProvider`/`switchableTracer`/`switchablePropagator` (`oteltest/switchable.go`), each resolving a mutex-guarded `target` live on every call rather than fixing one when first obtained — the property that lets a `trace.Tracer` cached before this package's stand-in was ever installed still follow a later swap, since the SDK's one-time delegate wiring ends up binding such a tracer to the stand-in itself, and the stand-in never stops re-resolving. `NewSpanRecorder`/`UsePropagators` swap the stand-in's target instead of ever calling `otel.SetTracerProvider`/`otel.SetTextMapPropagator` themselves, a plain, always-safe field assignment regardless of nesting depth or SDK internals.

A first version of this design installed both stand-ins once only, via a `sync.OnceFunc` named `install`, deciding each one's starting target against a snapshot captured at this package's own initialization to tell a consumer's real pre-configuration apart from nothing having touched the global yet. A second review round found the gap this left: `install` being spent after its first run meant a consumer calling `otel.SetTracerProvider`/`otel.SetTextMapPropagator` *after* that first run detached the stand-in from the global — the global became the consumer's value, `NewSpanRecorder`/`UsePropagators` went on mutating a stand-in nothing read any more, and the recorder silently received no spans. The once-only shape only protected the "before the first helper call" half of the timeline, not the "any time after" half.

Decision (revised): the once-only `install` was replaced with `ensureAttached`, called on every helper entry rather than only the first. It reconciles rather than assumes: when the current global isn't this package's own stand-in — whether nothing has attached one yet, or something else took its place since the last attachment — it reattaches, adopting whatever is current as the new target, with the same fallback-to-inert-stand-in exception for a still-genuinely-untouched global (avoiding the self-referencing-target cycle). Critically, reattachment always reuses the *same* `switchableTracerProvider`/`switchablePropagator` object rather than constructing a new one: a `trace.Tracer` the SDK had already bound to that specific object (during the process's real first-ever `Set` call) only keeps working correctly if the object it's bound to keeps being the one whose target gets updated — replacing it on every detach would have silently reintroduced the pre-cached-tracer problem for the "detached after first attachment" case. This also let the separate once-ness mechanism disappear entirely: reconciliation already has to run every time attachment could have been lost, so a spent-once flag added a second piece of state to reason about for no remaining benefit.

Each of the five safety properties this design guarantees (a pre-configured provider/propagator survives; a pre-cached tracer/propagator reference still delivers after a later swap; a provider/propagator replaced *after* an earlier helper call reattaches and still restores correctly on cleanup; nested helper calls restore correctly; a pristine process leaks nothing after cleanup) is backed by its own test, including two which re-exec the test binary as a subprocess (`oteltest/pristine_test.go`) since the SDK's one-time delegate wiring can only be observed in a process where nothing has touched it yet, and Go tests can't get that guarantee for themselves once another test in the same binary has run. One residual case is out of reach regardless: a `trace.Tracer` or propagator reference bound directly to something else before either stand-in ever existed in the process stays bound to that other value — an existing property of the OpenTelemetry API itself, not something a test helper can change, and documented as such rather than left implicit.

## 2026-12-02: glue no longer offers a provider-hosted unsubscribe link

Adding a Lettermint sender alongside Postmark meant deciding what to do with the `unsubscribe` keyword. Passing it made the `postmark` sender put Postmark's `{{{ pm:unsubscribe }}}` substitution tag in the layout footer, so Postmark rendered a link and kept the opt-out on its own suppression list. The `postmark` sender also carried a `broadcast` message stream and marketing from-address that nothing could reach any more.

Alternatives considered:

- Keep the keyword for Postmark only: the two senders would no longer be interchangeable behind `email.Sender`, which is the point of the interface.
- Find a Lettermint equivalent: Lettermint has no unsubscribe placeholder for transactional routes.
- Drop the keyword: apps that need unsubscribe handle it themselves.

Decision: drop it. The opt-out record lived only at the provider, so switching providers would silently lose every opt-out, and the app had no record of its own to carry over. An app that needs unsubscribe now owns the link, the opt-out record, and the check before sending. The `{{unsubscribe}}` placeholder and the empty footer around it are gone from the default layout, and an app layout that still has the placeholder renders it literally unless the app passes a keyword of that name. The `broadcast` stream, the marketing branch, and `MarketingEmailAddress`/`MarketingEmailName` are removed from `postmark.NewSenderOptions` along with it. Both are breaking changes, made on purpose.

## 2026-12-02: The `lettermint` sender uses plain `net/http`, trusts any 2xx, and refuses redirects

The new `lettermint.Sender` had to decide how to talk to Lettermint and what counts as a sent email.

Alternatives considered:

- Lettermint's Go SDK: young, and one more dependency for a single POST. The `postmark` sender already shows the shape with plain `net/http`, so the two senders read alike.
- Treating only 202 as success: Lettermint documents 202, but any 2xx means it took the email, and failing a send it accepted would risk a retry sending it twice.
- A special case for suppressed recipients, like the `postmark` sender's ErrorCode 406: Lettermint accepts a send to a suppressed address with 202, skips it, and reports that only by webhook. There is nothing at send time to special-case.
- Following redirects, as `net/http` does by default: a 301 or 302 turns the POST into a GET without the email, and the `x-lettermint-token` header goes along to whatever host the redirect names. With any 2xx counting as success, the redirect target answering 200 would make a lost email look sent.

Decision: plain `net/http`, any 2xx is a sent email, no suppression case, and redirects are refused with `http.ErrUseLastResponse`, so a 3xx fails the send like any other non-2xx status. The `postmark` sender still follows redirects. Markus left it that way on purpose: Postmark's API does not redirect sends, so the risk is low, and changing it was outside this work.

## 2026-12-02: The live Lettermint test runs against a sandbox project and fails without a key

`TestLiveSendTransactional` sends through the real Lettermint API, which is the only way to check what the API accepts and how it refuses. A test that sends real email can't run on every `make test` and CI run, and the project rule is that a test only skips under `-short`.

Alternatives considered:

- An opt-in build tag or variable: the test would almost never run, and CI would never exercise the real API.
- Skipping without the key, so pull requests from forks, which get no secrets, would pass: rejected, because a skipped test looks like a passing one and a missing key would silently turn the check off.

Decision: the test runs whenever `LETTERMINT_KEY` is set, with the key of a Lettermint sandbox project, which accepts sends and simulates the outcome without delivering. It fails without the key, with a message that says so, and skips only under `-short`. Before any send, it asks for a simulated delivery, which only a sandbox project accepts, and fails if the key is not a sandbox key. Every recipient is a fixed `example.com` address.
