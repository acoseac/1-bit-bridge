//go:build linux

package directmedia_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dm "github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediafake"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The resolver while the media signer gives no answer (backlog B2020), over a
// real Unix socket and on the guard's clock, which only the test moves: the
// table of where the byte route would serve, how long a silence is remembered
// and what ends it, and what the log says. internal/api drives the same
// through both routes.

// song is the bytes of the file every resolve here asks for, testRel below
// its library's root.
const song = "a song"

// unanswered is a signer that ends the connection with no byte of an answer.
var unanswered = directmediatest.Answer{CloseUnread: true}

// directMint is the signer's capability for song, good for ten minutes from
// classifyAt.
var directMint = directmediatest.Answer{Status: http.StatusOK, Body: fmt.Sprintf(
	`{"delivery":"direct","url":"https://media.example/song","expiresAt":%q,"size":%d,"objectVersion":"1","etag":"\"1\""}`,
	classifyAt.Add(10*time.Minute).Format(time.RFC3339), len(song))}

// refusedMint is the signer's refusal: status, and code in its header and its
// envelope alike.
func refusedMint(status int, code string) directmediatest.Answer {
	return directmediatest.Answer{Status: status, Header: http.Header{dm.HeaderErrorCode: {code}, "Retry-After": {"20"}},
		Body: `{"error":"` + code + `","message":"x"}`}
}

// resolveRig is a resolver over a library of one song, asking the fake signer.
type resolveRig struct {
	t       *testing.T
	fake    *directmediatest.Signer
	root    string
	facts   *directmediafake.Facts
	learned *dm.Learned
	res     *dm.Resolver
	ask     dm.Ask // the song as its path resolved to it, for an app at the floor
}

func newResolveRig(t *testing.T, answers ...directmediatest.Answer) *resolveRig {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(testRel))
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(song), 0o644)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f := directmediafake.NewFacts(classifyAt, nil)
	r := &resolveRig{t: t, fake: directmediatest.Start(t, answers...), root: root, facts: f, learned: dm.NewLearned(f.Now),
		ask: dm.Ask{Path: path, Size: fi.Size(), MTimeNs: fi.ModTime().UnixNano(), ClientVersion: "2.4"}}
	r.confirm()
	r.res = r.resolver(r.fake.Socket, false)
	return r
}

// resolver is a resolver that remembers nothing yet, over the rig's library,
// asking the signer at socket, hosted a hosted tenant's. Its bounds are far
// past any answer of the fake's: no case here is a deadline.
func (r *resolveRig) resolver(socket string, hosted bool) *dm.Resolver {
	g := dm.NewGuard(dm.GuardConfig{Facts: r.facts, Polls: r.facts, Now: r.facts.Now, Learned: r.learned, LibraryRoot: r.root, Hosted: hosted})
	return dm.NewResolver(g, &dm.Signer{Socket: socket, UID: os.Getuid(), DialTimeout: time.Minute, ExchangeTimeout: time.Minute}, "media.example")
}

// confirm publishes a poll now: the policy current, the cutoff in force at
// 2.4 and the library hold admitting.
func (r *resolveRig) confirm() { r.facts.Publish(eligibleSnapshot(r.facts.Now(), 7)) }

// resolve is the song's resolve for an app of version, as said says it.
func (r *resolveRig) resolve(version string) string {
	a := r.ask
	a.ClientVersion = version
	return said(r.res.Resolve(context.Background(), a))
}

// wants confirms the state, resolves the song for an app of version, and
// fails the test unless that says want having asked the signer asked times.
func (r *resolveRig) wants(version, want string, asked int) {
	r.t.Helper()
	r.confirm()
	before := r.fake.Accepted()
	got := r.resolve(version)
	if n := r.fake.Accepted() - before; got != want || n != asked {
		r.t.Errorf("an app at %q is answered %s with the signer asked %d times, want %s and %d", version, got, n, want, asked)
	}
}

// said is res as one word: a bridge answer's reason, a refusal's code.
func said(res dm.Resolution) string {
	switch res.Outcome {
	case dm.OutcomeBridge:
		return res.Reason
	case dm.OutcomeDirect:
		return "direct"
	case dm.OutcomeRefused:
		return string(res.Refusal)
	case dm.OutcomeFairUse:
		return "fair_use_refused"
	case dm.OutcomeRateLimited:
		return "rate_limited"
	case dm.OutcomeUnavailable:
		return "media_unavailable"
	}
	return fmt.Sprintf("outcome %d", res.Outcome)
}

