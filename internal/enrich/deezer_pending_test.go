package enrich

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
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
	rigThird  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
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
					panic(http.ErrAbortHandler)
				}
			}
			how = r.next(req.URL.Query().Get("q"))
		}
		switch how {
		case "none":
			fmt.Fprint(w, `{"data":[]}`)
		case "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "notfound":
			w.WriteHeader(http.StatusNotFound)
		case "searchaway", "imageaway/pic":
			http.Redirect(w, req, awayURL, http.StatusFound)
		case "jpeg/pic":
			_, _ = w.Write(switchJPEG)
		case "stranger": // an artist of another name alone, whose picture would load
			fmt.Fprintf(w, `{"data":[{"id":2,"name":"Somebody Else","picture_xl":%q}]}`, u.srv.URL+"/pic?b=stranger/pic")
		case "stranger/pic":
			_, _ = w.Write(append(slices.Clone(switchJPEG), "stranger"...))
		case "notimage/pic":
			fmt.Fprint(w, "<html>no picture</html>")
		case "emptyimage/pic":
		case "envelope":
			fmt.Fprintf(w, `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4},"data":[{"id":1,"name":%q,"picture_xl":%q}]}`,
				req.URL.Query().Get("q"), u.srv.URL+"/pic?b=jpeg/pic")
		case "nodata":
			fmt.Fprint(w, `{"total":0}`)
		case "nulldata":
			fmt.Fprint(w, `{"data":null}`)
		case "shortsearch": // a body cut short of the length its header declares
			w.Header().Set("Content-Length", "4096")
			fmt.Fprint(w, `{"data":[]}`)
		case "shortimage/pic":
			w.Header().Set("Content-Length", "4096")
			_, _ = w.Write(switchJPEG)
		case "exactcap", "overcap", "shortcap": // {"data":[]} and spaces: the cap, declared; a byte more, no length (nil suppresses it); the cap, a byte more declared
			w.Header()["Content-Length"] = map[string][]string{"exactcap": {fmt.Sprint(maxJSONResponseBytes)}, "shortcap": {fmt.Sprint(maxJSONResponseBytes + 1)}}[how]
			fmt.Fprint(w, `{"data":[]}`+strings.Repeat(" ", maxJSONResponseBytes-len(`{"data":[]}`)+map[string]int{"overcap": 1}[how]))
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

// open opens the store and builds an enricher over it with empty caches, the
// two on the rig's clock.
func (r *portraitRig) open() {
	store, err := manifest.OpenStoreWithClockForTest(r.dbPath, r.clock)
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
	e.SetClockForTest(r.clock)
	e.PortraitPageLimit = r.pageLimit
	r.store, r.e = store, e
}

func (r *portraitRig) clock() time.Time { return time.Unix(0, r.now.Load()) }

// holdSearches makes every Deezer search wait for hold, or nil for none.
func (r *portraitRig) holdSearches(hold chan struct{}) {
	r.mu.Lock()
	r.hold = hold
	r.mu.Unlock()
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

// pictures is every picture Deezer was asked for, by its address, in order:
// rigPicture for the artist's own, and another one for a stranger's.
func (r *portraitRig) pictures() []string {
	var out []string
	for _, req := range r.deezer.requests() {
		if address := strings.TrimPrefix(req, "GET "); !strings.HasPrefix(address, "/search/") {
			out = append(out, address)
		}
	}
	return out
}

// rigPicture is the address of the picture the rig's Deezer gives an artist
// whose name answers "jpeg".
const rigPicture = "/pic?b=jpeg%2Fpic"

// rescanner returns what a rescan does each time path's file changes: the
// row stored again, unenriched, with its artist tag.
func (r *portraitRig) rescanner(path, artist string) func() {
	var gen int64
	return func() {
		gen++
		tr := manifest.Track{Path: path, Size: 1 + gen, ModTime: time.Unix(1_700_000_000+gen, 0), Artist: artist, Album: "Album"}
		if err := r.store.UpsertTrack(context.Background(), &tr); err != nil {
			r.t.Fatal(err)
		}
	}
}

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

// TestAPortraitIsTakenByTheArtistsName: a track's one lookup, whose search
// finds another artist alone, with a picture that would load, fetches nothing,
// stores nothing and ends the name: the row waits by none, and neither a second
// track of the artist nor a restart asks again. Beside it the same lookup finds
// the artist: one search, one picture and the portrait's two files (backlog
// B1930). MusicBrainz knows no release here, so the track is stamped as
// skipped, with its artist.
func TestAPortraitIsTakenByTheArtistsName(t *testing.T) {
	for _, c := range []struct {
		name, answer    string
		pictures, files []string
	}{
		{"another artist alone", "stranger", nil, nil},
		{"the artist", "jpeg", []string{rigPicture},
			[]string{ArtistImagePath("", rigArtist), ArtistImagePathByName("", "Dawn")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			r := newPortraitRig(t)
			r.deezerOn.Store(true)
			r.artists["dawn"] = [2]string{rigArtist, "Dawn"}
			r.answer("Dawn", c.answer)
			check := func(when string) {
				t.Helper()
				if got := r.searches(); !slices.Equal(got, []string{"Dawn"}) {
					t.Errorf("%s: searched %q, want the artist's name once", when, got)
				}
				if got := r.pictures(); !slices.Equal(got, c.pictures) {
					t.Errorf("%s: asked for the pictures %q, want %q", when, got, c.pictures)
				}
				entries, err := os.ReadDir(r.art)
				var files []string
				for _, en := range entries {
					files = append(files, en.Name())
				}
				if err != nil || !slices.Equal(files, c.files) {
					t.Errorf("%s: the cache holds %q (err %v), want %q", when, files, err, c.files)
				}
				// A name that ended stays on its row for Retry missing alone
				// (notePortrait): no probe calls it pending, no page reads it.
				waits, err := r.store.ArtistMBIDPortraitDeferred(ctx, rigArtist)
				due, perr := r.store.DeferredPortraitPage(ctx, r.clock().Add(24*time.Hour), 10)
				if err != nil || perr != nil || waits || len(due) != 0 {
					t.Errorf("%s: a row still waits by a name: pending %v (err %v), due within a day %+v (err %v)", when, waits, err, due, perr)
				}
			}

			var outcomes []string
			r.e.SetOnOutcomeForTest(func(path string, o Outcome) { outcomes = append(outcomes, path+" "+outcomeName(o)) })
			r.track("A/1.flac", "dawn", "Album")
			r.turn()
			tr, err := r.store.GetTrack(ctx, "A/1.flac")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(outcomes, []string{"A/1.flac skipped"}) || tr.ArtistMBID != rigArtist || stamps(t, r.dbPath, "A/1.flac")[0] == 0 {
				t.Fatalf("the pass came to %q, artist %q, enriched_at %d; want the track stamped as skipped, with its artist",
					outcomes, tr.ArtistMBID, stamps(t, r.dbPath, "A/1.flac")[0])
			}
			check("after the track's pass")
			r.track("A/2.flac", "dawn", "Album")
			r.turn()
			check("after a second track of the artist")
			r.reopen()
			r.rescanner("A/1.flac", "dawn")()
			r.advance(7 * time.Hour)
			r.turn()
			r.turn()
			check("after a restart and a rescan")
			if got := unenrichedPaths(t, r.store); len(got) != 0 {
				t.Errorf("%v still wait for the enricher, so their lookup was never judged", got)
			}
		})
	}
}

// TestAPortraitIsTakenByTheArtistsSecondName: a search that finds another
// artist alone ends the one name it was made by. The artist's other name, the
// fingerprint's, is searched all the same, its picture alone is fetched and
// stored, and the row waits by no name: in the pass that looks both names up,
// and in the turn that makes the lookups Deezer's switch held back (backlog
// B1930).
func TestAPortraitIsTakenByTheArtistsSecondName(t *testing.T) {
	for _, leg := range []string{"in the pass", "once Deezer is on"} {
		t.Run(leg, func(t *testing.T) {
			r := newPortraitRig(t)
			r.artists["dawn"] = [2]string{rigArtist, "Dawn"}
			r.acoustic["A/1.flac"] = AcousticMatch{ArtistMBID: rigArtist, ArtistName: "Dawn Chorus"}
			r.answer("Dawn", "stranger")
			r.answer("Dawn Chorus", "jpeg")
			r.track("A/1.flac", "dawn", "Album")
			if leg == "once Deezer is on" {
				r.turn()
				if _, names := r.claim("A/1.flac"); !slices.Equal(names, []string{"Dawn", "Dawn Chorus"}) {
					t.Fatalf("with Deezer off the row waits by %q, want both names", names)
				}
			}
			r.deezerOn.Store(true)
			r.turn()
			if got := r.searches(); !slices.Equal(got, []string{"Dawn", "Dawn Chorus"}) {
				t.Errorf("searched %q, want each of the artist's names once", got)
			}
			if got := r.pictures(); !slices.Equal(got, []string{rigPicture}) {
				t.Errorf("asked for the pictures %q, want the artist's own alone, %q", got, rigPicture)
			}
			for _, p := range []string{ArtistImagePath(r.art, rigArtist), ArtistImagePathByName(r.art, "Dawn Chorus")} {
				if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, switchJPEG) {
					t.Errorf("%s holds %q (err %v), want the artist's own picture", filepath.Base(p), got, err)
				}
			}
			if _, names := r.claim("A/1.flac"); names != nil {
				t.Errorf("the row still waits by %q once its portrait is cached", names)
			}
		})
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
// automatic work asks: the ordinary pass of a sibling whose file changed and
// the deferred turn alike. The refused host is never contacted.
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
			requeue := r.rescanner("S/1.flac", "sibling")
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
		for _, p := range []string{"A/1.flac", "A/2.flac"} {
			if mbid, names := r.claim(p); mbid != rigArtist || !slices.Equal(names, []string{"Name A"}) {
				t.Fatalf("before the portrait is there, %s waits by %q for %q, want Name A for its artist", p, names, mbid)
			}
		}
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
		r.rescanner("A/1.flac", "name a")()
		r.advance(7 * time.Hour)
		r.turn()
		r.turn()
		if got := r.searches(); len(got) != 1 {
			t.Fatalf("terminal name searched again: %q", got)
		}
		ctx := context.Background()
		a, err := r.store.PortraitAttemptOf(ctx, rigArtist, artistNameKey("Name A"))
		if deferred, derr := r.store.ArtistMBIDPortraitDeferred(ctx, rigArtist); err != nil || derr != nil || !a.Terminal || deferred {
			t.Errorf("after Deezer had no portrait: account %+v (%v), deferred %v (%v); want the name ended", a, err, deferred, derr)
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
		// its lookup with no attempt spent. What lets the turn go is in place
		// before it starts, and each phase fails within a bound of its own.
		r := refused(t)
		r.answer("Name A", "jpeg")
		if _, err := r.store.ResetEnrichedByArtistMBIDs(context.Background(), []string{rigArtist}); err != nil {
			t.Fatal(err)
		}
		r.e.deezer.http.Timeout = 0 // no client timeout: the caller's cancel alone can end the held search
		hold, done := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		release := sync.OnceFunc(func() { r.holdSearches(nil); close(hold) })
		t.Cleanup(func() {
			cancel()
			release()
			select {
			case <-done:
			case <-time.After(enricherWaitBound):
				t.Error("cleanup: the turn did not end once cancelled and let go")
			}
		})
		r.holdSearches(hold)
		go func() {
			defer close(done)
			r.e.turn(ctx)
		}()
		waitFor(t, func() bool { return r.deezer.count() == 1 }, "the lookup to reach Deezer")
		cancel()
		within(t, done, "the cancelled turn did not end while Deezer held its lookup")
		release()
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
		if _, names := r.claim("A/1.flac"); !slices.Contains(names, "Name A Duo") {
			t.Fatalf("other name cleared pending query: %q", names)
		}
	})
	t.Run("fairness", func(t *testing.T) {
		// One row a page: a name waiting out its backoff and a name Deezer
		// ended each leave the page to the rows behind them.
		r := newPortraitRig(t)
		r.e.PortraitPageLimit = 1
		r.artists["first"] = [2]string{rigArtist, "First"}
		r.artists["middle"] = [2]string{rigThird, "Middle"}
		r.artists["later"] = [2]string{rigOther, "Later"}
		r.track("A/1.flac", "first", "Album")
		r.track("M/1.flac", "middle", "Album")
		r.track("Z/1.flac", "later", "Album")
		r.turn()
		r.deezerOn.Store(true)
		r.answer("First", "busy")
		r.answer("Middle", "none")
		r.answer("Later", "jpeg")
		// Sustained ordinary work: a backlog the ordinary batch takes one row
		// of a turn.
		r.e.BatchLimit = 1
		for i := 0; i < 6; i++ {
			r.track(fmt.Sprintf("Q/%d.flac", i), "", "")
		}
		r.turn()
		r.turn()
		r.turn()
		if !r.portrait(rigOther) {
			t.Fatalf("later artist starved: searched %q in three turns", r.searches())
		}
		if got := len(unenrichedPaths(t, r.store)); got > 4 {
			t.Errorf("%d ordinary rows still wait after three turns, want the backlog to move", got)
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

// within waits for c to close, failing as what once enricherWaitBound passes.
func within(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(enricherWaitBound):
		t.Fatal(what)
	}
}

// TestPortraitIncompleteAnswer: a fifth failure in a row that is an answer
// Deezer did not complete (an error envelope beside usable data, no data
// array, a null one, a search or a picture cut short of its declared length)
// only backs the name off: no picture is asked after a search that failed,
// the claim stays, the count is five and the name not ended, nothing is
// asked before its deadline or cached in part, and the sixth lookup fetches
// the portrait. A complete answer still ends the name: no match, a 404 and
// an empty picture at once, a body that is no image at the fifth (backlog
// B761). A search body past its cap is incomplete, one that fills it is an answer, and none is read past its cap and a byte.
func TestPortraitIncompleteAnswer(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		prior        int
		ends         bool
	}{
		{"error", "envelope", 4, false}, {"missing", "nodata", 4, false}, {"null", "nulldata", 4, false},
		{"short_search", "shortsearch", 4, false}, {"short_image", "shortimage", 4, false},
		{"exact_cap", "exactcap", 0, true}, {"over_cap", "overcap", 4, false}, {"short_at_cap", "shortcap", 4, false},
		{"clean_miss", "none", 0, true}, {"not_found", "notfound", 0, true}, {"empty_image", "emptyimage", 0, true},
		{"invalid_image", "notimage", 4, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPortraitRig(t)
			past, base := new(atomic.Bool), r.e.deezer.http.Transport // set by a read asked of a body once it gave cap + 1 bytes
			r.e.deezer.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := base.RoundTrip(req)
				if lr := (&io.LimitedReader{N: maxJSONResponseBytes + 1}); err == nil {
					lr.R, resp.Body = resp.Body, struct {
						io.Reader
						io.Closer
					}{io.MultiReader(lr, &eofHook{resp.Body, func() { past.CompareAndSwap(false, lr.N == 0) }}), resp.Body}
				}
				return resp, err
			})
			r.artists["name a"] = [2]string{rigArtist, "Name A"}
			r.track("A/1.flac", "name a", "Album")
			r.turn()
			r.deezerOn.Store(true)
			r.answer("Name A", append(slices.Repeat([]string{"busy"}, c.prior), c.answer, "jpeg")...)
			for range c.prior + 1 {
				r.advance(7 * time.Hour)
				r.turn()
			}
			if past.Load() {
				t.Fatalf("a body was read past %d bytes", maxJSONResponseBytes+1)
			}
			images := map[string]int{"shortimage": 1, "emptyimage": 1, "notimage": 1}[c.answer]
			if got := r.images(); got != images {
				t.Fatalf("%d picture request(s) after searching %q, want %d", got, r.searches(), images)
			}
			a, err := r.store.PortraitAttemptOf(context.Background(), rigArtist, artistNameKey("Name A"))
			if err != nil || a.Terminal != c.ends {
				t.Fatalf("the name ended %v at %d failure(s) (err %v), want %v", a.Terminal, a.Failures, err, c.ends)
			}
			if c.ends {
				r.advance(7 * time.Hour)
				if r.turn(); len(r.searches()) != c.prior+1 {
					t.Errorf("an ended name was asked again: %q", r.searches())
				}
				return
			}
			_, names := r.claim("A/1.flac")
			if due := r.clock().Add(16 * time.Minute); !slices.Equal(names, []string{"Name A"}) || a.Failures != 5 || !a.NextAt.Equal(due) {
				t.Fatalf("waits by %q with %+v, want its claim, five failures and %v", names, a, due)
			}
			r.advance(16*time.Minute - time.Nanosecond)
			r.turn()
			if len(r.searches()) != 5 || r.portrait(rigArtist) || fileExists(ArtistImagePathByName(r.art, "Name A")) {
				t.Fatalf("before its deadline: searched %q, portrait cached %v", r.searches(), r.portrait(rigArtist))
			}
			r.advance(time.Nanosecond)
			r.turn()
			if got, err := os.ReadFile(ArtistImagePath(r.art, rigArtist)); err != nil || !bytes.Equal(got, switchJPEG) || len(r.searches()) != 6 {
				t.Errorf("at its deadline: searched %q, portrait %q (%v), want the sixth lookup's JPEG", r.searches(), got, err)
			}
		})
	}
}

