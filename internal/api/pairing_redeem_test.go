package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
	"github.com/acoseac/1-bit-bridge/internal/pairingcode"
)

// redeemFixture is a bridge with one paired device (its token minted as the
// console mints one for a pairing link) and the code the link carries.
type redeemFixture struct {
	srv      *Server
	store    *auth.Store
	path     string // the store's tokens.json, for a second process's store
	codes    *pairingcode.Store
	linkRaw  string // the token the link carries
	linkHash string // that token's hash, which the code is bound to
	tokenID  string
	linkCode string // the code the link carries
}

func newRedeemFixture(t *testing.T, wire bool) redeemFixture {
	t.Helper()
	cfg := &config.Config{LibraryRoots: []string{t.TempDir()}, ListenAddress: ":7788", LibraryName: "T"}
	path := filepath.Join(t.TempDir(), "tokens.json")
	store, err := auth.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, tok, err := store.Mint("Phone")
	if err != nil {
		t.Fatal(err)
	}
	codes := pairingcode.New()
	code, err := codes.Issue(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, store, nil, "fp")
	if wire {
		srv.WithPairingCodes(codes)
	}
	return redeemFixture{srv: srv, store: store, path: path, codes: codes, linkRaw: raw, linkHash: tok.Hash, tokenID: tok.ID, linkCode: code}
}

// redeem posts body to the redeem route with no bearer, as the app does,
// and returns the response with its body read and closed.
func redeem(t *testing.T, srv *Server, body string) (*http.Response, string) {
	t.Helper()
	resp := doReq(t, srv, http.MethodPost, "/v1/pairing/redeem", "", "", body)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

func codeBody(code string) string { return `{"code":"` + code + `"}` }

// TestPairingRedeemSwapsTheLinkTokenForAFreshOne pins the exchange the
// pairing link's code exists for: no bearer is needed, the answer is a token
// for the same device record, and the token the link carried stops working
// in the same step while the new one works.
func TestPairingRedeemSwapsTheLinkTokenForAFreshOne(t *testing.T) {
	f := newRedeemFixture(t, true)
	resp, body := redeem(t, f.srv, codeBody(f.linkCode))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem = %d %s, want 200", resp.StatusCode, body)
	}
	var got pairingRedeemResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if got.TokenID != f.tokenID {
		t.Fatalf("tokenId = %q, want the link token's record %q", got.TokenID, f.tokenID)
	}
	if got.Token == "" || got.Token == f.linkRaw {
		t.Fatalf("token = %q: want a fresh token, not the one the link carried", got.Token)
	}
	if tok, ok := f.store.Validate(got.Token); !ok || tok.ID != f.tokenID || tok.Name != "Phone" {
		t.Fatalf("the redeemed token does not validate as the device's record (ok=%v tok=%+v)", ok, tok)
	}
	if _, ok := f.store.Validate(f.linkRaw); ok {
		t.Fatal("the token the link carried still validates after the code was redeemed")
	}
}

// TestPairingRedeemIsSingleUse pins that a code is redeemed once: a second
// presentation (a copy of the link used after the device) is refused, and
// the device's token from the first redemption keeps working.
func TestPairingRedeemIsSingleUse(t *testing.T) {
	f := newRedeemFixture(t, true)
	first, body := redeem(t, f.srv, codeBody(f.linkCode))
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first redeem = %d %s", first.StatusCode, body)
	}
	var got pairingRedeemResponse
	_ = json.Unmarshal([]byte(body), &got)

	second, body2 := redeem(t, f.srv, codeBody(f.linkCode))
	if second.StatusCode != http.StatusGone || !strings.Contains(body2, "pairing_code_invalid") {
		t.Fatalf("second redeem = %d %s, want 410 pairing_code_invalid", second.StatusCode, body2)
	}
	if _, ok := f.store.Validate(got.Token); !ok {
		t.Fatal("a refused second redemption invalidated the device's token")
	}
}

