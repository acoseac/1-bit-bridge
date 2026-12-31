package adminauth

import (
	"net/http"
	"testing"
)

func newReq(remote string, headers map[string]string) *http.Request {
	r := &http.Request{
		RemoteAddr: remote,
		Header:     http.Header{},
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestExtractClientIPFallsBackToRemoteAddrWhenNotTrusted(t *testing.T) {
	r := newReq("203.0.113.7:54321", map[string]string{
		"X-Forwarded-For": "1.2.3.4",
		"X-Real-IP":       "5.6.7.8",
	})
	// trustForwardedHeaders=false: the proxy headers MUST be ignored,
	// otherwise a direct attacker forges them to evade rate-limits.
	got := ExtractClientIP(r, false)
	if got != "203.0.113.7" {
		t.Errorf("trust=false: got %q, want %q", got, "203.0.113.7")
	}
}

// twoAddressesNamed is what ExtractClientIP answers where the headers name two
// addresses. Spelled out here, since the console's login lines print it.
const twoAddressesNamed = "conflicting-proxy-headers"

// proxyHeadersCase is one request that came over a proxy's connection, each of
// the two headers with its lines, and what it is counted under.
type proxyHeadersCase struct {
	name         string
	remote       string // "10.0.0.1:54321" where empty
	realIP       []string
	forwardedFor []string
	want         string
}

func checkProxyHeaders(t *testing.T, trustForwardedHeaders bool, cases []proxyHeadersCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := tc.remote
			if remote == "" {
				remote = "10.0.0.1:54321"
			}
			r := newReq(remote, nil)
			for _, line := range tc.realIP {
				r.Header.Add("X-Real-IP", line)
			}
			for _, line := range tc.forwardedFor {
				r.Header.Add("X-Forwarded-For", line)
			}
			if got := ExtractClientIP(r, trustForwardedHeaders); got != tc.want {
				t.Errorf("X-Real-IP %q and X-Forwarded-For %q over a connection from %s: got %q, want %q",
					tc.realIP, tc.forwardedFor, remote, got, tc.want)
			}
		})
	}
}

// Where the two headers name two addresses, neither is taken, and nothing else
// of the request decides between them: not the connection, and not an earlier
// element of X-Forwarded-For.
func TestExtractClientIPTakesNeitherAddressWhereTheHeadersNameTwo(t *testing.T) {
	checkProxyHeaders(t, true, []proxyHeadersCase{
		{
			name:         "neither is the connection's",
			realIP:       []string{"198.51.100.2"},
			forwardedFor: []string{"203.0.113.7"},
			want:         twoAddressesNamed,
		},
		{
			name:         "X-Real-IP names the connection's",
			remote:       "198.51.100.2:54321",
			realIP:       []string{"198.51.100.2"},
			forwardedFor: []string{"203.0.113.7"},
			want:         twoAddressesNamed,
		},
		{
			name:         "X-Forwarded-For names the connection's",
			remote:       "203.0.113.7:54321",
			realIP:       []string{"198.51.100.2"},
			forwardedFor: []string{"203.0.113.7"},
			want:         twoAddressesNamed,
		},
		{
			name:         "X-Real-IP's address stands further left in X-Forwarded-For",
			realIP:       []string{"198.51.100.2"},
			forwardedFor: []string{"198.51.100.2, 203.0.113.7"},
			want:         twoAddressesNamed,
		},
	})
}

func TestExtractClientIPTakesTheOneAddressBothHeadersName(t *testing.T) {
	checkProxyHeaders(t, true, []proxyHeadersCase{
		{
			name:         "X-Real-IP in the longer spelling",
			realIP:       []string{"::ffff:203.0.113.7"},
			forwardedFor: []string{"203.0.113.7"},
			want:         "203.0.113.7",
		},
		{
			name:         "X-Forwarded-For in the longer spelling",
			realIP:       []string{"203.0.113.7"},
			forwardedFor: []string{"::ffff:203.0.113.7"},
			want:         "203.0.113.7",
		},
		{
			name:         "the last of several elements",
			realIP:       []string{"::ffff:203.0.113.7"},
			forwardedFor: []string{"198.51.100.2, 192.0.2.9, 203.0.113.7"},
			want:         "203.0.113.7",
		},
		{
			name:         "the last of several elements, in the longer spelling",
			realIP:       []string{"203.0.113.7"},
			forwardedFor: []string{"198.51.100.2, 192.0.2.9, ::ffff:203.0.113.7"},
			want:         "203.0.113.7",
		},
	})
}

