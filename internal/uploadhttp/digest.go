package uploadhttp

import (
	"encoding/base64"
	"errors"
	"strings"
)

// ParseContentDigest reads an RFC 9530 Content-Digest header and returns its
// SHA-256, nil where the header is empty or names no SHA-256.
//
// The field is a structured dictionary whose values are byte sequences:
//
//	Content-Digest: sha-256=:BASE64:
//
// Only the sha-256 member is understood; other algorithms are ignored rather
// than refused, which is what the RFC asks of a receiver. The older `Digest:`
// header is deprecated by RFC 9530 and deliberately not accepted — don't "fix"
// this backward.
func ParseContentDigest(h string) ([]byte, error) {
	h = strings.TrimSpace(h)
	if h == "" {
		return nil, nil
	}
	for _, member := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(member), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "sha-256") {
			continue
		}
		v = strings.TrimSpace(v)
		// A structured-field member may carry parameters (RFC 8941 §3.1.2):
		// `sha-256=:base64:;q=1`. Without stripping them the byte-sequence
		// check below sees a trailing `1` and rejects a well-formed header.
		if before, _, found := strings.Cut(v, ";"); found {
			v = strings.TrimSpace(before)
		}
		if len(v) < 2 || v[0] != ':' || v[len(v)-1] != ':' {
			return nil, errors.New("Content-Digest sha-256 value must be a byte sequence (:base64:)")
		}
		raw, err := base64.StdEncoding.DecodeString(v[1 : len(v)-1])
		if err != nil {
			return nil, errors.New("Content-Digest sha-256 value is not valid base64")
		}
		if len(raw) != 32 {
			return nil, errors.New("Content-Digest sha-256 value is not 32 bytes")
		}
		return raw, nil
	}
	return nil, nil
}