// TestPortraitRepairBudget: a directory where the canonical portrait or the
// MBID's goes fails five siblings' lookups at one instant with no request:
// this host's cache, charged once, and only while both switches are on and
// the name is due, so none with Deezer off and one with it on, its deadline
// the first failure's. Each row keeps its claim, and once the portrait is
// there it is served at once, during the backoff and with Deezer off (backlog
// B761).
func TestPortraitRepairBudget(t *testing.T) {
	for _, leg := range []string{"off", "on"} {
		t.Run(leg, func(t *testing.T) {
			for _, at := range []string{"canonical", "mbid"} {
				t.Run(at, func(t *testing.T) {
					r := newPortraitRig(t)
					r.artists["name a"] = [2]string{rigArtist, "Name A"}
					blocked := map[string]string{"canonical": ArtistImagePathByName(r.art, "Name A"), "mbid": ArtistImagePath(r.art, rigArtist)}[at]
					if err := os.Mkdir(blocked, 0o755); err != nil {
						t.Fatal(err)
					}
					r.deezerOn.Store(leg == "on")
					for i := 1; i <= 5; i++ {
						r.track(fmt.Sprintf("S/%d.flac", i), "name a", "Album")
					}
					r.turn()
					for i := 1; i <= 5; i++ {
						if _, names := r.claim(fmt.Sprintf("S/%d.flac", i)); !slices.Equal(names, []string{"Name A"}) {
							t.Fatalf("S/%d.flac waits by %q, want Name A", i, names)
						}
					}
					want := manifest.PortraitAttempt{}
					if leg == "on" {
						want = manifest.PortraitAttempt{Failures: 1, NextAt: r.clock().Add(time.Minute)}
					}
					a, err := r.store.PortraitAttemptOf(context.Background(), rigArtist, artistNameKey("Name A"))
					if err != nil || a.Failures != want.Failures || !a.NextAt.Equal(want.NextAt) || a.Terminal || r.deezer.count() != 0 {
						t.Fatalf("five siblings' lookups charged %+v (err %v) with %d request(s), want %+v and none", a, err, r.deezer.count(), want)
					}
					if err := os.Remove(blocked); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(blocked, switchJPEG, 0o644); err != nil {
						t.Fatal(err)
					}
					r.track("S/6.flac", "name a", "Album")
					r.turn()
					if got, err := os.ReadFile(ArtistImagePath(r.art, rigArtist)); err != nil || !bytes.Equal(got, switchJPEG) || r.deezer.count() != 0 {
						t.Errorf("the portrait once there: %q (%v), %d request(s); want its bytes at once and no request", got, err, r.deezer.count())
					}
				})
			}
		})
	}
}

