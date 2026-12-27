package admin

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
)

// The tests in this file hold the console's live feed (GET /api/events) to
// the session that opened it (backlog B1792), all but the last of them over
// HTTP and through the console's real handler chain: the feed checks that
// session right before each named update and each heartbeat, and ends with it,
// nothing sent after a check that failed. An update or a heartbeat whose check
// had already passed may still arrive, so each test makes its change first and
// asks for an update after it, whose check can only follow the change.

// feedWait bounds each wait of these tests on its own. A feed sends an update
// within half a second of a pairing request and a heartbeat every 15 s.
const feedWait = time.Minute

// feedSnapshot is what a feed opens with, in order: one update of every kind
// a page paints from.
var feedSnapshot = []string{
	"stats", "pairing", "endpoints", "updates", "tailscale",
	"composition", "sources", "enrichment", "upscale", "analysis", "upnpwalk",
}

// feedConsole is a console served over HTTP with a real pairing store: a
// phone asking to pair is the update these tests ask a feed for.
type feedConsole struct {
	*httptest.Server
	srv *Server
	// origin is the Origin its browsers send, "" for none.
	origin   string
	requests *pairing.Store
	// stop ends the context every request derives from, as a shutdown does.
	stop context.CancelFunc
}

// serveFeeds serves srv's console, its handler inside wrap where one is
// given. Cleanups run last registered first, so the feeds and the barriers a
// test makes after this are let go before the server closes, which waits for
// its handlers.
func serveFeeds(t *testing.T, srv *Server, origin string, wrap func(http.Handler) http.Handler) *feedConsole {
	t.Helper()
	// An hour outlasts the test binary: no request expires under a test.
	requests := pairing.NewStore(pairing.Options{
		TTL: time.Hour, Grace: time.Hour, MaxPending: 8, RevokeToken: srv.deps.Auth.Revoke,
	})
	t.Cleanup(requests.Close)
	srv.deps.Pairing = requests
	handler := srv.Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	ctx, stop := context.WithCancel(context.Background())
	ts := httptest.NewUnstartedServer(handler)
	ts.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	ts.Start()
	t.Cleanup(ts.Close)
	t.Cleanup(stop)
	return &feedConsole{Server: ts, srv: srv, origin: origin, requests: requests, stop: stop}
}

// feedClock is a credential store's clock, moved by a test while the console
// reads it.
type feedClock struct {
	start time.Time
	past  atomic.Int64
}

func (c *feedClock) now() time.Time { return c.start.Add(time.Duration(c.past.Load())) }

// set moves the clock to past its start.
func (c *feedClock) set(past time.Duration) { c.past.Store(int64(past)) }

// serveClockedFeeds serves a public console whose credential store, the file
// at path, reads the clock it returns.
func serveClockedFeeds(t *testing.T) (console *feedConsole, clock *feedClock, path string) {
	t.Helper()
	srv, _, _, path := newPublicTestServerAt(t, signInPassword)
	clock = &feedClock{start: time.Date(2026, time.December, 27, 12, 0, 0, 0, time.UTC)}
	store, err := adminauth.OpenStoreWithClockForTest(path, clock.now)
	if err != nil {
		t.Fatal(err)
	}
	srv.deps.AdminAuth = store
	return serveFeeds(t, srv, publicOrigin, nil), clock, path
}

// signIn signs a browser in through the login form and returns its session.
func (c *feedConsole) signIn(t *testing.T) string {
	t.Helper()
	client := consoleClient(c.Server)
	client.Timeout = feedWait
	got := postLogin(client, c.URL, "admin", signInPassword)
	if got.err != nil || got.status != http.StatusOK || got.session == "" {
		t.Fatalf("signing in = %d %v (cookie set: %t), want 200 with a session", got.status, got.err, got.session != "")
	}
	return got.session
}

// send sends one request of the browser signed in with session, "" for none.
func (c *feedConsole) send(ctx context.Context, t *testing.T, method, path, session string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
	}
	resp, err := c.Client().Transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// ask is a request that is over once it is answered: its status and its body.
