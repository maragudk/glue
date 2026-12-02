// Package lettermint sends transactional emails through Lettermint, an email provider based in the EU.
package lettermint

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/errors"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/internal/compose"
	"maragu.dev/glue/model"
)

// Sender can send transactional emails through Lettermint, on the project's default route.
// See https://lettermint.co/docs/api-reference/introduction
type Sender struct {
	appName           string
	baseURL           string
	client            *http.Client
	emails            fs.FS
	endpointURL       string
	key               string
	log               *slog.Logger
	replyTo           compose.NameAndEmail
	tracer            trace.Tracer
	transactionalFrom compose.NameAndEmail
}

// NewSenderOptions for [NewSender].
// [NewSenderOptions.Key] is a Project API token, and [NewSenderOptions.EndpointURL] defaults to
// Lettermint's send endpoint.
type NewSenderOptions struct {
	AppName                   string
	BaseURL                   string
	EndpointURL               string
	Emails                    fs.FS
	Key                       string
	Log                       *slog.Logger
	ReplyToEmailAddress       model.EmailAddress
	ReplyToEmailName          string
	TransactionalEmailAddress model.EmailAddress
	TransactionalEmailName    string
}

// NewSender from the given options, panicking on a configured email address with a character that
// would change the structure of the header it goes into, or a configured name without its address.
func NewSender(opts NewSenderOptions) *Sender {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}

	if opts.EndpointURL == "" {
		opts.EndpointURL = "https://api.lettermint.co/v1/send"
	}

	return &Sender{
		appName: strings.TrimSpace(opts.AppName),
		baseURL: strings.TrimSuffix(opts.BaseURL, "/"),
		client: &http.Client{
			// A redirect is not followed, so it fails the send: following it would turn the POST into a
			// GET without the email, and hand the token to whatever host the redirect names.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: 3 * time.Second,
		},
		emails:            opts.Emails,
		endpointURL:       strings.TrimSuffix(opts.EndpointURL, "/"),
		key:               opts.Key,
		log:               opts.Log,
		replyTo:           compose.MustAddress("ReplyToEmailAddress", opts.ReplyToEmailName, opts.ReplyToEmailAddress),
		tracer:            otel.Tracer("maragu.dev/glue/email/lettermint"),
		transactionalFrom: compose.MustAddress("TransactionalEmailAddress", opts.TransactionalEmailName, opts.TransactionalEmailAddress),
	}
}

// SendTransactional email on the project's default route, which Lettermint makes a transactional one.
// An empty [email.SendOptions.ReplyTo] falls back to [NewSenderOptions.ReplyToEmailAddress], and with
// neither of them the email goes out with no reply-to, so replies go to the from address.
// Lettermint accepts an email to a suppressed recipient like any other, and leaves it unsent.
func (s *Sender) SendTransactional(ctx context.Context, opts email.SendOptions) error {
	ctx, span := s.tracer.Start(ctx, "lettermint.send",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("email.type", "transactional"),
			attribute.String("email.template", opts.Template),
		),
	)
	defer span.End()

	if opts.Template == "" {
		panic("no email template given")
	}

	// An address can be made hostile from outside, so a refused one is an error. Leaving one out
	// altogether cannot, so it is a mistake here and panics.
	to, err := compose.Address(opts.ToName, opts.To)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid recipient")
		return errors.Wrap(err, "error creating recipient")
	}
	if to == "" {
		panic("no recipient email address given")
	}

	compose.MustHaveAddress("the reply-to", opts.ReplyToName, opts.ReplyTo)

	replyTo, err := compose.Address(opts.ReplyToName, opts.ReplyTo)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid reply-to")
		return errors.Wrap(err, "error creating reply-to")
	}
	if replyTo == "" {
		replyTo = s.replyTo
	}

	// Copied, so the always-included keywords below stay out of the given map.
	keywords := model.Keywords{}
	maps.Copy(keywords, opts.Keywords)
	keywords["appName"] = s.appName
	keywords["baseURL"] = s.baseURL
	keywords["name"] = opts.ToName

	body := requestBody{
		From:    s.transactionalFrom,
		To:      []compose.NameAndEmail{to},
		Subject: opts.Subject,
		HTML:    compose.HTML(s.emails, opts.Template, opts.Preheader, keywords),
	}
	if replyTo != "" {
		body.ReplyTo = []compose.NameAndEmail{replyTo}
	}

	return s.sendRequest(ctx, span, body)
}