// decided is d as one word: sign, a refusal, or the class it serves in.
func decided(d dm.Decision) string {
	switch {
	case d.Sign:
		return "sign"
	case d.Refused():
		return string(d.Refusal)
	}
	return string(d.Class)
}

// TestASilentSignersResolveFollowsTheTable holds the classifier and the
// resolver to one table written by hand: for an original of a migrated library
// whose floor is 2.4, what /v1/read decides for an app at the floor, and for
// one below it or naming no version, and what the resolver's first pass
// decides for each of them, under a library hold that admits, one that holds
// and one unconfirmed. A resolve no signer answers is signer_unavailable
// exactly where the first pass signs and /v1/read serves; the first pass's
// refusal is its own, and everything else is media_unavailable.
func TestASilentSignersResolveFollowsTheTable(t *testing.T) {
	const (
		before  = "pre_cutoff pre_cutoff pre_cutoff"
		pending = "publication_pending publication_pending publication_pending"
		past    = "policy_unavailable policy_unavailable policy_unavailable"
		tooOld  = "direct_media_required direct_media_required direct_media_required"

		hostedBefore  = "pre_cutoff library_held policy_unavailable"
		hostedPending = "publication_pending library_held policy_unavailable"
		hostedPast    = "policy_unavailable library_held policy_unavailable"
		hostedTooOld  = "direct_media_required library_held policy_unavailable"
		eligible      = "eligible library_held policy_unavailable"

		signs     = "sign sign sign"
		signsHeld = "sign library_held policy_unavailable"
	)
	loggingtest.Record(t) // a line for each resolve would bury a failure's
	r := newResolveRig(t)
	resolvers := map[bool]*dm.Resolver{false: r.resolver("none.sock", false), true: r.resolver("none.sock", true)}
	for _, row := range []struct {
		hosted, fact, inForce, past bool // the cutoff in force, the policy past its time
		atFloor, below, first       string
	}{
		{false, false, false, false, before, before, signs},
		{false, false, false, true, before, before, signs},
		{false, false, true, false, eligible, tooOld, signsHeld},
		{false, false, true, true, past, tooOld, signsHeld},
		{false, true, false, false, pending, pending, signs},
		{false, true, false, true, pending, pending, signs},
		{false, true, true, false, pending, pending, signsHeld},
		{false, true, true, true, pending, pending, signsHeld},
		{true, false, false, false, hostedBefore, hostedBefore, signsHeld},
		{true, false, false, true, hostedBefore, hostedBefore, signsHeld},
		{true, false, true, false, eligible, hostedTooOld, signsHeld},
		{true, false, true, true, hostedPast, hostedTooOld, signsHeld},
		{true, true, false, false, hostedPending, hostedPending, signsHeld},
		{true, true, false, true, hostedPending, hostedPending, signsHeld},
		{true, true, true, false, hostedPending, hostedPending, signsHeld},
		{true, true, true, true, hostedPending, hostedPending, signsHeld},
	} {
		r.learned.ClearPublication(testRel, r.ask.Size, r.ask.MTimeNs)
		if row.fact {
			r.learned.RecordPublication(testRel, r.ask.Size, r.ask.MTimeNs)
		}
		for i, hold := range []string{"admitting", "held", "unconfirmed"} {
			s := eligibleSnapshot(classifyAt, 7)
			if !row.inForce {
				s.Policy.Taken.LegacyCutoff.Since = classifyAt.Add(time.Hour)
			}
			if row.past {
				s.Policy.Taken.ValidUntil = classifyAt
			}
			switch hold {
			case "held":
				s.Hold = directmediafake.Held(classifyAt, 7, "fair_use")
			case "unconfirmed":
				s.Hold.CheckedAt = classifyAt.Add(-dm.ConfirmBound - time.Millisecond)
			}
			r.facts.Publish(s)
			st := dm.State{Snapshot: s, Learned: r.learned, LibraryRoot: r.root, Now: classifyAt, Hosted: row.hosted, DirectMedia: true}
			req := dm.Request{Path: r.ask.Path, Size: r.ask.Size, MTimeNs: r.ask.MTimeNs}
			for version, column := range map[string]string{"2.4": row.atFloor, "2.3": row.below, "": row.below} {
				state := fmt.Sprintf("hosted %v, fact %v, cutoff in force %v, policy past its time %v, hold %s, app %q",
					row.hosted, row.fact, row.inForce, row.past, hold, version)
				served, first := strings.Fields(column)[i], strings.Fields(row.first)[i]
				req.Surface, req.ClientVersion = dm.SurfaceV1, version
				d := dm.Classify(req, st)
				if got := decided(d); got != served {
					t.Errorf("%s: /v1/read decides %s, want %s", state, got, served)
				}
				req.Surface = dm.SurfaceResolver
				if got := decided(dm.Classify(req, st)); got != first {
					t.Errorf("%s: the first pass decides %s, want %s", state, got, first)
				}
				want := first
				switch {
				case first == "sign" && !d.Refused():
					want = "signer_unavailable"
				case first == "sign":
					want = "media_unavailable"
				}
				r.res = resolvers[row.hosted]
				if got := r.resolve(version); got != want {
					t.Errorf("%s: the resolve is %s, want %s", state, got, want)
				}
			}
		}
	}
}

