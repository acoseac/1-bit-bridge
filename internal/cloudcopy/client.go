package cloudcopy

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// service is the account service: the one host that is told the secret of a
// sign-in. It is a constant on purpose, and only this package's own tests ask
// another address: a setting that named one would send the secret there.
const service = "https://cloud.1-bit.app"

const (
	callLimit = 30 * time.Second // one request, its answer's body included
	bodyLimit = 64 << 10         // an answer's body

	// The library may count itself before it answers, for which it has fifteen
	// minutes, and it answers for a thousand files at a time.
	libraryLimit = 16 * time.Minute
	libraryBody  = 8 << 20

	// The bounds of every wait, whatever the service or a failure asks for.
	minWait = 5 * time.Second
	maxWait = 5 * time.Minute
)

// The codes of the refusals that this bridge acts on, the service's and then
// the library's.
const (
	codeOver         = "over"
	codeLibraryOff   = "library-not-available"
	codeBusy         = "busy"
	codeProvisioning = "provisioning"
	codeNotReady     = "not-ready"
	codeNewerIssue   = "newer-issue"

	codeUnauthorized = "unauthorized"
	codeUnreadable   = "library_unreadable"
	codeFolderAway   = "root_not_mounted"
)

// client asks one server: the account service, or the owner's library.
type client struct {
	base   string
	token  Secret // the library's, shown with every request; the service is shown none
	bridge bool   // it asks a library, whose answers all have versionHeader
	http   *http.Client
	limit  time.Duration // for one request
	body   int64         // for its answer's length
}

// transport opens a connection for each request, with ordinary certificate
// checks. The requests are seconds or minutes apart, and one kept in between,
// dead since the network changed, would fail every request that took it.
func transport() *http.Transport {
	return &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, DisableKeepAlives: true}
}

// newClient asks base through by. It follows no redirect, since the next host
// would be sent the secret: a 3xx is an answer this bridge does not know.
func newClient(base string, by http.RoundTripper) *client {
	return &client{base: base, limit: callLimit, body: bodyLimit, http: &http.Client{
		Transport:     by,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// library asks l, address and token of one answer of Job.Library, by the same
// connections and the same rule for a redirect.
func (c *client) library(l Library) *client {
	return &client{base: strings.TrimSuffix(l.URL, "/"), token: l.Token, bridge: true, limit: libraryLimit, body: libraryBody, http: c.http}
}

// answer is what one request brought: the status, with a refusal's code where
// it is one of the constants above, or, with status 0, the cause why there was
// none. Neither the service's text nor an error's leaves this file: either may
// quote a body that holds a secret.
type answer struct {
	status int
	code   string
	retry  time.Duration // Retry-After within the bounds, 0 for none
	cause  string
}

// over reports the service's own word that a permission is over. A 410 that
// does not say so is some other server's.
func (a answer) over() bool { return a.status == http.StatusGone && a.code == codeOver }

// post sends in to path and reads a 200's or a 201's body into out.
func (c *client) post(ctx context.Context, path string, in, out any) answer {
	body, err := json.Marshal(in)
	if err != nil {
		return answer{cause: "request"}
	}
	return c.do(ctx, http.MethodPost, path, body, out)
}

// do is post for any method, and sends no body where body is empty.
func (c *client) do(ctx context.Context, method, path string, body []byte, out any) answer {
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return answer{cause: "request"}
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if token := c.token.Reveal(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return answer{cause: causeOf(err)}
	}
	defer resp.Body.Close()
	if c.bridge && resp.Header.Get(versionHeader) == "" {
		return answer{cause: causeNotTheirs}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.body+1))
	switch {
	case err != nil:
		return answer{cause: causeOf(err)}
	case int64(len(data)) > c.body:
		return answer{cause: causeLength}
	}
	a := answer{status: resp.StatusCode, retry: retryAfter(resp.Header.Get("Retry-After"))}
	switch {
	case a.status == http.StatusOK || a.status == http.StatusCreated:
		if json.Unmarshal(data, out) != nil {
			return answer{cause: causeForm}
		}
	case a.status >= http.StatusBadRequest:
		var refusal struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &refusal) == nil {
			a.code = c.knownCode(refusal.Error)
		}
	}
	return a
}

// knownCode is code where this bridge acts on it, or the protocol has it for a
// library's refusal, and "" for any other, which is the other side's text and goes
// nowhere.
func (c *client) knownCode(code string) string {
	if _, protocol := kinds[code]; c.bridge && protocol {
		return code
	}
	switch code {
	case codeOver, codeLibraryOff, codeBusy, codeProvisioning, codeNotReady, codeNewerIssue,
		codeUnauthorized, codeUnreadable, codeFolderAway:
		return code
	}
	return ""
}

// The causes this bridge acts on; the others are for the log alone.
const (
	causeCertificate = "certificate"
	causeForm        = "not the form of an answer"
	causeLength      = "too long an answer"
	causeNotTheirs   = "not the library's answer"
)

// causeOf names what kind of failure err is, and nothing it says.
func causeOf(err error) string {
	var (
		cert *tls.CertificateVerificationError
		dns  *net.DNSError
		nerr net.Error
	)
	switch {
	case errors.As(err, &cert):
		return causeCertificate
	case errors.As(err, &dns):
		return "name lookup"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &nerr) && nerr.Timeout():
		return "timeout"
	}
	return "connection"
}

