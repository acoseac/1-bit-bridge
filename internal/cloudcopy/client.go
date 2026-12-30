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

	// The bounds of every wait, whatever the service or a failure asks for.
	minWait = 5 * time.Second
	maxWait = 5 * time.Minute
)

// The codes of the service's refusals that this bridge acts on.
const (
	codeOver         = "over"
	codeLibraryOff   = "library-not-available"
	codeBusy         = "busy"
	codeProvisioning = "provisioning"
	codeNotReady     = "not-ready"
	codeNewerIssue   = "newer-issue"
)

// client asks the account service.
type client struct {
	base  string
	http  *http.Client
	limit time.Duration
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
	return &client{base: base, limit: callLimit, http: &http.Client{
		Transport:     by,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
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
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	body, err := json.Marshal(in)
	if err != nil {
		return answer{cause: "request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return answer{cause: "request"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return answer{cause: causeOf(err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	switch {
	case err != nil:
		return answer{cause: causeOf(err)}
	case len(data) > bodyLimit:
		return answer{cause: "too long an answer"}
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
			a.code = knownCode(refusal.Error)
		}
	}
	return a
}

// knownCode is code where this bridge acts on it, and "" for any other, which
// is the service's text and goes nowhere.
func knownCode(code string) string {
	switch code {
	case codeOver, codeLibraryOff, codeBusy, codeProvisioning, codeNotReady, codeNewerIssue:
		return code
	}
	return ""
}

// The causes the job tells apart; the others are for the log alone.
const (
	causeCertificate = "certificate"
	causeForm        = "not the form of an answer"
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

// libraryAddress reports whether raw is an address the token may be sent to:
// https, with a host, and without user information, query or fragment.
func libraryAddress(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 512 && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		!strings.ContainsAny(raw, "?#")
}
