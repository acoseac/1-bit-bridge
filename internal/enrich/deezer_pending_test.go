package enrich

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The portrait lookups a stamp could not make, fetched once Deezer can answer
// (backlog B761): a rig whose MusicBrainz names artists by their tags, whose
// Deezer answers each name from a script, with a clock the test moves and a
// store the test reopens, the enricher's turns taken one at a time.

const (
	rigArtist = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	rigOther  = "ffffffff-ffff-4fff-8fff-ffffffffffff"
)

type portraitRig struct {
	t                *testing.T
	dbPath, art      string
	store            *manifest.Store
	e                *Enricher
	mb, deezer, away *countingUpstream
	now              atomic.Int64
	deezerOn         atomic.Bool
	acoustic         fixedAcoustic
	mu               sync.Mutex
	script           map[string][]string  // a name's answers, in turn; the last repeats
	artists          map[string][2]string // a tag's artist: MBID and canonical name
	hold             chan struct{}        // set, every search waits for it
	pageLimit        int
}

func newPortraitRig(t *testing.T) *portraitRig {
	dir := t.TempDir()
	r := &portraitRig{t: t, dbPath: filepath.Join(dir, "bridge.db"), art: filepath.Join(dir, "artwork"),
		acoustic: fixedAcoustic{}, script: map[string][]string{}, artists: map[string][2]string{}, pageLimit: 50}
	if err := os.MkdirAll(r.art, 0o755); err != nil {
		t.Fatal(err)
	}
	r.now.Store(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	r.away = newCountingUpstream(t, func(_ *countingUpstream, w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(switchJPEG) })
	r.mb = newCountingUpstream(t, func(_ *countingUpstream, w http.ResponseWriter, req *http.Request) {
		if !strings.HasPrefix(req.URL.Path, "/artist") {
			fmt.Fprint(w, `{"releases":[]}`)
			return
		}
		tag := strings.TrimSuffix(strings.TrimPrefix(req.URL.Query().Get("query"), `artist:"`), `"`)
		r.mu.Lock()
		a, ok := r.artists[tag]
		r.mu.Unlock()
		if !ok {
			fmt.Fprint(w, `{"artists":[]}`)
			return
		}
		fmt.Fprintf(w, `{"artists":[{"id":%q,"score":100,"name":%q}]}`, a[0], a[1])
	})
	r.deezer = newCountingUpstream(t, func(u *countingUpstream, w http.ResponseWriter, req *http.Request) {
		awayURL := strings.Replace(r.away.srv.URL, "127.0.0.1", "localhost", 1) + "/away.jpg"
		how := req.URL.Query().Get("b")
		if strings.HasPrefix(req.URL.Path, "/search/") {
			if hold := r.holding(); hold != nil {
				select {
				case <-hold:
				case <-req.Context().Done():
					return
				}
			}
			how = r.next(req.URL.Query().Get("q"))
		}
		switch how {
		case "none":
			fmt.Fprint(w, `{"data":[]}`)
		case "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "searchaway", "imageaway/pic":
			http.Redirect(w, req, awayURL, http.StatusFound)
		case "jpeg/pic":
			_, _ = w.Write(switchJPEG)
		case "notimage/pic":
			fmt.Fprint(w, "<html>no picture</html>")
		default:
			fmt.Fprintf(w, `{"data":[{"id":1,"name":%q,"picture_xl":%q}]}`, req.URL.Query().Get("q"),
				u.srv.URL+"/pic?b="+url.QueryEscape(how+"/pic"))
		}
	})
	r.open()
	return r
}

// next pops a name's next answer.
func (r *portraitRig) next(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.script[name]
	if len(s) == 0 {
		return "none"
	}
	if len(s) > 1 {
		r.script[name] = s[1:]
	}
	return s[0]
}

func (r *portraitRig) answer(name string, how ...string) {
	r.mu.Lock()
	r.script[name] = how
	r.mu.Unlock()
}

func (r *portraitRig) holding() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hold
}

