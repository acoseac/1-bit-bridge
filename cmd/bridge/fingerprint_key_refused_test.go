package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// What a fingerprint pass does once AcoustID refuses the key (backlog B1824):
// it marks no song as unmatched, ends there, still queues again what it had
// matched before, logs one warning, and says so on the Jobs page. Once the key
// is right, the songs are looked up again.

// The keys these tests' AcoustID is asked with, and its three refusals, which
// all come as an HTTP 400.
const (
	wrongKey = "wrong-key"
	rightKey = "right-key"

	refusedKeyAnswer      = `{"status":"error","error":{"code":4,"message":"invalid API key"}}`
	refusedUserKeyAnswer  = `{"status":"error","error":{"code":6,"message":"invalid user API key"}}`
	userKeyRequiredAnswer = `{"status":"error","error":{"code":21,"message":"user key required"}}`
)

// keyRefusedLine is the one line a pass logs when AcoustID refuses the key.
const keyRefusedLine = "fingerprint: AcoustID refused the key; the pass ends here"

// keyedSweep is a fingerprint sweeper whose key changes between passes, as a
// save on the Settings page changes it. One sweeper and one cache run every
// pass of a case.
type keyedSweep struct {
	*sweepSwitchFixture
	key     atomic.Value // the application key in the settings, a string
	decodes atomic.Int64
	mu      sync.Mutex
	sent    []string // each lookup sent, as "song key"
}

// newKeyedSweep is newSweepSwitchFixture over an AcoustID answering with
// answer, a wrong key in its settings. A song's fingerprint is its name, so a
// lookup says which song it is for (songOf).
func newKeyedSweep(t *testing.T, answer http.HandlerFunc, songs ...string) *keyedSweep {
	t.Helper()
	k := &keyedSweep{sweepSwitchFixture: newSweepSwitchFixture(t, songs...)}
	k.key.Store(wrongKey)
	k.acoustid = newSwitchCounter(t, answer)
	k.through(k.acoustid.srv.Client().Transport)
	k.sweeper.compute = k.decode
	return k
}

// decode stands in for fpcalc and counts its runs.
func (k *keyedSweep) decode(_ context.Context, abs string, _ time.Duration) (acoustid.Fingerprint, error) {
	k.decodes.Add(1)
	return acoustid.Fingerprint{Value: filepath.Base(abs), Duration: switchDuration, DistinctB64: 40}, nil
}

// through sends the sweep's lookups to its AcoustID over rt, and keeps each on
// its way out: the key is a header, which the server's log of URLs lacks.
func (k *keyedSweep) through(rt http.RoundTripper) {
	kept := answeredBy(func(req *http.Request) (*http.Response, error) {
		k.mu.Lock()
		k.sent = append(k.sent, songOf(req)+" "+keyOf(req))
		k.mu.Unlock()
		return rt.RoundTrip(req)
	})
	k.sweeper.client = acoustid.NewClient(k.acoustid.srv.URL, "", "ua", &http.Client{Transport: kept}, onSwitches).
		WithLiveKeys(func() acoustid.Keys { return acoustid.Keys{App: k.key.Load().(string)} })
}

// songOf and keyOf are the song a lookup is for and the application key it
// carries.
func songOf(r *http.Request) string { return r.URL.Query().Get("fingerprint") }
func keyOf(r *http.Request) string  { return r.Header.Get("Acoustid-App-Key") }

// refusingTheWrongKey answers as AcoustID does: a match for the right key, and
// refusal with status for any other.
func refusingTheWrongKey(status int, refusal string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if keyOf(r) == rightKey {
			_, _ = io.WriteString(w, switchAcoustIDMatch)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, refusal)
	}
}

// asked is every lookup so far as "song key", in the order they were sent.
func (k *keyedSweep) asked(t *testing.T) []string {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.sent)
}

// passResult is what a pass records, read from its JSON as the Jobs page reads
// it.
type passResult struct {
	Candidates int    `json:"candidates"`
	Resolved   int    `json:"resolved"`
	Requeued   int    `json:"requeued"`
	KeyRefused string `json:"keyRefused"`
}