// requestBody used in [Sender.sendRequest]. The route is left out, so the project's default route
// sends the email, with its own tracking settings.
// See https://lettermint.co/docs/api-reference/introduction
type requestBody struct {
	From compose.NameAndEmail   `json:"from"`
	To   []compose.NameAndEmail `json:"to"`

	// ReplyTo is the only field here an email can do without.
	ReplyTo []compose.NameAndEmail `json:"reply_to,omitempty"`

	Subject string `json:"subject"`
	HTML    string `json:"html"`
}

// successResponse from Lettermint to a send it has accepted.
type successResponse struct {
	MessageID string `json:"message_id"`
}

// sendRequest using the Lettermint API, recording the request and its outcome on the span.
func (s *Sender) sendRequest(ctx context.Context, span trace.Span, body requestBody) error {
	span.SetAttributes(
		semconv.HTTPRequestMethodPost,
		semconv.URLFull(s.endpointURL),
	)

	bodyAsBytes, err := json.Marshal(body)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "marshal failed")
		return errors.Wrap(err, "error marshalling request body to json")
	}

	span.SetAttributes(semconv.HTTPRequestBodySize(len(bodyAsBytes)))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpointURL, bytes.NewReader(bodyAsBytes))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "request creation failed")
		return errors.Wrap(err, "error creating request")
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-lettermint-token", s.key)

	res, err := s.client.Do(req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "request failed")
		return errors.Wrap(err, "error making request")
	}
	defer func() {
		_ = res.Body.Close()
	}()
	bodyAsBytes, err = io.ReadAll(res.Body)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read response failed")
		return errors.Wrap(err, "error reading response body")
	}

	span.SetAttributes(
		semconv.HTTPResponseStatusCode(res.StatusCode),
		semconv.HTTPResponseBodySize(len(bodyAsBytes)),
	)

	if res.StatusCode >= 200 && res.StatusCode < 300 {
		// Lettermint has accepted the email, so the send succeeded, and a body without a message ID only
		// goes in the log.
		var r successResponse
		if err := json.Unmarshal(bodyAsBytes, &r); err != nil || r.MessageID == "" {
			s.log.InfoContext(ctx, "Sent email, but got no message ID", "status code", res.StatusCode, "body", string(bodyAsBytes))
			return nil
		}
		span.SetAttributes(attribute.String("lettermint.message_id", r.MessageID))
		return nil
	}

	s.log.ErrorContext(ctx, "Error sending email", "status code", res.StatusCode, "body", string(bodyAsBytes))

	errMessage := fmt.Sprintf("error sending email, got http status code %v", res.StatusCode)

	code, message := parseError(bodyAsBytes)
	if code != "" {
		span.SetAttributes(attribute.String("lettermint.error_code", code))
		errMessage += ", error code " + code
	}
	if message != "" {
		errMessage += ": " + message
	}

	err = errors.New(errMessage)
	span.RecordError(err)
	span.SetStatus(codes.Error, "lettermint error")
	return err
}

// parseError body from Lettermint into its error code and message, either of which is empty when the
// body does not have it, as when the body is not JSON at all.
// Lettermint answers with an error object with a code and a message, or with a validation error with
// a message and the messages for each field. The message falls back to the first field message, and
// an error that is just a string is the code when it looks like one, and the message otherwise.
// Each part is read on its own, so one of an unexpected type does not lose the others.
func parseError(body []byte) (code, message string) {
	var r struct {
		Error   json.RawMessage `json:"error"`
		Message json.RawMessage `json:"message"`
		Errors  json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", ""
	}

	var detail struct {
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(r.Error, &detail); err == nil {
		code, message = jsonString(detail.Code), jsonString(detail.Message)
	} else if s := jsonString(r.Error); s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == "" {
		code = s
	} else {
		message = s
	}

	if message == "" {
		message = jsonString(r.Message)
	}

	if message == "" {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(r.Errors, &fields)
		for _, field := range slices.Sorted(maps.Keys(fields)) {
			var messages []string
			if err := json.Unmarshal(fields[field], &messages); err == nil && len(messages) > 0 {
				message = messages[0]
				break
			}
		}
	}

	return code, message
}

// jsonString value of the raw JSON, or the empty string when it is not a JSON string.
func jsonString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

var _ email.Sender = (*Sender)(nil)
