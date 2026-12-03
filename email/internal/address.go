package internal

import (
	"fmt"
	"mime"
	"net/mail"

	"maragu.dev/errors"

	"maragu.dev/glue/model"
)

// NameAndEmail combo, of the form "Name" <email@example.com>, where the name is either a quoted
// string or an RFC 2047 encoded-word, and is left out entirely when empty.
type NameAndEmail = string

// address returns a name and email combo ready for a from, to, or reply-to header, and an error if
// [structuralRune] finds a character in the address that would change the structure of the header.
// The address is lowercased and trimmed of surrounding whitespace first. An address that is empty by
// then gives an empty combo, name and all, for a field to leave out.
// A printable ASCII display name becomes an RFC 5322 quoted string, any other name an RFC 2047
// encoded-word, and an empty name is left out entirely, so no display name can end its own quoted
// string or encoded-word. Between that and the check on the address, neither part can turn one
// address into several or end the header line. Nothing here checks that the address is deliverable
// or even well-formed, and an address that passes is used exactly as given.
func address(name string, email model.EmailAddress) (NameAndEmail, error) {
	addr := mail.Address{Address: email.ToLower().String()}

	if addr.Address == "" {
		return "", nil
	}

	if r, found := structuralRune(addr.Address); found {
		return "", errors.Newf("email address contains %q, which would change the structure of the header", r)
	}

	// [mail.Address.String] reaches for Q-encoding for most names that need RFC 2047 encoding, and
	// Q-encoding leaves a backslash bare, which makes the encoded-word unparseable. B-encoding has no
	// such gap, so encode those names here and leave only the address to [mail.Address.String].
	if needsEncodedWord(name) {
		return mime.BEncoding.Encode("utf-8", name) + " " + addr.String(), nil
	}

	addr.Name = name
	return addr.String(), nil
}

// MustAddress returns a name and email combo ready for a from, to, or reply-to header. The address is
// lowercased and trimmed of surrounding whitespace, and one that is empty by then gives an empty combo,
// for a field to leave out. A display name of printable ASCII and tabs becomes a quoted string, any
// other name an RFC 2047 encoded-word, and an empty name is left out.
// It panics on an address with an angle bracket, a comma, or an ASCII control character, any of which
// would change the structure of the header, and on a display name without an address. The panic names
// option, so it says which address to fix.
func MustAddress(option, name string, email model.EmailAddress) NameAndEmail {
	mustHaveAddress(option, name, email)

	combo, err := address(name, email)
	if err != nil {
		panic(errors.Wrap(err, "error creating name and email for %v", option))
	}
	return combo
}

// mustHaveAddress panics when a display name came without an address to go with it, naming what
// carried the two so the panic says which one to fix. A name addresses nobody on its own, so the two
// apart are a mistake where they were chosen, not something an address can be made to do from
// outside. Left alone, [address] would drop the name along with the empty address.
func mustHaveAddress(what, name string, email model.EmailAddress) {
	if name != "" && email.ToLower() == "" {
		panic(fmt.Sprintf("%v has a display name %q but no email address", what, name))
	}
}

// structuralRune returns the first rune of the email address that would change the structure of the
// header it goes into, and whether there was one. Angle brackets and the comma delimit addresses, and
// [mail.Address.String] copies the domain of an address into the header verbatim, so one placed there
// would end the address, start another, or split it in two. Control characters are refused across the
// whole address for two reasons: a carriage return or line feed in the domain would end the header
// line, and [mail.Address.String] quotes the local part without escaping controls, dropping them
// instead, which would send the mail to a different mailbox than the one asked for.
func structuralRune(email string) (rune, bool) {
	for _, r := range email {
		if r == '<' || r == '>' || r == ',' || r < ' ' || r == '\x7f' {
			return r, true
		}
	}
	return 0, false
}

// needsEncodedWord reports whether the display name has to become an RFC 2047 encoded-word because a
// quoted string cannot carry it. The condition is the one [mime.WordEncoder.Encode] uses to decide
// whether to encode at all: a name it would pass through unchanged must go down the quoting path
// instead, or it would end up in the header raw and unquoted.
func needsEncodedWord(name string) bool {
	for _, r := range name {
		if (r < ' ' || r > '~') && r != '\t' {
			return true
		}
	}
	return false
}