// pass runs one pass to its end and returns what it recorded.
func (k *keyedSweep) pass(t *testing.T) passResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	counts := k.sweeper.sweep(ctx)
	if ctx.Err() != nil {
		t.Fatal("the pass did not end within a minute")
	}
	if counts == nil {
		t.Fatal("the pass recorded nothing, as one that was shut down does")
	}
	var got passResult
	readBack(t, counts, &got)
	return got
}

// readBack reads v's JSON into out.
func readBack(t *testing.T, v, out any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

// What a pass can leave behind for a song.
const (
	keptNothing = "nothing"
	// keptInMemory holds the song out of every later pass until a restart.
	keptInMemory = "an answer in memory alone"
	keptNoMatch  = "a no-match in memory and in the store"
	keptMatch    = "a match, recorded and queued again"
)

// kept says what the passes so far left behind for song.
func (k *keyedSweep) kept(t *testing.T, song string) string {
	t.Helper()
	tr, err := k.store.GetTrack(context.Background(), song)
	if err != nil {
		t.Fatal(err)
	}
	held, inMemory := k.sweeper.cache.Get(acoustid.Key{Path: song, Size: tr.Size, MTimeNS: tr.ModTime.UnixNano()})
	noMatches, matches := k.verdicts(t)
	noMatch, recorded, queued := slices.Contains(noMatches, song), slices.Contains(matches, song), k.requeued(t, song)
	switch {
	case held.Matched && recorded && queued && !noMatch:
		return keptMatch
	case inMemory && !held.Matched && noMatch && !recorded && !queued:
		return keptNoMatch
	case inMemory && !held.Matched && !noMatch && !recorded && !queued:
		return keptInMemory
	case !inMemory && !noMatch && !recorded && !queued:
		return keptNothing
	}
	return fmt.Sprintf("a mix: in memory %v (a match %v), no-match stored %v, match recorded %v, queued again %v",
		inMemory, held.Matched, noMatch, recorded, queued)
}

// wantKept fails the test for each song of which want says otherwise.
func (k *keyedSweep) wantKept(t *testing.T, when string, want map[string]string) {
	t.Helper()
	for song, kept := range want {
		if got := k.kept(t, song); got != kept {
			t.Errorf("%s, %s: kept %s, want %s", when, song, got, kept)
		}
	}
}

// wantAsked fails the test unless AcoustID heard exactly these lookups.
func (k *keyedSweep) wantAsked(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := k.asked(t); !slices.Equal(got, want) {
		t.Errorf("%s, AcoustID was asked for %q, want %q", when, got, want)
	}
}

// TestARefusedKeyMarksNoSongAsUnmatched: when AcoustID refuses the key, however
// the refusal comes, the pass keeps nothing for the song it asked about. The
// first pass with the right key then asks again, matches the song and queues it
// again. Until backlog B1824 the refusal was kept in memory as "no match", and
// the song was skipped until a restart or "Retry missing".
func TestARefusedKeyMarksNoSongAsUnmatched(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		answer     string
		keyRefused string
		reason     string
	}{
		{"HTTP 400, code 4", http.StatusBadRequest, refusedKeyAnswer, "invalid", "wrong application key (code 4)"},
		{"HTTP 400, code 6", http.StatusBadRequest, refusedUserKeyAnswer, "user_key_invalid", "wrong user key (code 6)"},
		{"HTTP 400, code 21", http.StatusBadRequest, userKeyRequiredAnswer, "user_key_required", "a user key is required (code 21)"},
		{"HTTP 400, code 4, in a long answer", http.StatusBadRequest,
			`{"status":"error","error":{"message":"` + strings.Repeat("client="+wrongKey+" ", 200) + `","code":4}}`,
			"invalid", "wrong application key (code 4)"},
		{"HTTP 200, code 4", http.StatusOK, refusedKeyAnswer, "invalid", "wrong application key (code 4)"},
		{"a bare 401", http.StatusUnauthorized, "", "invalid", "HTTP 401"},
		{"a bare 403", http.StatusForbidden, "", "invalid", "HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			k := newKeyedSweep(t, refusingTheWrongKey(tc.status, tc.answer), "a.flac")

			if got, want := k.pass(t), (passResult{Candidates: 1, KeyRefused: tc.keyRefused}); got != want {
				t.Errorf("the pass with the wrong key recorded %+v, want %+v", got, want)
			}
			k.wantAsked(t, "with the wrong key", "a.flac "+wrongKey)
			k.wantKept(t, "with the wrong key", map[string]string{"a.flac": keptNothing})
			if lines := rec.Failures(); len(lines) != 1 || !strings.Contains(lines[0], keyRefusedLine) || !strings.Contains(lines[0], tc.reason) {
				t.Errorf("the pass logged, want one line, %q with %q:\n%s", keyRefusedLine, tc.reason, strings.Join(lines, "\n"))
			}

			k.key.Store(rightKey)
			if got, want := k.pass(t), (passResult{Candidates: 1, Resolved: 1, Requeued: 1}); got != want {
				t.Errorf("the pass with the right key recorded %+v, want %+v", got, want)
			}
			k.wantAsked(t, "with the right key", "a.flac "+wrongKey, "a.flac "+rightKey)
			k.wantKept(t, "with the right key", map[string]string{"a.flac": keptMatch})
		})
	}
}