// open opens the store and builds an enricher over it with empty caches.
func (r *portraitRig) open() {
	store, err := manifest.OpenStore(r.dbPath)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = store.Close() })
	deezer := NewDeezerClient(r.deezer.srv.URL, "t", nil, onDeezerSwitches)
	deezer.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	e := NewEnricher(store, NewMusicBrainzClient(r.mb.srv.URL, "t", nil, onSwitches),
		NewCoverArtClient(r.mb.srv.URL, "t", nil, onSwitches), deezer, r.art)
	tuneForTest(e)
	e.WithDeezerEnabled(r.deezerOn.Load).WithAcousticFallback(r.acoustic)
	e.SetClockForTest(func() time.Time { return time.Unix(0, r.now.Load()) })
	e.PortraitPageLimit = r.pageLimit
	r.store, r.e = store, e
}

// reopen closes the store and opens it again under a new enricher: a restart.
func (r *portraitRig) reopen() {
	_ = r.store.Close()
	r.open()
}

func (r *portraitRig) advance(d time.Duration) { r.now.Add(int64(d)) }

func (r *portraitRig) turn() { r.e.turn(context.Background()) }

// track stores an unenriched track whose tags name artist and album.
func (r *portraitRig) track(path, artist, album string) {
	tr := manifest.Track{Path: path, Size: 1, ModTime: time.Unix(1_700_000_000, 0), Artist: artist, Album: album}
	if err := r.store.UpsertTrack(context.Background(), &tr); err != nil {
		r.t.Fatal(err)
	}
}

// claim is the names path's row waits by, and their artist.
func (r *portraitRig) claim(path string) (string, []string) {
	d, ok, err := r.store.DeferredPortraitOf(context.Background(), path)
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok {
		return "", nil
	}
	var names []string
	for _, n := range d.Names {
		names = append(names, n.Name)
	}
	return d.MBID, names
}

// searches is every name Deezer was searched by, in order; images counts the
// picture requests and away the requests at the host a redirect named.
func (r *portraitRig) searches() []string {
	var out []string
	for _, req := range r.deezer.requests() {
		if u, err := url.Parse(strings.TrimPrefix(req, "GET ")); err == nil && strings.HasPrefix(u.Path, "/search/") {
			out = append(out, u.Query().Get("q"))
		}
	}
	return out
}

func (r *portraitRig) images() int { return r.deezer.count() - len(r.searches()) }

func (r *portraitRig) portrait(mbid string) bool { return fileExists(ArtistImagePath(r.art, mbid)) }

