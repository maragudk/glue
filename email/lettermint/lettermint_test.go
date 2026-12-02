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
	"net/mail"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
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

	t.Run("encodes non-ASCII display names as encoded-words", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ToName = "Søren Testersen"
		opts.ReplyTo = "someone@example.com"
		opts.ReplyToName = "Støtte"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		fields := rec.get().fields(t)
		is.EqualSlice(t, []any{`=?utf-8?b?U8O4cmVuIFRlc3RlcnNlbg==?= <you@example.com>`}, fields["to"].([]any))
		is.EqualSlice(t, []any{`=?utf-8?b?U3TDuHR0ZQ==?= <someone@example.com>`}, fields["reply_to"].([]any))
	})

	t.Run("lowercases the recipient email address", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.To = "YOU@Example.COM"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.EqualSlice(t, []any{`"You" <you@example.com>`}, rec.get().fields(t)["to"].([]any))
	})

	t.Run("sends the given reply-to instead of the configured one, lowercased", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ReplyTo = "Someone@Example.com"
		opts.ReplyToName = "Someone"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.EqualSlice(t, []any{`"Someone" <someone@example.com>`}, rec.get().fields(t)["reply_to"].([]any))
	})

	t.Run("sends the given reply-to without a name", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ReplyTo = "someone@example.com"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.EqualSlice(t, []any{`<someone@example.com>`}, rec.get().fields(t)["reply_to"].([]any))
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

	// The always-included keywords cannot be set in the options, so a keyword of the same name is
	// overwritten.
	t.Run("overrides a given keyword with the same name as an always-included one", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.Template = "new-email-notification"
		opts.Keywords = model.Keywords{"name": "Someone else"}

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		html := rec.get().fields(t)["html"].(string)
		is.True(t, strings.Contains(html, "<h1>Hi You!</h1>"), "name keyword was not overridden")
	})

	t.Run("leaves the given keywords alone", func(t *testing.T) {
		sender, _ := newSender(t, nil)

		opts := newSendOptions()
		opts.Keywords = model.Keywords{"title": "Hello"}

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.Equal(t, 1, len(opts.Keywords))
		is.Equal(t, "Hello", opts.Keywords["title"])
	})

	t.Run("escapes the keywords and the preheader", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.Preheader = `<b>{{title}}</b>`
		opts.Keywords = model.Keywords{"title": `<script>{{content}}</script>`, "content": "World"}

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		html := rec.get().fields(t)["html"].(string)
		is.True(t, strings.Contains(html, `<span class="preheader">&lt;b&gt;{{title}}&lt;/b&gt;</span>`), "preheader was not escaped, or was expanded")
		is.True(t, strings.Contains(html, `<h1>&lt;script&gt;{{content}}&lt;/script&gt;</h1>`), "keyword was not escaped, or was expanded")
	})

	// Nothing an address can be made to say from outside produces any of these, so each one is a
	// mistake in the options given, and panics rather than failing the send.
	panics := []struct {
		name     string
		adjust   func(opts *email.SendOptions)
		expected string
	}{
		{
			name:     "panics without a template",
			adjust:   func(opts *email.SendOptions) { opts.Template = "" },
			expected: "no email template given",
		},
		{
			name: "panics without a recipient email address",
			adjust: func(opts *email.SendOptions) {
				opts.To = " "
				opts.ToName = ""
			},
			expected: "no recipient email address given",
		},
		{
			name:     "panics on a recipient name without an address",
			adjust:   func(opts *email.SendOptions) { opts.To = "" },
			expected: "no recipient email address given",
		},
		{
			// Falling back to the configured reply-to here would answer a name with somebody else's
			// address.
			name:     "panics on a reply-to name without an address",
			adjust:   func(opts *email.SendOptions) { opts.ReplyToName = "Someone" },
			expected: `the reply-to has a display name "Someone" but no email address`,
		},
	}

	for _, test := range panics {
		t.Run(test.name, func(t *testing.T) {
			sender, rec := newSender(t, nil)

			opts := newSendOptions()
			test.adjust(&opts)

			defer func() {
				r := recover()
				is.True(t, r != nil, "SendTransactional did not panic")

				message, ok := r.(string)
				is.True(t, ok, "panic value is not a string")
				is.Equal(t, test.expected, message)

				is.Equal(t, 0, rec.requests())
			}()

			_ = sender.SendTransactional(t.Context(), opts)
		})
	}

	// An address can be made hostile by whoever supplies it, so a refused one fails the send and does
	// not panic: panicking would hand anyone who can influence an address a way to stop the process.
	refused := []struct {
		name     string
		adjust   func(opts *email.SendOptions)
		expected string
	}{
		{
			name:     "returns error on a recipient address that would change the structure of the header",
			adjust:   func(opts *email.SendOptions) { opts.To = "you@example.com>, <evil@example.com" },
			expected: `error creating recipient: email address contains '>', which would change the structure of the header`,
		},
		{
			name:     "returns error on a reply-to address that would change the structure of the header",
			adjust:   func(opts *email.SendOptions) { opts.ReplyTo = "someone@example.com\r\nBcc: evil@example.com" },
			expected: `error creating reply-to: email address contains '\r', which would change the structure of the header`,
		},
	}

	for _, test := range refused {
		t.Run(test.name, func(t *testing.T) {
			sender, rec := newSender(t, nil)

			opts := newSendOptions()
			test.adjust(&opts)

			err := sender.SendTransactional(t.Context(), opts)
			is.True(t, err != nil, "address was not rejected")
			is.Equal(t, test.expected, err.Error())

			// The address is refused before anything reaches Lettermint.
			is.Equal(t, 0, rec.requests())
		})
	}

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

	// Following a redirect would turn the POST into a GET without the email, and hand the token to
	// whatever host the redirect names.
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

	names := []struct {
		name     string
		opts     lettermint.NewSenderOptions
		expected string
	}{
		{
			name:     "panics on a configured reply-to name without its address",
			opts:     lettermint.NewSenderOptions{ReplyToEmailName: "Supporter"},
			expected: `ReplyToEmailAddress has a display name "Supporter" but no email address`,
		},
		{
			name:     "panics on a configured transactional name without its address",
			opts:     lettermint.NewSenderOptions{TransactionalEmailName: "Transactionaler"},
			expected: `TransactionalEmailAddress has a display name "Transactionaler" but no email address`,
		},
	}

	for _, test := range names {
		t.Run(test.name, func(t *testing.T) {
			defer func() {
				r := recover()
				is.True(t, r != nil, "NewSender did not panic")

				message, ok := r.(string)
				is.True(t, ok, "panic value is not a string")
				is.Equal(t, test.expected, message)
			}()

			lettermint.NewSender(test.opts)
		})
	}

	t.Run("does not panic on ordinary configured email addresses", func(t *testing.T) {
		lettermint.NewSender(lettermint.NewSenderOptions{
			ReplyToEmailAddress:       "support@localhost",
			TransactionalEmailAddress: "transactional@[192.168.1.1]",
		})
	})
}

