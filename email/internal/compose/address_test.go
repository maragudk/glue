package compose_test

import (
	"net/mail"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/glue/email/internal/compose"
	"maragu.dev/glue/model"
)

func TestAddress(t *testing.T) {
	names := []struct {
		name        string
		displayName string
		expected    string
	}{
		{
			name:        "renders a plain ASCII name as a quoted string",
			displayName: "Markus",
			expected:    `"Markus" <you@example.com>`,
		},
		{
			name:        "renders an empty name as just the address",
			displayName: "",
			expected:    `<you@example.com>`,
		},
		{
			name:        "quotes a name containing a comma",
			displayName: "Doe, John",
			expected:    `"Doe, John" <you@example.com>`,
		},
		{
			name:        "escapes double quotes and backslashes in a name",
			displayName: `Ba"ck\slash`,
			expected:    `"Ba\"ck\\slash" <you@example.com>`,
		},
		{
			name:        "quotes a name that tries to smuggle in a second recipient",
			displayName: `You, "Friend" <evil@example.com>`,
			expected:    `"You, \"Friend\" <evil@example.com>" <you@example.com>`,
		},
		{
			name:        "quotes a name with a tab that tries to smuggle in a second recipient",
			displayName: "You\t<evil@example.com>",
			expected:    "\"You\t<evil@example.com>\" <you@example.com>",
		},
		{
			// A line break in a name would otherwise end the header and let the rest of the name
			// start one of its own. Encoding the name leaves no raw CRLF to break on.
			name:        "encodes a name containing a line break, so it cannot start a header of its own",
			displayName: "You\r\nBcc: evil@example.com",
			expected:    `=?utf-8?b?WW91DQpCY2M6IGV2aWxAZXhhbXBsZS5jb20=?= <you@example.com>`,
		},
		{
			name:        "encodes a non-ASCII name as an encoded-word",
			displayName: "Søren",
			expected:    `=?utf-8?b?U8O4cmVu?= <you@example.com>`,
		},
		{
			name:        "encodes a non-ASCII name containing a backslash as an encoded-word",
			displayName: `Sø\ren`,
			expected:    `=?utf-8?b?U8O4XHJlbg==?= <you@example.com>`,
		},
	}

	for _, test := range names {
		t.Run(test.name, func(t *testing.T) {
			combo, err := compose.Address(test.displayName, "you@example.com")
			is.NotError(t, err)
			is.Equal(t, test.expected, combo)

			// Whatever the name contains, the rendered value must be one address, with the name
			// intact, and must carry no raw line break for a header of its own to start after.
			is.True(t, !strings.ContainsAny(combo, "\r\n"), "rendered value has a raw line break")

			addresses, err := mail.ParseAddressList(combo)
			is.NotError(t, err)
			is.Equal(t, 1, len(addresses))
			is.Equal(t, test.displayName, addresses[0].Name)
			is.Equal(t, "you@example.com", addresses[0].Address)
		})
	}

	t.Run("lowercases and trims the address", func(t *testing.T) {
		combo, err := compose.Address("You", " YOU@Example.COM ")
		is.NotError(t, err)
		is.Equal(t, `"You" <you@example.com>`, combo)
	})

	// An empty combo is what tells a field to leave the address out, so the name goes with it.
	t.Run("returns an empty combo for an empty or blank address, name and all", func(t *testing.T) {
		for _, address := range []model.EmailAddress{"", " "} {
			combo, err := compose.Address("You", address)
			is.NotError(t, err)
			is.Equal(t, "", combo)
		}
	})

	// The display name is quoted or encoded, but the address goes into the header as given, so an
	// address that would restructure the header around it has to be refused outright. Rewriting it
	// into something acceptable risks delivering to a mailbox nobody asked for.
	rejected := []struct {
		name     string
		address  model.EmailAddress
		expected string
	}{
		{
			name:     "rejects an address that closes the angle-addr to append a second recipient",
			address:  "you@example.com>, <evil@example.com",
			expected: `email address contains '>', which would change the structure of the header`,
		},
		{
			name:     "rejects an address with a line break that would start a header of its own",
			address:  "you@example.com\r\nBcc: evil@example.com",
			expected: `email address contains '\r', which would change the structure of the header`,
		},
		{
			name:     "rejects an address with a blank line that would start the body",
			address:  "you@example.com\r\n\r\nEvil body",
			expected: `email address contains '\r', which would change the structure of the header`,
		},
		{
			name:     "rejects an address with a null byte, which would silently change the mailbox",
			address:  "yo\x00u@example.com",
			expected: `email address contains '\x00', which would change the structure of the header`,
		},
		{
			name:     "rejects an address with a delete, which would silently change the mailbox",
			address:  "yo\x7fu@example.com",
			expected: `email address contains '\x7f', which would change the structure of the header`,
		},
		{
			name:     "rejects an address opening a second angle-addr",
			address:  "you@example.com <evil@example.com",
			expected: `email address contains '<', which would change the structure of the header`,
		},
		{
			name:     "rejects an address separating a second recipient with a comma",
			address:  "you@example.com,evil@example.com",
			expected: `email address contains ',', which would change the structure of the header`,
		},
		{
			name:     "rejects an address with a tab",
			address:  "you@example.com\tevil",
			expected: `email address contains '\t', which would change the structure of the header`,
		},
	}

	for _, test := range rejected {
		t.Run(test.name, func(t *testing.T) {
			combo, err := compose.Address("You", test.address)
			is.True(t, err != nil, "address was not rejected")
			is.Equal(t, test.expected, err.Error())
			is.Equal(t, "", combo)
		})
	}

	// The check is narrow on purpose: it asks only what the address would do to the header around it,
	// never whether the address is one a provider can deliver to.
	accepted := []struct {
		name     string
		address  model.EmailAddress
		expected string
	}{
		{
			name:     "accepts an address without a dotted domain",
			address:  "you@localhost",
			expected: `"You" <you@localhost>`,
		},
		{
			name:     "accepts an IPv4 address literal",
			address:  "you@[192.168.1.1]",
			expected: `"You" <you@[192.168.1.1]>`,
		},
		{
			// The address is lowercased, so the standardised IPv6 tag comes out as "ipv6".
			name:     "accepts an IPv6 address literal, colons and all",
			address:  "you@[IPv6:2001:db8::1]",
			expected: `"You" <you@[ipv6:2001:db8::1]>`,
		},
		{
			name:     "accepts an internationalised domain name",
			address:  "you@例え.jp",
			expected: `"You" <you@例え.jp>`,
		},
		{
			// A semicolon ends a group in RFC 5322, but a display name is always followed by an
			// angle-addr here, so there is no group for it to end, and any second address it tries to
			// introduce is pulled into the quoted local part.
			name:     "accepts a semicolon, which cannot open a group from inside the angle-addr",
			address:  "you@example.com;evil@example.com",
			expected: `"You" <"you@example.com;evil"@example.com>`,
		},
	}

	for _, test := range accepted {
		t.Run(test.name, func(t *testing.T) {
			combo, err := compose.Address("You", test.address)
			is.NotError(t, err)
			is.Equal(t, test.expected, combo)

			// An accepted address still has to leave the header with one address in it and no way to
			// start another, even where a stricter parser would not accept the address itself.
			is.True(t, !strings.ContainsAny(combo, "\r\n"), "rendered value has a raw line break")
			is.Equal(t, 1, strings.Count(combo, "<"))
			is.True(t, strings.HasSuffix(combo, ">"), "rendered value does not end in an angle-addr")
			is.True(t, !strings.ContainsAny(combo[strings.LastIndex(combo, "<"):], ","), "angle-addr can introduce another address")
		})
	}
}

