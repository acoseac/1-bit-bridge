package cloudcopy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// TestEveryRecordedAnswerIsRead: status and code alone, from the service's own
// bytes, and nothing of its text.
func TestEveryRecordedAnswerIsRead(t *testing.T) {
	want := map[string]answer{
		"ask":                              {status: 201},
		"redeem, nobody has decided":       {status: 202},
		"redeem, the library does not run": {status: 409, code: codeLibraryOff},
		"redeem, the library is busy":      {status: 503, code: codeBusy, retry: 5 * time.Second},
		"redeem, the host has failed":      {status: 500, code: codeProvisioning},
		"ack, no token yet":                {status: 409, code: codeNotReady},
		"redeem, approved":                 {status: 200},
		"ack, an older issue":              {status: 409, code: codeNewerIssue},
		"ack":                              {status: 204},
		"ack, again":                       {status: 204},
		"redeem, active":                   {status: 410, code: codeOver},
		"redeem, at once again":            {status: 429},
		"revoke":                           {status: 204},
		"revoke, again":                    {status: 204},
		"ack, over":                        {status: 410, code: codeOver},
		"a grant that nobody knows":        {status: 410, code: codeOver},
		"a body that is none":              {status: 400},
		"ask, too often":                   {status: 429},
		"ask, too many wait":               {status: 503, code: codeBusy, retry: time.Minute},
		"ask, the service has it off":      {status: 404},
	}
	s := NewScript(t)
	c := newClient(s.URL, s.Trusting())
	for name, a := range s.recorded {
		t.Run(name, func(t *testing.T) {
			s.Answer(name)
			var in, out map[string]any
			if err := json.Unmarshal([]byte(a.Request), &in); err != nil {
				t.Fatal(err)
			}
			if got := c.post(t.Context(), a.Path, in, &out); got != want[name] {
				t.Errorf("read as %+v, want %+v", got, want[name])
			}
			if (a.Status < 202) != (out != nil) {
				t.Errorf("the body was read into %v", out)
			}
		})
	}
	var g grantAnswer
	s.Answer("ask")
	c.post(t.Context(), PathAsk, map[string]string{"name": "x"}, &g)
	if !g.whole() || g.GrantID != RecordedGrant || g.UserCode != RecordedCode || g.DeviceSecret.Reveal() != RecordedSecret || bounded(g.PollSeconds) != 5*time.Second {
		t.Errorf("the grant is %+v", g)
	}
	var k tokenAnswer
	s.Answer("redeem, approved")
	c.post(t.Context(), PathRedeem, record{grantID: "g", secret: NewSecret("s")}.proof(), &k)
	if !k.whole() || k.LibraryURL != RecordedURL || k.LibraryName != RecordedLibrary || k.UploadToken.Reveal() != RecordedToken || *k.Issue != 4 {
		t.Errorf("the token is %+v", k)
	}
}

// TestNoRedirectIsFollowed: the next host would be sent the secret, which a
// 307 and a 308 carry along in the body.
func TestNoRedirectIsFollowed(t *testing.T) {
	var told atomic.Int32
	hostile := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		told.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hostile.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := NewRig(t)
			r.ToActive()
			// The rig's client trusts the hostile service, so nothing but this
			// package's own rule keeps the request from it.
			pool := r.Script.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			pool.AddCert(hostile.Certificate())
			r.Script.On(PathRevoke, Raw(status, map[string]string{"Location": hostile.URL + PathRevoke}, ""))
			if _, err := r.Job.SignOut(t.Context(), Console(), false); err != nil {
				t.Fatal(err)
			}
			r.Waits(minWait)
			r.Is(StateEnding, reasonFailing)
			if n := told.Load(); n != 0 {
				t.Errorf("the redirect was followed: another host has the secret")
			}
			r.Asks("revoke")
		})
	}
}

// TestAServiceWithAnotherCertificateIsToldNothing: the ordinary checks stand,
// and the owner reads what is wrong.
func TestAServiceWithAnotherCertificateIsToldNothing(t *testing.T) {
	r := NewRig(t)
	r.Start()
	r.Rests()
	r.Job.client.http.Transport = &http.Transport{}
	r.SignIn()
	r.Waits(minWait)
	r.Is(StateAsking, reasonCertificate)
	r.Asks()
}