// TestTheFirstRefusalOfTheKeyEndsThePass: each further song would be read whole
// and refused too, so no worker takes another song once one was refused. Of
// five songs, one worker reads and asks for one, and three workers for at most
// one each.
func TestTheFirstRefusalOfTheKeyEndsThePass(t *testing.T) {
	songs := []string{"a.flac", "b.flac", "c.flac", "d.flac", "e.flac"}
	for _, workers := range []int{1, 3} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			k := newKeyedSweep(t, refusingTheWrongKey(http.StatusBadRequest, refusedKeyAnswer), songs...)
			k.sweeper.workers = workers
			if got, want := k.pass(t), (passResult{Candidates: len(songs), KeyRefused: "invalid"}); got != want {
				t.Errorf("the pass recorded %+v, want %+v", got, want)
			}
			if asked := k.asked(t); len(asked) < 1 || len(asked) > workers {
				t.Errorf("AcoustID was asked %d time(s), want at most one a worker: %q", len(asked), asked)
			}
			if n := int(k.decodes.Load()); n < 1 || n > workers {
				t.Errorf("the pass read %d song(s), want at most one a worker", n)
			}
			for _, song := range songs {
				k.wantKept(t, "after the refusal", map[string]string{song: keptNothing})
			}
		})
	}
}

// stopGate holds one song's step until the other song's refusal has stopped the
// pass, and keeps that other song waiting until the step is held. Every wait is
// bounded, and one that ran out is kept for the test to report, since a step
// runs on a worker's goroutine or the server's.
type stopGate struct {
	mu      sync.Mutex
	song    string // the song held: the first to come
	holding chan struct{}
	ranOut  atomic.Bool
}

const stopGateWait = 10 * time.Second

func newStopGate() *stopGate { return &stopGate{holding: make(chan struct{})} }

// claim makes song the one held if none is, and says whether it did.
func (g *stopGate) claim(song string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.song != "" {
		return false
	}
	g.song = song
	return true
}

// held is the song held.
func (g *stopGate) held() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.song
}

// hold keeps the claimed song's step where it is until stopped closes.
func (g *stopGate) hold(stopped <-chan struct{}) {
	close(g.holding)
	g.await(stopped)
}

// await waits for ch, and keeps that it never came.
func (g *stopGate) await(ch <-chan struct{}) {
	select {
	case <-ch:
	case <-time.After(stopGateWait):
		g.ranOut.Store(true)
	}
}

// answeredThenHeld is a transport that has the claimed song's whole answer in
// hand before it holds it, so the stop finds the answer complete.
type answeredThenHeld struct {
	base http.RoundTripper
	gate *stopGate
}