// TestASilenceIsRememberedForTenSeconds: once a mint has gone unanswered the
// signer is asked nothing for ten seconds of the guard's clock; then the next
// resolve asks it, and another silence is remembered for ten seconds of its
// own; a clock that went back ends it.
func TestASilenceIsRememberedForTenSeconds(t *testing.T) {
	r := newResolveRig(t, unanswered)
	r.wants("2.4", "signer_unavailable", 1)
	r.wants("2.4", "signer_unavailable", 0)
	r.facts.Advance(10*time.Second - 1)
	r.wants("2.4", "signer_unavailable", 0)
	r.facts.Advance(1)
	r.wants("2.4", "signer_unavailable", 1)
	r.facts.Advance(10*time.Second - 1)
	r.wants("2.4", "signer_unavailable", 0)
	r.facts.Advance(-time.Second)
	r.wants("2.4", "signer_unavailable", 1)
}

// TestAnyAnswerToAMintEndsTheSilence: a song this app may not have from the
// bridge is put to the signer while the silence stands, and whatever the
// signer answers, a refusal and its own 503 too, the next song asks it again.
func TestAnyAnswerToAMintEndsTheSilence(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer directmediatest.Answer
		said   string
	}{
		{"a capability", directMint, "direct"},
		{"a bridge answer", directmediatest.Answer{Status: http.StatusOK, Body: `{"delivery":"bridge","reason":"publication_pending"}`}, "publication_pending"},
		{"a 200 that fails a check", directmediatest.Answer{Status: http.StatusOK, Body: `{}`}, "media_unavailable"},
		{"fair_use_refused", refusedMint(http.StatusForbidden, "fair_use_refused"), "fair_use_refused"},
		{"rate_limited", refusedMint(http.StatusTooManyRequests, "rate_limited"), "rate_limited"},
		{"a code of its own", refusedMint(http.StatusInternalServerError, "internal"), "media_unavailable"},
		{"its own 503", refusedMint(http.StatusServiceUnavailable, "media_unavailable"), "media_unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newResolveRig(t, unanswered, c.answer, unanswered)
			r.wants("2.4", "signer_unavailable", 1)
			r.wants("2.4", "signer_unavailable", 0)
			r.wants("2.3", c.said, 1)
			r.wants("2.4", "signer_unavailable", 1)
		})
	}
}

