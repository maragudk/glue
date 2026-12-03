package lettermint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/env"
	"maragu.dev/is"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/lettermint"
	"maragu.dev/glue/email/letterminttest"
	"maragu.dev/glue/model"
	"maragu.dev/glue/oteltest"
)

func TestSender_SendTransactional(t *testing.T) {
	t.Run("posts to the endpoint with the token and JSON headers", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		req := rec.get()
		is.Equal(t, http.MethodPost, req.method)
		is.Equal(t, "/v1/send", req.path)
		is.Equal(t, "lm_123abc", req.header.Get("x-lettermint-token"))
		is.Equal(t, "application/json", req.header.Get("Content-Type"))
		is.Equal(t, "application/json", req.header.Get("Accept"))
	})

	// Lettermint takes lowercase fields, with the recipients and reply-to as arrays. Anything else,
	// such as a route or tracking settings, is left to the project's configuration.
	t.Run("sends from, to, reply_to, subject, and html, and nothing else", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.Keywords = model.Keywords{"title": "Hello", "content": "World"}

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		fields := rec.get().fields(t)
		is.EqualSlice(t, []string{"from", "html", "reply_to", "subject", "to"}, slices.Sorted(maps.Keys(fields)))

		is.Equal(t, `"Transactionaler" <transactional@example.com>`, fields["from"].(string))
		is.EqualSlice(t, []any{`"You" <you@example.com>`}, fields["to"].([]any))
		is.EqualSlice(t, []any{`"Supporter" <support@example.com>`}, fields["reply_to"].([]any))
		is.Equal(t, "Hi", fields["subject"].(string))

		html := fields["html"].(string)
		is.True(t, strings.HasPrefix(html, "<!DOCTYPE html"), "html is not the rendered layout")
		is.True(t, strings.Contains(html, "<h1>Hello</h1>"), "title keyword was not replaced")
		is.True(t, strings.Contains(html, "<p>World</p>"), "content keyword was not replaced")
		is.True(t, strings.Contains(html, `<span class="preheader">Hey there.</span>`), "preheader was not replaced")
	})

	t.Run("leaves out reply_to when neither the sender nor the send has one", func(t *testing.T) {
		endpointURL, rec := newServer(t, nil)

		sender := lettermint.NewSender(lettermint.NewSenderOptions{
			Emails:                    os.DirFS("../emails"),
			EndpointURL:               endpointURL,
			TransactionalEmailAddress: "transactional@example.com",
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		fields := rec.get().fields(t)
		_, found := fields["reply_to"]
		is.True(t, !found, "a reply-to was sent")
		is.Equal(t, `<transactional@example.com>`, fields["from"].(string))
	})

	t.Run("sends the given reply-to instead of the configured one", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ReplyTo = "someone@example.com"
		opts.ReplyToName = "Someone"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.EqualSlice(t, []any{`"Someone" <someone@example.com>`}, rec.get().fields(t)["reply_to"].([]any))
	})

	// The sender fills in these three itself, from what it and the send were given, and the templates
	// under emails use them.
	t.Run("replaces the always-included keywords in the email", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.Template = "new-email-notification"
		opts.ToName = "You"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		html := rec.get().fields(t)["html"].(string)
		is.True(t, strings.Contains(html, "<h1>Hi You!</h1>"), "name keyword was not replaced")
		is.True(t, strings.Contains(html, ">Appy</a>"), "appName keyword was not replaced")
		is.True(t, strings.Contains(html, `href="http://localhost:1234"`), "baseURL keyword was not replaced")
	})

	// The options are checked before anything is sent.
	t.Run("panics on a reply-to name without an address, before sending anything", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ReplyToName = "Someone"

		defer func() {
			r := recover()
			is.True(t, r != nil, "SendTransactional did not panic")
			is.Equal(t, `the reply-to has a display name "Someone" but no email address`, r)
			is.Equal(t, 0, rec.requests())
		}()

		_ = sender.SendTransactional(t.Context(), opts)
	})

	t.Run("returns error on a recipient address that would change the structure of the header, and records it on the span", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.To = "you@example.com>, <evil@example.com"

		err := sender.SendTransactional(t.Context(), opts)
		is.True(t, err != nil, "address was not rejected")
		is.Equal(t, `error creating recipient: email address contains '>', which would change the structure of the header`, err.Error())

		// The address is refused before anything reaches Lettermint.
		is.Equal(t, 0, rec.requests())

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.Equal(t, codes.Error, span.Status().Code)
		is.Equal(t, "invalid recipient", span.Status().Description)
	})

	t.Run("returns no error on 202 with a message ID", func(t *testing.T) {
		sender, rec := newSender(t, accepted)

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)
		is.Equal(t, 1, rec.requests())
	})

	// Lettermint has accepted the email, so the send succeeded, message ID or not.
	accepts := []struct {
		name string
		body string
	}{
		{name: "returns no error on 202 with a body that is not JSON", body: "Accepted"},
		{name: "returns no error on 202 with a JSON body without a message ID", body: `{"status":"pending"}`},
	}

	for _, test := range accepts {
		t.Run(test.name, func(t *testing.T) {
			sr := oteltest.NewSpanRecorder(t)

			sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(test.body))
			})

			err := sender.SendTransactional(t.Context(), newSendOptions())
			is.NotError(t, err)

			span := findSpan(t, sr.Ended(), "lettermint.send")
			is.True(t, !oteltest.HasAttributeKey(span.Attributes(), "lettermint.message_id"), "has lettermint.message_id")
			is.True(t, span.Status().Code != codes.Error, "span status is error")
		})
	}

	// The status says Lettermint has accepted the email, so the send succeeded, whatever happens to
	// the body after it. The read error still goes on the span and in the log.
	t.Run("returns no error on 202 with a body that breaks off, and records the read error", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		endpointURL, _ := newServer(t, brokenBody(t, http.StatusAccepted))

		var log strings.Builder
		sender := lettermint.NewSender(lettermint.NewSenderOptions{
			Emails:      os.DirFS("../emails"),
			EndpointURL: endpointURL,
			Log:         slog.New(slog.NewTextHandler(&log, nil)),
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		span := findSpan(t, sr.Ended(), "lettermint.send")
		attrs := span.Attributes()
		is.True(t, oteltest.HasAttribute(attrs, semconv.HTTPResponseStatusCode(http.StatusAccepted)), "no http.response.status_code")
		is.True(t, !oteltest.HasAttributeKey(attrs, semconv.HTTPResponseBodySizeKey), "has http.response.body.size")
		is.True(t, !oteltest.HasAttributeKey(attrs, "lettermint.message_id"), "has lettermint.message_id")
		is.True(t, span.Status().Code != codes.Error, "span status is error")
		is.True(t, slices.ContainsFunc(span.Events(), func(e sdktrace.Event) bool { return e.Name == "exception" }), "no exception event")

		is.True(t, strings.Contains(log.String(), `msg="Sent email, but could not read the response body"`), "no log line")
		is.True(t, strings.Contains(log.String(), `error="unexpected EOF"`), "log line has no read error")
	})

	t.Run("returns error with the status on 503 with a body that breaks off", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, _ := newSender(t, brokenBody(t, http.StatusServiceUnavailable))

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.True(t, err != nil, "send did not fail")
		is.Equal(t, "error reading response body, got http status code 503: unexpected EOF", err.Error())

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.True(t, oteltest.HasAttribute(span.Attributes(), semconv.HTTPResponseStatusCode(http.StatusServiceUnavailable)), "no http.response.status_code")
		is.Equal(t, codes.Error, span.Status().Code)
		is.Equal(t, "read response failed", span.Status().Description)
	})

	// Following a redirect would hand the token to whatever host the redirect names, and a 302 like
	// this one would also turn the POST into a GET without the email.
	t.Run("returns error on a redirect, without following it", func(t *testing.T) {
		target, targetRec := newServer(t, nil)

		sender, rec := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.True(t, err != nil, "send did not fail")
		is.Equal(t, "error sending email, got http status code 302", err.Error())
		is.Equal(t, 1, rec.requests())
		is.Equal(t, 0, targetRec.requests())
	})

	t.Run("sends to Lettermint's send endpoint by default", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender := lettermint.NewSender(lettermint.NewSenderOptions{Emails: os.DirFS("../emails")})

		// The context is cancelled before the request is made, so nothing reaches Lettermint.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := sender.SendTransactional(ctx, newSendOptions())
		is.True(t, errors.Is(err, context.Canceled), "send did not fail with the cancelled context")

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.True(t, oteltest.HasAttribute(span.Attributes(), semconv.URLFull("https://api.lettermint.co/v1/send")), "wrong url.full")
		is.Equal(t, codes.Error, span.Status().Code)
	})

	t.Run("trims a trailing slash from the endpoint URL", func(t *testing.T) {
		endpointURL, rec := newServer(t, nil)

		sender := lettermint.NewSender(lettermint.NewSenderOptions{
			Emails:      os.DirFS("../emails"),
			EndpointURL: endpointURL + "/",
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)
		is.Equal(t, "/v1/send", rec.get().path)
	})

	// The bodies are the ones Lettermint really answers with, where it has been seen to.
	errorResponses := []struct {
		name     string
		status   int
		body     string
		expected string
	}{
		{
			name:     "returns error with the code and message from an error object",
			status:   http.StatusUnprocessableEntity,
			body:     `{"error":{"code":"VALIDATION_ERROR","message":"Invalid route provided."}}`,
			expected: `error sending email, got http status code 422, error code VALIDATION_ERROR: Invalid route provided.`,
		},
		{
			name:     "returns error with the code from an error object with details but no message",
			status:   http.StatusConflict,
			body:     `{"error":{"code":"IDEMPOTENCY_CONFLICT","details":{"key":"abc"}}}`,
			expected: `error sending email, got http status code 409, error code IDEMPOTENCY_CONFLICT`,
		},
		{
			name:     "returns error with the code from an error string",
			status:   http.StatusForbidden,
			body:     `{"error":"FORBIDDEN"}`,
			expected: `error sending email, got http status code 403, error code FORBIDDEN`,
		},
		{
			name:     "returns error with the message from a validation error",
			status:   http.StatusUnprocessableEntity,
			body:     `{"message":"The domain 'example.com' is not verified or does not belong to your account.","errors":{"from":["The domain 'example.com' is not verified or does not belong to your account."]}}`,
			expected: `error sending email, got http status code 422: The domain 'example.com' is not verified or does not belong to your account.`,
		},
		{
			name:     "returns error with the message from a body with only a message",
			status:   http.StatusUnauthorized,
			body:     `{"message":"Provided API token is invalid."}`,
			expected: `error sending email, got http status code 401: Provided API token is invalid.`,
		},
		{
			name:     "returns error on a rate limit",
			status:   http.StatusTooManyRequests,
			body:     `{"message":"Too Many Attempts."}`,
			expected: `error sending email, got http status code 429: Too Many Attempts.`,
		},
		{
			name:     "returns error on a body that is not JSON",
			status:   http.StatusBadGateway,
			body:     `<html><body>Bad gateway</body></html>`,
			expected: `error sending email, got http status code 502`,
		},
		{
			name:     "returns error on an empty body",
			status:   http.StatusInternalServerError,
			body:     ``,
			expected: `error sending email, got http status code 500`,
		},
		{
			name:     "returns error on a JSON body without an error code or message",
			status:   http.StatusServiceUnavailable,
			body:     `{"status":"down"}`,
			expected: `error sending email, got http status code 503`,
		},
		{
			name:     "returns error with the code from an error object and the message beside it",
			status:   http.StatusUnprocessableEntity,
			body:     `{"error":{"code":"VALIDATION_ERROR"},"message":"The given data was invalid."}`,
			expected: `error sending email, got http status code 422, error code VALIDATION_ERROR: The given data was invalid.`,
		},
		{
			name:     "returns error with the message from an error object whose code is not a string",
			status:   http.StatusUnprocessableEntity,
			body:     `{"error":{"code":422,"message":"Invalid route provided."}}`,
			expected: `error sending email, got http status code 422: Invalid route provided.`,
		},
		{
			name:     "returns error with the code from an error object whose message is not a string",
			status:   http.StatusUnprocessableEntity,
			body:     `{"error":{"code":"VALIDATION_ERROR","message":["a","b"]}}`,
			expected: `error sending email, got http status code 422, error code VALIDATION_ERROR`,
		},
		{
			name:     "returns error with the code from an error object beside a message that is not a string",
			status:   http.StatusUnprocessableEntity,
			body:     `{"error":{"code":"VALIDATION_ERROR"},"message":["a"]}`,
			expected: `error sending email, got http status code 422, error code VALIDATION_ERROR`,
		},
		{
			name:     "returns error with the first field error from a validation error without a message",
			status:   http.StatusUnprocessableEntity,
			body:     `{"errors":{"to.0":["The to.0 field must be a valid email address."],"from":["The from field is required."]}}`,
			expected: `error sending email, got http status code 422: The from field is required.`,
		},
		{
			name:     "returns error with the message from an error string that is not a code",
			status:   http.StatusUnauthorized,
			body:     `{"error":"Unauthenticated."}`,
			expected: `error sending email, got http status code 401: Unauthenticated.`,
		},
		{
			name:     "returns error on a 400 without a body",
			status:   http.StatusBadRequest,
			body:     ``,
			expected: `error sending email, got http status code 400`,
		},
	}

	for _, test := range errorResponses {
		t.Run(test.name, func(t *testing.T) {
			sender, rec := newSender(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			})

			err := sender.SendTransactional(t.Context(), newSendOptions())
			is.True(t, err != nil, "send did not fail")
			is.Equal(t, test.expected, err.Error())

			// A failed send is not retried.
			is.Equal(t, 1, rec.requests())
		})
	}

	t.Run("records a span with the email, the HTTP request, and the message ID", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, rec := newSender(t, accepted)

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.Equal(t, trace.SpanKindClient, span.SpanKind())
		is.Equal(t, "maragu.dev/glue/email/lettermint", span.InstrumentationScope().Name)

		attrs := span.Attributes()
		is.True(t, oteltest.HasAttribute(attrs, attribute.String("email.type", "transactional")), "no email.type")
		is.True(t, oteltest.HasAttribute(attrs, attribute.String("email.template", "generic")), "no email.template")
		is.True(t, oteltest.HasAttribute(attrs, semconv.HTTPRequestMethodPost), "no http.request.method")
		is.True(t, oteltest.HasAttribute(attrs, semconv.URLFull(rec.endpointURL)), "no url.full")
		is.True(t, oteltest.HasAttributeKey(attrs, semconv.HTTPRequestBodySizeKey), "no http.request.body.size")
		is.True(t, oteltest.HasAttribute(attrs, semconv.HTTPResponseStatusCode(http.StatusAccepted)), "no http.response.status_code")
		is.True(t, oteltest.HasAttributeKey(attrs, semconv.HTTPResponseBodySizeKey), "no http.response.body.size")
		is.True(t, oteltest.HasAttribute(attrs, attribute.String("lettermint.message_id", "msg_123")), "no lettermint.message_id")
		is.True(t, !oteltest.HasAttributeKey(attrs, "lettermint.error_code"), "has lettermint.error_code")
		is.True(t, span.Status().Code != codes.Error, "span status is error")
	})

	t.Run("records the error code and an error status on the span when the send fails", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"code":"VALIDATION_ERROR","message":"Invalid route provided."}}`))
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.True(t, err != nil, "send did not fail")

		span := findSpan(t, sr.Ended(), "lettermint.send")
		attrs := span.Attributes()
		is.True(t, oteltest.HasAttribute(attrs, semconv.HTTPResponseStatusCode(http.StatusUnprocessableEntity)), "no http.response.status_code")
		is.True(t, oteltest.HasAttribute(attrs, attribute.String("lettermint.error_code", "VALIDATION_ERROR")), "no lettermint.error_code")
		is.True(t, !oteltest.HasAttributeKey(attrs, "lettermint.message_id"), "has lettermint.message_id")
		is.Equal(t, codes.Error, span.Status().Code)
	})

	t.Run("records an error status on the span when the send fails without an error code", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.True(t, err != nil, "send did not fail")

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.True(t, !oteltest.HasAttributeKey(span.Attributes(), "lettermint.error_code"), "has lettermint.error_code")
		is.Equal(t, codes.Error, span.Status().Code)
	})
}

func TestNewSender(t *testing.T) {
	// Every configured address goes through the same check, and the panic has to say which one to fix.
	options := []struct {
		name     string
		opts     lettermint.NewSenderOptions
		expected string
	}{
		{
			name:     "names the reply-to address in the panic",
			opts:     lettermint.NewSenderOptions{ReplyToEmailAddress: "support@example.com>, <evil@example.com"},
			expected: `error creating name and email for ReplyToEmailAddress: email address contains '>', which would change the structure of the header`,
		},
		{
			name:     "names the transactional address in the panic",
			opts:     lettermint.NewSenderOptions{TransactionalEmailAddress: "transactional@example.com\rBcc: evil@example.com"},
			expected: `error creating name and email for TransactionalEmailAddress: email address contains '\r', which would change the structure of the header`,
		},
	}

	for _, test := range options {
		t.Run(test.name, func(t *testing.T) {
			defer func() {
				r := recover()
				is.True(t, r != nil, "NewSender did not panic")

				err, ok := r.(error)
				is.True(t, ok, "panic value is not an error")
				is.Equal(t, test.expected, err.Error())
			}()

			lettermint.NewSender(test.opts)
		})
	}
}

// TestLiveSendTransactional sends through the Lettermint API for real, with the key of a sandbox
// project from email/.env.test or the environment. A sandbox project accepts a send and simulates the
// outcome without delivering, and [requireSandbox] fails the test before any send when the key is not
// for one. Every recipient is a fixed example.com address.
// The from and reply-to addresses are those of TRANSACTIONAL_EMAIL_ADDRESS and REPLY_TO_EMAIL_ADDRESS,
// defaulting to support@mail.maragu.dev and support@maragu.dev, so the test needs only the key.
// It fails without LETTERMINT_KEY, and skips only under -short.
// The name shares no prefix with the other tests, so running those by name never sends an email.
func TestLiveSendTransactional(t *testing.T) {
	// [letterminttest.NewSender] loads the environment file over these, so the addresses in it win.
	t.Setenv("TRANSACTIONAL_EMAIL_ADDRESS", env.GetStringOrDefault("TRANSACTIONAL_EMAIL_ADDRESS", "support@mail.maragu.dev"))
	t.Setenv("REPLY_TO_EMAIL_ADDRESS", env.GetStringOrDefault("REPLY_TO_EMAIL_ADDRESS", "support@maragu.dev"))

	sender := letterminttest.NewSender(t)

	key := os.Getenv("LETTERMINT_KEY")
	if key == "" {
		t.Fatal("LETTERMINT_KEY is not set, set it to a sandbox project's key to send through Lettermint")
	}

	requireSandbox(t, key)

	t.Run("sends an email with a non-ASCII display name", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		err := sender.SendTransactional(t.Context(), email.SendOptions{
			Keywords: model.Keywords{
				"title":   "Hej Søren",
				"content": "This email comes from the glue Lettermint live test.",
			},
			Preheader: "A test of display names with non-ASCII characters through Lettermint.",
			Subject:   "glue Lettermint live test",
			Template:  "generic",
			To:        "someone@example.com",
			ToName:    "Søren Testersen",
		})
		is.NotError(t, err)

		span := findSpan(t, sr.Ended(), "lettermint.send")
		is.True(t, oteltest.HasAttribute(span.Attributes(), semconv.HTTPResponseStatusCode(http.StatusAccepted)), "response status is not 202")
		t.Log("Message ID:", messageID(t, span))
	})

	// Lettermint refuses a from address without a domain, before sending anything, which shows how a
	// real refusal comes back. The log has the body as it came.
	t.Run("returns the error from Lettermint for a from address without a domain", func(t *testing.T) {
		sender := lettermint.NewSender(lettermint.NewSenderOptions{
			Emails:                    email.GetTemplates(),
			Key:                       key,
			Log:                       slog.New(slog.NewTextHandler(t.Output(), nil)),
			TransactionalEmailAddress: "nobody",
		})

		err := sender.SendTransactional(t.Context(), email.SendOptions{
			Subject:  "glue Lettermint live test",
			Template: "generic",
			To:       "someone@example.com",
		})
		is.True(t, err != nil, "send did not fail")
		t.Log("Error:", err)

		// The wording is Lettermint's to change, so only the status and that a message, rather than an
		// error code, came with it are checked.
		message, found := strings.CutPrefix(err.Error(), "error sending email, got http status code 422: ")
		is.True(t, found, "error is not a 422 with a message")
		is.True(t, message != "", "error has no message from Lettermint")
	})
}

// requireSandbox fails the test unless the key is for a Lettermint sandbox project. It sends a request
// for a simulated delivery, which only a sandbox project accepts, from an unverified domain to
// example.com, so a live project refuses it on both counts and sends nothing.
func requireSandbox(t *testing.T, key string) {
	t.Helper()

	body := `{"from":"nobody@example.com","to":["someone@example.com"],"subject":"glue Lettermint sandbox check",` +
		`"html":"<p>Sandbox check.</p>","sandbox_result":"delivered"}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.lettermint.co/v1/send", strings.NewReader(body))
	is.NotError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-lettermint-token", key)

	// A redirect is not followed, so the token goes nowhere but Lettermint, and a request that hangs
	// fails the test instead of stalling it.
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 3 * time.Second,
	}
	res, err := client.Do(req)
	is.NotError(t, err)
	defer func() {
		_ = res.Body.Close()
	}()

	resBody, err := io.ReadAll(res.Body)
	is.NotError(t, err)

	var r struct {
		Sandbox bool `json:"sandbox"`
	}
	if res.StatusCode != http.StatusAccepted || json.Unmarshal(resBody, &r) != nil || !r.Sandbox {
		t.Fatalf("LETTERMINT_KEY is not for a sandbox project: got http status code %v and body %s", res.StatusCode, resBody)
	}
}