// TestPairingRedeemRefusals pins every refusal and that none of them rotates
// anything: a bridge without codes (404), a body that is not JSON or a code
// of the wrong shape (400), a code nobody issued, and a code whose token the
// operator revoked, or that has expired, since (all 410, the same answer,
// and the revoked case consumes the code).
func TestPairingRedeemRefusals(t *testing.T) {
	t.Run("not wired", func(t *testing.T) {
		f := newRedeemFixture(t, false)
		resp, body := redeem(t, f.srv, codeBody(f.linkCode))
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "pairing_code_not_supported") {
			t.Fatalf("= %d %s, want 404 pairing_code_not_supported", resp.StatusCode, body)
		}
	})
	for _, tc := range []struct{ name, body string }{
		{"not JSON", "code=abc"},
		{"no code", `{}`},
		{"short code", codeBody("abc")},
		{"not base64url", codeBody(strings.Repeat("+", 43))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRedeemFixture(t, true)
			resp, body := redeem(t, f.srv, tc.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("= %d %s, want 400", resp.StatusCode, body)
			}
			if _, ok := f.store.Validate(f.linkRaw); !ok {
				t.Fatal("a refused redeem rotated the link token")
			}
		})
	}
	t.Run("never issued", func(t *testing.T) {
		f := newRedeemFixture(t, true)
		resp, body := redeem(t, f.srv, codeBody(strings.Repeat("A", 43)))
		if resp.StatusCode != http.StatusGone || !strings.Contains(body, "pairing_code_invalid") {
			t.Fatalf("= %d %s, want 410 pairing_code_invalid", resp.StatusCode, body)
		}
		if _, ok := f.store.Validate(f.linkRaw); !ok {
			t.Fatal("an unknown code rotated the link token")
		}
	})
	t.Run("token expired since", func(t *testing.T) {
		f := newRedeemFixture(t, true)
		past := time.Now().Add(-time.Minute)
		if _, err := f.store.SetExpiry(f.tokenID, &past); err != nil {
			t.Fatal(err)
		}
		resp, body := redeem(t, f.srv, codeBody(f.linkCode))
		if resp.StatusCode != http.StatusGone || !strings.Contains(body, "pairing_code_invalid") {
			t.Fatalf("= %d %s, want 410 pairing_code_invalid", resp.StatusCode, body)
		}
		if strings.Contains(body, `"token"`) {
			t.Fatalf("a refused redemption handed over a token: %s", body)
		}
	})
	// Backlog B160: `bridge token rotate` runs in another process, with its
	// own store on the same tokens.json, so it cannot drop the code the way
	// a console rotation does (Issue). Redeeming the code would rotate the
	// token again and hand the old QR's holder a working secret, while the
	// secret the CLI printed stopped validating.
	t.Run("token rotated since by another process", func(t *testing.T) {
		f := newRedeemFixture(t, true)
		cli, err := auth.OpenStore(f.path)
		if err != nil {
			t.Fatal(err)
		}
		cliRaw, _, err := cli.Rotate(f.tokenID)
		if err != nil {
			t.Fatal(err)
		}
		resp, body := redeem(t, f.srv, codeBody(f.linkCode))
		if resp.StatusCode != http.StatusGone || !strings.Contains(body, "pairing_code_invalid") {
			t.Errorf("= %d %s, want 410 pairing_code_invalid", resp.StatusCode, body)
		}
		if strings.Contains(body, `"token"`) {
			t.Errorf("a refused redemption handed over a token: %s", body)
		}
		if _, ok := f.store.Validate(cliRaw); !ok {
			t.Error("the secret the other process's rotation made no longer validates: the redemption rotated the token again")
		}
		if _, _, ok := f.codes.Take(f.linkCode); ok {
			t.Error("the refused redemption left the code redeemable")
		}
	})
	t.Run("token revoked since", func(t *testing.T) {
		f := newRedeemFixture(t, true)
		if err := f.store.Revoke(f.tokenID); err != nil {
			t.Fatal(err)
		}
		resp, body := redeem(t, f.srv, codeBody(f.linkCode))
		if resp.StatusCode != http.StatusGone || !strings.Contains(body, "pairing_code_invalid") {
			t.Fatalf("= %d %s, want 410 pairing_code_invalid", resp.StatusCode, body)
		}
		if _, _, ok := f.codes.Take(f.linkCode); ok {
			t.Fatal("the refused redemption left the code redeemable")
		}
	})
}

