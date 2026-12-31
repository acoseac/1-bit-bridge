package adminauth

import (
	"net"
	"net/http"
	"strings"
)

// conflictingProxyHeaders is what ExtractClientIP answers where the
// proxy's headers name two addresses: one fixed word, so that all such
// logins to a username are counted in one place. Not an address, and not
// the connection's, which is the proxy's own: the console's login lines
// print the answer as ip, and an operator's fail2ban blocks what stands
// there.
const conflictingProxyHeaders = "conflicting-proxy-headers"

// ExtractClientIP returns the client IP for rate-limit and audit
// purposes, or conflictingProxyHeaders where the proxy's headers name
// two. The trustForwardedHeaders flag MUST come from the
// operator's explicit `deployment.adminTLSTerminatedByProxy: true`
// — never default it to true, never sniff it from header presence:
// a direct attacker could otherwise forge X-Forwarded-For to
// arbitrary values and key the rate-limit bucket onto an
// uninvolved third party (defeating the limiter for everyone).
//
// Returns "" only when r.RemoteAddr itself is unparseable, which
// shouldn't happen for an HTTP request that reached a handler.
// Callers should treat an empty return as "use a fallback key" or
// simply log + skip (don't crash the request).
//
// When trustForwardedHeaders is true, the proxy names the client in
// two headers, and what is no address in either is passed over:
//
//   - **X-Real-IP**: the address on each of its lines.
//   - **X-Forwarded-For, right-most valid element**:
//     XFF is a comma-separated chain where each proxy APPENDS the
//     IP it saw on connect. The RIGHT-most entry is therefore the
//     IP your trusted proxy saw (== the true client in a one-hop
//     setup). The left-most is whatever the client claimed,
//     including arbitrary attacker-forged values (Gemini High
//     security review on PR #290). Taking the right-most defeats
//     header injection regardless of whether the proxy strips
//     client-supplied XFF on ingress.
//
// Where they name one address between them, that is the answer,
// compared and returned in its canonical form. Where they name two,
// or X-Real-IP does by itself, neither is taken and the answer is
// conflictingProxyHeaders. Where they name none, it is
// r.RemoteAddr's host.
//
// Neither header goes before the other. Caddy as it comes sets
// X-Forwarded-For, many an nginx X-Real-IP alone, and a header the
// proxy does not set can still be there: either order is right behind
// one of them and wrong behind the other, and the bridge cannot see
// which it has. Its operator can, so the proxy has to set one of the
// two itself to the address it sees, and where both are sent they have
// to name the same one (docs/deployment/public-vps.md).
//
// The shared count is the limiter's as any other is: a good login whose
// headers name two addresses clears it (RateLimiter.RecordSuccess drops
// the whole bucket), and one whose headers agree leaves it as it is.
//
// Single-proxy assumption: this code is correct for the common
// `Caddy → bridge` and `nginx → bridge` shapes. Operators chaining
// multiple proxies (CDN → load balancer → bridge) get the
// load-balancer's IP, not the original client, or the shared count for
// everybody where one header names the client and the other the load
// balancer; a trusted-proxy-count hop wouldn't be hard to add later,
// but the PR 2 scope only documents single-proxy reverse-proxy
// deployments.
func ExtractClientIP(r *http.Request, trustForwardedHeaders bool) string {
	if trustForwardedHeaders {
		// Values, not Get: repeated field lines are stored as separate
		// slice entries and Get returns only index 0, so a proxy that
		// APPENDS a header line rather than comma-appending to the
		// existing one would leave the rightmost-valid walk looking at
		// nothing but the client-supplied first line.
		//
		// Caddy and nginx — the two proxies this file documents — both
		// collapse into a single line, so this is hardening rather than
		// a live hole. HAProxy's `option forwardfor` adds a line, which
		// is the shape that would bite. rightmostValidForwardedFor
		// TrimSpaces each element before net.ParseIP, so joining with a
		// bare comma is safe.
		client := rightmostValidForwardedFor(
			strings.Join(r.Header.Values("X-Forwarded-For"), ","))
		// Values here too: a second line can name another address.
		for _, line := range r.Header.Values("X-Real-IP") {
			ip := canonicalIP(line)
			if ip == "" {
				continue
			}
			if client != "" && client != ip {
				return conflictingProxyHeaders
			}
			client = ip
		}
		if client != "" {
			return client
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		// RemoteAddr could already be host-only on some test
		// shims — return it verbatim if it parses as an IP.
		if net.ParseIP(r.RemoteAddr) != nil {
			return r.RemoteAddr
		}
		return ""
	}
	return host
}

// canonicalIP parses s as an IP and returns its CANONICAL text form,
// or "" when it isn't one.
//
// Returning ParseIP's re-serialisation rather than the caller's
// substring does two things:
//
//   - Stabilises the rate-limit bucket key. `192.0.2.1` and
//     `::ffff:192.0.2.1` are the same host but distinct map keys, so
//     varying the spelling handed a caller a fresh bucket and diluted
//     the limiter. Canonicalising collapses them.
//   - Makes the "this function only ever returns a bare IP literal"
//     guarantee structural instead of a property you have to re-derive
//     from the validation above each return. A parsed-and-reformatted
//     IP cannot carry a newline, so nothing downstream (audit log
//     lines, bucket keys) can be injected through it.
func canonicalIP(s string) string {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return ""
	}
	return ip.String()
}

// rightmostValidForwardedFor returns the right-most parseable element
// of an X-Forwarded-For header value, in canonical form. Empty string
// if none found.
//
// Right-most is the spoof-resistant choice — see ExtractClientIP's
// docstring for the threat model. An attacker who can append to
// XFF (the realistic case where they control their own connection
// to the reverse proxy) can spoof the LEFT entries but the proxy
// will append its own (true-client) view as the rightmost.
func rightmostValidForwardedFor(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		if ip := canonicalIP(parts[i]); ip != "" {
			return ip
		}
	}
	return ""
}
