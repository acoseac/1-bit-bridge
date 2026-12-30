//go:build linux

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/fsutil/fsutiltest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// POST /v1/media-url while the media signer gives no answer (backlog B2020),
// through both routes of Server.Handler(): bridge signer_unavailable exactly
// where /v1/read serves the same app at that moment, and everywhere else the
// answer the route gave before.

// linked is a link to the socket at path that stays inside sun_path, dialled
// from any working directory.
func linked(t *testing.T, path string) string {
	t.Helper()
	link := filepath.Join(shortLinkDir(t), "s.sock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// signerAt gives the route a resolver of its own, which remembers nothing of
// the signer, over the fixture's guard: its signer at socket, an exchange
// bounded at bound, 0 for the transport's own.
func (fx *dmFixture) signerAt(socket string, bound time.Duration) {
	fx.srv.mediaResolver = directmedia.NewResolver(fx.srv.directMedia,
		&directmedia.Signer{Socket: socket, UID: os.Geteuid(), ExchangeTimeout: bound}, mediaURLHost)
}

// guardAs wires the fixture's guard, a hosted tenant's or a home bridge's.
func (fx *dmFixture) guardAs(hosted bool) {
	if hosted {
		fx.rewireHosted(false, nil)
		return
	}
	fx.rewire(nil)
}

// resolveAs asks where the fixture's eligible original is, as an app of
// version, naming none for "".
func (fx *dmFixture) resolveAs(version string) (*http.Response, []byte) {
	fx.t.Helper()
	return fx.do(dmRequest{method: http.MethodPost, target: "/v1/media-url", body: `{"path":"` + dmBig + `"}`, version: &version})
}

// readAs reads the same original's first 100 bytes as the same app.
func (fx *dmFixture) readAs(version string) (*http.Response, []byte) {
	fx.t.Helper()
	return fx.do(dmRequest{target: "/v1/read?path=" + dmBig, header: map[string]string{"Range": "bytes=0-99"}, version: &version})
}

func beforeCutoff(s *directmedia.Snapshot) {
	s.Policy.Taken.LegacyCutoff.Since = s.PolledAt.Add(time.Hour)
}

func policyPast(s *directmedia.Snapshot) {
	s.Policy.Taken.ValidUntil = s.PolledAt.Add(-time.Second)
}

func holdUnconfirmed(s *directmedia.Snapshot) {
	s.Hold.CheckedAt = s.PolledAt.Add(-2 * directmedia.ConfirmBound)
}

// silences are the ways a signer gives no answer to a mint, and its own word
// that it cannot decide now: each starts one and answers its socket and the
// exchange's bound.
var silences = []struct {
	name  string
	start func(t *testing.T) (socket string, bound time.Duration)
}{
	{"its socket gone", func(t *testing.T) (string, time.Duration) {
		return filepath.Join(shortLinkDir(t), "none.sock"), 0
	}},
	{"no listener at its socket", func(t *testing.T) (string, time.Duration) {
		p := filepath.Join(t.TempDir(), "r.sock")
		fsutiltest.BindSocket(t, p)
		return linked(t, p), 0
	}},
	{"it closes unread", func(t *testing.T) (string, time.Duration) {
		return linked(t, directmediatest.Start(t, directmediatest.Answer{CloseUnread: true}).Path), 0
	}},
	{"it hangs until the bound", func(t *testing.T) (string, time.Duration) {
		hold := make(chan struct{})
		t.Cleanup(func() { close(hold) })
		return linked(t, directmediatest.Start(t, directmediatest.Answer{Hold: hold}).Path), 100 * time.Millisecond
	}},
	{"it answers 503 media_unavailable", func(t *testing.T) (string, time.Duration) {
		return linked(t, directmediatest.Start(t, signerRefusal(http.StatusServiceUnavailable, "media_unavailable", "Retry-After", "20")).Path), 0
	}},
}

// TestASongGoesOnThroughTheBridgeWhileTheSignerGivesNoAnswer: however the
// signer gives none, its own 503 media_unavailable included, the resolve is
// bridge signer_unavailable with no Retry-After and no fact recorded, and
// /v1/read then serves the bytes to the same app at the same state, counted
// as they were before: pre_cutoff before the cutoff, eligible after it.
func TestASongGoesOnThroughTheBridgeWhileTheSignerGivesNoAnswer(t *testing.T) {
	for _, s := range silences {
		for _, c := range []struct {
			name  string
			set   func(*directmedia.Snapshot)
			class directmedia.Class
		}{
			{"before the cutoff", beforeCutoff, directmedia.ClassPreCutoff},
			{"after the cutoff", nil, directmedia.ClassEligible},
		} {
			t.Run(s.name+", "+c.name, func(t *testing.T) {
				fx := newResolverFixture(t)
				fx.signerAt(s.start(t))
				fx.set(c.set)
				resp, body := fx.resolveAs("2.4")
				wantBridge(t, resp, body, "signer_unavailable")
				if got := resp.Header.Values("Retry-After"); len(got) != 0 {
					t.Errorf("a bridge answer carries Retry-After %v", got)
				}
				metrics := fx.dmMetrics()
				before := metrics()
				fx.set(c.set)
				read, got := fx.readAs("2.4")
				if read.StatusCode != http.StatusPartialContent || !bytes.Equal(got, goldenBytes(100, 5)) {
					t.Errorf("/v1/read answered %d with %d bytes, want 206 with the file's first 100", read.StatusCode, len(got))
				}
				if fx.countsFinal(t) {
					after := metrics()
					if n := classBytes(after, c.class) - classBytes(before, c.class); n != 100 || totalBytes(after)-totalBytes(before) != 100 {
						t.Errorf("%d bytes counted %s and %d in all, want 100 in that class alone", n, c.class, totalBytes(after)-totalBytes(before))
					}
				}
				if _, ok := fx.learned.Rollback(); ok || fx.learned.Publications() != 0 {
					t.Error("a signer that gave no answer left a fact")
				}
			})
		}
	}
}

// TestASilentSignersAnswerIsTheByteRoutesOwnDecision: over every state of the
// table (a hosted tenant or not, a publication fact or none, the cutoff ahead
// or in force, the policy current or past its time, the library hold
// admitting, held or unconfirmed) and for an app at the floor, below it and
// naming no version, a resolve no signer answers is bridge
// signer_unavailable only where /v1/read serves that app at that state, and
// 503 media_unavailable only where it refuses it; what the first pass refuses
// by the library hold stays its refusal.
func TestASilentSignersAnswerIsTheByteRoutesOwnDecision(t *testing.T) {
	loggingtest.Record(t) // the lines of 288 requests would bury a failure's
	fx := newResolverFixture(t)
	size, mtime := fx.bigStat()
	none := filepath.Join(shortLinkDir(t), "none.sock")
	holds := []struct {
		name string
		set  func(*directmedia.Snapshot)
	}{{"admitting", func(*directmedia.Snapshot) {}}, {"held", heldBy("fair_use")}, {"unconfirmed", holdUnconfirmed}}
	below := map[string]int{"signer_unavailable": 20, "media_unavailable": 4, "library_held": 12, "policy_unavailable": 12}
	for version, want := range map[string]map[string]int{
		"2.4": {"signer_unavailable": 22, "media_unavailable": 2, "library_held": 12, "policy_unavailable": 12},
		"2.3": below, "": below,
	} {
		got := map[string]int{}
		for cell := range 48 {
			hosted, fact, inForce, past, hold := cell&1 != 0, cell&2 != 0, cell&4 != 0, cell&8 != 0, holds[cell>>4]
			set := func(s *directmedia.Snapshot) {
				if !inForce {
					beforeCutoff(s)
				}
				if past {
					policyPast(s)
				}
				hold.set(s)
			}
			fx.guardAs(hosted)
			fx.signerAt(none, 0)
			fx.learned.ClearPublication(dmBigRel, size, mtime)
			if fact {
				fx.learned.RecordPublication(dmBigRel, size, mtime)
			}
			fx.set(set)
			resp, body := fx.resolveAs(version)
			var a mediaURLAnswer
			_ = json.Unmarshal(body, &a)
			word := a.Reason + resp.Header.Get(directmedia.HeaderErrorCode)
			got[word]++
			fx.set(set)
			read, _ := fx.readAs(version)
			served := read.StatusCode == http.StatusPartialContent
			if (word == "signer_unavailable" && !served) || (word == "media_unavailable" && served) {
				t.Errorf("app %q, hosted %v, fact %v, cutoff in force %v, policy past its time %v, hold %s: resolved %s where /v1/read answers %d",
					version, hosted, fact, inForce, past, hold.name, word, read.StatusCode)
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("app %q: the 48 states resolve as %v, want %v", version, got, want)
		}
	}
}

// TestASilentSignerTurnsNoRefusalIntoADelivery: the cutoff in force and the
// signer asked and gone without a word, each state the byte route refuses,
// and each file that is not the one resolved, answers as it did before, on a
// home bridge and under the hosted switch: the first pass's refusal, the
// signer asked nothing, or 503 media_unavailable, never the byte route's own
// code; and /v1/read refuses the same app at that state.
func TestASilentSignerTurnsNoRefusalIntoADelivery(t *testing.T) {
	fake := directmediatest.Start(t)
	link := linked(t, fake.Path)
	fx := newResolverFixture(t)
	path := filepath.Join(fx.r2, filepath.FromSlash(dmBigRel))
	file := func(change func() error) func() {
		return func() {
			if err := change(); err != nil {
				t.Error(err)
			}
		}
	}
	for _, c := range []struct {
		name    string
		set     func(*directmedia.Snapshot)
		version string
		asked   func() // run while the signer holds the request
		moved   bool   // the file is another now, which /v1/read judges as it is
		code    string
	}{
		{"held", heldBy("fair_use"), "2.4", nil, false, "library_held"},
		{"held for a lapse alone", heldBy("lapsed"), "2.4", nil, false, "library_held"},
		{"being deleted", func(s *directmedia.Snapshot) { s.Hold.State = directmedia.HoldDeleting }, "2.4", nil, false, "library_held"},
		{"its hold unconfirmed", holdUnconfirmed, "2.4", nil, false, "policy_unavailable"},
		{"no policy taken", func(s *directmedia.Snapshot) { s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone} },
			"2.4", nil, false, "media_unavailable"},
		{"a policy past its time", policyPast, "2.4", nil, false, "media_unavailable"},
		{"a cutoff that does not parse", func(s *directmedia.Snapshot) { s.Policy.Taken.LegacyCutoff.MinClientVersion = "next" },
			"2.4", nil, false, "media_unavailable"},
		{"an app below the floor", nil, "2.3", nil, false, "media_unavailable"},
		{"an app that names no version", nil, "", nil, false, "media_unavailable"},
		{"held while the signer is asked", nil, "2.4", func() { fx.set(heldBy("fair_use")) }, false, "media_unavailable"},
		{"its policy past its time while the signer is asked", nil, "2.4", func() { fx.set(policyPast) }, false, "media_unavailable"},
		{"a file of another size", nil, "2.4", file(func() error { return os.Truncate(path, dmBigSize-1) }), true, "media_unavailable"},
		{"a file of the same size at another time", nil, "2.4",
			file(func() error { return os.Chtimes(path, goldenModTime, goldenModTime.Add(time.Microsecond)) }), true, "media_unavailable"},
		{"a file gone", nil, "2.4", file(func() error { return os.Remove(path) }), true, "media_unavailable"},
		{"a file that cannot be opened", nil, "2.4", file(func() error { return os.Chmod(path, 0) }), true, "media_unavailable"},
		{"a named pipe there", nil, "2.4", file(func() error { return errors.Join(os.Remove(path), syscall.Mkfifo(path, 0o644)) }),
			true, "media_unavailable"},
	} {
		for _, hosted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, hosted %v", c.name, hosted), func(t *testing.T) {
				if c.name == "a file that cannot be opened" && os.Geteuid() == 0 {
					t.Skip("root opens a file of any mode")
				}
				t.Cleanup(func() {
					_ = os.RemoveAll(path)
					writeGoldenFile(t, path, goldenBytes(dmBigSize, 5))
				})
				// The connection ends with no byte once asked has run, so the
				// state or the file has moved before the signer is silent.
				fake.Program(directmediatest.Answer{Read: c.asked, Raw: []byte{}})
				fx.guardAs(hosted)
				fx.signerAt(link, time.Minute)
				fx.set(c.set)
				before := fake.Accepted()
				resp, body := fx.resolveAs(c.version)
				status, asked := http.StatusServiceUnavailable, 0
				switch c.code {
				case "library_held":
					status = http.StatusForbidden
				case "media_unavailable":
					asked = 1
				}
				wantRouteError(t, resp, body, status, c.code)
				if n := fake.Accepted() - before; n != asked {
					t.Errorf("the signer was asked %d times, want %d", n, asked)
				}
				if n := fx.learned.Publications(); n != 0 {
					t.Errorf("%d facts recorded", n)
				}
				if read, _ := fx.readAs(c.version); !c.moved && read.StatusCode == http.StatusPartialContent {
					t.Error("/v1/read serves this app at this state: the resolve refused it a song it may have")
				}
			})
		}
	}
}