// TestPairingRedeemSurvivesChangesThatKeepTheSecret pins the other side of
// B160's refusal: what another process writes WITHOUT replacing the token's
// secret (an expiry set ahead, a debounced last-used flush) leaves the code
// redeemable. Only a rotation, which replaces the secret the link carried,
// ends it.
func TestPairingRedeemSurvivesChangesThatKeepTheSecret(t *testing.T) {
	f := newRedeemFixture(t, true)
	other, err := auth.OpenStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	ahead := time.Now().Add(time.Hour)
	if _, err := other.SetExpiry(f.tokenID, &ahead); err != nil {
		t.Fatal(err)
	}
	if _, ok := other.Validate(f.linkRaw); !ok {
		t.Fatal("fixture broken: the link's token does not validate")
	}
	if err := other.FlushLastUsed(); err != nil {
		t.Fatal(err)
	}
	resp, body := redeem(t, f.srv, codeBody(f.linkCode))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem after an expiry change and a last-used flush = %d %s, want 200", resp.StatusCode, body)
	}
}

// The messages of the redeem route's refusals, as a client has always had
// them.
const (
	redeemSaysNoBody  = `body must be {"code": "..."}`
	redeemSaysNoShape = "code must be the 43-character pairing code"
	redeemSaysGone    = "this pairing code has expired or was already used; make a new pairing QR in the bridge console"
	redeemSaysWait    = "too many pairing requests; try again in a few seconds"
)

// pairingClock is a clock that stands still until a case moves it: the
// pairing store's, for a case that reads the seconds left, or the limiters'
// (holdPairingClock).
type pairingClock struct{ moved atomic.Int64 }

func (c *pairingClock) now() time.Time {
	return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(c.moved.Load()))
}

func (c *pairingClock) move(by time.Duration) { c.moved.Add(int64(by)) }

// holdPairingClock gives both pairing limiters one such clock, for a case
// that counts answers: nothing comes back to an address between two requests.
func holdPairingClock(srv *Server) *pairingClock {
	c := &pairingClock{}
	srv.pairingRateLimiter.now = c.now
	srv.redeemRateLimiter.now = c.now
	return c
}

