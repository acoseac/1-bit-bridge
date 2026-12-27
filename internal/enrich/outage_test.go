package enrich

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What a lookup made while this machine has no network leaves behind (backlog
// B1826). The resolver of such a machine can answer "no such host", as it does
// for a name that is gone. Each test fails a lookup that way, brings the
// network back, and asks the same enricher again, with all that it remembers.

// resolverDown is a client's transport on a machine whose resolver answers
// "no such host" to the requests match takes, while on is set. The others go
// through.
type resolverDown struct {
	through http.RoundTripper
	match   func(*http.Request) bool
	on      atomic.Bool
	failed  atomic.Int32
}

func (d *resolverDown) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.on.Load() && d.match(r) {
		d.failed.Add(1)
		return nil, &net.OpError{Op: "dial", Net: "tcp",
			Err: &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}}
	}
	return d.through.RoundTrip(r)
}

func isArtistSearch(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/artist") }
func isReleaseSearch(r *http.Request) bool {
	return r.URL.Path == "/release/" && r.URL.Query().Has("query")
}
func isGroupLookup(r *http.Request) bool { return r.URL.Query().Get("inc") == "release-groups" }

// newOutageRig is an enricher whose MusicBrainz knows one release, its group
// and one artist, and answers but for the lookups fails takes while down is
// on. Its Cover Art Archive has a cover for the group alone.
func newOutageRig(t *testing.T, fails func(*http.Request) bool) (rig logTestRig, down *resolverDown, mb *countingUpstream) {
	t.Helper()
	const group = `"release-group":{"id":%q,"title":"Album","primary-type":"Album"}`
	mb = newCountingUpstream(t, func(_ *countingUpstream, w http.ResponseWriter, r *http.Request) {
		switch {
		case isArtistSearch(r):
			fmt.Fprintf(w, `{"artists":[{"id":%q,"score":100,"name":"Artist"}]}`, switchArtistMBID)
		case isReleaseSearch(r):
			fmt.Fprintf(w, `{"releases":[{"id":%q,"score":100,"title":"Album","artist-credit":[{"name":"Artist"}],`+group+`}]}`,
				switchSearchedMBID, switchGroupMBID)
		case isGroupLookup(r):
			fmt.Fprintf(w, `{"id":%q,`+group+`}`, switchReleaseMBID, switchGroupMBID)
		default:
			http.NotFound(w, r)
		}
	})
	caa := newCountingUpstream(t, func(_ *countingUpstream, w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/release-group/"+switchGroupMBID+"/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(switchJPEG)
	})
	down = &resolverDown{through: mb.srv.Client().Transport, match: fails}
	return newLogTestRig(t, mb.srv, caa.srv, &http.Client{Transport: down}, caa.srv.Client()), down, mb
}

// batch stores the tracks, waiting for the enricher, and runs one of its
// batches.
func (r logTestRig) batch(t *testing.T, tracks ...manifest.Track) {
	t.Helper()
	for _, tr := range tracks {
		tr.Size, tr.ModTime, tr.Artist, tr.Album = 1, time.Now(), "Artist", "Album"
		if err := r.store.UpsertTrack(context.Background(), &tr); err != nil {
			t.Fatal(err)
		}
	}
	r.e.runBatch(context.Background())
}

// stored is the track the store holds at path.
func (r logTestRig) stored(t *testing.T, path string) manifest.Track {
	t.Helper()
	tr, err := r.store.GetTrack(context.Background(), path)
	if err != nil || tr == nil {
		t.Fatalf("no track at %s (err %v)", path, err)
	}
	return *tr
}

// askedPaths is the path of each request u was sent, in order.
func askedPaths(u *countingUpstream) []string {
	var out []string
	for _, req := range u.requests() {
		path, _, _ := strings.Cut(strings.TrimPrefix(req, "GET "), "?")
		out = append(out, path)
	}
	return out
}

// TestATrackLookedUpWithNoNetworkKeepsItsTurn: a track whose release search or
// whose artist search fails with "no such host" is not stamped, and the next
// batch asks what was not answered, and that alone, and stores both IDs.
func TestATrackLookedUpWithNoNetworkKeepsItsTurn(t *testing.T) {
	const path = "Artist/Album/01.flac"
	for _, c := range []struct {
		name  string
		fails func(*http.Request) bool
	}{
		{"release search", isReleaseSearch},
		{"artist search", isArtistSearch}, // the release search before it is answered
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, down, mb := newOutageRig(t, c.fails)
			down.on.Store(true)
			rig.batch(t, manifest.Track{Path: path, ArtworkMBID: "local-" + strings.Repeat("ab", 32)})
			if !unenrichedPaths(t, rig.store)[path] {
				t.Error("the track was stamped by a batch that had no network")
			}

			down.on.Store(false)
			rig.batch(t)
			if tr := rig.stored(t, path); tr.MusicBrainzAlbumID != switchSearchedMBID || tr.ArtistMBID != switchArtistMBID {
				t.Errorf("with the network back the track holds release %q and artist %q, want both", tr.MusicBrainzAlbumID, tr.ArtistMBID)
			}
			if got := askedPaths(mb); down.failed.Load() != 1 || !slices.Equal(got, []string{"/release/", "/artist/"}) {
				t.Errorf("%d lookup(s) failed and MusicBrainz was asked %q, want one failed and each search once", down.failed.Load(), got)
			}
		})
	}
}