func (a *answeredThenHeld) RoundTrip(req *http.Request) (*http.Response, error) {
	mine := a.gate.claim(songOf(req))
	if !mine {
		a.gate.await(a.gate.holding)
	}
	resp, err := a.base.RoundTrip(req)
	if err != nil || !mine {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	a.gate.hold(req.Context().Done())
	return resp, nil
}

// TestARefusedKeyStopsWhatIsUnderWay: with two workers, one song's step is held
// until the other song's refusal has stopped the pass. A decode or a lookup
// under way ends as at a shutdown, with nothing kept or logged for it. A match
// AcoustID had already answered in full is either recorded and queued again or
// not kept at all: kept in memory alone, it would hold its song out of every
// later pass. The next pass looks up exactly the songs nothing was kept for.
func TestARefusedKeyStopsWhatIsUnderWay(t *testing.T) {
	songs := []string{"a.flac", "b.flac"}
	for _, tc := range []struct {
		name  string
		park  func(k *keyedSweep, g *stopGate)
		kept  []string // what may be left behind for the song held
		asked int      // the lookups of the pass
	}{
		{
			name: "a decode",
			park: func(k *keyedSweep, g *stopGate) {
				k.sweeper.compute = func(ctx context.Context, abs string, length time.Duration) (acoustid.Fingerprint, error) {
					if g.claim(filepath.Base(abs)) {
						g.hold(ctx.Done())
					} else {
						g.await(g.holding)
					}
					if err := ctx.Err(); err != nil {
						return acoustid.Fingerprint{}, err
					}
					return k.decode(ctx, abs, length)
				}
			},
			kept: []string{keptNothing}, asked: 1,
		},
		{
			name: "a lookup on the wire",
			park: func(k *keyedSweep, g *stopGate) {
				k.acoustid.setHold(func(r *http.Request) {
					if g.claim(songOf(r)) {
						g.hold(r.Context().Done())
					} else {
						g.await(g.holding)
					}
				})
			},
			kept: []string{keptNothing}, asked: 2,
		},
		{
			name: "a lookup already answered",
			park: func(k *keyedSweep, g *stopGate) {
				k.through(&answeredThenHeld{base: k.acoustid.srv.Client().Transport, gate: g})
			},
			kept: []string{keptMatch, keptNothing}, asked: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			g := newStopGate()
			refuse := refusingTheWrongKey(http.StatusBadRequest, refusedKeyAnswer)
			k := newKeyedSweep(t, func(w http.ResponseWriter, r *http.Request) {
				if songOf(r) == g.held() {
					_, _ = io.WriteString(w, switchAcoustIDMatch)
					return
				}
				refuse(w, r)
			}, songs...)
			k.sweeper.workers = 2
			tc.park(k, g)

			got := k.pass(t)
			if g.ranOut.Load() {
				t.Fatalf("the refusal of the key did not reach the step held within %v", stopGateWait)
			}
			held := g.held()
			refused := songs[1-slices.Index(songs, held)]
			left := k.kept(t, held)
			if !slices.Contains(tc.kept, left) {
				t.Errorf("the song whose step was stopped: kept %s, want one of %q", left, tc.kept)
			}
			k.wantKept(t, "refused", map[string]string{refused: keptNothing})
			want := passResult{Candidates: 2, KeyRefused: "invalid"}
			if left == keptMatch {
				want.Resolved, want.Requeued = 1, 1
			}
			if got != want {
				t.Errorf("the pass recorded %+v, want %+v", got, want)
			}
			first := k.asked(t)
			if len(first) != tc.asked {
				t.Errorf("AcoustID was asked for %q, want %d lookup(s)", first, tc.asked)
			}
			if lines := rec.Failures(); len(lines) != 1 || !strings.Contains(lines[0], keyRefusedLine) {
				t.Errorf("the pass logged, want the refusal's line alone:\n%s", strings.Join(lines, "\n"))
			}

			k.key.Store(rightKey)
			k.pass(t)
			offered := []string{refused + " " + rightKey}
			if left == keptNothing {
				offered = append(offered, held+" "+rightKey)
			}
			again := k.asked(t)[len(first):]
			slices.Sort(again)
			slices.Sort(offered)
			if !slices.Equal(again, offered) {
				t.Errorf("the next pass asked for %q, want %q", again, offered)
			}
			k.wantKept(t, "with the right key", map[string]string{held: keptMatch, refused: keptMatch})
		})
	}
}

// answeredBy is an AcoustID with no network in between.
type answeredBy func(*http.Request) (*http.Response, error)