// unknownCode is the nth of the codes that have the right shape and that no
// bridge has issued.
func unknownCode(n int) string {
	sum := sha256.Sum256([]byte(fmt.Sprint("never issued ", n)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// pairingAnswer is one answer of a pairing route, whole but for what names the
// request or the server of it and not the answer: its date, its id, and the
// port that Alt-Svc offers, which is a new one with every server doReq starts.
type pairingAnswer struct {
	Status int
	Header http.Header
	Body   string
}

func wholePairingAnswer(resp *http.Response, body string) pairingAnswer {
	header := resp.Header.Clone()
	for _, name := range []string{"Date", "X-Request-Id", "Alt-Svc"} {
		header.Del(name)
	}
	return pairingAnswer{Status: resp.StatusCode, Header: header, Body: body}
}

func redeemWhole(t *testing.T, srv *Server, body string) pairingAnswer {
	t.Helper()
	resp, text := redeem(t, srv, body)
	return wholePairingAnswer(resp, text)
}

// requireSays fails the case unless the answer is this status with this
// error envelope, and has a Retry-After of five seconds exactly when it is
// the 429.
func (a pairingAnswer) requireSays(t *testing.T, status int, code, message string) {
	t.Helper()
	wait := ""
	if status == http.StatusTooManyRequests {
		wait = "5"
	}
	want, err := json.Marshal(ErrorResponse{Error: code, Message: message})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != status || strings.TrimSpace(a.Body) != string(want) || a.Header.Get("Retry-After") != wait {
		t.Fatalf("= %d, Retry-After %q, %s, want %d, Retry-After %q, %s",
			a.Status, a.Header.Get("Retry-After"), a.Body, status, wait, want)
	}
}

// useUpRedeem has one address refused until its allowance is gone, and
// requires every answer on the way: the 410 while there is room, then the
// 429.
func useUpRedeem(t *testing.T, srv *Server) {
	t.Helper()
	for i := range pairingRateBurst {
		redeemWhole(t, srv, codeBody(unknownCode(i))).requireSays(t, http.StatusGone, "pairing_code_invalid", redeemSaysGone)
	}
	redeemWhole(t, srv, codeBody(unknownCode(pairingRateBurst))).requireSays(t, http.StatusTooManyRequests, "rate_limited", redeemSaysWait)
}

// requirePairs redeems the link's code and requires a token that validates
// as the device's own record.
func (f redeemFixture) requirePairs(t *testing.T) {
	t.Helper()
	resp, body := redeem(t, f.srv, codeBody(f.linkCode))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the good code = %d %s, want 200", resp.StatusCode, body)
	}
	f.requireDevice(t, body)
}

// requireDevice fails the case unless body is the redeem route's 200 with a
// token that validates as the device's own record.
func (f redeemFixture) requireDevice(t *testing.T, body string) {
	t.Helper()
	var got pairingRedeemResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if tok, ok := f.store.Validate(got.Token); !ok || tok.ID != f.tokenID || got.TokenID != f.tokenID {
		t.Fatalf("the redeemed token does not validate as the device's record (ok=%v)", ok)
	}
}

// TestAGoodPairingCodePairsHoweverManyWereRefused pins what the route's
// allowance is spent on: an address's refusals and nothing else. It gets its
// first refusals as they are, then the 429 with its Retry-After, which is
// true: one refusal comes back with every interval. A good code pairs from
// that same address whatever is left.
func TestAGoodPairingCodePairsHoweverManyWereRefused(t *testing.T) {
	f := newRedeemFixture(t, true)
	clock := holdPairingClock(f.srv)
	useUpRedeem(t, f.srv)

	clock.move(pairingRateRefillInterval)
	redeemWhole(t, f.srv, codeBody(unknownCode(10))).requireSays(t, http.StatusGone, "pairing_code_invalid", redeemSaysGone)
	redeemWhole(t, f.srv, codeBody(unknownCode(11))).requireSays(t, http.StatusTooManyRequests, "rate_limited", redeemSaysWait)

	f.requirePairs(t)
}

// TestEachRefusedRedemptionTakesOne pins what a refusal costs and how it is
// answered, for every kind there is. Each is answered as its kind exactly as
// often as the allowance has room, so it takes one and no more; from then on
// it is the 429. A code whose token was revoked, rotated by another process
// or has expired is refused only once it was taken, and its answers are an
// unknown code's, headers and all, with room and with none left.
func TestEachRefusedRedemptionTakesOne(t *testing.T) {
	always := func(body string) func(*testing.T, redeemFixture) func() string {
		return func(*testing.T, redeemFixture) func() string { return func() string { return body } }
	}
	// freshly answers a new code for the device's token at every call, since
	// each one is taken: bound to the hash that hash gives.
	freshly := func(t *testing.T, f redeemFixture, hash func() string) func() string {
		return func() string {
			code, err := f.codes.Issue(f.tokenID, hash())
			if err != nil {
				t.Fatal(err)
			}
			return codeBody(code)
		}
	}
	atIssue := func(f redeemFixture) func() string { return func() string { return f.linkHash } }

	gone := func(t *testing.T) (whileRoom, after pairingAnswer) {
		f := newRedeemFixture(t, true)
		holdPairingClock(f.srv)
		whileRoom = redeemWhole(t, f.srv, codeBody(unknownCode(0)))
		for i := 1; i < pairingRateBurst; i++ {
			redeemWhole(t, f.srv, codeBody(unknownCode(i)))
		}
		return whileRoom, redeemWhole(t, f.srv, codeBody(unknownCode(pairingRateBurst)))
	}
	unknown, limited := gone(t)
	unknown.requireSays(t, http.StatusGone, "pairing_code_invalid", redeemSaysGone)
	limited.requireSays(t, http.StatusTooManyRequests, "rate_limited", redeemSaysWait)

	for _, tc := range []struct {
		name    string
		status  int
		code    string
		message string
		// ready puts the bridge into the state the case is about, and what it
		// returns gives the body of each presentation.
		ready func(t *testing.T, f redeemFixture) func() string
	}{
		{"a body past its limit", http.StatusBadRequest, "bad_request", redeemSaysNoBody,
			always(codeBody(strings.Repeat("A", pairingRedeemMaxBodyBytes)))},
		{"no JSON", http.StatusBadRequest, "bad_request", redeemSaysNoBody, always("code=abc")},
		{"no body", http.StatusBadRequest, "bad_request", redeemSaysNoBody, always("")},
		{"a code of another shape", http.StatusBadRequest, "bad_request", redeemSaysNoShape, always(codeBody("abc"))},
		{"an unknown code", http.StatusGone, "pairing_code_invalid", redeemSaysGone, always(codeBody(unknownCode(0)))},
		{"a code used before", http.StatusGone, "pairing_code_invalid", redeemSaysGone,
			func(t *testing.T, f redeemFixture) func() string {
				f.requirePairs(t)
				return func() string { return codeBody(f.linkCode) }
			}},
		{"a code whose token was revoked", http.StatusGone, "pairing_code_invalid", redeemSaysGone,
			func(t *testing.T, f redeemFixture) func() string {
				if err := f.store.Revoke(f.tokenID); err != nil {
					t.Fatal(err)
				}
				return freshly(t, f, atIssue(f))
			}},
		{"a code whose token was rotated by another process", http.StatusGone, "pairing_code_invalid", redeemSaysGone,
			func(t *testing.T, f redeemFixture) func() string {
				other, err := auth.OpenStore(f.path)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := other.Rotate(f.tokenID); err != nil {
					t.Fatal(err)
				}
				return freshly(t, f, atIssue(f))
			}},
		{"a code whose token has expired", http.StatusGone, "pairing_code_invalid", redeemSaysGone,
			func(t *testing.T, f redeemFixture) func() string {
				past := time.Now().Add(-time.Minute)
				if _, err := f.store.SetExpiry(f.tokenID, &past); err != nil {
					t.Fatal(err)
				}
				return freshly(t, f, func() string {
					tok, err := f.store.Get(f.tokenID)
					if err != nil {
						t.Fatal(err)
					}
					return tok.Hash
				})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRedeemFixture(t, true)
			holdPairingClock(f.srv)
			next := tc.ready(t, f)
			for range pairingRateBurst {
				got := redeemWhole(t, f.srv, next())
				got.requireSays(t, tc.status, tc.code, tc.message)
				if tc.status == http.StatusGone && !reflect.DeepEqual(got, unknown) {
					t.Fatalf("= %+v, want an unknown code's answer, %+v", got, unknown)
				}
			}
			if got := redeemWhole(t, f.srv, next()); !reflect.DeepEqual(got, limited) {
				t.Fatalf("with none left = %+v, want an unknown code's answer, %+v", got, limited)
			}
		})
	}
}

// TestTheTwoPairingAllowancesAreApart uses up one pairing route's allowance
// and asks the other route, from the same address and of a bridge that has
// both. Requests refused leave a good code good, and redemptions refused
// leave a request its place. The request route still asks its limiter before
// it reads a body.
func TestTheTwoPairingAllowancesAreApart(t *testing.T) {
	setup := func(t *testing.T) redeemFixture {
		t.Helper()
		f := newRedeemFixture(t, true)
		requests := pairing.NewStore(pairing.Options{
			TTL:         pairingTestTTL,
			Grace:       3 * pairingTestTTL,
			RevokeToken: f.store.Revoke,
		})
		t.Cleanup(requests.Close)
		f.srv.WithPairing(requests)
		holdPairingClock(f.srv)
		return f
	}
	ask := func(t *testing.T, srv *Server, body string) (int, string) {
		t.Helper()
		resp := doReq(t, srv, http.MethodPost, "/v1/pairing/requests", "", "", body)
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(got)
	}
	_, hash := makePollSecret(t, "apart")
	device := `{"deviceName":"iPhone","pollSecretHash":"` + hash + `"}`

	t.Run("requests used up", func(t *testing.T) {
		f := setup(t)
		for range pairingRateBurst {
			if status, body := ask(t, f.srv, device); status != http.StatusCreated {
				t.Fatalf("a request with room = %d %s, want 201", status, body)
			}
		}
		if status, body := ask(t, f.srv, "no JSON"); status != http.StatusTooManyRequests {
			t.Fatalf("a request with none left = %d %s, want 429 before its body is read", status, body)
		}
		f.requirePairs(t)
	})
	t.Run("redemptions used up", func(t *testing.T) {
		f := setup(t)
		useUpRedeem(t, f.srv)
		if status, body := ask(t, f.srv, device); status != http.StatusCreated {
			t.Fatalf("a request = %d %s, want 201", status, body)
		}
	})
}

// meetAtTake lets the presentations of a code into the store together: each
// Take says that it has come, and waits until the case opens the way.
type meetAtTake struct {
	PairingCodeTaker
	came chan struct{}
	open chan struct{}
}

func (m meetAtTake) Take(code string) (tokenID, tokenHash string, ok bool) {
	m.came <- struct{}{}
	<-m.open
	return m.PairingCodeTaker.Take(code)
}

// TestOnePairingCodePresentedTwiceAtOncePairsOnce holds two presentations of
// one good code at the store's door and lets them in together: one gets the
// device's token, the other is refused, and the token stays good.
func TestOnePairingCodePresentedTwiceAtOncePairsOnce(t *testing.T) {
	const both = 2
	f := newRedeemFixture(t, true)
	meet := meetAtTake{PairingCodeTaker: f.codes, came: make(chan struct{}, both), open: make(chan struct{})}
	f.srv.WithPairingCodes(meet)
	hs := httptest.NewServer(f.srv.Handler())
	t.Cleanup(hs.Close)
	letIn := sync.OnceFunc(func() { close(meet.open) })
	t.Cleanup(letIn) // before the server's Close, which waits for its requests

	type answer struct {
		status int
		body   string
		err    error
	}
	answers := make(chan answer, both)
	for range both {
		go func() {
			resp, err := hs.Client().Post(hs.URL+"/v1/pairing/redeem", "application/json", strings.NewReader(codeBody(f.linkCode)))
			if err != nil {
				answers <- answer{err: err}
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			answers <- answer{status: resp.StatusCode, body: string(body), err: err}
		}()
	}
	late := time.After(30 * time.Second)
	for n := range both {
		select {
		case <-meet.came:
		case a := <-answers:
			t.Fatalf("a presentation was answered before both had come: %+v", a)
		case <-late:
			t.Fatalf("%d of %d presentations came to the store", n, both)
		}
	}
	letIn()

	paired, refused := 0, 0
	for range both {
		select {
		case a := <-answers:
			switch {
			case a.err != nil:
				t.Fatal(a.err)
			case a.status == http.StatusOK:
				paired++
				f.requireDevice(t, a.body)
			case a.status == http.StatusGone:
				refused++
			default:
				t.Fatalf("a presentation = %d %s, want 200 or 410", a.status, a.body)
			}
		case <-late:
			t.Fatalf("no answer; %d paired and %d refused so far", paired, refused)
		}
	}
	if paired != 1 || refused != 1 {
		t.Fatalf("%d paired and %d refused, want one of each", paired, refused)
	}
}

// TestARedemptionTheBridgeCannotFinishIsNoRefusal pins the 500 of a token
// that could not be changed: it is the bridge's failure and not the
// caller's, so it takes nothing from the allowance, and it stays a 500 once
// the allowance is used up.
func TestARedemptionTheBridgeCannotFinishIsNoRefusal(t *testing.T) {
	setup := func(t *testing.T) redeemFixture {
		t.Helper()
		f := newRedeemFixture(t, true)
		holdPairingClock(f.srv)
		return f
	}
	fails := func(t *testing.T, f redeemFixture) {
		t.Helper()
		// A folder in the file's place fails its read on every platform.
		if err := os.Remove(f.path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.path, 0o700); err != nil {
			t.Fatal(err)
		}
		redeemWhole(t, f.srv, codeBody(f.linkCode)).requireSays(t, http.StatusInternalServerError,
			"persist_failed", "failed to issue the device's token")
	}
	t.Run("with room", func(t *testing.T) {
		f := setup(t)
		fails(t, f)
		useUpRedeem(t, f.srv) // every refusal is still there
	})
	t.Run("with none left", func(t *testing.T) {
		f := setup(t)
		useUpRedeem(t, f.srv)
		fails(t, f)
	})
}
