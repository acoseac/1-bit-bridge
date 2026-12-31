package cloudcopy

import (
	"fmt"
	"io"
)

// Secret holds one of the two values that open something: the secret a
// permission is fetched and ended with, and the token that adds music to a
// library. Every way Go prints or encodes a value prints a redaction instead:
// String, GoString, Format (every verb) and MarshalText, which encoding/json,
// yaml and slog all take. The one way out is Reveal. Three places write down
// what it gives: the file's form (form), the body of a request to the account
// service (proof), and the Authorization header of one to the library
// (client.do for the plan, uploadRequest for the files). whole
// only looks at it.
//
// The value sits behind a pointer, so a Secret that fmt reaches through an
// unexported field, where it cannot call Format, prints as an address
// (usbid.Serial's shape).
type Secret struct{ v *string }

// NewSecret returns v as a Secret; an empty v is no secret.
func NewSecret(v string) Secret {
	if v == "" {
		return Secret{}
	}
	return Secret{v: &v}
}

// Reveal is the value itself, "" for none.
func (s Secret) Reveal() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

// String is the redaction, and says only whether there is a value.
func (s Secret) String() string {
	if s.v == nil {
		return "[none]"
	}
	return "[redacted]"
}

// GoString is String, for %#v.
func (s Secret) GoString() string { return s.String() }

// Format prints String for every verb.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// MarshalText is String, for every encoder that takes one.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText takes the value itself, as the service's answers carry it.
func (s *Secret) UnmarshalText(b []byte) error {
	*s = NewSecret(string(b))
	return nil
}
