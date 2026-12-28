package acoustid

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/neterr"
)

// DefaultBaseURL is the public AcoustID web service root.
const DefaultBaseURL = "https://api.acoustid.org/v2"

const (
	// PublicMinInterval paces requests to api.acoustid.org. AcoustID asks for
	// no more than 3 requests/second; 350ms is a deliberate margin over the
	// 333ms that implies.
	PublicMinInterval = 350 * time.Millisecond

	// SelfHostedMinInterval paces any OTHER host — a caching proxy, or a test
	// server. Mirrors enrich.SelfHostedMinInterval's rationale: a host that is
	// not the public service has not asked us for anything.
	SelfHostedMinInterval = 150 * time.Millisecond
)

// publicHosts are the hosts that get PublicMinInterval. Suffix matches are
// dot-anchored so "notacoustid.org" and "acoustid.org.example.com" stay
// third-party (same trap enrich.minIntervalForBase documents).
var publicHosts = []string{"acoustid.org"}

// maxResponseBytes bounds a lookup response. A fingerprint matching a heavily
// compiled recording can carry a lot of release groups, but never megabytes;
// this only stops a hostile or broken upstream streaming forever.
const maxResponseBytes = 8 << 20

// maxErrorBytes bounds an error status's body. It is read whole up to here for
// the code its JSON holds, and one that goes on past it holds none.
const maxErrorBytes = 64 << 10

// errorExcerptBytes is how much of that body an error's text repeats.
const errorExcerptBytes = 512

// maxDrainBytes bounds how much of a discarded error body we read back before
// Close so the keep-alive connection returns to the idle pool. Twin of
// enrich.maxDrainBytes — keep in lockstep.
const maxDrainBytes = 64 << 10

// MaxRetryAfter caps an upstream's advisory wait so a hostile or
// misconfigured header can't park a sweep for arbitrary durations.
//
// Exported because the sweeper honours RateLimitError.RetryAfter by stalling
// its whole pool, and that field is settable from outside this package — so the
// consumer needs the same bound rather than inventing a second one that could
// drift from the one applied at parse time.
const MaxRetryAfter = time.Hour

// maxRedirects bounds the redirect chain the guard below will follow. Matches
// net/http's own default and enrich.DeezerClient's guard.
const maxRedirects = 10

// sharedHTTPTransport mirrors internal/enrich.sharedHTTPTransport's tuning.
// Duplicated rather than imported because internal/enrich will import THIS
// package (the enricher is the consumer), so depending on it here would be a
// cycle. Keep the two in lockstep.
//
// Pool sizing is smaller than enrich's: this client talks to exactly one host,
// and the sweeper's concurrency is deliberately low (default 1 worker), so a
// handful of warm connections is the whole requirement.
var sharedHTTPTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          8,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       60 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// Artist is one credited artist on a recording.
type Artist struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ReleaseGroup is one release group a recording appears on.
type ReleaseGroup struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

// Recording is one MusicBrainz recording linked to a fingerprint.
type Recording struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Sources counts how many users submitted this fingerprint→recording
	// link. It grades the LINK rather than the audio, which makes it the only
	// reliability signal in the payload: one person running Picard over
	// mis-tagged files produces a 1-source link that still scores 1.00.
	//
	// It lives PER RECORDING — verified against a live response, whose result
	// objects carry only {id, score, recordings}. An earlier draft read it off
	// the result and therefore always saw 0, which rejected every track. Being
	// per-recording is also strictly more useful: it discriminates between two
	// recordings hanging off one cluster, which a cluster-level count cannot.
	Sources int `json:"sources"`
	// Duration is AcoustID's recorded length in seconds. Zero or absent means
	// "unknown", which the gate treats as disqualifying — an unverifiable
	// length is exactly what we cannot accept an MBID on.
	Duration      float64        `json:"duration"`
	Artists       []Artist       `json:"artists"`
	ReleaseGroups []ReleaseGroup `json:"releasegroups"`
}

// Result is one AcoustID match cluster.
type Result struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
	// NOTE there is deliberately no Sources field here: AcoustID reports it
	// per RECORDING, and a result object carries only {id, score, recordings}.
	// See Recording.Sources.
	Recordings []Recording `json:"recordings"`
}