// A feed that opens has no end to read to, so it is let go with no body.
func (c *feedConsole) ask(t *testing.T, method, path, session string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), feedWait)
	defer cancel()
	resp := c.send(ctx, t, method, path, session)
	defer resp.Body.Close()
	if path == "/api/events" && resp.StatusCode == http.StatusOK {
		return resp.StatusCode, ""
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(body)
}

// requireRefused requires that the browser signed in with session, "" for
// none, is asked to sign in when it opens a feed.
func (c *feedConsole) requireRefused(t *testing.T, session string) {
	t.Helper()
	if status, body := c.ask(t, http.MethodGet, "/api/events", session); status != http.StatusUnauthorized {
		t.Errorf("opening a feed = %d %q, want 401", status, body)
	}
}

// signOutOthers is the Devices page's "Sign out all other sessions", pressed
// in the browser signed in with session: it signs one other browser out.
func (c *feedConsole) signOutOthers(t *testing.T, session string) {
	t.Helper()
	status, body := c.ask(t, http.MethodPost, "/api/console-sessions/sign-out-others", session)
	var got signOutOthersResponse
	if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Ended != 1 || !got.Saved {
		t.Fatalf("sign out all other sessions = %d %q, want one ended and saved", status, body)
	}
}

// join is a phone asking to pair, which the next pairing update lists, and
// returns the request's id. Each device asks once a test.
func (c *feedConsole) join(t *testing.T, device string) string {
	t.Helper()
	id, _ := seedPending(t, c.requests, device, c.srv.deps.Fingerprint)
	return id
}

// liveFeed is a browser's live feed, read by one goroutine from its opening
// to its end.
type liveFeed struct {
	cancel context.CancelFunc
	joined chan struct{} // closed as the reader returns

	mu    sync.Mutex
	moved chan struct{} // closed, and another made, at every line read
	// frames are the named updates and heartbeats the comments that landed
	// whole; partial is what the body ended on past the last of either.
	frames     []frame
	heartbeats int
	partial    string
	// end is why the body ended: io.EOF where the server ended the response,
	// never for a connection that dropped or a request the test gave up.
	end error
}

// open opens the live feed in the browser signed in with session, "" for
// none, and reads it until it ends or the test does.
func (c *feedConsole) open(t *testing.T, session string) *liveFeed {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opening := time.AfterFunc(feedWait, cancel)
	resp := c.send(ctx, t, http.MethodGet, "/api/events", session)
	opening.Stop()
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("opening the feed = %d, want 200", resp.StatusCode)
	}
	f := &liveFeed{cancel: cancel, joined: make(chan struct{}), moved: make(chan struct{})}
	go f.follow(resp.Body)
	t.Cleanup(func() {
		cancel()
		select {
		case <-f.joined:
		case <-time.After(feedWait):
			t.Error("the feed's reader did not return once its request was given up")
		}
	})
	return f
}

