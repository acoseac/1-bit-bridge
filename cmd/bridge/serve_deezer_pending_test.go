package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestServeResumesDeferredPortraitOnSettingsSave boots the real serve over a
// store whose one row (its file gone, so no scan rewrites it) keeps the
// portrait lookup the Deezer switch refused, with the enricher's wait between
// turns three minutes long. With both switches on, the first turn asks Deezer
// for it, the ordinary queue empty. With one switch off, serve asks nothing
// once its enricher waits, a save the console refuses wakes nothing, and the
// console's save of the last switch on wakes it: Deezer is searched by the
// artist's name long before that wait would end, for each switch as the last
// (backlog B761). Deezer's base is the test's for the search alone; its
// answer is no match.
func TestServeResumesDeferredPortraitOnSettingsSave(t *testing.T) {
	persistentMedium(t)
	const poll = 3 * time.Minute
	for _, leg := range []struct{ name, yaml, last, key string }{
		{"direct", "", "", ""},
		{"deezer_last", "  deezerEnabled: false\n", `{"enrichDeezerEnabled":true}`, "enrichDeezerEnabled"},
		{"enrichment_last", "  enabled: false\n", `{"enrichEnabled":true}`, "enrichEnabled"},
	} {
		t.Run(leg.name, func(t *testing.T) {
			mirror := serveSwitchMirror(t)
			deezer := newSwitchCounter(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":[]}`) })
			var idle, woken atomic.Int64
			seed := func(lib string) {
				dataDir := filepath.Join(filepath.Dir(lib), "data")
				if err := os.MkdirAll(dataDir, 0o755); err != nil {
					t.Fatal(err)
				}
				store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				tr := manifest.Track{Path: "Artist/Album/01.flac", Size: 1, ModTime: time.Unix(1_700_000_000, 0),
					Artist: "Artist", Album: "Album", ArtistMBID: switchArtistMBID}
				if err := store.UpsertTrack(context.Background(), &tr); err != nil {
					t.Fatal(err)
				}
				tr.DeferPortrait(switchArtistMBID, manifest.PortraitName{Name: "Artist", Key: "artist"})
				if err := store.MarkEnriched(context.Background(), &tr); err != nil {
					t.Fatal(err)
				}
			}
			yaml := "enrich:\n  musicbrainzBaseURL: " + mirror.srv.URL + "/ws/2\n  coverArtBaseURL: " + mirror.srv.URL + "/caa\n" + leg.yaml
			b := startConsoleBridge(t, yaml, seed, func(o *serveOpts) {
				o.deezerBase = deezer.srv.URL
				o.enricherPoll = poll
				o.enricherBoot = func(e *enrich.Enricher) {
					e.SetOnIdleForTest(func() { idle.Add(1) })
					e.SetOnWakeForTest(func() { woken.Add(1) })
				}
			})
			// searched waits, no longer than within, for Deezer's search by the
			// artist's name.
			searched := func(within time.Duration) bool {
				for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
					if deezer.asked("GET /search/artist") > 0 {
						return true
					}
				}
				return false
			}
			if leg.last == "" {
				if !searched(poll - 30*time.Second) {
					t.Fatalf("deferred portrait missing after enabled turn: Deezer asked %q\n%s", deezer.requests(), b.stderr.String())
				}
			} else {
				untilServed(t, func() bool { return idle.Load() > 0 }, "the enricher's wait between its turns")
				if status, body := patchSettings(t, b, `{"libraryName":""}`); status != http.StatusBadRequest {
					t.Fatalf("PATCH of a blank library name = %d %s, want it refused", status, body)
				}
				if got := deezer.requests(); len(got) != 0 {
					t.Fatalf("Deezer was asked with a switch off:\n%s", strings.Join(got, "\n"))
				}
				status, body := patchSettings(t, b, leg.last)
				if status != http.StatusOK {
					t.Fatalf("PATCH %s = %d %s", leg.last, status, body)
				}
				if on := effectiveSetting(t, b, leg.key); !on {
					t.Fatalf("GET /api/settings says %s is off after it was saved on", leg.key)
				}
				if !searched(poll - 30*time.Second) {
					t.Fatalf("published switch-on did not wake portrait work: %d notification(s), Deezer asked %q", woken.Load(), deezer.requests())
				}
				if n := woken.Load(); n != 1 {
					t.Errorf("the enricher heard %d notification(s), want the switch-on save's one (a refused save sends none)", n)
				}
			}
			if got := deezer.requests(); got[0] != "GET /search/artist?q=Artist&limit=5" {
				t.Errorf("Deezer was asked %q, want the search by the name the row waits by", got[0])
			}
		})
	}
}

// untilServed waits for cond, giving up only at the test binary's deadline
// (serveGiveUpTime), and then names what serve was doing.
func untilServed(t *testing.T, cond func() bool, what string) {
	t.Helper()
	giveUp := serveGiveUp(t)
	for !cond() {
		select {
		case <-giveUp:
			t.Fatalf("gave up waiting for %s\n%s", what, serveStacks())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// effectiveSetting reads key, a switch, from the console's settings.
func effectiveSetting(t *testing.T, b *consoleBridge, key string) bool {
	t.Helper()
	resp, err := b.console.Get(b.adminBase + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	on, _ := got[key].(bool)
	return on
}