// lookupResponse is the /v2/lookup envelope. AcoustID signals failure via the
// `status` field, and can do so under an HTTP 200 — so the status is checked
// on every response, not only on non-2xx.
type lookupResponse struct {
	Status  string   `json:"status"`
	Error   *apiErr  `json:"error"`
	Results []Result `json:"results"`
}

type apiErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// httpError carries an upstream status so IsTransient can classify it
// STRUCTURALLY. The message format is load-bearing: IsTransient parses it back
// with HasPrefix + Atoi rather than substring-matching, so a persistent 4xx
// whose body happens to mention "HTTP 503" cannot be misclassified as
// transient and retried forever (the trap enrich.httpError documents).
type httpError struct {
	StatusCode int
	Body       string // the start of what the upstream said, without the keys
	Code       int    // the error code its JSON holds, 0 for none
}

// newHTTPError is the error for a body answered under an error status. The
// code is read from the whole body and the keys taken out of it before the text
// is cut to errorExcerptBytes: a caller logs that text, and an upstream can
// repeat the request it was sent (backlog B1824).
func newHTTPError(status int, body []byte, keys Keys) *httpError {
	e := &httpError{StatusCode: status}
	var payload lookupResponse
	if json.Unmarshal(body, &payload) == nil && payload.Error != nil {
		e.Code = payload.Error.Code
	}
	text := withoutKeys(string(body), keys)
	e.Body = strings.TrimSpace(text[:min(len(text), errorExcerptBytes)])
	return e
}

// withoutKeys is text with the keys a lookup sent taken out of it. The greater
// of the two is looked for first: where one key begins with the other it is the
// longer one, of which the shorter's removal would leave the rest standing. The
// keys AcoustID gives out are letters and digits, which no encoding changes.
func withoutKeys(text string, sent Keys) string {
	first, second := max(sent.App, sent.User), cmp.Or(min(sent.App, sent.User), sent.App)
	return strings.NewReplacer(first, "[key]", second, "[key]").Replace(text)
}

func (e *httpError) Error() string {
	return fmt.Sprintf("acoustid: HTTP %d: %s", e.StatusCode, e.Body)
}

// Status exposes the upstream status for callers that want to branch on it
// without re-parsing the message.
func (e *httpError) Status() int { return e.StatusCode }

// upstreamError carries an AcoustID error ENVELOPE's code, so IsTransient can
// classify it the same structural way httpError's status is classified.
//
// This exists because the envelope is the one failure shape a status-based
// classifier cannot see: AcoustID reports failure in the body's `status` field
// and can do so under an HTTP 200 (which is why Lookup checks the field on
// every response). A plain fmt.Errorf here discarded the code, so a transient
// upstream condition arriving that way — code 5 "internal error", code 14 "too
// many requests" — walked every arm of IsTransient and came out persistent. The
// sweeper then cached a permanent "no match" for whatever batch was in flight:
// the PR #74 poisoning class, through the one door the structured classifier
// had no key for.
type upstreamError struct {
	Code    int
	Message string
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("acoustid: upstream error %d: %s", e.Code, e.Message)
}

// AcoustID's documented error codes. Only these two describe a condition that
// can clear on its own; everything else in the set (invalid key, invalid
// fingerprint, missing parameter, unknown format …) fails identically on retry.
//
// Note a genuine rate limit normally arrives as an HTTP 429 carrying
// Retry-After, which get() turns into a RateLimitError so the sweeper can stall
// its whole pool. A code-14 envelope under a 200 carries no such advice, so all
// that can be said about it is that it is worth retrying later.
const (
	errCodeInternalError   = 5
	errCodeTooManyRequests = 14
)

// The codes that refuse the key and say nothing about the song, from the
// source of AcoustID's own server: a wrong application key, a wrong user key,
// and, from 1 January 2027, a lookup sent without a user's key. All three come
// as an HTTP 400. See KeyRefusal.
const (
	errCodeInvalidAPIKey     = 4
	errCodeInvalidUserAPIKey = 6
	errCodeUserKeyRequired   = 21
)

// ErrNoMatch reports that AcoustID answered cleanly and knows nothing about
// this fingerprint. Distinct from an error: it is a fact about the audio, and
// callers record it rather than retrying.
var ErrNoMatch = errors.New("acoustid: no match")

