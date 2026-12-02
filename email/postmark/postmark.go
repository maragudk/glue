// Package postmark sends transactional emails through Postmark.
package postmark

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/errors"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/internal"
	"maragu.dev/glue/model"
)

// Sender can send transactional emails through Postmark.
// See https://postmarkapp.com/developer
type Sender struct {
	client            *http.Client
	composer          internal.Composer
	endpointURL       string
	key               string
	log               *slog.Logger
	tracer            trace.Tracer
	transactionalFrom internal.NameAndEmail
}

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

func NewSender(opts NewSenderOptions) *Sender {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}

	if opts.EndpointURL == "" {
		opts.EndpointURL = "https://api.postmarkapp.com/email"
	}

	return &Sender{
		client: &http.Client{Timeout: 3 * time.Second},
		composer: internal.Composer{
			AppName: strings.TrimSpace(opts.AppName),
			BaseURL: strings.TrimSuffix(opts.BaseURL, "/"),
			Emails:  opts.Emails,
			ReplyTo: internal.MustAddress("ReplyToEmailAddress", opts.ReplyToEmailName, opts.ReplyToEmailAddress),
		},
		endpointURL:       strings.TrimSuffix(opts.EndpointURL, "/"),
		key:               opts.Key,
		log:               opts.Log,
		tracer:            otel.Tracer("maragu.dev/glue/email/postmark"),
		transactionalFrom: internal.MustAddress("TransactionalEmailAddress", opts.TransactionalEmailName, opts.TransactionalEmailAddress),
	}
}

// SendTransactional email on the transactional message stream.
// An empty ReplyTo in the options falls back to ReplyToEmailAddress in [NewSenderOptions], and with
// neither of them the email goes out with no reply-to, so replies go to the from address.
func (s *Sender) SendTransactional(ctx context.Context, opts email.SendOptions) error {
	return s.send(ctx, opts)
}

// requestBody used in [Sender.send].
// See https://postmarkapp.com/developer/user-guide/send-email-with-api
type requestBody struct {
	MessageStream string
	From          internal.NameAndEmail
	To            internal.NameAndEmail

	// ReplyTo is the only field here an email can do without, and without the tag one that has no
	// reply-to would go out carrying an empty address.
	ReplyTo internal.NameAndEmail `json:",omitempty"`

	Subject  string
	TextBody string
	HtmlBody string
}

func (s *Sender) send(ctx context.Context, opts email.SendOptions) error {
	ctx, span := s.operationTracerStart(ctx, "postmark.send",
		trace.WithAttributes(
			attribute.String("email.type", "transactional"),
			attribute.String("email.template", opts.Template),
		),
	)
	defer span.End()

	e, err := s.composer.Compose(span, opts)
	if err != nil {
		return err
	}

	err = s.sendRequest(ctx, requestBody{
		MessageStream: "outbound",
		From:          s.transactionalFrom,
		ReplyTo:       e.ReplyTo,
		To:            e.To,
		Subject:       opts.Subject,
		HtmlBody:      e.HTML,
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "send failed")
		return err
	}

	return nil
}

type postmarkResponse struct {
	ErrorCode int
	Message   string
}

// send using the Postmark API.
func (s *Sender) sendRequest(ctx context.Context, body requestBody) error {
	ctx, span := s.operationTracerStart(ctx, "postmark.sendRequest",
		trace.WithAttributes(
			attribute.String("postmark.message_stream", body.MessageStream),
			semconv.HTTPRequestMethodPost,
			semconv.URLFull(s.endpointURL),
		),
	)
	defer span.End()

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
	req.Header.Set("X-Postmark-Server-Token", s.key)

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

	// https://postmarkapp.com/developer/api/overview#response-codes
	if res.StatusCode == http.StatusUnprocessableEntity {
		var r postmarkResponse
		if err := json.Unmarshal(bodyAsBytes, &r); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "unmarshal error response failed")
			return errors.Wrap(err, "error unwrapping postmark error response body")
		}

		span.SetAttributes(attribute.Int("postmark.error_code", r.ErrorCode))

		// https://postmarkapp.com/developer/api/overview#error-codes
		switch r.ErrorCode {
		case 406:
			s.log.InfoContext(ctx, "Not sending email, recipient is inactive", "recipient", body.To)
			span.SetStatus(codes.Ok, "recipient inactive, email not sent")
			return nil
		default:
			s.log.ErrorContext(ctx, "Error sending email, got error code", "error code", r.ErrorCode, "message", r.Message)
			err := errors.Newf("error sending email, got error code %v", r.ErrorCode)
			span.RecordError(err)
			span.SetStatus(codes.Error, "postmark error")
			return err
		}
	}

	if res.StatusCode >= 300 {
		s.log.InfoContext(ctx, "Error sending email, got http status code", "status code", res.StatusCode, "body", string(bodyAsBytes))
		err := errors.Newf("error sending email, got http status code %v", res.StatusCode)
		span.RecordError(err)
		span.SetStatus(codes.Error, "http error")
		return err
	}

	return nil
}

func (s *Sender) operationTracerStart(ctx context.Context, operation string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	allOpts := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindClient),
	}
	allOpts = append(allOpts, opts...)
	return s.tracer.Start(ctx, operation, allOpts...)
}

var _ email.Sender = (*Sender)(nil)