// TestWhatIsNeitherAnAnswerNorASilenceLeavesTheMemoryAsItWas: a caller who
// went away while the signer had the request, a health check of either
// outcome, and an answer that is no HTTP leave a silence standing where one
// stood, and start none where none did.
func TestWhatIsNeitherAnAnswerNorASilenceLeavesTheMemoryAsItWas(t *testing.T) {
	health := func(answer directmediatest.Answer, healthy bool) func(*resolveRig) {
		return func(r *resolveRig) {
			r.fake.Program(answer)
			if err := r.res.Health(context.Background()); (err == nil) != healthy {
				r.t.Errorf("the health check answers %v", err)
			}
		}
	}
	for _, c := range []struct {
		name string
		do   func(r *resolveRig)
	}{
		{"a caller who went away", func(r *resolveRig) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.fake.Program(directmediatest.Answer{Read: cancel, Hold: make(chan struct{})})
			a := r.ask
			a.ClientVersion = "2.3"
			if res := r.res.Resolve(ctx, a); res.Outcome != dm.OutcomeUnavailable || !errors.Is(res.Err, context.Canceled) {
				r.t.Errorf("a caller who went away is answered %+v", res)
			}
		}},
		{"a health check answered", health(directmediatest.Answer{Status: http.StatusOK, Body: `{"status":"ok"}`}, true)},
		{"a health check gone unanswered", health(unanswered, false)},
		{"an answer that is no HTTP", func(r *resolveRig) {
			r.fake.Program(directmediatest.Answer{Raw: []byte("SIGNER/9 OK\r\n\r\n")})
			r.wants("2.3", "media_unavailable", 1)
		}},
	} {
		for _, stood := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, a silence standing %v", c.name, stood), func(t *testing.T) {
				r := newResolveRig(t, unanswered)
				asked := 1
				if stood {
					r.wants("2.4", "signer_unavailable", 1)
					asked = 0
				}
				c.do(r)
				r.fake.Program(unanswered)
				r.wants("2.4", "signer_unavailable", asked)
			})
		}
	}
}

// TestTheMintThatEndsLastDecidesWhetherASilenceStands: of two mints at once,
// one refused and one gone unanswered, the one that ends last decides: a
// silence stands after the unanswered one, and none after the refused.
func TestTheMintThatEndsLastDecidesWhetherASilenceStands(t *testing.T) {
	for _, c := range []struct {
		name  string
		order [2]int // which of the two, the unanswered one and the refused one, ends first
		asked int
	}{
		{"the silence last", [2]int{1, 0}, 0},
		{"the refusal last", [2]int{0, 1}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newResolveRig(t)
			answers := []directmediatest.Answer{{Raw: []byte{}}, refusedMint(http.StatusForbidden, "fair_use_refused")}
			want := []string{"signer_unavailable", "fair_use_refused"}
			var let [2]chan struct{}
			var read, ended [2]chan string
			for i := range answers {
				let[i], read[i], ended[i] = make(chan struct{}), make(chan string, 1), make(chan string, 1)
				answers[i].Hold, answers[i].Read = let[i], func() { read[i] <- "" }
			}
			r.fake.Program(answers...)
			for i := range answers {
				go func() { ended[i] <- r.resolve("2.4") }()
				within(t, read[i], "the signer's reading of a mint")
			}
			for _, i := range c.order {
				close(let[i])
				if got := within(t, ended[i], "a resolve's end"); got != want[i] {
					t.Errorf("the mint is answered %s, want %s", got, want[i])
				}
			}
			r.fake.Program(unanswered)
			r.wants("2.4", "signer_unavailable", c.asked)
		})
	}
}

// TestACallerGoneInASilenceIsAnsweredNothing: a caller who went away before
// the resolve is answered its own context's error while a silence stands, as
// without one: neither served from the bridge nor put to the signer.
func TestACallerGoneInASilenceIsAnsweredNothing(t *testing.T) {
	for _, stood := range []bool{true, false} {
		t.Run(fmt.Sprintf("a silence standing %v", stood), func(t *testing.T) {
			r := newResolveRig(t, unanswered)
			if stood {
				r.wants("2.4", "signer_unavailable", 1)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			before := r.fake.Accepted()
			res := r.res.Resolve(ctx, r.ask)
			if n := r.fake.Accepted() - before; res.Outcome != dm.OutcomeUnavailable || !errors.Is(res.Err, context.Canceled) || n != 0 {
				t.Errorf("a caller who went away is answered %+v, the signer asked %d times", res, n)
			}
		})
	}
}

// TestASongRefusedInASilenceIsJudgedAgain: a song the byte route refuses while
// a silence stands is put to the signer, and where that decides nothing
// either, it is answered by what the byte route would do then: from the bridge
// where the policy became current meanwhile, 503 media_unavailable where it
// did not. The signer silent again is remembered anew; its own word that it
// cannot decide ends the silence.
func TestASongRefusedInASilenceIsJudgedAgain(t *testing.T) {
	ownWord := refusedMint(http.StatusServiceUnavailable, "media_unavailable")
	for _, c := range []struct {
		name       string
		answer     directmediatest.Answer
		current    bool // the policy is taken again while the signer is asked
		want       string
		retryAfter string
		asked      int
	}{
		{"silent again, the policy current by then", directmediatest.Answer{Raw: []byte{}}, true, "signer_unavailable", "", 0},
		{"its own 503, the policy current by then", ownWord, true, "signer_unavailable", "", 1},
		{"silent again, the policy still past its time", directmediatest.Answer{Raw: []byte{}}, false, "media_unavailable", "", 0},
		{"its own 503, the policy still past its time", ownWord, false, "media_unavailable", "20", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newResolveRig(t, unanswered)
			r.wants("2.4", "signer_unavailable", 1)
			r.facts.Advance(9 * time.Second)
			past := eligibleSnapshot(r.facts.Now(), 7)
			past.Policy.Taken.ValidUntil = r.facts.Now()
			r.facts.Publish(past)
			if c.current {
				c.answer.Read = r.confirm
			}
			r.fake.Program(c.answer, unanswered)
			before := r.fake.Accepted()
			res := r.res.Resolve(context.Background(), r.ask)
			if n := r.fake.Accepted() - before; said(res) != c.want || res.RetryAfter != c.retryAfter || n != 1 {
				t.Errorf("the resolve is %s, Retry-After %q, the signer asked %d times, want %s, %q and once",
					said(res), res.RetryAfter, n, c.want, c.retryAfter)
			}
			r.facts.Advance(9 * time.Second)
			r.wants("2.4", "signer_unavailable", c.asked)
		})
	}
}