// TestWhatIsNoSilenceAnswersAsBeforeAndIsNotRemembered: a peer of another
// UID, an answer that is no HTTP or past its bound, and a refusal whose head
// or body is cut short are each 503 media_unavailable where /v1/read serves
// the app, for the resolve after it too, and each is said in the log.
func TestWhatIsNoSilenceAnswersAsBeforeAndIsNotRemembered(t *testing.T) {
	fake := directmediatest.Start(t)
	link := linked(t, fake.Path)
	fx := newResolverFixture(t)
	uid := os.Geteuid()
	for _, c := range []struct {
		name    string
		uid     int
		answer  directmediatest.Answer
		failure string
	}{
		{"a peer of another UID", uid + 1, directmediatest.Answer{CloseUnread: true}, "peer_uid"},
		{"an answer that is no HTTP", uid, directmediatest.Answer{Raw: []byte("SIGNER/9 OK\r\n\r\n")}, "malformed"},
		{"an answer past its bound", uid, directmediatest.Answer{Status: http.StatusForbidden,
			Body: strings.Repeat("x", directmedia.MaxAnswerBytes+1)}, "too_large"},
		{"a refusal's head cut short", uid, directmediatest.Answer{Raw: []byte("HTTP/1.1 403 Forb")}, "malformed"},
		{"a refusal's body cut short", uid, directmediatest.Answer{Raw: []byte(refusalHead + `{"error":"fair_use_ref`)}, "malformed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			fake.Program(c.answer)
			fx.srv.mediaResolver = directmedia.NewResolver(fx.srv.directMedia, &directmedia.Signer{Socket: link, UID: c.uid}, mediaURLHost)
			for range 2 {
				fx.set(nil)
				resp, body := fx.resolveAs("2.4")
				wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable")
			}
			lines := rec.Lines("direct media: the signer gave no answer to a mint")
			if len(lines) != 2 || !strings.Contains(lines[0], "failure="+c.failure) || !strings.Contains(lines[1], "failure="+c.failure) {
				t.Errorf("two resolves say %q, want failure=%s for each", lines, c.failure)
			}
		})
	}
}

