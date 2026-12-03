// Package internal composes an email from [email.SendOptions]: it checks the options, renders the HTML
// body, and encodes the name-and-address combos for the from, to, and reply-to headers.
package internal

import (
	"io/fs"
	"maps"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/errors"

	"maragu.dev/glue/email"
	"maragu.dev/glue/model"
)

// Composer of emails.
// AppName and BaseURL are the appName and baseURL keywords in every email, AppName trimmed of
// surrounding whitespace and BaseURL of a trailing slash. Emails holds the templates and their layout,
// and ReplyTo is the reply-to for an email whose options give none.
type Composer struct {
	AppName string
	BaseURL string
	Emails  fs.FS
	ReplyTo NameAndEmail
}

// Email composed from [email.SendOptions] by [Composer.Compose].
// ReplyTo is empty when neither the options nor the [Composer] has a reply-to.
type Email struct {
	To      NameAndEmail
	ReplyTo NameAndEmail
	HTML    string
}

// Compose the [Email] for the given options, recording an address it refuses on the span.
// It panics without a template or a recipient address, and on a reply-to name without its address,
// since nothing an address can be made to say from outside produces any of those. It also panics when
// the template or the layout cannot be read from [Composer.Emails]. A recipient or
// reply-to address with a character that would change the structure of the header is an error
// instead, because whoever supplies an address can make it hostile.
// An empty reply-to in the options falls back to [Composer.ReplyTo]. The keywords are copied, so the
// given map is left alone, and the appName, baseURL, and name keywords are set in the copy, name from
// [email.SendOptions.ToName], overriding any given keyword of the same name.
func (c Composer) Compose(span trace.Span, opts email.SendOptions) (Email, error) {
	if opts.Template == "" {
		panic("no email template given")
	}

	to, err := address(opts.ToName, opts.To)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid recipient")
		return Email{}, errors.Wrap(err, "error creating recipient")
	}
	if to == "" {
		panic("no recipient email address given")
	}

	mustHaveAddress("the reply-to", opts.ReplyToName, opts.ReplyTo)

	replyTo, err := address(opts.ReplyToName, opts.ReplyTo)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid reply-to")
		return Email{}, errors.Wrap(err, "error creating reply-to")
	}
	if replyTo == "" {
		replyTo = c.ReplyTo
	}

	keywords := model.Keywords{}
	maps.Copy(keywords, opts.Keywords)
	keywords["appName"] = strings.TrimSpace(c.AppName)
	keywords["baseURL"] = strings.TrimSuffix(c.BaseURL, "/")
	keywords["name"] = opts.ToName

	return Email{
		To:      to,
		ReplyTo: replyTo,
		HTML:    renderHTML(c.Emails, opts.Template, opts.Preheader, keywords),
	}, nil
}