// Keys are the two keys of one lookup, both free: App names the program that
// asks, User the person.
//
// A lookup without App is never sent. One without User is, with no header for
// it: whether a lookup needs one is AcoustID's to say, which answers without one
// until 1 January 2027 and refuses from then on (code 21).
type Keys struct{ App, User string }

// The errors of a lookup that was not sent because one of its keys holds a byte
// no header can carry, a line break say; KeyRefusal gives their text as its
// reason. Sent anyway, net/http refuses the request in an error that reads as
// one that lasts, which a sweep keeps for the song (backlog B1972).
var (
	errUnsentAppKey  = errors.New("acoustid: the application key was not sent: it holds a character no header can carry")
	errUnsentUserKey = errors.New("acoustid: the user key was not sent: it holds a character no header can carry")
)

// Client talks to the AcoustID web service.
type Client struct {
	base string
	// lookupKeys gives a lookup its two keys, asked once by each: the
	// application key NewClient was given alone, or what WithLiveKeys attached.
	lookupKeys func() Keys
	userAgent  string
	http       *http.Client
	// sw is the client's own switch, enrich.enabled, which its transport
	// asks and Admit answers (backlog B617).
	sw enrichgate.Switches

	// minInterval is the politeness pacing the CALLER must apply before each
	// request. It lives here, derived from base at construction, so it can
	// never drift out of sync with the host it protects — the same reason
	// enrich.MusicBrainzClient carries its own (see internal/enrich/pacing.go).
	minInterval time.Duration
}

// NewClient builds an AcoustID client. An empty baseURL uses DefaultBaseURL;
// a nil httpClient gets a 20s-timeout default over the shared transport.
//
// The 20s timeout covers the whole exchange including the body read, which is
// safe here because responses are small and bounded — unlike a binary
// download, where a whole-exchange timeout is the trap that PR #374 fixed.
//
// sw is enrich.enabled as the client asks it (enrichgate.Enrichment; backlog
// B617): a lookup is sent, and its answer taken, only while it is on,
// whatever context the lookup carries; zero switches are off, and send
// nothing.
func NewClient(baseURL, apiKey, userAgent string, httpClient *http.Client, sw enrichgate.Switches) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second, Transport: sharedHTTPTransport}
	}
	// Shallow-copy before installing the redirect guard: CheckRedirect is a
	// field on the client, *http.Client instances are routinely shared across
	// services in Go, and a caller passing http.DefaultClient must not find this
	// package's origin restriction applied to every redirect in the process. Same
	// reasoning as enrich.NewDeezerClient's copy. sw.Client is that copy, and
	// the lookup it sends goes out only while sw is on.
	c := &Client{
		base:        baseURL,
		lookupKeys:  func() Keys { return Keys{App: apiKey} },
		userAgent:   userAgent,
		http:        sw.Client(httpClient),
		sw:          sw,
		minInterval: minIntervalForBase(baseURL),
	}
	c.installRedirectGuard()
	return c
}

// Admit asks the client's switch, and those ctx carries, before a write of
// what a lookup learnt (enrichgate.Switches.Answer): ErrOff while one is off,
// nil while all are on. A nil client is off.
func (c *Client) Admit(ctx context.Context) error {
	if c == nil {
		return enrichgate.ErrOff
	}
	return c.sw.Answer(ctx)
}

// installRedirectGuard refuses any redirect that would leave the configured
// base origin.
//
// It is what keeps the two keys with the service they are for. They travel in
// headers of AcoustID's own, which net/http copies onto every hop, whatever
// host it names: it withholds an Authorization header from another host, and
// knows nothing of these. The base URL is a compile-time constant in
// production, and that stops being true the first time someone points the base
// at a proxy. enrich/deezer, updater/github, upnp/discovery and dlna/discovery
// pin their redirects as well.
//
// Derived from the client's own base rather than hardcoded to
// api.acoustid.org, because the base is configurable (tests point it at
// httptest, an operator could point it at a caching proxy) and a hardcoded host
// would refuse every legitimate redirect there while permitting one away from
// it. FAILS CLOSED: a base with no parseable origin refuses every hop.
//
// Compares the whole ORIGIN, not just the hostname as enrich/deezer's does.
// That guard protects a set of named CDN hosts, where the host is the identity;
// here the base names one service, and a redirect to a different port or a
// downgraded scheme on the same host reaches a different one. Two loopback
// listeners are the everyday case: same host, different service.
func (c *Client) installRedirectGuard() {
	prev := c.http.CheckRedirect
	var allowed string
	if u, err := url.Parse(c.base); err == nil {
		allowed = originOf(u)
	}
	c.http.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("acoustid: stopped after %d redirects", maxRedirects)
		}
		origin := originOf(req.URL)
		if allowed == "" || origin != allowed {
			return fmt.Errorf("acoustid: refusing redirect to unexpected origin %q", origin)
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
}