// TestLiveSendTransactional sends through Lettermint for real, with the key and the recipient of the
// one delivered email from email/.env.test or the environment. Every send goes through [sendLive],
// which refuses a recipient outside example.com and maragu.dk before anything reaches Lettermint.
// The name shares no prefix with the other tests, so running those by name never sends an email.
func TestLiveSendTransactional(t *testing.T) {
	sender := letterminttest.NewSender(t)

	if os.Getenv("LETTERMINT_KEY") == "" || os.Getenv("LETTERMINT_TEST_RECIPIENT") == "" {
		t.Skip("set LETTERMINT_KEY and LETTERMINT_TEST_RECIPIENT to send through Lettermint")
	}

	// A real email to a person's inbox, to check by eye that the names and the email render.
	t.Run("sends an email with non-ASCII display names to a real recipient", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		replyTo := os.Getenv("REPLY_TO_EMAIL_ADDRESS")
		if replyTo == "" {
			replyTo = "support@example.com"
		}

		err := sendLive(t, sender, email.SendOptions{
			Keywords: model.Keywords{
				"title":   "Hej Søren",
				"content": "This email comes from the glue Lettermint live test. The recipient name should read Søren Testersen, and the reply-to name Maragu Støtte.",
			},
			Preheader:   "A test of display names with non-ASCII characters through Lettermint.",
			ReplyTo:     model.EmailAddress(replyTo),
			ReplyToName: "Maragu Støtte",
			Subject:     "glue Lettermint live test",
			Template:    "generic",
			To:          model.EmailAddress(os.Getenv("LETTERMINT_TEST_RECIPIENT")),
			ToName:      "Søren Testersen",
		})
		is.NotError(t, err)

		t.Log("Message ID:", messageID(t, sr.Ended()))
	})

	// Lettermint refuses a from address on a domain the account has not verified, before sending
	// anything, which shows how a real refusal comes back. The log has the body as it came.
	t.Run("returns the error from Lettermint for a from address on a domain that is not verified", func(t *testing.T) {
		sender := lettermint.NewSender(lettermint.NewSenderOptions{
			Emails:                    email.GetTemplates(),
			Key:                       os.Getenv("LETTERMINT_KEY"),
			Log:                       slog.New(slog.NewTextHandler(t.Output(), nil)),
			TransactionalEmailAddress: "nobody@example.com",
		})

		err := sendLive(t, sender, email.SendOptions{
			Subject:  "glue Lettermint live test",
			Template: "generic",
			To:       "someone@example.com",
		})
		is.True(t, err != nil, "send did not fail")
		t.Log("Error:", err)
		is.Equal(t, "error sending email, got http status code 422: The domain 'example.com' is not verified or does not belong to your account.", err.Error())
	})
}