// request received by the test server.
type request struct {
	method string
	path   string
	header http.Header
	body   []byte
}

// fields of the JSON request body.
func (r request) fields(t *testing.T) map[string]any {
	t.Helper()

	var fields map[string]any
	is.NotError(t, json.Unmarshal(r.body, &fields))
	return fields
}

// recorder of the requests received by the test server.
type recorder struct {
	mu    sync.Mutex
	req   request
	count int

	// endpointURL the server answers on.
	endpointURL string
}

func (r *recorder) set(req request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.req = req
	r.count++
}

func (r *recorder) get() request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.req
}

// requests received so far.
func (r *recorder) requests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// accepted is how Lettermint answers a send it has queued.
func accepted(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(`{"message_id":"msg_123","status":"pending"}`))
}

// brokenBody answers with the given status and a Content-Length longer than the body it writes, then
// closes the connection, so reading the body fails after the status has come through.
func brokenBody(t *testing.T, status int) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error("error hijacking connection:", err)
			return
		}
		defer func() {
			_ = conn.Close()
		}()

		_, _ = fmt.Fprintf(buf, "HTTP/1.1 %v %v\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"message_id\":",
			status, http.StatusText(status))
		_ = buf.Flush()
	}
}

// newServer which records each request before delegating to the given handler, returning the
// endpoint URL to point a sender at and the recorder. A nil handler is [accepted].
func newServer(t *testing.T, h http.HandlerFunc) (string, *recorder) {
	t.Helper()

	if h == nil {
		h = accepted
	}

	var rec recorder

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("error reading request body:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		rec.set(request{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body})

		h(w, r)
	}))
	t.Cleanup(server.Close)

	rec.endpointURL = server.URL + "/v1/send"

	return rec.endpointURL, &rec
}