// refusalHead is the head of a signer's 403 fair_use_refused, its body 64
// bytes.
const refusalHead = "HTTP/1.1 403 Forbidden\r\nX-Onebit-Error-Code: fair_use_refused\r\nContent-Length: 64\r\n\r\n"

// TestADeadlineOnceAnAnswerHasBegunIsNoSilence: the exchange's bound passing
// after a first byte of the answer was read, inside a refusal's head or once
// the head is there, is 503 media_unavailable as before, where /v1/read
// serves the app, and the next resolve asks the signer again.
func TestADeadlineOnceAnAnswerHasBegunIsNoSilence(t *testing.T) {
	for name, raw := range map[string]string{"inside the head": "HTTP/1.1 403 Forb", "after the head": refusalHead} {
		t.Run(name, func(t *testing.T) {
			left := make(chan bool, 1)
			fake := directmediatest.Start(t, directmediatest.Answer{Raw: []byte(raw), Left: left})
			link := linked(t, fake.Path)
			fx := newResolverFixture(t)
			// A bound that passed before those bytes were read is a silence,
			// another case: the client then left them unread, and twice the time
			// is given.
			asked := 0
			for bound := 50 * time.Millisecond; asked < 2; bound *= 2 {
				if bound > 10*time.Second {
					t.Fatal("no bound was long enough for the answer's first bytes to be read")
				}
				// A resolver of its own a bound, so no silence stands before the
				// first of its two resolves.
				fx.signerAt(link, bound)
				for asked = 0; asked < 2; asked++ {
					fx.set(beforeCutoff)
					resp, body := fx.resolveAs("2.4")
					// Both ask the signer: each waits to see its connection end.
					if !within(t, left, "the connection's end") {
						break
					}
					if wantRouteError(t, resp, body, http.StatusServiceUnavailable, "media_unavailable"); t.Failed() {
						return
					}
				}
			}
		})
	}
}