func TestExtractClientIPReadsEveryXRealIPLine(t *testing.T) {
	checkProxyHeaders(t, true, []proxyHeadersCase{
		{
			name:   "one address in two spellings, the longer first",
			realIP: []string{"::ffff:203.0.113.7", "203.0.113.7"},
			want:   "203.0.113.7",
		},
		{
			name:   "one address in two spellings, the longer second",
			realIP: []string{"203.0.113.7", "::ffff:203.0.113.7"},
			want:   "203.0.113.7",
		},
		{
			name:   "two addresses, no X-Forwarded-For",
			realIP: []string{"198.51.100.2", "203.0.113.7"},
			want:   twoAddressesNamed,
		},
		{
			name:         "two addresses, X-Forwarded-For names the first",
			realIP:       []string{"198.51.100.2", "203.0.113.7"},
			forwardedFor: []string{"198.51.100.2"},
			want:         twoAddressesNamed,
		},
		{
			name:         "two addresses, X-Forwarded-For names the second",
			realIP:       []string{"198.51.100.2", "203.0.113.7"},
			forwardedFor: []string{"203.0.113.7"},
			want:         twoAddressesNamed,
		},
		{
			name:   "no address, then one",
			realIP: []string{"unknown", "203.0.113.7"},
			want:   "203.0.113.7",
		},
	})
}

func TestExtractClientIPPassesOverAHeaderThatNamesNoAddress(t *testing.T) {
	checkProxyHeaders(t, true, []proxyHeadersCase{
		{
			name:         "X-Real-IP names none",
			realIP:       []string{"unknown"},
			forwardedFor: []string{"203.0.113.7"},
			want:         "203.0.113.7",
		},
		{
			name:         "X-Forwarded-For names none",
			realIP:       []string{"203.0.113.7"},
			forwardedFor: []string{"unknown"},
			want:         "203.0.113.7",
		},
		{
			name:         "neither names one",
			realIP:       []string{"unknown"},
			forwardedFor: []string{"unknown"},
			want:         "10.0.0.1",
		},
	})
}

func TestExtractClientIPReadsNoHeaderWithTheSwitchOff(t *testing.T) {
	checkProxyHeaders(t, false, []proxyHeadersCase{
		{
			name:         "the headers agree",
			realIP:       []string{"203.0.113.7"},
			forwardedFor: []string{"203.0.113.7"},
			want:         "10.0.0.1",
		},
		{
			name:         "they name two addresses",
			realIP:       []string{"198.51.100.2"},
			forwardedFor: []string{"203.0.113.7"},
			want:         "10.0.0.1",
		},
		{
			name:   "X-Real-IP alone names two",
			realIP: []string{"198.51.100.2", "203.0.113.7"},
			want:   "10.0.0.1",
		},
	})
}

func TestExtractClientIPUsesRightmostXForwardedForWhenNoRealIP(t *testing.T) {
	// XFF chain semantics: each proxy appends the IP it saw on
	// connect. Right-most = trusted-proxy view of the immediate
	// client = the spoof-resistant choice (left-most could be
	// arbitrary client-supplied junk).
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Forwarded-For": "198.51.100.2, 203.0.113.7",
	})
	got := ExtractClientIP(r, true)
	if got != "203.0.113.7" {
		t.Errorf("got %q, want %q (right-most XFF entry)", got, "203.0.113.7")
	}
}

func TestExtractClientIPRightmostHandlesWhitespace(t *testing.T) {
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Forwarded-For": "  198.51.100.2  ,  203.0.113.7  ",
	})
	got := ExtractClientIP(r, true)
	if got != "203.0.113.7" {
		t.Errorf("got %q, want %q", got, "203.0.113.7")
	}
}

