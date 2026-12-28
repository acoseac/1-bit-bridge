package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
)

// DefaultDeezerBase is the public Deezer API root. Overridable in tests
// via NewDeezerClient.
const DefaultDeezerBase = "https://api.deezer.com"

// DeezerClient resolves artist images. The public Deezer search endpoint
// is unauthenticated and returns ~50 req / 5s; we pace well under that.
// Same client the iOS app already uses — keeping the fallback path
// consistent across platforms.
type DeezerClient struct {
	base      string
	userAgent string
	http      *http.Client
	// sw is the client's own switches, enrich.enabled and
	// enrich.deezerEnabled, which its transport asks (backlog B617).
	sw enrichgate.Switches
	// allowedImageHosts suffix-matches on the Deezer image URL host.
	// Production values (".dzcdn.net", ".deezer.com") are set by
	// NewDeezerClient; tests may append their httptest host via
	// SetAllowedImageHostsForTest.
	allowedImageHosts []string
	// noteAnswered ends the Deezer failure streak when a request is
	// answered, including a 404. A 429 or a 5xx keeps the streak. A
	// transport error does not call it. Nil when the client is built
	// outside an enricher.
	noteAnswered func()
}

// NewDeezerClient constructs a client.
//
// The returned client re-validates every HTTP redirect target against the
// image allowlist. Without this gate, the initial `hostAllowed` check in
// FetchImage/SearchArtist would only cover the *first* URL — a malicious
// or misconfigured CDN could 30x-redirect to 169.254.169.254 (cloud
// metadata) or an RFC1918 address and we'd happily fetch it. The check
// fires for every hop, keeping the allowlist authoritative for the whole
// redirect chain.
//
// sw is enrich.enabled and enrich.deezerEnabled as the client asks them
// (enrichgate.Deezer; backlog B617): a request is sent, and its answer taken,
// only while both are on, whatever context the request carries. Switches
// that are not Deezer's have no Deezer switch, which is off (ForDeezer), and
// zero switches are off: either sends nothing.
func NewDeezerClient(base, userAgent string, httpClient *http.Client, sw enrichgate.Switches) *DeezerClient {
	if base == "" {
		base = DefaultDeezerBase
	}
	if httpClient == nil {
		// sharedHTTPTransport tunes the pool size for metadata
		// API hosts — see transport.go for the rationale.
		httpClient = &http.Client{Timeout: 10 * time.Second, Transport: sharedHTTPTransport}
	}
	// Shallow-copy the caller's client before installing the redirect
	// guard. installRedirectGuard mutates CheckRedirect, and *http.Client
	// instances are routinely shared across goroutines/services in Go;
	// without this copy a caller passing http.DefaultClient or a client
	// shared with NewMusicBrainzClient would suddenly see Deezer's
	// SSRF allowlist constrain redirects across the whole process.
	// sw.Client is that copy, sending only while its switches are on.
	sw = sw.ForDeezer()
	c := &DeezerClient{
		base:              base,
		userAgent:         userAgent,
		http:              sw.Client(httpClient),
		sw:                sw,
		allowedImageHosts: append([]string(nil), deezerAllowedHosts...),
	}
	c.installRedirectGuard()
	return c
}

// SetAllowedImageHostsForTest replaces the client's image-host allowlist.
// Production code should never call this — it exists so httptest-backed
// tests can let FetchImage reach 127.0.0.1.
func (c *DeezerClient) SetAllowedImageHostsForTest(hosts []string) {
	c.allowedImageHosts = append([]string(nil), hosts...)
}

// installRedirectGuard wires CheckRedirect on c.http so every hop's host
// is re-validated against the current allowlist. Returning a non-nil
// error here causes http.Client to abort the redirect *and* return the
// error — no silent follow-through.
func (c *DeezerClient) installRedirectGuard() {
	prev := c.http.CheckRedirect
	c.http.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("deezer: stopped after 10 redirects")
		}
		host := req.URL.Hostname()
		if !hostAllowed(host, c.allowedImageHosts) {
			return fmt.Errorf("deezer: refusing redirect to non-allowlisted host %q: %w", host, errRefusedHost)
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
}