// heldLookup is a fingerprint source that holds the one consult a pass makes
// once its portrait lookup has answered and before its stamp: read closes as
// it is asked, and it answers no verdict once stamp closes.
type heldLookup struct{ read, stamp chan struct{} }

func (h heldLookup) LookupPath(string) (AcousticMatch, bool) {
	close(h.read)
	<-h.stamp
	return AcousticMatch{}, false
}

// TestPortraitOperatorRetry: a name Deezer answered with no portrait, or that
// failed five times in a way no wait changes, stays ended through a changed
// file's rescan, a fresh sibling and a restart; Retry missing's artist-image
// reset, warm and across a restart, reopens it: one search and one picture
// across the artist's rows, and the name an untagged track's fingerprint
// recovered, whose verdict the retry dropped, asked once through the claim
// its row keeps. Another artist's ended name and a selected artist's live
// backoff stay, and the reset counts the rows it queues. A stamp that read
// the ended name before the reset keeps the lookup the reset reopened
// (backlog B761).
func TestPortraitOperatorRetry(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"miss", "exhausted"} {
		t.Run(kind, func(t *testing.T) {
			ends := []string{"none"}
			if kind == "exhausted" {
				ends = slices.Repeat([]string{"notimage"}, 5)
			}
			for _, restart := range []bool{false, true} {
				r := newPortraitRig(t)
				r.artists["sibling"] = [2]string{rigArtist, "Sibling"}
				r.acoustic["U/1.flac"] = AcousticMatch{ArtistMBID: rigThird, ArtistName: "Recovered"}
				r.track("S/1.flac", "sibling", "Album")
				r.track("U/1.flac", "", "")
				r.deezerOn.Store(true)
				for _, name := range []string{"Sibling", "Recovered"} {
					r.answer(name, append(slices.Clone(ends), "jpeg")...)
				}
				for range ends {
					r.advance(7 * time.Hour)
					r.turn()
				}
				ended, images := len(r.searches()), r.images()
				r.rescanner("S/1.flac", "sibling")()
				r.rescanner("U/1.flac", "")()
				r.track("S/2.flac", "sibling", "Album")
				r.advance(7 * time.Hour)
				r.turn()
				if restart {
					r.reopen()
					r.turn()
				}
				if got := r.searches(); len(got) != ended || ended != 2*len(ends) {
					t.Fatalf("restart %v: automatic work asked an ended name again: %q", restart, got)
				}
				at := r.clock()
				if err := r.store.RecordPortraitAnswer(ctx, rigOther, "other", false, at); err != nil {
					t.Fatal(err)
				}
				if _, err := r.store.RecordPortraitFailure(ctx, rigArtist, "live", at, false); err != nil {
					t.Fatal(err)
				}
				delete(r.acoustic, "U/1.flac") // the retry drops the fingerprint verdicts
				if n, err := r.store.ResetEnrichedByArtistMBIDs(ctx, []string{rigArtist, rigThird}); err != nil || n != 3 {
					t.Fatalf("the reset queued %d row(s) (err %v), want 3", n, err)
				}
				other, _ := r.store.PortraitAttemptOf(ctx, rigOther, "other")
				live, _ := r.store.PortraitAttemptOf(ctx, rigArtist, "live")
				if !other.Terminal || live.Failures != 1 || !live.NextAt.Equal(at.Add(time.Minute)) {
					t.Fatalf("the reset took another artist's ended name %+v or a live backoff %+v", other, live)
				}
				r.turn()
				got := r.searches()[ended:]
				if len(got) == 0 {
					t.Fatalf("restart %v: explicit retry made zero new searches", restart)
				}
				slices.Sort(got)
				if !slices.Equal(got, []string{"Recovered", "Sibling"}) || r.images() != images+2 || !r.portrait(rigArtist) || !r.portrait(rigThird) {
					t.Errorf("restart %v: the retry searched %q with %d picture(s); want each ended name once, its picture and both portraits",
						restart, got, r.images()-images)
				}
			}
		})
	}
	t.Run("barrier", func(t *testing.T) {
		r := newPortraitRig(t)
		r.artists["sibling"] = [2]string{rigArtist, "Sibling"}
		r.track("S/1.flac", "sibling", "Album")
		r.deezerOn.Store(true)
		r.answer("Sibling", "none", "jpeg")
		r.turn()
		// Retry missing's first facet queues the row; its pass reads the ended
		// name and waits before its stamp while the artist-image facet runs.
		if n, err := r.store.ResetEnrichedMisses(ctx); err != nil || n != 1 {
			t.Fatalf("the first facet queued %d row(s) (err %v), want 1", n, err)
		}
		read, stamp, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		r.e.WithAcousticFallback(heldLookup{read, stamp})
		go func() {
			defer close(done)
			r.turn()
		}()
		release := sync.OnceFunc(func() { close(stamp) })
		t.Cleanup(func() { release(); <-done })
		within(t, read, "the pass never came past the ended name")
		if n, err := r.store.ResetEnrichedByArtistMBIDs(ctx, []string{rigArtist}); err != nil || n != 0 {
			t.Fatalf("the artist-image facet queued %d row(s) (err %v), want none: the first facet queued it", n, err)
		}
		release()
		within(t, done, "the pass did not end once let go")
		r.turn()
		if got := r.searches(); len(got) != 2 || !r.portrait(rigArtist) {
			t.Errorf("a stamp that read the ended name before the reset: searched %q, portrait %v; want one lookup more and its portrait",
				got, r.portrait(rigArtist))
		}
	})
}