// follow reads the feed to its end.
func (f *liveFeed) follow(body io.ReadCloser) {
	defer close(f.joined)
	defer body.Close()
	lines := bufio.NewReader(body)
	block := ""
	for {
		line, err := lines.ReadString('\n')
		block += line
		f.mu.Lock()
		switch {
		case err != nil:
			f.partial, f.end = block, err
		case block == ": heartbeat\n\n":
			f.heartbeats++
			block = ""
		case line == "\n":
			event, data, _ := strings.Cut(strings.TrimSuffix(block, "\n\n"), "\n")
			f.frames = append(f.frames, frame{strings.TrimPrefix(event, "event: "), strings.TrimPrefix(data, "data: ")})
			block = ""
		}
		close(f.moved)
		f.moved = make(chan struct{})
		f.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// until waits until done, which is asked with f.mu held, and fails the test
// after feedWait, or at once where the feed has ended without it.
func (f *liveFeed) until(t *testing.T, what string, done func() bool) {
	t.Helper()
	limit := time.NewTimer(feedWait)
	defer limit.Stop()
	for {
		f.mu.Lock()
		ok, end, partial, moved := done(), f.end, f.partial, f.moved
		f.mu.Unlock()
		if ok {
			return
		}
		if end != nil {
			t.Fatalf("the feed ended (%v, on %q) before %s", end, partial, what)
		}
		select {
		case <-moved:
		case <-limit.C:
			t.Fatalf("%s did not come within %v", what, feedWait)
		}
	}
}

// sent returns the updates and the count of heartbeats the feed has carried
// so far.
func (f *liveFeed) sent() ([]frame, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.frames), f.heartbeats
}

// hydrated waits for the whole snapshot the feed opens with.
func (f *liveFeed) hydrated(t *testing.T) {
	t.Helper()
	f.until(t, "its opening snapshot", func() bool { return len(f.frames) >= len(feedSnapshot) })
}

// lists reports whether a pairing update listed the request id. f.mu is held.
func (f *liveFeed) lists(id string) bool {
	return slices.ContainsFunc(f.frames, func(got frame) bool {
		return got.event == "pairing" && strings.Contains(got.data, `"id":"`+id+`"`)
	})
}

// shows waits for a pairing update that lists the request id.
func (f *liveFeed) shows(t *testing.T, id string) {
	t.Helper()
	f.until(t, "an update that lists the request", func() bool { return f.lists(id) })
}

// requireEnds requires that the server ends the feed before next has landed,
// which is what the check that ends it stands in front of, and that the feed
// carries nothing past its last whole update or heartbeat.
func (f *liveFeed) requireEnds(t *testing.T, what string, next func() bool) {
	t.Helper()
	f.until(t, "its end", func() bool { return f.end != nil || next() })
	f.mu.Lock()
	defer f.mu.Unlock()
	if next() {
		t.Fatalf("the feed carried %s, want it ended at the check before", what)
	}
	if f.end != io.EOF {
		t.Fatalf("the feed ended with %v, want the end of a whole response", f.end)
	}
	if f.partial != "" {
		t.Fatalf("the feed ended on %q, want no byte after its last check", f.partial)
	}
}

// requireEndsWithout is requireEnds for a pairing update that lists the
// request id.
func (f *liveFeed) requireEndsWithout(t *testing.T, id string) {
	t.Helper()
	f.requireEnds(t, "an update that lists the request", func() bool { return f.lists(id) })
}

// requireSent requires the named updates, in order, and the heartbeats the
// feed has carried so far.
func (f *liveFeed) requireSent(t *testing.T, heartbeats int, events ...string) {
	t.Helper()
	frames, beats := f.sent()
	var got []string
	for _, sent := range frames {
		got = append(got, sent.event)
	}
	if !slices.Equal(got, events) || beats != heartbeats {
		t.Errorf("the feed carried %q and %d heartbeats, want %q and %d", got, beats, events, heartbeats)
	}
}

// feedHold holds a feed's handler right after its nth flush: the headers' own
// is the first and each update's its next.
type feedHold struct {
	flush   int
	held    chan struct{}
	holding sync.Once
	release chan struct{}
	freeing sync.Once
}

func holdFeedAt(flush int) *feedHold {
	return &feedHold{flush: flush, held: make(chan struct{}), release: make(chan struct{})}
}

// wrap gives next's live feed a response the hold can stop at.
func (h *feedHold) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" {
			w = &heldFeedResponse{ResponseWriter: w, hold: h}
		}
		next.ServeHTTP(w, r)
	})
}

// wait waits until the handler is held.
func (h *feedHold) wait(t *testing.T) {
	t.Helper()
	select {
	case <-h.held:
	case <-time.After(feedWait):
		t.Fatalf("the feed did not reach its flush %d within %v", h.flush, feedWait)
	}
}

// letGo lets the handler go on, and every later one through.
func (h *feedHold) letGo() { h.freeing.Do(func() { close(h.release) }) }

// heldFeedResponse is the response of a feed under a feedHold.
type heldFeedResponse struct {
	http.ResponseWriter
	hold    *feedHold
	flushes int
}

func (w *heldFeedResponse) Flush() {
	w.ResponseWriter.(http.Flusher).Flush()
	if w.flushes++; w.flushes != w.hold.flush {
		return
	}
	w.hold.holding.Do(func() { close(w.hold.held) })
	<-w.hold.release
}

// setDeploymentMode publishes srv's config with another deployment mode, as a
// save or a reload does.
func setDeploymentMode(srv *Server, mode config.DeploymentMode) {
	cfg := srv.deps.CfgHolder.Clone()
	cfg.Deployment.Mode = string(mode)
	srv.deps.CfgHolder.Store(cfg)
}