func (f answeredBy) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestAWorkerThePassGaveUpOnKeepsNoMatch: a pass the key ended waits
// sweeperDrainGrace for its workers. One that comes back within it hands its
// match to the pass, which queues the song again. One that comes back after it
// finds the pass gone and keeps nothing: a match left in memory, which no pass
// queues again, would hold its song out of every later one. What a newer pass
// has kept for the song by then stays as it is. The rows differ in when the
// worker comes back, on synctest's clock, and in that newer pass.
func TestAWorkerThePassGaveUpOnKeepsNoMatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		back time.Duration // when the matched worker comes back
		kept int           // the matches the pass returns, and what stays in memory
		next bool          // a newer pass matched the song before that
	}{
		{"within the grace", sweeperDrainGrace / 2, 1, false},
		{"after the grace", 2 * sweeperDrainGrace, 0, false},
		{"after the grace and a newer pass", 2 * sweeperDrainGrace, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asked atomic.Int64
				var matched atomic.Bool // the match has been read to its end
				back := make(chan struct{})
				acoustID := answeredBy(func(req *http.Request) (*http.Response, error) {
					if asked.Add(1) > 1 {
						return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Request: req,
							Body: io.NopCloser(strings.NewReader(refusedKeyAnswer))}, nil
					}
					match := io.NopCloser(strings.NewReader(switchAcoustIDMatch))
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req,
						Body: &bodyEOFHook{ReadCloser: match, at: func() { matched.Store(true) }}}, nil
				})
				// The client asks its switch once it has read an answer: the
				// worker with the match stays in that ask until back closes.
				on := func() bool {
					if matched.CompareAndSwap(true, false) {
						<-back
					}
					return true
				}
				s := &fingerprintSweeper{
					client:  acoustid.NewClient("http://acoustid.test", "k", "ua", &http.Client{Transport: acoustID}, enrichgate.Enrichment(on)),
					cache:   acoustid.NewCache(16),
					workers: 2,
					compute: func(context.Context, string, time.Duration) (acoustid.Fingerprint, error) {
						return acoustid.Fingerprint{Value: "AQABz0mUaEkSRZEG", Duration: switchDuration, DistinctB64: 40}, nil
					},
				}
				song := func(name string) candidate {
					return candidate{path: name, absPath: name, size: 5, mtimeNS: 1, durationS: switchDuration, artist: "Some Artist"}
				}

				newer := acoustid.Decision{AcoustID: "the newer pass's"}
				time.AfterFunc(tc.back, func() {
					if tc.next {
						// Both songs, since either worker may have had the match.
						for _, path := range []string{"a.flac", "b.flac"} {
							s.cache.Set(acoustid.Key{Path: path, Size: 5, MTimeNS: 1}, acoustid.Outcome{Matched: true, Decision: newer})
						}
					}
					close(back)
				})
				matches, stopped := s.fingerprintAll(context.Background(), []candidate{song("a.flac"), song("b.flac")})
				if _, refused := acoustid.KeyRefusal(stopped); !refused {
					t.Errorf("the pass ended on %v, want the refusal of the key", stopped)
				}
				if len(matches) != tc.kept {
					t.Errorf("the pass returned %d match(es), want %d", len(matches), tc.kept)
				}
				time.Sleep(2 * tc.back)
				synctest.Wait()
				if tc.next {
					for _, path := range []string{"a.flac", "b.flac"} {
						if got, _ := s.cache.LookupPath(path); got.AcoustID != newer.AcoustID {
							t.Errorf("%s is kept as %q once the worker is back, want what the newer pass kept", path, got.AcoustID)
						}
					}
					return
				}
				if n := s.cache.Len(); n != tc.kept {
					t.Errorf("%d song(s) in memory once the worker is back, want %d", n, tc.kept)
				}
			})
		})
	}
}

