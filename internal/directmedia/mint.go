package directmedia

import (
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The hosted mint (the plan's §2.4 to §2.7, backlog B1004 PR 3c), built on
// Signer.Do: the request the bridge sends, the answers it takes, the checks a
// direct answer passes before anything of it is relayed, and the closed table
// of what the route answers for every other answer.

// The mint's bounds (§2.6, §2.7): a capability URL's length, how far past the
// bridge's now its expiresAt may be (issuance plus 600 s and 30 s of skew),
// the object version's and the entity tag's lengths, and the two Retry-After
// ceilings the route relays.
const (
	maxCapabilityURL    = 8 << 10
	maxCapabilityAhead  = 630 * time.Second
	maxObjectVersion    = 256
	maxETag             = 258
	maxRateLimitedRetry = 3600
	maxUnavailableRetry = 60
)

// mintRequest is §2.4's request: the representation's path below the media
// host's mount, no variant (the original), and the stat the bridge serves.
type mintRequest struct {
	Path    string   `json:"path"`
	Variant *string  `json:"variant"`
	Stat    mintStat `json:"stat"`
}

type mintStat struct {
	Size    int64 `json:"size"`
	MTimeNs int64 `json:"mtimeNs"`
}

// Capability is a direct answer that passed §2.6's checks, relayed to the
// client as the signer sent it. It prints and logs as a word alone: a
// capability URL is never written where it can leak.
type Capability struct {
	URL, ExpiresAt, ObjectVersion, ETag string
	Size                                int64
}

// String keeps the URL out of every print.
func (Capability) String() string { return "capability" }

// LogValue keeps the URL out of every log line.
func (Capability) LogValue() slog.Value { return slog.StringValue("capability") }

// mintAnswer is a 200's answer: a capability, or a bridge answer's reason
// and, for a rollback, the policy version it names.
type mintAnswer struct {
	direct  bool
	cap     Capability
	reason  string
	version int64
}

// decodeMint is a 200's body as §2.5's answer, checked: a direct answer by
// §2.6 against the size the bridge sent, the capability host and now, a
// bridge answer by its reason, one of the five, and a rollback's version, 1
// to 2^53 - 1. It answers the first check that fails by its name, "" for
// none; a member it does not know is ignored.
func decodeMint(body []byte, size int64, host string, now time.Time) (mintAnswer, string) {
	ms, ok := object(body)
	if !ok || ms.bad {
		return mintAnswer{}, "body"
	}
	switch delivery, _ := ms.str("delivery"); delivery {
	case "bridge":
		a := mintAnswer{}
		a.reason, _ = ms.str("reason")
		if a.reason == string(ClassOperatorRollback) {
			a.version = ms.integer("policyVersion", 1, maxSafeInt)
		}
		if ms.bad || Class(a.reason).Reason() != a.reason || a.reason == "" {
			return mintAnswer{}, "reason"
		}
		return a, ""
	case "direct":
		c := Capability{Size: size}
		c.URL, _ = ms.str("url")
		c.ExpiresAt, _ = ms.str("expiresAt")
		got := ms.integer("size", 0, maxSafeInt)
		c.ObjectVersion, _ = ms.str("objectVersion")
		c.ETag, _ = ms.str("etag")
		exp, err := time.Parse(time.RFC3339, c.ExpiresAt)
		switch {
		case ms.bad:
			return mintAnswer{}, "body"
		case urlCheck(c.URL, host) != "":
			return mintAnswer{}, urlCheck(c.URL, host)
		case err != nil || !exp.After(now) || exp.Sub(now) > maxCapabilityAhead:
			return mintAnswer{}, "expires_at"
		case got != size:
			return mintAnswer{}, "size"
		case !visibleASCII(c.ObjectVersion, maxObjectVersion):
			return mintAnswer{}, "object_version"
		case !strongETag(c.ETag):
			return mintAnswer{}, "etag"
		}
		return mintAnswer{direct: true, cap: c}, ""
	}
	return mintAnswer{}, "delivery"
}

// urlCheck is the first of §2.6's checks of a capability URL that raw fails,
// by its name, or "": at most 8 KiB of visible ASCII, https, no user
// information (an empty one included) and no fragment (a bare # included),
// no port or 443 (an empty one is neither), its host host compared in ASCII
// lower case, as written, nothing in it decoded first, and a URL that parses.
func urlCheck(raw, host string) string {
	rest, https := strings.CutPrefix(raw, "https://")
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	name, port, hasPort := strings.Cut(rest[:end], ":")
	_, err := url.Parse(raw)
	switch {
	case len(raw) > maxCapabilityURL:
		return "url_length"
	case !visibleASCII(raw, maxCapabilityURL):
		return "url_bytes"
	case !https:
		return "url_scheme"
	case strings.Contains(rest[:end], "@"):
		return "url_userinfo"
	case strings.Contains(raw, "#"):
		return "url_fragment"
	case hasPort && port != "443":
		return "url_port"
	case asciiLower(name) != asciiLower(host):
		return "url_host"
	case err != nil:
		return "url_syntax"
	}
	return ""
}

// visibleASCII reports whether s is 1 to max bytes of visible ASCII.
func visibleASCII(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// strongETag reports whether e is a strong entity tag (RFC 9110, §8.8.3) of
// at most maxETag bytes: etagc between two quotes, no W/ before them.
func strongETag(e string) bool {
	if len(e) < 2 || len(e) > maxETag || e[0] != '"' || e[len(e)-1] != '"' {
		return false
	}
	for i := 1; i < len(e)-1; i++ {
		if c := e[i]; c < 0x21 || c == '"' || c == 0x7f {
			return false
		}
	}
	return true
}

// asciiLower is s with A to Z lower-cased and every other byte as it is, so
// no letter outside ASCII folds into one inside it (the Kelvin sign).
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// refusalOf is §2.7's row for the signer's answer a, a status other than
// 200, its code taken only where its header and its envelope name it alike;
// a 4xx, a 5xx or anything else is mapped as it stands, no fact recorded, and
// its own 503 media_unavailable alone is marked undecided.
func refusalOf(a *Answer) Resolution {
	code := ""
	if a.Envelope != nil && a.Envelope.Error == a.Code {
		code = a.Code
	}
	switch {
	case a.Status == 400 && code == "invalid_path":
		return Resolution{Outcome: OutcomeInvalidPath}
	case a.Status == 400 && code == "invalid_variant":
		return Resolution{Outcome: OutcomeInvalidVariant}
	case a.Status == 400 && code == "bad_request":
		return Resolution{Outcome: OutcomeInternal}
	case a.Status == 403 && code == "fair_use_refused":
		return Resolution{Outcome: OutcomeFairUse}
	case a.Status == 403 && code == string(RefusalLibraryHeld) && a.Scope == ScopeLibrary:
		return Resolution{Outcome: OutcomeRefused, Refusal: RefusalLibraryHeld}
	case a.Status == 429 && code == "rate_limited":
		if ra, ok := retryAfter(a.RetryAfter, maxRateLimitedRetry); ok {
			return Resolution{Outcome: OutcomeRateLimited, RetryAfter: ra}
		}
	case a.Status == 503 && code == "media_unavailable":
		ra, _ := retryAfter(a.RetryAfter, maxUnavailableRetry)
		return Resolution{Outcome: OutcomeUnavailable, RetryAfter: ra, undecided: true}
	case a.Status == 503 && code == string(RefusalPolicyUnavailable):
		return Resolution{Outcome: OutcomeRefused, Refusal: RefusalPolicyUnavailable}
	}
	return Resolution{Outcome: OutcomeUnavailable}
}

// retryAfter is v, a Retry-After in base-10 seconds, held to 1 to max: zero
// or below is 1, above max (overflow included) max; false for a value that is
// no base-10 integer, empty or an HTTP-date included.
func retryAfter(v string, max int) (string, bool) {
	digits := strings.TrimPrefix(v, "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return "", false
	}
	n, err := strconv.Atoi(digits)
	switch {
	case digits != v, n < 1 && err == nil:
		n = 1
	case err != nil, n > max:
		n = max
	}
	return strconv.Itoa(n), true
}