// stamps is the enriched_at and indexed_at of path's row.
func stamps(t *testing.T, dbPath, path string) [2]int64 {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var s [2]int64
	if err := db.QueryRow(`SELECT enriched_at, indexed_at FROM tracks WHERE path = ?`, path).Scan(&s[0], &s[1]); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDeferredPortraitSurvivesRestart: a track whose release MusicBrainz does
// not know asks for its portrait by the artist's canonical name and by the
// name its fingerprint gives, one artist, while Deezer is off. Both lookups
// are kept on the row, bound to the artist, and survive a restart that drops
// every cache; once Deezer is on a turn asks each name once, in that order,
// the first answering no match and the second the portrait. The tag's own
// spelling is asked for nothing.
func TestDeferredPortraitSurvivesRestart(t *testing.T) {
	r := newPortraitRig(t)
	// The tag "dawn", MusicBrainz's canonical "Dawn", the fingerprint's "Dawn
	// Chorus" (which the tag does not contradict).
	r.artists["dawn"] = [2]string{rigArtist, "Dawn"}
	r.acoustic["A/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: "Dawn Chorus"}
	r.track("A/1.flac", "dawn", "Album")
	r.turn()
	var bound [][]string
	for stage := 0; stage < 2; stage++ {
		mbid, names := r.claim("A/1.flac")
		bound = append(bound, append([]string{mbid}, names...))
		if stage == 0 {
			r.reopen()
		}
	}
	r.deezerOn.Store(true)
	r.answer("Dawn", "none")
	r.answer("Dawn Chorus", "jpeg")
	r.turn()
	got := r.searches()
	if !slices.Contains(got, "Dawn") {
		t.Fatalf("canonical portrait search missing after reopen: Deezer searched %q", got)
	}
	want := []string{"Dawn", "Dawn Chorus"}
	if !slices.Equal(got, want) || r.images() != 1 || !r.portrait(rigArtist) {
		t.Errorf("searched %q with %d picture request(s), portrait cached %v; want %q, one picture, cached",
			got, r.images(), r.portrait(rigArtist), want)
	}
	for i, b := range bound {
		if want := []string{rigArtist, "Dawn", "Dawn Chorus"}; !slices.Equal(b, want) {
			t.Errorf("binding %s: %q, want %q", []string{"after the stamp", "after the reopen"}[i], b, want)
		}
	}
	if _, names := r.claim("A/1.flac"); names != nil {
		t.Errorf("the row still waits by %q once its portrait is cached", names)
	}
}

// TestBlankPortraitNameLeavesValidNameEligible: a fingerprint that names its
// artist with nothing but white space asks for nothing and records nothing,
// before a sibling's valid name for the same artist in one pass, and after a
// valid text name on one track; once Deezer is on the valid name alone is
// asked, once.
func TestBlankPortraitNameLeavesValidNameEligible(t *testing.T) {
	r := newPortraitRig(t)
	r.artists["valid name"] = [2]string{rigArtist, "Valid Name"}
	r.track("B/2.flac", "valid name", "Album")
	r.track("B/1.flac", "", "")
	r.track("C/1.flac", "valid name", "Album")
	// White space on the untagged track; on the tagged one an empty name,
	// which the local-artist veto passes as it passes no name (white space
	// beside the tag "valid name" is vetoed before any lookup).
	r.acoustic["B/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: " \t"}
	r.acoustic["C/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: ""}
	r.turn()
	for _, p := range []string{"B/2.flac", "C/1.flac"} {
		if _, names := r.claim(p); !slices.Equal(names, []string{"Valid Name"}) {
			t.Fatalf("valid portrait query lost after blank name: %s waits by %q", p, names)
		}
	}
	if _, names := r.claim("B/1.flac"); names != nil {
		t.Errorf("the blank fingerprint name was recorded: %q", names)
	}
	r.deezerOn.Store(true)
	r.answer("Valid Name", "jpeg")
	r.turn()
	if got := r.searches(); !slices.Equal(got, []string{"Valid Name"}) || !r.portrait(rigArtist) {
		t.Errorf("searched %q, portrait cached %v; want the valid name once and the portrait", got, r.portrait(rigArtist))
	}
}

// TestPortraitRetryBudgetSurvivesSiblingRestart: two siblings wait for one
// artist's portrait, one page a turn. Four lookups fail on a picture that is
// no image and the fifth on a redirect the client refuses, each due when it
// is asked; that stops the name for good, across a restart and whatever
// asks: the ordinary pass of a requeued sibling and the deferred turn alike.
// The refused host is never contacted.
func TestPortraitRetryBudgetSurvivesSiblingRestart(t *testing.T) {
	for _, leg := range []string{"search_redirect", "image_redirect"} {
		t.Run(leg, func(t *testing.T) {
			r := newPortraitRig(t)
			r.pageLimit = 1
			r.e.PortraitPageLimit = 1
			r.artists["sibling"] = [2]string{rigArtist, "Sibling"}
			r.track("S/1.flac", "sibling", "Album")
			r.track("S/2.flac", "sibling", "Album")
			r.turn()
			r.deezerOn.Store(true)
			last := map[string]string{"search_redirect": "searchaway", "image_redirect": "imageaway"}[leg]
			r.answer("Sibling", "notimage", "notimage", "notimage", "notimage", last, "busy")
			requeue := func() {
				if _, err := r.store.ResetEnrichedByArtistMBIDs(context.Background(), []string{rigArtist}); err != nil {
					t.Fatal(err)
				}
			}
			for attempt := 1; attempt <= 5; attempt++ {
				r.advance(7 * time.Hour)
				if attempt%2 == 1 {
					requeue()
				}
				r.turn()
			}
			before := len(r.searches())
			r.reopen()
			for i := 0; i < 3; i++ {
				r.advance(7 * time.Hour)
				requeue()
				r.turn()
				r.turn()
			}
			if after := len(r.searches()); after > before {
				t.Fatalf("sixth portrait attempt after reopen: %d search(es) before the reopen, %d after", before, after)
			}
			if before != 5 || r.away.count() != 0 || r.portrait(rigArtist) {
				t.Errorf("%d attempt(s), %d request(s) at the refused host, portrait cached %v; want 5, none, none",
					before, r.away.count(), r.portrait(rigArtist))
			}
		})
	}
}

// TestDeferredPortraitOutcomes drives each outcome of a deferred lookup.
func TestDeferredPortraitOutcomes(t *testing.T) {
	// refused gives a rig whose two tracks of one artist were stamped while
	// Deezer was off, each waiting by "Name A", with Deezer on.
	refused := func(t *testing.T) *portraitRig {
		r := newPortraitRig(t)
		r.artists["name a"] = [2]string{rigArtist, "Name A"}
		r.track("A/1.flac", "name a", "Album")
		r.track("A/2.flac", "name a", "Album")
		r.turn()
		r.deezerOn.Store(true)
		return r
	}
	t.Run("cached", func(t *testing.T) {
		r := refused(t)
		if err := os.WriteFile(ArtistImagePath(r.art, rigArtist), switchJPEG, 0o644); err != nil {
			t.Fatal(err)
		}
		r.turn()
		if _, names := r.claim("A/1.flac"); names != nil || r.deezer.count() != 0 {
			t.Fatalf("cached portrait still queued: %q, %d request(s)", names, r.deezer.count())
		}
		// A canonical file that arrives while a lookup waits out its backoff
		// settles it when due, asking nothing.
		r = refused(t)
		r.answer("Name A", "busy")
		r.turn()
		if err := os.WriteFile(ArtistImagePathByName(r.art, "Name A"), switchJPEG, 0o644); err != nil {
			t.Fatal(err)
		}
		r.advance(2 * time.Minute)
		r.turn()
		if _, names := r.claim("A/2.flac"); names != nil || len(r.searches()) != 1 || !r.portrait(rigArtist) {
			t.Errorf("cached portrait still queued: %q after %q", names, r.searches())
		}
	})
	t.Run("miss", func(t *testing.T) {
		r := refused(t)
		r.answer("Name A", "none")
		r.turn()
		r.track("A/3.flac", "name a", "Album")
		r.turn()
		r.reopen()
		if _, err := r.store.ResetEnrichedByArtistMBIDs(context.Background(), []string{rigArtist}); err != nil {
			t.Fatal(err)
		}
		r.advance(7 * time.Hour)
		r.turn()
		r.turn()
		if got := r.searches(); len(got) != 1 {
			t.Fatalf("terminal name searched again: %q", got)
		}
		for _, p := range []string{"A/1.flac", "A/2.flac", "A/3.flac"} {
			if _, names := r.claim(p); names != nil {
				t.Errorf("%s still waits by %q after Deezer had no portrait", p, names)
			}
		}
	})
	t.Run("transient", func(t *testing.T) {
		r := refused(t)
		r.answer("Name A", "busy", "busy", "jpeg")
		// Retry missing between the refusal and the failure: the ordinary pass
		// fails, and keeps the lookup.
		if _, err := r.store.ResetEnrichedByArtistMBIDs(context.Background(), []string{rigArtist}); err != nil {
			t.Fatal(err)
		}
		r.turn()
		r.advance(30 * time.Second)
		r.turn()
		r.reopen()
		r.turn()
		if got := r.searches(); len(got) != 1 {
			t.Fatalf("lookup retried before deadline: %q", got)
		}
		r.advance(time.Minute)
		r.turn()
		r.advance(3 * time.Minute)
		r.turn()
		if got := r.searches(); len(got) != 3 || !r.portrait(rigArtist) {
			t.Errorf("searched %q, portrait cached %v; want three lookups at their deadlines, the last fetching it", got, r.portrait(rigArtist))
		}
		if _, names := r.claim("A/1.flac"); names != nil {
			t.Errorf("A/1.flac still waits by %q", names)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		// Retry missing hands the rows to the ordinary pass, whose lookup a
		// shutdown cancels at Deezer: neither row is stamped, and each keeps
		// its lookup with no attempt spent.
		r := refused(t)
		r.answer("Name A", "jpeg")
		if _, err := r.store.ResetEnrichedByArtistMBIDs(context.Background(), []string{rigArtist}); err != nil {
			t.Fatal(err)
		}
		hold := make(chan struct{})
		r.mu.Lock()
		r.hold = hold
		r.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.e.turn(ctx)
		}()
		waitFor(t, func() bool { return r.deezer.count() == 1 }, "the lookup to be held at Deezer")
		cancel()
		<-done
		r.mu.Lock()
		r.hold = nil
		r.mu.Unlock()
		close(hold)
		a, err := r.store.PortraitAttemptOf(context.Background(), rigArtist, artistNameKey("Name A"))
		for _, p := range []string{"A/1.flac", "A/2.flac"} {
			if _, names := r.claim(p); names == nil || err != nil || a.Failures != 0 {
				t.Fatalf("cancelled lookup lost: %s waits by %q, %+v, %v", p, names, a, err)
			}
		}
		r.turn()
		if !r.portrait(rigArtist) {
			t.Errorf("the lookup was not asked again once the cancel had passed: %q", r.searches())
		}
	})
	t.Run("other_name", func(t *testing.T) {
		r := newPortraitRig(t)
		r.artists["name a"] = [2]string{rigArtist, "Name A"}
		r.acoustic["A/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: "Name A Duo"}
		r.track("A/1.flac", "name a", "Album")
		r.turn()
		r.deezerOn.Store(true)
		r.answer("Name A", "none")
		r.answer("Name A Duo", "busy")
		r.turn()
		if _, names := r.claim("A/1.flac"); !slices.Equal(names, []string{"Name A Duo"}) {
			t.Fatalf("other name cleared pending query: %q", names)
		}
	})
	t.Run("fairness", func(t *testing.T) {
		r := newPortraitRig(t)
		r.e.PortraitPageLimit = 1
		r.artists["first"] = [2]string{rigArtist, "First"}
		r.artists["later"] = [2]string{rigOther, "Later"}
		r.track("A/1.flac", "first", "Album")
		r.track("Z/1.flac", "later", "Album")
		r.turn()
		r.deezerOn.Store(true)
		r.answer("First", "busy")
		r.answer("Later", "jpeg")
		// Sustained ordinary work: a backlog the ordinary batch takes one row
		// of a turn.
		r.e.BatchLimit = 1
		for i := 0; i < 6; i++ {
			r.track(fmt.Sprintf("Q/%d.flac", i), "", "")
		}
		r.turn()
		r.turn()
		if !r.portrait(rigOther) {
			t.Fatalf("later artist starved: searched %q in two turns", r.searches())
		}
		if got := len(unenrichedPaths(t, r.store)); got > 4 {
			t.Errorf("%d ordinary rows still wait after two turns, want the backlog to move", got)
		}
	})
	t.Run("restamp", func(t *testing.T) {
		for _, path := range []string{"text", "fingerprint"} {
			r := newPortraitRig(t)
			tag, name := "name a", "Name A"
			if path == "fingerprint" {
				tag = ""
				r.acoustic["A/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: name}
			}
			r.artists["name a"] = [2]string{rigArtist, name}
			r.track("A/1.flac", tag, "Album")
			r.turn()
			r.deezerOn.Store(true)
			r.answer(name, "busy", "jpeg")
			r.turn()
			tr := manifest.Track{Path: "A/1.flac", Size: 2, ModTime: time.Unix(1_700_000_100, 0), Artist: tag, Album: "Album"}
			if err := r.store.UpsertTrack(context.Background(), &tr); err != nil {
				t.Fatal(err)
			}
			r.turn()
			if _, names := r.claim("A/1.flac"); !slices.Equal(names, []string{name}) {
				t.Fatalf("%s: restamp lost backed-off claim: %q", path, names)
			}
			r.reopen()
			r.turn()
			if got := r.searches(); len(got) != 1 {
				t.Fatalf("%s: %q asked before its deadline", path, got)
			}
			r.advance(2 * time.Minute)
			r.turn()
			if got := r.searches(); len(got) != 2 || r.images() != 1 || !r.portrait(rigArtist) {
				t.Errorf("%s: searched %q with %d picture(s); want one fetch once due", path, got, r.images())
			}
		}
	})
}