func TestMustAddress(t *testing.T) {
	// The refused address is what went wrong, so the panic carries that error itself, and names the
	// option so it says which one to fix.
	t.Run("panics with the error and the option name on an address that would change the structure of the header", func(t *testing.T) {
		defer func() {
			r := recover()
			is.True(t, r != nil, "MustAddress did not panic")

			err, ok := r.(error)
			is.True(t, ok, "panic value is not an error")
			is.Equal(t, `error creating name and email for SomeOption: email address contains ',', which would change the structure of the header`, err.Error())
		}()

		compose.MustAddress("SomeOption", "", "you@example.com,evil@example.com")
	})

	t.Run("panics on a name without its address", func(t *testing.T) {
		defer func() {
			r := recover()
			is.True(t, r != nil, "MustAddress did not panic")

			message, ok := r.(string)
			is.True(t, ok, "panic value is not a string")
			is.Equal(t, `SomeOption has a display name "You" but no email address`, message)
		}()

		compose.MustAddress("SomeOption", "You", "")
	})

	t.Run("returns the combo for an ordinary address", func(t *testing.T) {
		is.Equal(t, `"You" <you@example.com>`, compose.MustAddress("SomeOption", "You", "You@Example.com"))
	})

	t.Run("returns an empty combo for no address and no name", func(t *testing.T) {
		is.Equal(t, "", compose.MustAddress("SomeOption", "", ""))
	})
}

func TestMustHaveAddress(t *testing.T) {
	t.Run("panics on a name with a blank address", func(t *testing.T) {
		defer func() {
			r := recover()
			is.True(t, r != nil, "MustHaveAddress did not panic")

			message, ok := r.(string)
			is.True(t, ok, "panic value is not a string")
			is.Equal(t, `the reply-to has a display name "Someone" but no email address`, message)
		}()

		compose.MustHaveAddress("the reply-to", "Someone", " ")
	})

	t.Run("does not panic on an address without a name, or on neither", func(t *testing.T) {
		compose.MustHaveAddress("the reply-to", "", "someone@example.com")
		compose.MustHaveAddress("the reply-to", "", "")
	})
}
