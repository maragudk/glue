package postmark_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/codes"
	"maragu.dev/is"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/postmark"
	"maragu.dev/glue/oteltest"
)

func TestSender_SendTransactional(t *testing.T) {
	t.Run("returns error on status code 422 and errors from API", func(t *testing.T) {
		sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, err := w.Write([]byte(`{"ErrorCode":100, "Message":"Datacenter burning."}`))
			is.NotError(t, err)
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.Equal(t, "error sending email, got error code 100", err.Error())
	})

	t.Run("returns error on 300+ HTTP status code from API", func(t *testing.T) {
		sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.Equal(t, "error sending email, got http status code 500", err.Error())
	})

	t.Run("does not return error on inactive recipient", func(t *testing.T) {
		sender, _ := newSender(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, err := w.Write([]byte(`{"ErrorCode":406, "Message":"Blerp."}`))
			is.NotError(t, err)
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)
	})

	t.Run("sends the configured from, the recipient, and the configured reply-to on the transactional message stream", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		body := rec.get()
		is.Equal(t, `"Transactionaler" <transactional@example.com>`, body.From)
		is.Equal(t, `"You" <you@example.com>`, body.To)
		is.Equal(t, `"Supporter" <support@example.com>`, body.ReplyTo)
		is.Equal(t, "Hi", body.Subject)
		is.Equal(t, "outbound", body.MessageStream)
	})

	t.Run("sends the given reply-to instead of the configured one", func(t *testing.T) {
		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.ReplyTo = "someone@example.com"
		opts.ReplyToName = "Someone"

		err := sender.SendTransactional(t.Context(), opts)
		is.NotError(t, err)

		is.Equal(t, `"Someone" <someone@example.com>`, rec.get().ReplyTo)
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

		body := rec.get().HtmlBody
		is.True(t, strings.Contains(body, "<h1>Hi You!</h1>"), "name keyword was not replaced")
		is.True(t, strings.Contains(body, ">Appy</a>"), "appName keyword was not replaced")
		is.True(t, strings.Contains(body, `href="http://localhost:1234"`), "baseURL keyword was not replaced")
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

	t.Run("leaves out the reply-to when neither the sender nor the send has one", func(t *testing.T) {
		endpointURL, rec := newServer(t, nil)

		sender := postmark.NewSender(postmark.NewSenderOptions{
			Emails:                    os.DirFS("../emails"),
			EndpointURL:               endpointURL,
			TransactionalEmailAddress: "transactional@example.com",
		})

		err := sender.SendTransactional(t.Context(), newSendOptions())
		is.NotError(t, err)

		var fields map[string]any
		is.NotError(t, json.Unmarshal(rec.json(), &fields))
		_, found := fields["ReplyTo"]
		is.True(t, !found, "a reply-to was sent")
	})

	t.Run("returns error on a recipient address that would change the structure of the header, and records it on the span", func(t *testing.T) {
		sr := oteltest.NewSpanRecorder(t)

		sender, rec := newSender(t, nil)

		opts := newSendOptions()
		opts.To = "you@example.com>, <evil@example.com"

		err := sender.SendTransactional(t.Context(), opts)
		is.True(t, err != nil, "address was not rejected")
		is.Equal(t, `error creating recipient: email address contains '>', which would change the structure of the header`, err.Error())

		// The address is refused before anything reaches Postmark.
		is.Equal(t, 0, rec.requests())

		spans := sr.Ended()
		is.Equal(t, 1, len(spans))
		is.Equal(t, "postmark.send", spans[0].Name())
		is.Equal(t, codes.Error, spans[0].Status().Code)
		is.Equal(t, "invalid recipient", spans[0].Status().Description)
	})
}

func TestNewSender(t *testing.T) {
	// Every configured address goes through the same check, and the panic has to say which one to fix.
	options := []struct {
		name     string
		opts     postmark.NewSenderOptions
		expected string
	}{
		{
			name:     "names the reply-to address in the panic",
			opts:     postmark.NewSenderOptions{ReplyToEmailAddress: "support@example.com>, <evil@example.com"},
			expected: `error creating name and email for ReplyToEmailAddress: email address contains '>', which would change the structure of the header`,
		},
		{
			name:     "names the transactional address in the panic",
			opts:     postmark.NewSenderOptions{TransactionalEmailAddress: "transactional@example.com\rBcc: evil@example.com"},
			expected: `error creating name and email for TransactionalEmailAddress: email address contains '\r', which would change the structure of the header`,
		},
	}

	for _, test := range options {
		t.Run(test.name, func(t *testing.T) {
			defer func() {
				r := recover()
				is.True(t, r != nil, "NewSender did not panic")

				// The refused address is what went wrong, so the panic carries that error itself.
				err, ok := r.(error)
				is.True(t, ok, "panic value is not an error")
				is.Equal(t, test.expected, err.Error())
			}()

			postmark.NewSender(test.opts)
		})
	}
}

// requestBody sent to the Postmark API.
// See https://postmarkapp.com/developer/user-guide/send-email-with-api
type requestBody struct {
	MessageStream string
	From          string
	To            string
	ReplyTo       string
	Subject       string
	TextBody      string
	HtmlBody      string
}

// recorder of the request bodies received by the test server.
type recorder struct {
	mu    sync.Mutex
	body  requestBody
	count int
	raw   []byte
}

func (r *recorder) set(body requestBody, raw []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.body = body
	r.raw = raw
	r.count++
}

func (r *recorder) get() requestBody {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body
}

// json of the last request body, for telling a field that was left out from one that was sent empty.
func (r *recorder) json() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.raw
}

// requests received so far.
func (r *recorder) requests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// newServer which records the request body before delegating to the given handler, returning the
// endpoint URL to point a sender at and the recorder. A nil handler responds with a bare 200.
func newServer(t *testing.T, h http.HandlerFunc) (string, *recorder) {
	t.Helper()

	var rec recorder

	mux := chi.NewRouter()
	mux.Post("/email", func(w http.ResponseWriter, r *http.Request) {
		bodyAsBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("error reading request body:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		var body requestBody
		if err := json.Unmarshal(bodyAsBytes, &body); err != nil {
			t.Error("error decoding request body:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		rec.set(body, bodyAsBytes)

		if h != nil {
			h(w, r)
		}
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL + "/email", &rec
}

// newSender with every address configured, backed by [newServer].
func newSender(t *testing.T, h http.HandlerFunc) (*postmark.Sender, *recorder) {
	t.Helper()

	endpointURL, rec := newServer(t, h)

	sender := postmark.NewSender(postmark.NewSenderOptions{
		AppName:                   "Appy",
		BaseURL:                   "http://localhost:1234",
		Emails:                    os.DirFS("../emails"),
		EndpointURL:               endpointURL,
		Key:                       "123abc",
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
