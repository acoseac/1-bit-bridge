package directmedia

import (
	"strings"
	"testing"
)

// The policy at its bounds (the plan's §4.3), compact as the control plane
// writes it: at every bound it is taken, and a step past any one of them is
// field_invalid.

// boundPolicy is a compact policy of n pending entries, each path and
// variant as given, its other members at their bounds unless changed.
type boundPolicy struct {
	n                   int
	path, variant       string
	version, generation string
	issuedAt, until     string
	minClient           string
}

func atBounds() boundPolicy {
	return boundPolicy{
		n: maxPending, path: strings.Repeat("a", maxPendingPathBytes), variant: strings.Repeat("v", maxVariantBytes),
		version: "9007199254740991", generation: "9007199254740991",
		issuedAt: "2026-11-24T12:00:00.123456789Z", until: "2026-11-24T12:10:00.123456789Z",
		minClient: strings.Repeat("1", maxMinClientBytes),
	}
}

func (b boundPolicy) bytes() []byte {
	entry := `{"path":"` + b.path + `","variant":"` + b.variant + `"}`
	entries := make([]string, b.n)
	for i := range entries {
		entries[i] = entry
	}
	return []byte(`{"schema":1,"version":` + b.version + `,"issuedAt":"` + b.issuedAt + `","validUntil":"` + b.until +
		`","inventoryGeneration":` + b.generation + `,"deliveryMode":"bridge","legacyCutoff":{"since":"` + b.issuedAt +
		`","minClientVersion":"` + b.minClient + `"},"publicationPending":[` + strings.Join(entries, ",") + `]}`)
}

// TestThePolicyAtEveryBoundIsTaken: 7,000 entries of the longest path and
// variant, every other member at its bound, is the plan's 8,239,327 bytes,
// under the read's 8 MiB, and taken.
func TestThePolicyAtEveryBoundIsTaken(t *testing.T) {
	raw := atBounds().bytes()
	if len(raw) != 8_239_327 || len(raw) > maxPolicyBytes {
		t.Fatalf("the policy at its bounds is %d bytes, want 8,239,327, within %d", len(raw), maxPolicyBytes)
	}
	p, reason := decodePolicy(raw)
	if reason != "" {
		t.Fatalf("the policy at its bounds is refused: %s", reason)
	}
	if len(p.PublicationPending) != maxPending || p.Version != maxSafeInt || p.LegacyCutoff == nil ||
		p.PublicationPending[0].Variant == nil || len(*p.PublicationPending[0].Variant) != maxVariantBytes {
		t.Errorf("the policy taken is %d entries at version %d, cutoff %v", len(p.PublicationPending), p.Version, p.LegacyCutoff)
	}
}

// TestAPolicyAStepPastABoundIsFieldInvalid: one entry more, a path's string
// a byte longer, the byte an escape (the decoded string within the bound,
// the raw token past it), and each other member a step past its bound.
func TestAPolicyAStepPastABoundIsFieldInvalid(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(b *boundPolicy)
	}{
		{"one entry more", func(b *boundPolicy) { b.n = maxPending + 1 }},
		{"a path a byte longer", func(b *boundPolicy) { b.path += "a" }},
		{"a path whose last byte is an escape", func(b *boundPolicy) { b.path = b.path[:maxPendingPathBytes-1] + `\u0061` }},
		{"an empty path", func(b *boundPolicy) { b.path = "" }},
		{"a variant a byte longer", func(b *boundPolicy) { b.variant += "v" }},
		{"a variant outside its alphabet", func(b *boundPolicy) { b.variant = "Optimized" }},
		{"a minClientVersion a byte longer", func(b *boundPolicy) { b.minClient += "1" }},
		{"a minClientVersion outside its alphabet", func(b *boundPolicy) { b.minClient = "2.4 beta" }},
		{"version 2^53", func(b *boundPolicy) { b.version = "9007199254740992" }},
		{"version 0", func(b *boundPolicy) { b.version = "0" }},
		{"version a fraction", func(b *boundPolicy) { b.version = "42.0" }},
		{"version an exponent", func(b *boundPolicy) { b.version = "4.2e1" }},
		{"version a string", func(b *boundPolicy) { b.version = `"42"` }},
		{"inventoryGeneration 2^53", func(b *boundPolicy) { b.generation = "9007199254740992" }},
		{"inventoryGeneration -1", func(b *boundPolicy) { b.generation = "-1" }},
		{"inventoryGeneration null", func(b *boundPolicy) { b.generation = "null" }},
		{"validUntil not after issuedAt", func(b *boundPolicy) { b.until = b.issuedAt }},
		{"validUntil past an hour", func(b *boundPolicy) { b.until = "2026-11-24T13:00:00.123456790Z" }},
		{"a time with ten fractional digits", func(b *boundPolicy) { b.issuedAt = "2026-11-24T12:00:00.1234567890Z" }},
		{"a time not in UTC", func(b *boundPolicy) { b.issuedAt = "2026-11-24T13:00:00.123456789+01:00" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := atBounds()
			b.n = 2
			tc.change(&b)
			if _, reason := decodePolicy(b.bytes()); reason != ReasonFieldInvalid {
				t.Errorf("decoded as %q, want field_invalid", reason)
			}
		})
	}
	// The escape's decoded string is within the bound: the raw token alone
	// is past it.
	b := atBounds()
	b.n, b.path = 1, b.path[:maxPendingPathBytes-6]+`\u0061`
	if _, reason := decodePolicy(b.bytes()); reason != "" {
		t.Errorf("a path whose escaped token is within the bound is refused: %s", reason)
	}
}