// TestAfterASilenceNoSongAsksTheSignerForTenSeconds: once a mint has gone
// unanswered, the songs of the next ten seconds are answered from the bridge
// with the signer asked nothing, so one that hangs costs one listener its
// bound; then it is asked again, and once it answers, every song is its own.
func TestAfterASilenceNoSongAsksTheSignerForTenSeconds(t *testing.T) {
	fx, fake := signerFixture(t, directmediatest.Answer{CloseUnread: true})
	size, _ := fx.bigStat()
	fx.facts = directmediafake.NewFacts(time.Now(), nil) // a clock only the test moves
	fx.rewire(nil)
	for range 3 {
		fx.set(nil)
		resp, body := fx.resolveAs("2.4")
		wantBridge(t, resp, body, "signer_unavailable")
	}
	if n := fake.Accepted(); n != 1 {
		t.Errorf("three songs asked a silent signer %d times, want once", n)
	}
	fake.Program(directAnswer(size, nil))
	fx.facts.Advance(10 * time.Second)
	for i := range 2 {
		fx.set(nil)
		resp, body := fx.resolveAs("2.4")
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"delivery":"direct"`)) {
			t.Errorf("song %d of a signer that is back: %d %s", i, resp.StatusCode, body)
		}
	}
	if n := fake.Accepted(); n != 3 {
		t.Errorf("the signer was asked %d times in all, want 3", n)
	}
}