// originOf renders a URL's scheme/host/port in a comparable form, making the
// scheme's default port explicit so https://h/x and https://h:443/x match.
// Returns "" for anything it cannot reduce to an origin, which the caller
// treats as "refuse".
func originOf(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme == "" || host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		default:
			return ""
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// MinInterval is the minimum spacing the caller must leave between requests.
func (c *Client) MinInterval() time.Duration { return c.minInterval }

// minIntervalForBase picks the pacing for a client pointed at base.
//
// FAILS SAFE: an unparseable or host-less base resolves to PublicMinInterval,
// so a malformed config can only ever make us MORE polite, never less.
func minIntervalForBase(base string) time.Duration {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Hostname() == "" {
		return PublicMinInterval
	}
	host := strings.ToLower(u.Hostname())
	for _, ph := range publicHosts {
		if host == ph || strings.HasSuffix(host, "."+ph) {
			return PublicMinInterval
		}
	}
	return SelfHostedMinInterval
}

// lookupMeta is the metadata the gate needs, and it must be requested
// explicitly — AcoustID returns bare AcoustID IDs by default.
//
//   - recordings:    the recording MBIDs and their artist credits
//   - releasegroups: nested per recording; backs the unambiguous-album case
//   - sources:       the submission count the gate's reliability clause grades
//   - compress:      gzip the response body
//
// Dropping any of the first three silently disables a gate clause rather than
// failing loudly, which is why they are one constant and not a builder.
const lookupMeta = "recordings+releasegroups+sources+compress"

// Lookup submits a fingerprint and returns the matching clusters, best score
// first (AcoustID orders them, and the gate re-checks rather than assuming).
//
// Returns ErrNoMatch when AcoustID answers cleanly with no results, and an
// error KeyRefusal answers for a key AcoustID refuses or no header can carry.
func (c *Client) Lookup(ctx context.Context, fp Fingerprint) ([]Result, error) {
	if fp.Value == "" {
		return nil, fmt.Errorf("acoustid: empty fingerprint")
	}
	// ONE read per lookup, not two, and of both keys at once. The provider is
	// live, so a second call can land after a key change and disagree with the
	// first: the guards below passing on a key that is no longer the one sent,
	// or an old key sent beside a new one.
	keys := c.lookupKeys()
	// Trimmed here: a trailing space is easy to introduce (Windows `set
	// VAR=value && ...` captures one, as do many .env editors) and AcoustID
	// answers a padded key with a bare "invalid API key", which sends you
	// looking at the key itself rather than the whitespace around it.
	keys.App, keys.User = strings.TrimSpace(keys.App), strings.TrimSpace(keys.User)
	switch {
	case keys.App == "":
		return nil, fmt.Errorf("acoustid: no API key configured")
	case !httpguts.ValidHeaderFieldValue(keys.App):
		return nil, errUnsentAppKey
	case !httpguts.ValidHeaderFieldValue(keys.User):
		return nil, errUnsentUserKey
	}

	q := url.Values{}
	q.Set("duration", strconv.Itoa(fp.DurationSeconds()))
	q.Set("fingerprint", fp.Value)
	q.Set("format", "json")
	// url.Values.Encode() would percent-escape the '+' separators that the
	// meta parameter uses as its own delimiter, so it is appended raw.
	endpoint := c.base + "/lookup?" + q.Encode() + "&meta=" + lookupMeta

	body, err := c.get(ctx, endpoint, keys)
	if err != nil {
		return nil, err
	}

	var payload lookupResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("acoustid: decoding response: %w", err)
	}
	// AcoustID can report failure under an HTTP 200, so status is checked on
	// every response rather than only on a non-2xx.
	if payload.Status != "ok" {
		code, msg := 0, "unknown error"
		if payload.Error != nil {
			code, msg = payload.Error.Code, withoutKeys(payload.Error.Message, keys)
		}
		// Typed, not fmt.Errorf: the CODE is the only thing that says whether
		// this is worth retrying, and discarding it made every envelope error
		// look persistent. See upstreamError.
		return nil, &upstreamError{Code: code, Message: msg}
	}
	if len(payload.Results) == 0 {
		return nil, ErrNoMatch
	}
	return payload.Results, nil
}