// TestARateLimitOutlivesTheRefusalThatEndedThePass: one worker is told to wait
// while another's key is refused. The pass ends on the refusal, and the next one
// still waits as long as AcoustID asked.
func TestARateLimitOutlivesTheRefusalThatEndedThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const advice = 2 * time.Minute
		var asked atomic.Int64
		acoustID := answeredBy(func(req *http.Request) (*http.Response, error) {
			if asked.Add(1) > 1 {
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Request: req,
					Body: io.NopCloser(strings.NewReader(refusedKeyAnswer))}, nil
			}
			// The rate limit's body ends once the refusal has stopped the pass.
			limited := io.NopCloser(strings.NewReader("slow down"))
			return &http.Response{StatusCode: http.StatusTooManyRequests, Request: req,
				Header: http.Header{"Retry-After": {strconv.Itoa(int(advice / time.Second))}},
				Body:   &bodyEOFHook{ReadCloser: limited, at: func() { <-req.Context().Done() }}}, nil
		})
		s := &fingerprintSweeper{
			client:  acoustid.NewClient("http://acoustid.test", "k", "ua", &http.Client{Transport: acoustID}, onSwitches),
			cache:   acoustid.NewCache(16),
			workers: 2,
			compute: func(context.Context, string, time.Duration) (acoustid.Fingerprint, error) {
				return acoustid.Fingerprint{Value: "AQABz0mUaEkSRZEG", Duration: switchDuration, DistinctB64: 40}, nil
			},
		}
		song := func(name string) candidate {
			return candidate{path: name, absPath: name, size: 5, mtimeNS: 1, durationS: switchDuration, artist: "Some Artist"}
		}
		began := time.Now()
		_, stopped := s.fingerprintAll(context.Background(), []candidate{song("a.flac"), song("b.flac")})
		if _, refused := acoustid.KeyRefusal(stopped); !refused {
			t.Fatalf("the pass ended on %v, want the refusal of the key", stopped)
		}
		synctest.Wait()
		s.awaitPause(context.Background())
		if waited := time.Since(began); waited < advice {
			t.Errorf("the next pass may ask again after %v, want the %v AcoustID asked for", waited, advice)
		}
	})
}

// TestAPassTheKeyEndedKeepsWhatItHadLearnt: what AcoustID said of a song before
// it refused the key stands. A match is recorded and queued again as at the end
// of any pass, a clean no-match stays stored, and the next pass asks about the
// refused song alone.
func TestAPassTheKeyEndedKeepsWhatItHadLearnt(t *testing.T) {
	for _, tc := range []struct {
		name, answer, kept string
		resolved           int
	}{
		{"a match", switchAcoustIDMatch, keptMatch, 1},
		{"a clean no-match", switchAcoustIDNoMatch, keptNoMatch, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refuse := refusingTheWrongKey(http.StatusBadRequest, refusedKeyAnswer)
			k := newKeyedSweep(t, func(w http.ResponseWriter, r *http.Request) {
				if songOf(r) == "a.flac" {
					_, _ = io.WriteString(w, tc.answer)
					return
				}
				refuse(w, r)
			}, "a.flac", "b.flac")
			want := passResult{Candidates: 2, Resolved: tc.resolved, Requeued: tc.resolved, KeyRefused: "invalid"}
			if got := k.pass(t); got != want {
				t.Errorf("the pass the key ended recorded %+v, want %+v", got, want)
			}
			k.wantAsked(t, "in the pass the key ended", "a.flac "+wrongKey, "b.flac "+wrongKey)
			k.wantKept(t, "after the refusal", map[string]string{"a.flac": tc.kept, "b.flac": keptNothing})

			k.key.Store(rightKey)
			if got, want := k.pass(t), (passResult{Candidates: 1, Resolved: 1, Requeued: 1}); got != want {
				t.Errorf("the next pass recorded %+v, want %+v", got, want)
			}
			k.wantAsked(t, "after the next pass", "a.flac "+wrongKey, "b.flac "+wrongKey, "b.flac "+rightKey)
			k.wantKept(t, "with the right key", map[string]string{"a.flac": tc.kept, "b.flac": keptMatch})
		})
	}
}