// newSender with every address configured, backed by [newServer].
func newSender(t *testing.T, h http.HandlerFunc) (*lettermint.Sender, *recorder) {
	t.Helper()

	endpointURL, rec := newServer(t, h)

	sender := lettermint.NewSender(lettermint.NewSenderOptions{
		AppName:                   "Appy",
		BaseURL:                   "http://localhost:1234",
		Emails:                    os.DirFS("../emails"),
		EndpointURL:               endpointURL,
		Key:                       "lm_123abc",
		ReplyToEmailAddress:       "support@example.com",
		ReplyToEmailName:          "Supporter",
		TransactionalEmailAddress: "transactional@example.com",
		TransactionalEmailName:    "Transactionaler",
	})

	return sender, rec
}

// newSendOptions for an ordinary email, which a test can adjust one field at a time.
func newSendOptions() email.SendOptions {
	return email.SendOptions{
		Preheader: "Hey there.",
		Subject:   "Hi",
		Template:  "generic",
		To:        "you@example.com",
		ToName:    "You",
	}
}

// messageID recorded on the span, failing the test when there is none.
func messageID(t *testing.T, span sdktrace.ReadOnlySpan) string {
	t.Helper()

	for _, attr := range span.Attributes() {
		if attr.Key == "lettermint.message_id" {
			return attr.Value.AsString()
		}
	}
	t.Fatal("no message ID on the span")
	return ""
}

func findSpan(t *testing.T, spans []sdktrace.ReadOnlySpan, name string) sdktrace.ReadOnlySpan {
	t.Helper()

	for _, span := range spans {
		if span.Name() == name {
			return span
		}
	}
	t.Fatalf("no span named %v", name)
	return nil
}