// bounded is seconds, a number from outside, as a wait within the bounds,
// rounded up to a whole second.
func bounded(seconds float64) time.Duration {
	return time.Duration(math.Ceil(min(max(seconds, minWait.Seconds()), maxWait.Seconds()))) * time.Second
}

// retryAfter is a Retry-After that is a number of seconds, bounded, and 0 for
// none or for anything else.
func retryAfter(v string) time.Duration {
	n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return 0
	}
	return bounded(float64(n))
}

// grantAnswer is the service's answer to the asking.
type grantAnswer struct {
	GrantID      string    `json:"grantId"`
	UserCode     string    `json:"userCode"`
	DeviceSecret Secret    `json:"deviceSecret"`
	ExpiresAt    time.Time `json:"expiresAt"`
	PollSeconds  float64   `json:"pollSeconds"`
}

func (g grantAnswer) whole() bool {
	return opaque.MatchString(g.GrantID) && opaque.MatchString(g.DeviceSecret.Reveal()) &&
		userCode.MatchString(g.UserCode) && !g.ExpiresAt.IsZero()
}

// tokenAnswer is the service's answer once the owner has approved.
type tokenAnswer struct {
	LibraryURL  string `json:"libraryURL"`
	LibraryName string `json:"libraryName"`
	UploadToken Secret `json:"uploadToken"`
	Issue       *int64 `json:"issue"`
}

func (t tokenAnswer) whole() bool {
	return opaque.MatchString(t.UploadToken.Reveal()) && t.Issue != nil
}

// libraryHost is a host's name in ASCII, of two labels or more. Its last label
// starts with a letter, as in no spelling of an IPv4 address: 127.1 and 0x7f.1
// are two, and a full-width digit becomes one on the way to the resolver.
var libraryHost = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

// libraryAddress reports whether raw is an address the token may be sent to:
// https, with the name of a host on the internet, and without user information,
// query or fragment. A name that only a home network or this host resolves is
// none, whatever the service says: the token would go to a neighbour.
func libraryAddress(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Scheme != "https" || u.User != nil || strings.ContainsAny(raw, "?#") {
		return false
	}
	for _, own := range []string{".localhost", ".local", ".internal"} {
		if strings.HasSuffix(strings.ToLower(u.Hostname()), own) {
			return false
		}
	}
	return libraryHost.MatchString(u.Hostname())
}