// DeezerArtist is the subset of Deezer's artist shape we consume.
type DeezerArtist struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	PictureXL  string `json:"picture_xl"`
	PictureBig string `json:"picture_big"`
}

// SearchArtist queries Deezer for the artist's image URL. Returns
// ("", nil) if no result is the artist by name (pickDeezerArtist) or the
// one that is has no picture, errNotFound if the API 404s, and
// errDeezerIncomplete for an answer it could not take whole.
func (c *DeezerClient) SearchArtist(ctx context.Context, name string) (imageURL string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	u := fmt.Sprintf("%s/search/artist?q=%s&limit=5", c.base, url.QueryEscape(name))
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	// Every return from here asks the client's switches again, as
	// MusicBrainzClient.get's do (backlog B617): a no-match whose body
	// finished after a switch-off would reach deezerNegCache, which outlives
	// the switch, and a 404 or an error status read then is no answer either.
	defer func() {
		if r := c.sw.Answer(ctx); r != nil {
			imageURL, err = "", r
		}
	}()
	noteSettledAnswer(c.noteAnswered, resp.StatusCode)
	// An error status's body is drained before the return, as
	// MusicBrainzClient.get's is: the deferred Close then returns the
	// connection to the idle pool, and the answer is whole by the time the
	// return asks the switches again.
	if resp.StatusCode == http.StatusNotFound {
		drainBody(resp.Body)
		return "", errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		drainBody(resp.Body)
		return "", carryTransientStatus(resp.StatusCode, fmt.Errorf("deezer: HTTP %d", resp.StatusCode))
	}

	// The answer is the body read whole within its cap, an object holding a
	// data array and no error envelope, which Deezer sends with a 200
	// (backlog B761): anything less is no answer, and no data in it is taken.
	// The read goes a byte past the cap and no further, so a body longer than
	// the cap is told from one that fills it, and refused before it is parsed.
	var body struct {
		Data  *[]DeezerArtist `json:"data"`
		Error any             `json:"error"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes+1))
	if err == nil && (len(raw) > maxJSONResponseBytes || json.Unmarshal(raw, &body) != nil || body.Data == nil || body.Error != nil) {
		err = errors.New("no search answer")
	}
	if err != nil {
		return "", fmt.Errorf("deezer: %w: %w", errDeezerIncomplete, err)
	}
	match := pickDeezerArtist(*body.Data, name)
	if match == nil {
		return "", nil
	}
	// Prefer picture_xl when present (1000×1000); fall back to big (500×500).
	if match.PictureXL != "" {
		return match.PictureXL, nil
	}
	return match.PictureBig, nil
}

// maxDeezerImageBytes caps image downloads so a compromised CDN can't
// exhaust memory. 20 MB comfortably holds a 1000x1000 JPEG.
const maxDeezerImageBytes = 20 * 1024 * 1024

// deezerAllowedHosts is the SSRF allowlist for FetchImage. The public
// search API returns picture URLs under these suffixes (verified against
// live /search/artist responses 2026-04); reject anything else to prevent
// a crafted response pointing at cloud-metadata (169.254.169.254) or RFC1918.
var deezerAllowedHosts = []string{".dzcdn.net", ".deezer.com"}

// errRefusedHost is a picture's host, or a redirect's, outside the
// allowlist, which no request reaches: wrapped through the client's
// url.Error, it is a failure no wait changes (backlog B761).
var errRefusedHost = errors.New("host outside the allowlist")

// errDeezerIncomplete is an answer this client could not take whole: a body
// cut short, or a search's that is no answer (no data array, an error
// envelope). A portrait lookup counts it as a failure a wait may change,
// never one that ends a name (backlog B761); IsTransient does not know it.
var errDeezerIncomplete = errors.New("incomplete answer")

// FetchImage downloads the JPEG at url (which must be a Deezer-hosted
// picture URL returned by SearchArtist). Cap at maxDeezerImageBytes.
func (c *DeezerClient) FetchImage(ctx context.Context, u string) (buf []byte, err error) {
	if u == "" {
		return nil, errors.New("deezer: empty image URL")
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return nil, fmt.Errorf("deezer: parse image URL: %w", err)
	}
	if !hostAllowed(parsed.Hostname(), c.allowedImageHosts) {
		return nil, fmt.Errorf("deezer: refusing non-Deezer image host %q: %w", parsed.Hostname(), errRefusedHost)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Every return from here asks the client's switches again, as
	// SearchArtist's do (backlog B617).
	defer func() {
		if r := c.sw.Answer(ctx); r != nil {
			buf, err = nil, r
		}
	}()
	noteSettledAnswer(c.noteAnswered, resp.StatusCode)
	// Drained before the return, as SearchArtist's are.
	if resp.StatusCode == http.StatusNotFound {
		drainBody(resp.Body)
		return nil, errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		drainBody(resp.Body)
		return nil, carryTransientStatus(resp.StatusCode, fmt.Errorf("deezer: image HTTP %d", resp.StatusCode))
	}
	// Read one byte past the cap so an over-sized body surfaces as an
	// explicit error rather than silently truncating mid-JPEG.
	buf, err = io.ReadAll(io.LimitReader(resp.Body, maxDeezerImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("deezer: %w: %w", errDeezerIncomplete, err)
	}
	if len(buf) > maxDeezerImageBytes {
		return nil, fmt.Errorf("deezer: image exceeds %d-byte limit", maxDeezerImageBytes)
	}
	// A 200 OK with an empty body must NOT be written to disk: existence
	// is checked via os.Stat (size-blind), so a 0-byte file becomes a
	// permanent broken cache hit that the enricher never retries. Treat
	// an empty body as "no image" — the same outcome as a 404 — so the
	// next enrich pass can try again. The CAA/iTunes streaming path has
	// the equivalent n==0 guard; this is the buffered path's version.
	if len(buf) == 0 {
		return nil, errNotFound
	}
	return buf, nil
}

func hostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(host)
	for _, suf := range allowed {
		suf = strings.ToLower(suf)
		// Exact-match path covers dot-less allowlist entries like
		// "127.0.0.1" or explicit apex domains.
		if host == suf {
			return true
		}
		// Leading-dot entries match the apex (".deezer.com" → "deezer.com")
		// and any proper subdomain (".deezer.com" → "cdn.deezer.com"). The
		// bare-HasSuffix path this replaces was SSRF-fragile: without the
		// leading-dot gate an allowlist entry like "deezer.com" would
		// have matched "attackerdeezer.com", and "127.0.0.1" would have
		// matched "evil.127.0.0.1" — both let a compromised/ misconfigured
		// allowlist exfiltrate through a look-alike hostname. Require the
		// suffix to start with "." so the match is anchored at a label
		// boundary.
		if strings.HasPrefix(suf, ".") {
			apex := strings.TrimPrefix(suf, ".")
			if host == apex || strings.HasSuffix(host, suf) {
				return true
			}
		}
	}
	return false
}

// pickDeezerArtist is the result that is query's artist by its name alone, or
// nil for none, by the passes that accept a MusicBrainz artist by name
// (indexOfArtist): an equal name, one equal once folded, one equal but for a
// leading article. A result is not taken for its place in the list, or for a
// name that holds the query's or is held by it: both stored another artist's
// photograph under this one's MBID (backlog B1930). Two artists whose names
// compare equal still pass for one another. Deezer's results carry no score, so
// pickBestArtist's A4 has no twin here.
//
// A blank query is nobody's name and takes nothing. With it refused, no query
// matches a result that has no name, or only blanks for one.
func pickDeezerArtist(list []DeezerArtist, query string) *DeezerArtist {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	names := make([]string, len(list))
	for i := range list {
		names[i] = list[i].Name
	}
	if i := indexOfArtist(names, query); i >= 0 {
		return &list[i]
	}
	return nil
}