// TestAnAnswerGivenBeforeTheRequestWasReadIsNoSilence: a signer that refuses
// and closes while the mint is still being written fails the write, its
// refusal waiting to be read: that is no silence, so nothing comes from the
// bridge and nothing is remembered. The mint is longer than a socket's buffer,
// so its write always fails.
func TestAnAnswerGivenBeforeTheRequestWasReadIsNoSilence(t *testing.T) {
	r := newResolveRig(t, directmediatest.Answer{CloseUnread: true, Raw: []byte("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")})
	r.ask.RequestID = strings.Repeat("r", 1<<20)
	r.wants("2.4", "media_unavailable", 1)
	r.wants("2.4", "media_unavailable", 1)
}

// TestTheSignersSilenceIsSaidOnceAndSoIsItsEnd: an outage is one line as it
// begins and one once a mint is answered, whatever the answer and however
// long after, both naming the failure it began with, whatever songs, health
// checks and other silences came between; the next outage is said again; and
// no line names a socket or a path.
func TestTheSignersSilenceIsSaidOnceAndSoIsItsEnd(t *testing.T) {
	rec := loggingtest.Record(t)
	r := newResolveRig(t, unanswered)
	r.res = r.resolver("later.sock", false) // beside the fake's, in the test's working directory
	songs := func(want string, n int) {
		t.Helper()
		for range n {
			r.confirm()
			if got := r.resolve("2.4"); got != want {
				t.Errorf("a song is answered %s, want %s", got, want)
			}
			r.facts.Advance(4 * time.Second)
		}
	}
	songs("signer_unavailable", 5)
	if err := os.Symlink(r.fake.Path, "later.sock"); err != nil {
		t.Fatal(err)
	}
	songs("signer_unavailable", 5) // closed unread now, the same outage
	r.fake.Program(directmediatest.Answer{Status: http.StatusOK, Body: `{"status":"ok"}`})
	if err := r.res.Health(context.Background()); err != nil {
		t.Errorf("the health check answers %v", err)
	}
	r.facts.Advance(time.Hour)
	r.fake.Program(refusedMint(http.StatusForbidden, "fair_use_refused"))
	songs("fair_use_refused", 2)
	r.fake.Program(unanswered)
	songs("signer_unavailable", 2)

	const silent, back = "direct media: the signer gave no answer to a mint", "direct media: the signer answers mints again"
	for msg, want := range map[string][]string{silent: {"failure=socket_missing", "failure=closed_unread"}, back: {"failure=socket_missing"}} {
		lines := rec.Lines(msg)
		if len(lines) != len(want) {
			t.Errorf("%q is said %d times, want %d: %q", msg, len(lines), len(want), lines)
			continue
		}
		for i, line := range lines {
			if !strings.Contains(line, want[i]) {
				t.Errorf("line %d is %q, want it to name %s", i, line, want[i])
			}
		}
	}
	if got := rec.Carrying("signer.sock", "later.sock", r.root, testRel); len(got) != 0 {
		t.Errorf("a line names a path: %q", got)
	}
}