// get performs the request and returns the body bytes.
//
// Both keys go as headers, never in the URL, and a user key that is not there
// sends none. The URL is NEVER logged or embedded in an error all the same: it
// carries a multi-kilobyte fingerprint. Errors name the endpoint's status only.
func (c *Client) get(ctx context.Context, endpoint string, keys Keys) (body []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		// err from NewRequest embeds the URL — replace it wholesale rather
		// than wrapping, so the fingerprint cannot reach a log.
		return nil, fmt.Errorf("acoustid: malformed request URL")
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Acoustid-App-Key", keys.App)
	if keys.User != "" {
		req.Header.Set("Acoustid-User-Key", keys.User)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// *url.Error stringifies with the full URL. Unwrap to the cause so the
		// fingerprint never reaches a log line.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, fmt.Errorf("acoustid: %s: %w", urlErr.Op, urlErr.Err)
		}
		return nil, err
	}
	defer resp.Body.Close()
	// Every return from here is an answer, or what the client made of one:
	// an error status's body and a no-match alike can finish after a
	// switch-off its headers' admission did not see, and a no-match is what
	// a sweep persists. So each return asks the client's own switch, and
	// those ctx carries, again (backlog B617); a refusal stands for the
	// answer and its error.
	defer func() {
		if r := c.sw.Answer(ctx); r != nil {
			body, err = nil, r
		}
	}()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		drainBody(resp.Body)
		herr := newHTTPError(resp.StatusCode, b, keys)
		// Surface the upstream's own advice so the caller can honour it
		// instead of guessing a backoff.
		if d := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); d > 0 {
			return nil, &RateLimitError{RetryAfter: d, err: herr}
		}
		return nil, herr
	}

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	drainBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("acoustid: reading response: %w", err)
	}
	return body, nil
}

// RateLimitError carries the upstream's Retry-After advice.
//
// It exists so the sweeper can pause its WHOLE pool rather than only the
// worker that hit the limit. That matters more here than it does for
// MusicBrainz: the expensive decode happens BEFORE the lookup, so continuing
// to fingerprint into a rate-limited wall burns CPU — and, on a
// network-backed library, egress that has already been paid for.
type RateLimitError struct {
	RetryAfter time.Duration
	err        error
}

// Error is nil-safe on the unexported cause: RetryAfter is exported while err
// is not, so any caller outside this package — the sweeper, the control
// harness — can legitimately build &RateLimitError{RetryAfter: d}, and that
// must not panic.
func (e *RateLimitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("acoustid: rate limited, retry after %s", e.RetryAfter)
	}
	return e.err.Error()
}