// TestAReleaseGroupLookedUpWithNoNetworkIsAskedAgain: a cover's release-group
// lookup that fails with "no such host" is not remembered as a release with no
// group, so the next track of the release asks again and gets the cover. The
// first may be stamped without one: a cover's failure holds no stamp back.
func TestAReleaseGroupLookedUpWithNoNetworkIsAskedAgain(t *testing.T) {
	rig, down, mb := newOutageRig(t, isGroupLookup)
	down.on.Store(true)
	rig.batch(t, manifest.Track{Path: "Artist/Album/01.flac", MusicBrainzAlbumID: switchReleaseMBID})

	down.on.Store(false)
	rig.batch(t, manifest.Track{Path: "Artist/Album/02.flac", MusicBrainzAlbumID: switchReleaseMBID})
	if tr := rig.stored(t, "Artist/Album/02.flac"); tr.ArtworkMBID != switchReleaseMBID {
		t.Errorf("with the network back the release's next track holds cover %q, want its release's", tr.ArtworkMBID)
	}
	if got := askedPaths(mb); down.failed.Load() != 1 || !slices.Equal(got, []string{"/artist/", "/release/" + switchReleaseMBID}) {
		t.Errorf("%d lookup(s) failed and MusicBrainz was asked %q, want one failed and the group asked for again", down.failed.Load(), got)
	}
}

// TestNoSuchHostNeverEndsAPortraitsName: five "no such host" failures in a row
// are counted and back the artist's name off, but never end it, and the sixth
// lookup, once due, fetches the portrait.
func TestNoSuchHostNeverEndsAPortraitsName(t *testing.T) {
	r := newPortraitRig(t)
	down := &resolverDown{through: r.deezer.srv.Client().Transport, match: func(*http.Request) bool { return true }}
	r.e.deezer = NewDeezerClient(r.deezer.srv.URL, "t", &http.Client{Transport: down}, onDeezerSwitches)
	r.e.deezer.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	r.e.watchUpstreamAnswers()
	r.artists["name a"] = [2]string{rigArtist, "Name A"}
	r.answer("Name A", "jpeg")
	r.track("A/1.flac", "name a", "Album")
	r.turn() // stamped with Deezer off, so its portrait is still to be fetched

	r.deezerOn.Store(true)
	down.on.Store(true)
	for range 5 {
		r.advance(7 * time.Hour)
		r.turn()
	}
	a, err := r.store.PortraitAttemptOf(context.Background(), rigArtist, artistNameKey("Name A"))
	if due := r.clock().Add(16 * time.Minute); err != nil || a.Terminal || a.Failures != 5 || !a.NextAt.Equal(due) {
		t.Errorf("after five lookups with no network the name's account is %+v (err %v), want five failures, not ended, due %v", a, err, due)
	}

	down.on.Store(false)
	r.advance(16 * time.Minute)
	r.turn()
	if got := r.searches(); !r.portrait(rigArtist) || down.failed.Load() != 5 || !slices.Equal(got, []string{"Name A"}) {
		t.Errorf("with the network back: portrait cached %v, %d lookup(s) failed, Deezer searched %q; want the sixth lookup's portrait",
			r.portrait(rigArtist), down.failed.Load(), got)
	}
}