// TestTheLiveFeedEndsWhenItsBrowserIsSignedOut: "Sign out all other sessions"
// ends the live feed of every browser it signs out, at the check before that
// feed's next update, and leaves the feed of the browser that asked. A
// browser signed out opens no other feed and approves no request.
func TestTheLiveFeedEndsWhenItsBrowserIsSignedOut(t *testing.T) {
	srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	a, b := console.signIn(t), console.signIn(t)
	feedA, feedB := console.open(t, a), console.open(t, b)
	feedA.hydrated(t)
	feedB.hydrated(t)

	console.signOutOthers(t, a)
	id := console.join(t, "a phone")
	feedB.requireEndsWithout(t, id)
	feedA.shows(t, id)

	console.requireRefused(t, b)
	if status, body := console.ask(t, http.MethodPost, "/api/pairing/"+id+"/approve", b); status != http.StatusUnauthorized {
		t.Errorf("an approval from the browser signed out = %d %q, want 401", status, body)
	}
}

// TestTheLiveFeedChecksItsSessionBeforeEachUpdate holds the feed's handler
// inside its opening snapshot, right after a flush, and signs its browser out
// there, so what ends the feed is the check in front of the very next update,
// with no ticker armed yet: held after its headers, the feed carries no byte
// at all, and held after its first update, that update alone. The other
// browser's sign-out answers while the feed is held, since the feed holds
// nothing of the credential store's between its checks.
func TestTheLiveFeedChecksItsSessionBeforeEachUpdate(t *testing.T) {
	for _, c := range []struct {
		name  string
		flush int
		sent  []string
	}{
		{"held after its headers", 1, nil},
		{"held after its first update", 2, feedSnapshot[:1]},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
			hold := holdFeedAt(c.flush)
			console := serveFeeds(t, srv, publicOrigin, hold.wrap)
			t.Cleanup(hold.letGo)
			a, b := console.signIn(t), console.signIn(t)
			feed := console.open(t, b)
			hold.wait(t)

			console.signOutOthers(t, a)
			hold.letGo()
			feed.requireEnds(t, "another update", func() bool { return len(feed.frames) > len(c.sent) })
			feed.requireSent(t, 0, c.sent...)
		})
	}
}

// TestTheLiveFeedChecksItsSessionBeforeEachHeartbeat: a feed with nothing new
// to send ends too, at the check before its next heartbeat. Another tab of
// its browser signs out once the first heartbeat has landed, and the feed
// carries nothing after it: its opening snapshot is every update it was sent,
// so no update's check can have ended it.
func TestTheLiveFeedChecksItsSessionBeforeEachHeartbeat(t *testing.T) {
	srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	session := console.signIn(t)
	feed := console.open(t, session)
	feed.until(t, "its first heartbeat", func() bool { return feed.heartbeats == 1 })

	if status, body := console.ask(t, http.MethodPost, "/logout", session); status != http.StatusOK {
		t.Fatalf("signing out in another tab = %d %q, want 200", status, body)
	}
	feed.requireEnds(t, "another heartbeat", func() bool { return feed.heartbeats > 1 })
	feed.requireSent(t, 1, feedSnapshot...)
	console.requireRefused(t, session)
}

// TestTheLiveFeedEndsWhenAnotherProcessSignsTheConsolesOut: a command run
// beside the bridge that signs every console out ends the live feeds. No
// request reaches the console between the command and the feed's end, so the
// feed's own check is what reads the sign-out from the credential file.
func TestTheLiveFeedEndsWhenAnotherProcessSignsTheConsolesOut(t *testing.T) {
	for _, cmd := range []elsewhere{resetDefault, signOutElsewhere} {
		t.Run(cmd.name, func(t *testing.T) {
			srv, _, _, path := newPublicTestServerAt(t, signInPassword)
			console := serveFeeds(t, srv, publicOrigin, nil)
			session := console.signIn(t)
			feed := console.open(t, session)
			feed.hydrated(t)

			cmd.run(t, path)
			feed.requireEndsWithout(t, console.join(t, "a phone"))
			console.requireRefused(t, session)
		})
	}
}

