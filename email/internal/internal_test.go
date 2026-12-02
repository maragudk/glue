package internal_test

import (
	"os"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/is"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/internal"
	"maragu.dev/glue/model"
	"maragu.dev/glue/oteltest"
)

func TestComposer_Compose(t *testing.T) {
	t.Run("composes the recipient, the configured reply-to, and the HTML body, leaving the span alone", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		_, span := otel.Tracer("test").Start(t.Context(), "test")
		e, err := newComposer().Compose(span, newSendOptions())
		span.End()
		is.NotError(t, err)

		spans := sr.Ended()
		is.Equal(t, 1, len(spans))
		is.Equal(t, codes.Unset, spans[0].Status().Code)
		is.Equal(t, 0, len(spans[0].Events()))

		is.Equal(t, `"You" <you@example.com>`, e.To)
		is.Equal(t, `"Supporter" <support@example.com>`, e.ReplyTo)
		is.True(t, strings.HasPrefix(e.HTML, "<!DOCTYPE html"), "email is not inside the layout")
		is.True(t, strings.Contains(e.HTML, `<span class="preheader">Hey there.</span>`), "preheader was not replaced")
	})

	t.Run("lowercases the recipient email address", func(t *testing.T) {
		opts := newSendOptions()
		opts.To = "YOU@Example.COM"

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.Equal(t, `"You" <you@example.com>`, e.To)
	})

	t.Run("encodes non-ASCII display names as encoded-words", func(t *testing.T) {
		opts := newSendOptions()
		opts.ToName = "Søren Testersen"
		opts.ReplyTo = "someone@example.com"
		opts.ReplyToName = "Støtte"

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.Equal(t, `=?utf-8?b?U8O4cmVuIFRlc3RlcnNlbg==?= <you@example.com>`, e.To)
		is.Equal(t, `=?utf-8?b?U3TDuHR0ZQ==?= <someone@example.com>`, e.ReplyTo)
	})

	t.Run("uses the given reply-to instead of the configured one, lowercased", func(t *testing.T) {
		opts := newSendOptions()
		opts.ReplyTo = "Someone@Example.com"
		opts.ReplyToName = "Someone"

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.Equal(t, `"Someone" <someone@example.com>`, e.ReplyTo)
	})

	t.Run("uses the given reply-to without a name", func(t *testing.T) {
		opts := newSendOptions()
		opts.ReplyTo = "someone@example.com"

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.Equal(t, `<someone@example.com>`, e.ReplyTo)
	})

	t.Run("leaves the reply-to empty when neither the composer nor the options have one", func(t *testing.T) {
		c := newComposer()
		c.ReplyTo = ""

		e, err := c.Compose(noSpan(t), newSendOptions())
		is.NotError(t, err)
		is.Equal(t, "", e.ReplyTo)
	})

	// The composer fills in these three itself, from what it and the options were given, and the
	// templates under emails use them.
	t.Run("replaces the always-included keywords in the email", func(t *testing.T) {
		opts := newSendOptions()
		opts.Template = "new-email-notification"

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.True(t, strings.Contains(e.HTML, "<h1>Hi You!</h1>"), "name keyword was not replaced")
		is.True(t, strings.Contains(e.HTML, ">Appy</a>"), "appName keyword was not replaced")
		is.True(t, strings.Contains(e.HTML, `href="http://localhost:1234"`), "baseURL keyword was not replaced")
	})

	t.Run("trims whitespace from the app name and a trailing slash from the base URL", func(t *testing.T) {
		c := newComposer()
		c.AppName = " Appy\n"
		c.BaseURL = "http://localhost:1234/"

		opts := newSendOptions()
		opts.Template = "new-email-notification"

		e, err := c.Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.True(t, strings.Contains(e.HTML, ">Appy</a>"), "appName keyword was not trimmed")
		is.True(t, strings.Contains(e.HTML, `href="http://localhost:1234"`), "baseURL keyword was not trimmed")
	})

	// The always-included keywords cannot be set in the options, so a keyword of the same name is
	// overwritten.
	t.Run("overrides given keywords with the same names as the always-included ones", func(t *testing.T) {
		opts := newSendOptions()
		opts.Template = "new-email-notification"
		opts.Keywords = model.Keywords{"name": "Someone else", "appName": "Other app", "baseURL": "http://example.com"}

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.True(t, strings.Contains(e.HTML, "<h1>Hi You!</h1>"), "name keyword was not overridden")
		is.True(t, strings.Contains(e.HTML, ">Appy</a>"), "appName keyword was not overridden")
		is.True(t, strings.Contains(e.HTML, `href="http://localhost:1234"`), "baseURL keyword was not overridden")
	})

	t.Run("replaces the given keywords and leaves the map alone", func(t *testing.T) {
		opts := newSendOptions()
		opts.Keywords = model.Keywords{"title": "Hello"}

		e, err := newComposer().Compose(noSpan(t), opts)
		is.NotError(t, err)
		is.True(t, strings.Contains(e.HTML, "<h1>Hello</h1>"), "title keyword was not replaced")

		is.Equal(t, 1, len(opts.Keywords))
		is.Equal(t, "Hello", opts.Keywords["title"])
	})

	// Nothing an address can be made to say from outside produces any of these, so each one is a
	// mistake in the options given, and panics rather than returning an error.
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
		{
			name: "panics without a template before looking at the addresses",
			adjust: func(opts *email.SendOptions) {
				opts.Template = ""
				opts.To = "you@example.com>, <evil@example.com"
			},
			expected: "no email template given",
		},
	}

	for _, test := range panics {
		t.Run(test.name, func(t *testing.T) {
			opts := newSendOptions()
			test.adjust(&opts)

			defer func() {
				r := recover()
				is.True(t, r != nil, "Compose did not panic")

				message, ok := r.(string)
				is.True(t, ok, "panic value is not a string")
				is.Equal(t, test.expected, message)
			}()

			_, _ = newComposer().Compose(noSpan(t), opts)
		})
	}

	// An address can be made hostile by whoever supplies it, so a refused one is an error and does not
	// panic: panicking would hand anyone who can influence an address a way to stop the process.
	refused := []struct {
		name     string
		adjust   func(opts *email.SendOptions)
		expected string
		status   string
	}{
		{
			name:     "returns error on a recipient address that would change the structure of the header",
			adjust:   func(opts *email.SendOptions) { opts.To = "you@example.com>, <evil@example.com" },
			expected: `error creating recipient: email address contains '>', which would change the structure of the header`,
			status:   "invalid recipient",
		},
		{
			name:     "returns error on a reply-to address that would change the structure of the header",
			adjust:   func(opts *email.SendOptions) { opts.ReplyTo = "someone@example.com\r\nBcc: evil@example.com" },
			expected: `error creating reply-to: email address contains '\r', which would change the structure of the header`,
			status:   "invalid reply-to",
		},
		{
			name: "returns error on a refused recipient address before checking the reply-to",
			adjust: func(opts *email.SendOptions) {
				opts.To = "you@example.com>, <evil@example.com"
				opts.ReplyToName = "Someone"
			},
			expected: `error creating recipient: email address contains '>', which would change the structure of the header`,
			status:   "invalid recipient",
		},
	}

	for _, test := range refused {
		t.Run(test.name+", and records it on the span", func(t *testing.T) {
			sr := oteltest.NewSpanRecorder(t)

			opts := newSendOptions()
			test.adjust(&opts)

			_, span := otel.Tracer("test").Start(t.Context(), "test")
			e, err := newComposer().Compose(span, opts)
			span.End()

			is.True(t, err != nil, "address was not rejected")
			is.Equal(t, test.expected, err.Error())
			is.Equal(t, internal.Email{}, e)

			spans := sr.Ended()
			is.Equal(t, 1, len(spans))
			is.Equal(t, codes.Error, spans[0].Status().Code)
			is.Equal(t, test.status, spans[0].Status().Description)
			is.Equal(t, 1, len(spans[0].Events()), "error was not recorded")
		})
	}
}

// newComposer with everything configured.
func newComposer() internal.Composer {
	return internal.Composer{
		AppName: "Appy",
		BaseURL: "http://localhost:1234",
		Emails:  os.DirFS("../emails"),
		ReplyTo: internal.MustAddress("SomeOption", "Supporter", "support@example.com"),
	}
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

// noSpan for a test that does not look at the span, one that records nothing.
func noSpan(t *testing.T) trace.Span {
	t.Helper()
	return trace.SpanFromContext(t.Context())
}