// TestCheckLiveRecipient pins down the guard in [sendLive], since a real email must never reach a
// domain outside example.com and maragu.dk.
func TestCheckLiveRecipient(t *testing.T) {
	t.Run("accepts bare addresses at the live domains, in any case", func(t *testing.T) {
		for _, address := range []model.EmailAddress{"someone@example.com", "Someone@Example.COM", "markus@maragu.dk"} {
			is.NotError(t, checkLiveRecipient(address), string(address))
		}
	})

	t.Run("refuses anything else", func(t *testing.T) {
		addresses := []model.EmailAddress{
			"",
			"ok@lettermint.dev",
			"someone@sub.example.com",
			"someone@example.com.evil.com",
			"someone@maragu.dk.",
			"someone@evil.com,markus@maragu.dk",
			"someone@evil.com>, <markus@maragu.dk",
			`"Markus" <markus@maragu.dk>`,
			"markus@maragu.dk\r\nBcc: someone@evil.com",
		}
		for _, address := range addresses {
			is.True(t, checkLiveRecipient(address) != nil, "accepted "+string(address))
		}
	})
}

// sendLive through the given sender, failing the test before anything is sent when
// [checkLiveRecipient] refuses the recipient.
func sendLive(t *testing.T, sender *lettermint.Sender, opts email.SendOptions) error {
	t.Helper()

	if err := checkLiveRecipient(opts.To); err != nil {
		t.Fatal("refusing to send a real email:", err)
	}

	return sender.SendTransactional(t.Context(), opts)
}

// checkLiveRecipient returns an error unless the address is a single bare address at example.com or
// maragu.dk, the only domains a test may send a real email to.
func checkLiveRecipient(address model.EmailAddress) error {
	parsed, err := mail.ParseAddress(string(address))
	if err != nil || parsed.Name != "" || parsed.Address != string(address) {
		return fmt.Errorf("recipient %q is not a single bare email address", address)
	}

	domain := strings.ToLower(parsed.Address[strings.LastIndex(parsed.Address, "@")+1:])
	if domain != "example.com" && domain != "maragu.dk" {
		return fmt.Errorf("recipient %q is not at example.com or maragu.dk", address)
	}

	return nil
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

// messageID recorded on the lettermint.send span, failing the test when there is none.
func messageID(t *testing.T, spans []sdktrace.ReadOnlySpan) string {
	t.Helper()

	for _, attr := range findSpan(t, spans, "lettermint.send").Attributes() {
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