// TestTheServiceIsOneConstant: https, and what production asks.
func TestTheServiceIsOneConstant(t *testing.T) {
	if service != "https://cloud.1-bit.app" {
		t.Errorf("the account service is %q", service)
	}
	ctx, cancel := context.WithCancel(t.Context())
	j := Start(ctx, t.TempDir(), NewRig(t).Phones, func() {}) // asks nothing: nobody has pressed
	if j.client.base != service {
		t.Errorf("a bridge asks %q", j.client.base)
	}
	if tr, ok := j.client.http.Transport.(*http.Transport); !ok || tr.TLSClientConfig != nil {
		t.Errorf("its certificate checks are not the ordinary ones: %+v", j.client.http.Transport)
	}
	cancel()
	Within(t, j.Done(), "the job's end")
}

// failing is a transport that answers with an error.
type failing struct{ err error }

func (f failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// broken is a body that breaks off.
type broken struct{ err error }

func (b broken) Read([]byte) (int, error) { return 0, b.err }
func (broken) Close() error               { return nil }

// TestAFailureIsOneWordForTheLog: what a request's failure is kept as names its
// kind and quotes nothing, since an error may name a host, or hold a body.
func TestAFailureIsOneWordForTheLog(t *testing.T) {
	const told = "what the error says"
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"no name":            {&net.OpError{Op: "dial", Err: &net.DNSError{Err: told, Name: told}}, "name lookup"},
		"a refusal":          {&net.OpError{Op: "dial", Err: errors.New(told)}, "connection"},
		"a time limit":       {fmt.Errorf("%s: %w", told, context.DeadlineExceeded), "timeout"},
		"a name's own limit": {&net.DNSError{Err: told, IsTimeout: true}, "name lookup"},
		"a certificate":      {&tls.CertificateVerificationError{Err: errors.New(told)}, causeCertificate},
		"anything else":      {errors.New(told), "connection"},
	} {
		t.Run(name, func(t *testing.T) {
			got := newClient("https://service.example", failing{c.err}).post(t.Context(), PathAsk, "x", nil)
			if got != (answer{cause: c.want}) {
				t.Errorf("no answer: %+v, want the cause %q", got, c.want)
			}
			cut := roundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNoContent, Body: broken{c.err}}, nil
			})
			got = newClient("https://service.example", cut).post(t.Context(), PathAck, "x", nil)
			if got != (answer{cause: c.want}) {
				t.Errorf("an answer that breaks off: %+v, want the cause %q", got, c.want)
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestADeadConnectionIsNotUsedAgain: every request opens its own, so one that
// died while the network changed costs nothing.
func TestADeadConnectionIsNotUsedAgain(t *testing.T) {
	s := NewScript(t)
	var opened atomic.Int32
	by := s.Trusting()
	by.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		opened.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c := newClient(s.URL, by)
	s.Answer("revoke")
	for want := int32(1); want <= 3; want++ {
		if got := c.post(t.Context(), PathRevoke, record{grantID: "g", secret: NewSecret("s")}.proof(), nil); got.status != http.StatusNoContent {
			t.Fatalf("request %d: %+v", want, got)
		}
		if n := opened.Load(); n != want {
			t.Fatalf("%d connections for %d requests", n, want)
		}
	}
}

// TestARequestHasALimit in time, its answer's body included, and in length.
func TestARequestHasALimit(t *testing.T) {
	s := NewScript(t)
	c := newClient(s.URL, s.Trusting())
	if c.limit != callLimit {
		t.Errorf("a request's limit is %v", c.limit)
	}
	c.limit = 50 * time.Millisecond
	s.Hold(PathRedeem, Lost)
	if got := c.post(t.Context(), PathRedeem, map[string]any{}, nil); got != (answer{cause: "timeout"}) {
		t.Errorf("an answer that does not come: %+v", got)
	}
	s.On(PathRedeem, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		panic(http.ErrAbortHandler)
	})
	if got := c.post(t.Context(), PathRedeem, map[string]any{}, nil); got != (answer{cause: "timeout"}) {
		t.Errorf("a body that does not end: %+v", got)
	}
	c.limit = callLimit
	var out map[string]any
	pad := func(n int) string { return `{"a":"` + strings.Repeat("a", n-8) + `"}` }
	s.On(PathRedeem, Raw(http.StatusOK, nil, pad(bodyLimit)))
	if got := c.post(t.Context(), PathRedeem, map[string]any{}, &out); got.status != http.StatusOK || len(out) != 1 {
		t.Errorf("a body of the limit's length: %+v", got)
	}
	s.On(PathRedeem, Raw(http.StatusOK, nil, pad(bodyLimit+1)))
	if got := c.post(t.Context(), PathRedeem, map[string]any{}, &out); got != (answer{cause: "too long an answer"}) {
		t.Errorf("a longer body: %+v", got)
	}
}

// TestEveryWaitIsBounded: a number from outside makes the bridge neither ask
// without a pause nor wait for ever.
func TestEveryWaitIsBounded(t *testing.T) {
	for seconds, want := range map[float64]time.Duration{
		-1e300: minWait, -1: minWait, 0: minWait, 4.9: minWait, 5: minWait, 5.1: 6 * time.Second, 60: time.Minute,
		299.5: maxWait, 300: maxWait, 301: maxWait, 1e300: maxWait,
	} {
		if got := bounded(seconds); got != want {
			t.Errorf("%v seconds are %v, want %v", seconds, got, want)
		}
	}
	for v, want := range map[string]time.Duration{
		"0": minWait, "1": minWait, "7": 7 * time.Second, " 60 ": time.Minute, "300": maxWait, "86400": maxWait,
		"18446744073709551615": maxWait,
		"":                     0, "-5": 0, "5.5": 0, "soon": 0, "Sat, 01 Jan 2000 00:10:00 GMT": 0, "99999999999999999999999": 0,
	} {
		if got := retryAfter(v); got != want {
			t.Errorf("Retry-After: %q is %v, want %v", v, got, want)
		}
	}
	r := NewRig(t)
	r.Start()
	r.Rests()
	r.Script.On(PathAsk, Raw(http.StatusCreated, nil, strings.Replace(r.Script.need("ask").Response, `"pollSeconds":5`, `"pollSeconds":0.001`, 1)))
	r.SignIn()
	r.Waits(minWait)
	r.Script.On(PathRedeem, Raw(http.StatusServiceUnavailable, map[string]string{"Retry-After": "0"}, ""),
		Raw(http.StatusServiceUnavailable, map[string]string{"Retry-After": "31536000"}, ""),
		Raw(http.StatusTooManyRequests, map[string]string{"Retry-After": "90"}, ""))
	for _, want := range []time.Duration{minWait, maxWait, 90 * time.Second} {
		r.Pass(minWait)
		r.Waits(want)
		r.Is(StateWaiting, reasonBusy)
	}
}

// TestTheRedeemKeepsToPollSeconds: no answer has it asked sooner than the
// service's own pace.
func TestTheRedeemKeepsToPollSeconds(t *testing.T) {
	r := NewRig(t)
	r.Start()
	r.Rests()
	r.Script.On(PathAsk, Raw(http.StatusCreated, nil, strings.Replace(r.Script.need("ask").Response, `"pollSeconds":5`, `"pollSeconds":45`, 1)))
	r.SignIn()
	pace := 45 * time.Second
	r.Waits(pace)
	r.Script.Answer("redeem, nobody has decided", "redeem, the library does not run", "redeem, the library is busy", "redeem, the host has failed")
	for range 4 {
		r.Pass(pace)
		r.Waits(pace)
	}
	r.Start() // nor is a restart a way to ask sooner
	r.Waits(pace)
	r.Script.Answer("redeem, approved", "ack, an older issue")
	r.Pass(pace)
	r.Waits(pace)
}

// TestTheAddressOfALibrary: https with a host's name, and nothing in it that
// could send the token elsewhere, to this bridge's own network included, or
// carry something along.
func TestTheAddressOfALibrary(t *testing.T) {
	for raw, want := range map[string]bool{
		RecordedURL:                        true,
		RecordedURL + "/":                  true,
		"HTTPS://l.example":                true,
		"https://L.Example":                true,
		"https://l.example:8443/music":     true,
		"https://xn--bcher-kva.example":    true,
		"https://1.example":                true,
		"https://local.example":            true,
		"https://[2001:db8::1]":            false,
		"https://[::ffff:127.0.0.1]:443":   false,
		"https://[fe80::1%25eth0]":         false,
		"https://127.0.0.1":                false,
		"https://127.0.0.1:8443":           false,
		"https://127.1":                    false,
		"https://2130706433":               false,
		"https://0x7f000001":               false,
		"https://0x7f.1":                   false,
		"https://127.0.0.0x1":              false,
		"https://0177.0.0.01":              false,
		"https://１２７.１":                    false,
		"https://bücher.example":           false,
		"https://l":                        false,
		"https://localhost":                false,
		"https://LOCALHOST":                false,
		"https://l.localhost":              false,
		"https://l.Localhost":              false,
		"https://music.local":              false,
		"https://music.LOCAL:7788":         false,
		"https://metadata.google.internal": false,
		"https://l.example.":               false,
		"https://l..example":               false,
		"https://.example":                 false,
		"https://-l.example":               false,
		"https://l-.example":               false,
		"https://l_1.example":              false,
		"https://l.ex ample":               false,
		"http://l.example":                 false,
		"l.example":                        false,
		"//l.example":                      false,
		"https:l.example":                  false,
		"https://":                         false,
		"https://:443":                     false,
		"https://ada@l.example":            false,
		"https://ada:secret@l.example":     false,
		"https://l.example@other.example":  false,
		"https://l.example?":               false,
		"https://l.example?a=b":            false,
		"https://l.example#":               false,
		"https://l.example#a":              false,
		"https://l.example\\other.example": false,
		"https://l.example\n":              false,
		" https://l.example":               false,
		"ftp://l.example":                  false,
		"":                                 false,

		"https://" + strings.Repeat("l", 600) + ".x": false,
	} {
		if got := libraryAddress(raw); got != want {
			t.Errorf("%q is an address for the token: %v, want %v", raw, got, want)
		}
	}
}

// holder keeps a secret where fmt cannot call its methods.
type holder struct {
	Open   Secret
	hidden Secret
}

// TestASecretPrintsAsARedaction, in every way Go prints or encodes a value; the
// control is Reveal, which gives it out.
func TestASecretPrintsAsARedaction(t *testing.T) {
	s := NewSecret(RecordedSecret)
	h := holder{Open: s, hidden: s}
	var said []string
	for _, v := range []any{s, &s, h, &h, []Secret{s}, map[string]Secret{"a": s}, map[Secret]int{s: 1}, Library{Token: s}, record{secret: s}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t"} {
			said = append(said, fmt.Sprintf(verb, v))
		}
		said = append(said, fmt.Sprint(v), fmt.Errorf("no: %v", v).Error())
		var text, js strings.Builder
		slog.New(slog.NewTextHandler(&text, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "v", v)
		said = append(said, text.String(), js.String())
	}
	for _, v := range []any{s, h, Library{Token: s}} {
		js, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		y, err := yaml.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(js), "[redacted]") || !strings.Contains(string(y), "[redacted]") {
			t.Errorf("encoded as %s and %s, want a redaction", js, y)
		}
		said = append(said, string(js), string(y))
	}
	hex := fmt.Sprintf("%x", RecordedSecret)
	for _, text := range said {
		if strings.Contains(text, RecordedSecret) || strings.Contains(strings.ToLower(text), hex) {
			t.Errorf("a secret prints as itself: %s", text)
		}
	}
	if s.Reveal() != RecordedSecret || s.String() != "[redacted]" || (Secret{}).String() != "[none]" || (Secret{}).Reveal() != "" {
		t.Errorf("Reveal gives %q, String %q", s.Reveal(), s)
	}
}