// Unwrap returns nil when there is no cause, which errors.Is/As handle, and for
// a nil *RateLimitError, which errors.As unwraps while it looks for another
// type.
func (e *RateLimitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// IsTransient reports whether err is worth retrying later.
//
// Transient: 429, any 5xx, and an outage (neterr.IsOutage): a timeout, a
// connection a restarting upstream or a boot-before-network window refuses,
// resets or has no route for, or a name that did not resolve. "No such host"
// is not taken for a host that is gone: the resolver of a Mac or a Windows
// machine with no network can say it too (backlog B1826). Persistent:
// context.Canceled, 4xx other than 429, and decode failures — those are
// guaranteed to fail identically on retry.
//
// The HTTP classification parses the status STRUCTURALLY out of
// httpError.Error()'s stable prefix. Substring-matching the message would
// misclassify a persistent 4xx whose body quotes "HTTP 503" as transient and
// retry it forever — the poisoning class documented on enrich.IsTransient.
func IsTransient(err error) bool {
	// A nil *net.DNSError is looked for first: errors.Is would panic on it.
	if err == nil || neterr.HasNilDNSError(err) {
		return false
	}
	// Checked before the rest: a cancel surfaces as context.Canceled, and
	// treating it as transient would have a shutting-down sweeper log a
	// spurious retry.
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var rle *RateLimitError
	if errors.As(err, &rle) {
		return true
	}
	var herr *httpError
	if errors.As(err, &herr) {
		return herr.StatusCode >= 500 || herr.StatusCode == http.StatusTooManyRequests
	}
	// The envelope arm. Placed here rather than left to the message fallback
	// below deliberately: upstreamError's message says "upstream error <code>",
	// not "HTTP <status>", so statusFromMessage cannot see it — and matching
	// the text instead of the field would reintroduce exactly the
	// body-mentions-a-number trap that fallback is written to avoid.
	//
	// Typed-nil guard: errors.As can report true with a nil pointer, and
	// reading Code off it would panic. Falls THROUGH rather than returning, so
	// the checks below still get a look.
	var uerr *upstreamError
	if errors.As(err, &uerr) && uerr != nil {
		return uerr.Code == errCodeInternalError || uerr.Code == errCodeTooManyRequests
	}
	// Fall back to the stable message prefix for an httpError that reached us
	// through a formatting wrap rather than %w.
	if code, ok := statusFromMessage(err.Error()); ok {
		return code >= 500 || code == http.StatusTooManyRequests
	}
	// Nothing answered. Classifying that persistent is the PR #74 poisoning
	// class.
	return neterr.IsOutage(err)
}

// wrongUserKeyReason is KeyRefusal's reason for code 6, which UserKeyRefused
// knows it by.
const wrongUserKeyReason = "wrong user key (code 6)"

// userKeyRequiredReason is KeyRefusal's reason for code 21, which
// UserKeyRequired knows it by.
const userKeyRequiredReason = "a user key is required (code 21)"

// KeyRefusal reports whether err is a refusal of the keys a lookup had, and
// why. Such an answer says nothing about the song, so nothing is kept for it,
// and every other song would get the same one (backlog B1824).
//
// Refused: the three key codes, under HTTP 200 or an error status, any 401 or
// 403 whatever its body says, and a key Lookup kept back because no header can
// carry it. Never a rate limit or a 5xx, whatever the body says: those pass on
// their own. It is decided by type, code and status, never by the message's
// words: "invalid API key" under another code is no refusal, and a body past
// maxErrorBytes, or one that is not JSON, holds no code.
//
// The reason is this package's own text, for a log line. Don't log the error
// in its place: that text carries the answer's body, which could repeat the
// URL, or a key as some encoding writes it.
func KeyRefusal(err error) (reason string, refused bool) {
	var rle *RateLimitError
	if err == nil || neterr.HasNilDNSError(err) || errors.As(err, &rle) {
		return "", false
	}
	status, code := 0, 0
	var herr *httpError
	var uerr *upstreamError
	if errors.As(err, &herr) && herr != nil {
		status, code = herr.StatusCode, herr.Code
	} else if errors.As(err, &uerr) && uerr != nil {
		code = uerr.Code
	}
	switch {
	case status == http.StatusTooManyRequests || status >= 500:
		return "", false
	case errors.Is(err, errUnsentAppKey):
		return errUnsentAppKey.Error(), true
	case errors.Is(err, errUnsentUserKey):
		return errUnsentUserKey.Error(), true
	case code == errCodeInvalidAPIKey:
		return "wrong application key (code 4)", true
	case code == errCodeInvalidUserAPIKey:
		return wrongUserKeyReason, true
	case code == errCodeUserKeyRequired:
		return userKeyRequiredReason, true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Sprintf("HTTP %d", status), true
	}
	return "", false
}

// UserKeyRequired reports whether err is the refusal of a lookup that had no
// user key.
func UserKeyRequired(err error) bool {
	reason, _ := KeyRefusal(err)
	return reason == userKeyRequiredReason
}

// UserKeyRefused reports whether err is the refusal of the user key itself: a
// wrong one, or one no header can carry.
func UserKeyRefused(err error) bool {
	reason, _ := KeyRefusal(err)
	return reason == wrongUserKeyReason || reason == errUnsentUserKey.Error()
}

// statusFromMessage recovers the status code from httpError's stable
// message prefix.
//
// What protects it is the DISTINCTIVENESS of "acoustid: HTTP ", not the
// position: that prefix is one this package writes and nothing else
// does, so "musicbrainz: HTTP 503" and "upstream returned HTTP 503 in
// its body" both miss.
//
// Deliberately strings.Index and NOT strings.HasPrefix. Callers wrap —
// `fmt.Errorf("lookup failed: %w", err)` puts the prefix mid-string —
// and anchoring at offset 0 silently stops recognising every wrapped
// error, which is most of them by the time this is consulted. A review
// pass proposed exactly that change on the strength of this comment,
// which previously claimed "Anchored with HasPrefix"; the swap turns
// TestStatusFromMessageRecognisesWrappedErrors red.
func statusFromMessage(msg string) (int, bool) {
	const prefix = "acoustid: HTTP "
	i := strings.Index(msg, prefix)
	if i < 0 {
		return 0, false
	}
	rest := msg[i+len(prefix):]
	end := strings.IndexByte(rest, ':')
	if end < 0 {
		return 0, false
	}
	code, err := strconv.Atoi(strings.TrimSpace(rest[:end]))
	if err != nil {
		return 0, false
	}
	return code, true
}

// drainBody discards up to maxDrainBytes so the underlying connection can be
// reused: net/http only returns an HTTP/1.1 connection to the idle pool if the
// body was read to EOF. Nil-safe for test mocks.
func drainBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
}