// TestTheLiveFeedEndsWhenTheCredentialStoreCannotBeRead: a file that cannot
// be read may hold a sign-out, so the feed ends at its next check, and the
// browser is answered 503 when it opens the feed again, as every request is.
// The store logs its one line for both and the feed adds none. The session is
// kept: once the file reads again, the same browser opens the feed.
func TestTheLiveFeedEndsWhenTheCredentialStoreCannotBeRead(t *testing.T) {
	srv, _, _, path := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	session := console.signIn(t)
	feed := console.open(t, session)
	feed.hydrated(t)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := loggingtest.Record(t)

	if err := os.WriteFile(path, []byte(`{"user": `), 0o600); err != nil {
		t.Fatal(err)
	}
	id := console.join(t, "a phone")
	feed.requireEndsWithout(t, id)
	status, body := console.ask(t, http.MethodGet, "/api/events", session)
	var refusal struct{ Error string }
	if status != http.StatusServiceUnavailable || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Error != "store_unreadable" {
		t.Errorf("opening the feed again = %d %q, want 503 store_unreadable", status, body)
	}
	if got := rec.Carrying(adminauth.ErrStoreUnreadable.Error()); len(got) != 1 {
		t.Errorf("%d lines say why the feed and the request were refused, want the store's one:\n%s",
			len(got), strings.Join(got, "\n"))
	}

	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	console.open(t, session).shows(t, id)
}

// TestTheLiveFeedEndsPastTheIdleLimit: an open page is no activity, so a
// session with none but the feed's checks reaches its idle limit under the
// feed. At the limit the feed goes on, and past it the feed ends.
func TestTheLiveFeedEndsPastTheIdleLimit(t *testing.T) {
	console, clock, _ := serveClockedFeeds(t)
	session := console.signIn(t)
	feed := console.open(t, session)
	feed.hydrated(t)

	clock.set(adminauth.SessionIdleTimeout)
	feed.shows(t, console.join(t, "a phone at the limit"))
	clock.set(adminauth.SessionIdleTimeout + 1)
	feed.requireEndsWithout(t, console.join(t, "a phone past the limit"))
	console.requireRefused(t, session)
}

// TestTheLiveFeedEndsPastTheSevenDayLimit: a session kept in use never idles
// out, and still ends seven days after its sign-in, its feed with it: at the
// limit the feed goes on, and past it the feed ends. The requests that keep
// it in use come 20 hours apart, the last of them 8 hours before the limit,
// so the idle limit is nowhere near either check.
func TestTheLiveFeedEndsPastTheSevenDayLimit(t *testing.T) {
	console, clock, _ := serveClockedFeeds(t)
	session := console.signIn(t)
	feed := console.open(t, session)
	feed.hydrated(t)

	const apart = 20 * time.Hour
	for at := apart; at < adminauth.SessionHardCap; at += apart {
		clock.set(at)
		if status, body := console.ask(t, http.MethodGet, "/api/stats", session); status != http.StatusOK {
			t.Fatalf("a request %v after the sign-in = %d %q, want 200", at, status, body)
		}
	}
	clock.set(adminauth.SessionHardCap)
	feed.shows(t, console.join(t, "a phone at the limit"))
	clock.set(adminauth.SessionHardCap + 1)
	feed.requireEndsWithout(t, console.join(t, "a phone past the limit"))
	console.requireRefused(t, session)
}

// TestTheLiveFeedEndsWithItsSessionWhateverTheModeBecomes: what admitted the
// request that opened the feed holds for the feed's whole life. Opened with a
// session, it goes on while that session stands and ends with it, after the
// console's mode has moved to one that asks for none.
func TestTheLiveFeedEndsWithItsSessionWhateverTheModeBecomes(t *testing.T) {
	srv, store, _, _ := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	session := console.signIn(t)
	feed := console.open(t, session)
	feed.hydrated(t)

	setDeploymentMode(srv, config.DeploymentModeLoopback)
	feed.shows(t, console.join(t, "a phone"))
	store.DeleteSession(session)
	feed.requireEndsWithout(t, console.join(t, "another phone"))
}