// refusedPortrait reports whether e kept a lookup of mbid's portrait by name
// as an answer or a failure: the negative cache's entry for the artist and
// the name's key, or any account of the pair in e's store, read on a context
// of its own. A read that fails reports one, so the check never passes for
// want of reading.
func refusedPortrait(e *Enricher, mbid, name string) bool {
	key := artistNameKey(name)
	if e.deezerNegCache.Has(mbid + "\x00" + key) {
		return true
	}
	if e.store == nil {
		return false
	}
	a, err := e.store.PortraitAttemptOf(context.Background(), mbid, key)
	return err != nil || a != manifest.PortraitAttempt{}
}

// TestPortraitRefusalEvidence: refusedPortrait finds each record a lookup can
// leave, the negative cache's entry for the artist and name and the name's
// account in the store, each alone, where a probe of the cache by the artist
// alone finds neither (backlog B761).
func TestPortraitRefusalEvidence(t *testing.T) {
	for _, poison := range []string{"negative entry", "durable account"} {
		t.Run(poison, func(t *testing.T) {
			r := newPortraitRig(t)
			key := artistNameKey("Name A")
			if poison == "negative entry" {
				r.e.deezerNegCache.Set(rigArtist+"\x00"+key, struct{}{})
			} else if err := r.store.RecordPortraitAnswer(context.Background(), rigArtist, key, false, r.clock()); err != nil {
				t.Fatal(err)
			}
			if r.e.deezerNegCache.Has(rigArtist) {
				t.Fatalf("the probe by the artist alone found the %s", poison)
			}
			if !refusedPortrait(r.e, rigArtist, "Name A") {
				t.Errorf("refusedPortrait missed the %s", poison)
			}
		})
	}
}