func TestExtractClientIPRightmostRejectsInvalidLastElement(t *testing.T) {
	// `X-Forwarded-For: 1.2.3.4, garbage` should NOT key the
	// bucket on "garbage" — we walk back from the right to the
	// first valid IP. Defeats trailing-junk injection.
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Forwarded-For": "1.2.3.4, garbage",
	})
	got := ExtractClientIP(r, true)
	if got != "1.2.3.4" {
		t.Errorf("invalid-right injection: got %q, want %q", got, "1.2.3.4")
	}
}

func TestExtractClientIPRejectsClientSpoofedLeftmost(t *testing.T) {
	// Threat model: attacker controls their own connection and
	// puts a forged value in XFF. Proxy appends its true-client
	// view. With right-most strategy, the proxy's view wins; the
	// attacker's forge is ignored. Use realistic IP values so the
	// walk's net.ParseIP check accepts both entries — the
	// assertion below pins that we still take the right-most.
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Forwarded-For": "1.1.1.1, 2.2.2.2",
	})
	got := ExtractClientIP(r, true)
	if got != "2.2.2.2" {
		t.Errorf("spoofed-left attack: got %q, want right-most %q", got, "2.2.2.2")
	}
}

func TestExtractClientIPRejectsInvalidXRealIP(t *testing.T) {
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Real-IP": "not-an-ip",
	})
	got := ExtractClientIP(r, true)
	if got != "10.0.0.1" {
		t.Errorf("invalid X-Real-IP should fall through to RemoteAddr (no XFF set); got %q", got)
	}
}

func TestExtractClientIPHandlesIPv6(t *testing.T) {
	r := newReq("[2001:db8::1]:54321", nil)
	got := ExtractClientIP(r, false)
	if got != "2001:db8::1" {
		t.Errorf("ipv6: got %q, want %q", got, "2001:db8::1")
	}
}

func TestExtractClientIPEmptyXRealIPFallsThroughToXFF(t *testing.T) {
	r := newReq("10.0.0.1:54321", map[string]string{
		"X-Real-IP":       "",
		"X-Forwarded-For": "203.0.113.7",
	})
	got := ExtractClientIP(r, true)
	if got != "203.0.113.7" {
		t.Errorf("empty X-Real-IP should fall through to XFF; got %q", got)
	}
}

// The returned IP is CANONICAL, not the caller's spelling.
//
// `192.0.2.1` and `::ffff:192.0.2.1` are the same host but were
// distinct strings, so they keyed distinct rate-limit buckets — varying
// the spelling handed a caller a fresh bucket and diluted the limiter.
// Canonicalising collapses them, and makes "an address it returns is a
// bare IP literal" structural rather than a property you re-derive from
// the validation at each return.
func TestExtractClientIP_CanonicalisesEquivalentSpellings(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   string
	}{
		{"v4-mapped v6 collapses to v4", "::ffff:192.0.2.1", "192.0.2.1"},
		{"plain v4 unchanged", "192.0.2.1", "192.0.2.1"},
		{"v6 lowercased and compressed", "2001:0DB8:0000:0000:0000:0000:0000:0001", "2001:db8::1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReq("10.0.0.1:1234", map[string]string{"X-Real-IP": tc.header})
			if got := ExtractClientIP(r, true); got != tc.want {
				t.Fatalf("ExtractClientIP = %q, want %q — equivalent spellings must "+
					"collapse to one rate-limit bucket key", got, tc.want)
			}
		})
	}
}

// Repeated X-Forwarded-For header LINES must all be considered, not
// just the first. Go stores them as separate slice entries and
// Header.Get returns only index 0, so a proxy that appends a line
// (HAProxy's `option forwardfor`) rather than comma-appending would
// leave the rightmost-valid walk seeing nothing but the
// client-supplied line.
func TestExtractClientIP_ConsidersRepeatedForwardedForLines(t *testing.T) {
	r := newReq("10.0.0.1:1234", nil)
	r.Header.Add("X-Forwarded-For", "203.0.113.9")  // attacker-supplied
	r.Header.Add("X-Forwarded-For", "198.51.100.7") // appended by the trusted proxy

	if got := ExtractClientIP(r, true); got != "198.51.100.7" {
		t.Fatalf("ExtractClientIP = %q, want the proxy-appended 198.51.100.7 — "+
			"only the first header line was examined", got)
	}
}