// TestTheLiveFeedGoesOnWhereItsSessionDoes: a change of the credential file
// that signs no browser out ends no feed: a password reset that keeps the
// sessions, and a file that is not there, which holds no sign-out.
func TestTheLiveFeedGoesOnWhereItsSessionDoes(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, path string)
	}{
		{resetKeeping.name, resetKeeping.run},
		{"the credential file is missing", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _, path := newPublicTestServerAt(t, signInPassword)
			console := serveFeeds(t, srv, publicOrigin, nil)
			feed := console.open(t, console.signIn(t))
			feed.hydrated(t)

			c.change(t, path)
			feed.shows(t, console.join(t, "a phone"))
		})
	}
}

// savedSession is session's record in the credential file at path, read from
// the file itself: a lookup through a store could date it.
func savedSession(t *testing.T, path, session string) adminauth.Session {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Sessions map[string]adminauth.Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(session))
	saved, ok := file.Sessions[hex.EncodeToString(digest[:])]
	if !ok {
		t.Fatalf("the credential file holds no record of the session among its %d", len(file.Sessions))
	}
	return saved
}

// TestTheLiveFeedsChecksAreNoActivity: an open page does not keep its session
// in use. An hour after the feed was opened, past an update and a heartbeat
// whose checks passed, the session is still dated by the request that opened
// the feed; a request of the browser's own dates it anew.
func TestTheLiveFeedsChecksAreNoActivity(t *testing.T) {
	console, clock, path := serveClockedFeeds(t)
	session := console.signIn(t)
	requireDated := func(what string, past time.Duration) {
		t.Helper()
		if err := console.srv.deps.AdminAuth.FlushSessions(); err != nil {
			t.Fatal(err)
		}
		if got, want := savedSession(t, path, session).LastUsedAt, clock.start.Add(past); !got.Equal(want) {
			t.Errorf("after %s the session is saved as last used at %v, want %v", what, got, want)
		}
	}

	clock.set(time.Minute)
	feed := console.open(t, session)
	feed.hydrated(t)
	requireDated("the request that opened the feed", time.Minute)

	clock.set(time.Hour)
	feed.shows(t, console.join(t, "a phone"))
	_, beats := feed.sent()
	feed.until(t, "another heartbeat", func() bool { return feed.heartbeats > beats })
	requireDated("the feed's checks", time.Minute)

	if status, body := console.ask(t, http.MethodGet, "/api/stats", session); status != http.StatusOK {
		t.Fatalf("a request of the browser's own = %d %q, want 200", status, body)
	}
	requireDated("a request of the browser's own", time.Hour)
}