// parseRetryAfter returns the duration to wait per RFC 9110 §10.2.3 — a
// delta-seconds non-negative integer OR an HTTP-date. Zero means "no advice
// given"; the caller must not sleep on it.
//
// Faithful twin of internal/enrich.parseRetryAfter — keep in lockstep. It is
// duplicated rather than shared because internal/enrich imports THIS package,
// so importing it back would be a cycle. Every subtlety below is load-bearing
// and was fixed once already there:
//
//   - the cap is applied in the SECONDS domain before multiplying, because a
//     header of 2^33 would otherwise overflow time.Duration's int64 nanoseconds
//     and silently bypass it;
//   - ParseInt(..., 64) so 32-bit platforms don't lose [2^31, 2^63);
//   - a value exceeding int64 returns ErrRange, which clamps to MaxRetryAfter
//     rather than falling through to 0 (which would defeat the cap entirely);
//   - a non-compliant fractional value ("86400.5") is truncated at the '.', so
//     the integer prefix is honoured instead of the whole header being dropped.
//     Guarded on -1 so HTTP-dates, which contain no '.', are never mis-sliced.
func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if idx := strings.IndexByte(header, '.'); idx != -1 {
		header = header[:idx]
	}
	secs, err := strconv.ParseInt(header, 10, 64)
	if err == nil && secs >= 0 {
		maxSecs := int64(MaxRetryAfter / time.Second)
		if secs > maxSecs {
			secs = maxSecs
		}
		return time.Duration(secs) * time.Second
	}
	var numErr *strconv.NumError
	if errors.As(err, &numErr) &&
		errors.Is(numErr.Err, strconv.ErrRange) &&
		!strings.HasPrefix(header, "-") {
		return MaxRetryAfter
	}
	if t, err := http.ParseTime(header); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return 0
		}
		if d > MaxRetryAfter {
			d = MaxRetryAfter
		}
		return d
	}
	return 0
}

// WithLiveKeys attaches a provider of both keys, asked once by each lookup, in
// place of the application key NewClient was given.
//
// It exists so `fingerprint.apiKey` and `fingerprint.userKey` apply without a
// restart: a key is otherwise read once when the client is built, so an operator
// pasting a freshly registered AcoustID key would keep getting "no API key
// configured" until they bounced the bridge — with nothing on screen connecting
// the two.
//
// One provider of the pair, never one of each key: a lookup would otherwise
// send an old key beside a new one where both change between the two reads.
func (c *Client) WithLiveKeys(f func() Keys) *Client {
	c.lookupKeys = f
	return c
}