// TestOnlyARefusedKeyEndsAPass: after every other answer the pass goes on to its
// next song, and keeps what it kept before. AcoustID's word on the song itself,
// a fingerprint it cannot read or does not know, is kept, and a changed key does
// not ask again. A rate limit or a server's own failure keeps nothing, even
// where its status or its code is a refusal's.
func TestOnlyARefusedKeyEndsAPass(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		answer     string
		kept       string
	}{
		{"HTTP 400, code 3", http.StatusBadRequest, "",
			`{"status":"error","error":{"code":3,"message":"invalid fingerprint"}}`, keptInMemory},
		{"a clean no-match", http.StatusOK, "", switchAcoustIDNoMatch, keptNoMatch},
		{"HTTP 429", http.StatusTooManyRequests, "", "", keptNothing},
		{"HTTP 503", http.StatusServiceUnavailable, "", "", keptNothing},
		{"HTTP 200, code 5", http.StatusOK, "",
			`{"status":"error","error":{"code":5,"message":"internal error"}}`, keptNothing},
		{"HTTP 200, code 14", http.StatusOK, "",
			`{"status":"error","error":{"code":14,"message":"rate limit exceeded"}}`, keptNothing},
		{"HTTP 401 with a Retry-After", http.StatusUnauthorized, "1", "", keptNothing},
		{"HTTP 400, code 4, with a Retry-After", http.StatusBadRequest, "1", refusedKeyAnswer, keptNothing},
		{"HTTP 503, code 4", http.StatusServiceUnavailable, "", refusedKeyAnswer, keptNothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKeyedSweep(t, func(w http.ResponseWriter, r *http.Request) {
				if songOf(r) != "a.flac" || keyOf(r) == rightKey {
					_, _ = io.WriteString(w, switchAcoustIDMatch)
					return
				}
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.answer)
			}, "a.flac", "b.flac")
			if got, want := k.pass(t), (passResult{Candidates: 2, Resolved: 1, Requeued: 1}); got != want {
				t.Errorf("the pass recorded %+v, want %+v", got, want)
			}
			asked := []string{"a.flac " + wrongKey, "b.flac " + wrongKey}
			k.wantAsked(t, "in the first pass", asked...)
			k.wantKept(t, "after the first pass", map[string]string{"a.flac": tc.kept, "b.flac": keptMatch})

			k.key.Store(rightKey)
			k.pass(t)
			kept := tc.kept
			if kept == keptNothing {
				asked, kept = append(asked, "a.flac "+rightKey), keptMatch
			}
			k.wantAsked(t, "after the next pass", asked...)
			k.wantKept(t, "after the next pass", map[string]string{"a.flac": kept, "b.flac": keptMatch})
		})
	}
}

// TestARefusedKeyIsLoggedOnceWithoutTheKeyOrTheURL: a pass logs one warning for
// a refused key, whatever its workers had under way, in words of the bridge's
// own. The answer's text could repeat the key or the URL, so it reaches no line
// at any level.
func TestARefusedKeyIsLoggedOnceWithoutTheKeyOrTheURL(t *testing.T) {
	rec := loggingtest.Record(t)
	k := newKeyedSweep(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"status":"error","error":{"code":4,"message":"invalid API key %s in http://%s%s"}}`,
			keyOf(r), r.Host, r.URL.RequestURI())
	}, "a.flac", "b.flac", "c.flac", "d.flac", "e.flac")
	k.sweeper.workers = 3
	k.pass(t)
	if lines := rec.Failures(); len(lines) != 1 || !strings.Contains(lines[0], keyRefusedLine) ||
		!strings.Contains(lines[0], "wrong application key (code 4)") {
		t.Errorf("the pass logged, want one line, %q with why:\n%s", keyRefusedLine, strings.Join(lines, "\n"))
	}
	if lines := rec.Carrying(wrongKey, k.acoustid.srv.URL, "/lookup?"); len(lines) != 0 {
		t.Errorf("the key or the URL reached the log:\n%s", strings.Join(lines, "\n"))
	}
}

// TestTheJobsCardSaysTheKeyWasRefusedUntilACleanPass runs the sweeper's loop:
// the card carries the refusal after the pass it ended, and the counts alone
// again once "Sweep now" with the right key has run a pass to its end.
func TestTheJobsCardSaysTheKeyWasRefusedUntilACleanPass(t *testing.T) {
	k := newKeyedSweep(t, refusingTheWrongKey(http.StatusBadRequest, userKeyRequiredAnswer), "a.flac")
	status := &sweepStatus[admin.FingerprintSweepCounts]{}
	card := func() passResult {
		var state struct {
			Last passResult `json:"last"`
		}
		readBack(t, fingerprintStateClosure(alwaysOn, alwaysOn, nil, status)(), &state)
		return state.Last
	}
	sweepNow := make(chan struct{}, 1)
	runSwitchSweeper(t, k.sweeper, alwaysOn, alwaysOn, sweepNow, status)
	sweepEnded(t, status)
	if got, want := card(), (passResult{Candidates: 1, KeyRefused: "user_key_required"}); got != want {
		t.Errorf("after the pass the key ended the card carries %+v, want %+v", got, want)
	}

	k.key.Store(rightKey)
	sweepNow <- struct{}{}
	want := passResult{Candidates: 1, Resolved: 1, Requeued: 1}
	eventually(t, func() bool { return card() == want }, "the card to carry the counts of a pass with the right key")
	k.wantKept(t, "with the right key", map[string]string{"a.flac": keptMatch})
}