// TestALiveFeedOpenedWithoutASessionNeverLooksAtOne: the loopback and the
// home-network consoles ask nobody to sign in, and a feed opened there asks
// nothing about a session either, over a credential file that does not read
// and with a cookie that names no session. It goes on so once the console's
// mode has moved to the one that asks, where a request made then is refused.
func TestALiveFeedOpenedWithoutASessionNeverLooksAtOne(t *testing.T) {
	lan := testLANPolicy(t, testLANAddr, testLANNet, 7789, "")
	for _, c := range []struct {
		name string
		wrap func(http.Handler) http.Handler
	}{
		{"the loopback console", nil},
		{"the home-network console", func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = onLAN(r, lan)
				r.RemoteAddr, r.Host = testLANPeer, testLANHost
				next.ServeHTTP(w, r)
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			path := filepath.Join(t.TempDir(), "adminauth.json")
			store, err := adminauth.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"user": `), 0o600); err != nil {
				t.Fatal(err)
			}
			srv.deps.AdminAuth = store
			console := serveFeeds(t, srv, "", c.wrap)
			feed := console.open(t, "no-session")
			feed.hydrated(t)
			feed.shows(t, console.join(t, "a phone"))

			setDeploymentMode(srv, config.DeploymentModePublic)
			if status, body := console.ask(t, http.MethodGet, "/api/events", "no-session"); status != http.StatusServiceUnavailable {
				t.Fatalf("a feed opened once the mode asks for a session = %d %q, want 503", status, body)
			}
			feed.shows(t, console.join(t, "another phone"))
		})
	}
}

// TestTheLiveFeedOpensOnlyWhereThePublicConsoleDoes: the refusals in front of
// a feed are the console's own. A browser with no session is asked to sign
// in, a page of another origin is told so, and a public console with no
// credential store opens for nobody.
func TestTheLiveFeedOpensOnlyWhereThePublicConsoleDoes(t *testing.T) {
	srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	session := console.signIn(t)
	console.requireRefused(t, "")
	console.origin = "https://elsewhere.example"
	if status, body := console.ask(t, http.MethodGet, "/api/events", session); status != http.StatusForbidden || !strings.Contains(body, errCodeCrossOrigin) {
		t.Errorf("a feed opened from another origin = %d %q, want 403 %s", status, body, errCodeCrossOrigin)
	}

	srv, _, _, _ = newPublicTestServerAt(t, signInPassword)
	srv.deps.AdminAuth = nil
	console = serveFeeds(t, srv, publicOrigin, nil)
	if status, body := console.ask(t, http.MethodGet, "/api/events", session); status != http.StatusServiceUnavailable {
		t.Errorf("a feed opened over no credential store = %d %q, want 503", status, body)
	}
}

// TestALiveFeedOpenedWithASessionCarriesTheWholeSnapshot: its checks take
// nothing from what the feed opens with, every kind of update once and in
// order, no request to pair as an empty list and never as null. A request
// then sends that one kind of update alone, since nothing else changed.
func TestALiveFeedOpenedWithASessionCarriesTheWholeSnapshot(t *testing.T) {
	srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
	console := serveFeeds(t, srv, publicOrigin, nil)
	feed := console.open(t, console.signIn(t))
	feed.hydrated(t)
	feed.requireSent(t, 0, feedSnapshot...)
	feed.shows(t, console.join(t, "a phone"))

	frames, _ := feed.sent()
	if got := frames[slices.Index(feedSnapshot, "pairing")].data; got != "[]" {
		t.Errorf("with no request to pair the feed opens with %q, want an empty list", got)
	}
	for _, sent := range frames[len(feedSnapshot):] {
		if sent.event != "pairing" {
			t.Errorf("a request to pair sent the feed another %s update", sent.event)
		}
	}
}

// TestTheLiveFeedEndsWithItsBrowserAndWithTheConsole: a browser that goes
// away ends its own feed's handler and no other's, and a console that stops
// ends the feeds still open as whole responses.
func TestTheLiveFeedEndsWithItsBrowserAndWithTheConsole(t *testing.T) {
	srv, _, _, _ := newPublicTestServerAt(t, signInPassword)
	returned := make(chan struct{}, 2)
	console := serveFeeds(t, srv, publicOrigin, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			if r.URL.Path == "/api/events" {
				returned <- struct{}{}
			}
		})
	})
	session := console.signIn(t)
	leaving, staying := console.open(t, session), console.open(t, session)
	leaving.hydrated(t)
	staying.hydrated(t)

	leaving.cancel()
	select {
	case <-returned:
	case <-time.After(feedWait):
		t.Fatalf("the feed's handler did not return within %v of its browser going away", feedWait)
	}
	staying.shows(t, console.join(t, "a phone"))

	console.stop()
	staying.requireEnds(t, "nothing", func() bool { return false })
}

// TestALiveFeedThatCannotAskAboutItsSessionSendsNothing drives the feed's
// handler itself, since the middleware lets no request in on a session
// without a cookie and a store to ask: marked as let in on one, and missing
// either, the feed ends at its first check.
func TestALiveFeedThatCannotAskAboutItsSessionSendsNothing(t *testing.T) {
	for _, c := range []struct {
		name          string
		cookie, store bool
	}{
		{"no cookie", false, true},
		{"no credential store", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, store, _ := newPublicTestServer(t, signInPassword)
			ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), sessionAdmittedKey{}, true), feedWait)
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/events", nil)
			if c.cookie {
				r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: signIn(t, store)})
			}
			if !c.store {
				srv.deps.AdminAuth = nil
			}
			w := httptest.NewRecorder()
			srv.apiEvents(w, r)
			if ctx.Err() != nil || w.Body.Len() != 0 {
				t.Errorf("the feed carried %q and ran past its first check: %t, want it ended there with nothing sent",
					w.Body, ctx.Err() != nil)
			}
		})
	}
}
