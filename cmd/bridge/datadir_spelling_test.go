package main

// The bridge's own data directory is never served as library content, by
// whatever name a library reaches it. By another name than its own the index
// holds what is found there, and every reader of a library file refuses it.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/library"
)

// servedLibrary is one index and what reads its files: the resolver the /v1
// file routes ask, the loopback route, the DLNA file route and the player's
// library.
type servedLibrary struct {
	store    *manifest.Store
	resolver *bridgefs.Resolver
	loopback string // the loopback route's base URL
	files    http.Handler
	player   *library.Resolver
}

// identifiedDataDir is the data directory at dir with its identity, as serve
// takes it at its start.
func identifiedDataDir(t *testing.T, dir string) fsutil.DataDir {
	t.Helper()
	d, err := fsutil.IdentifyDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// newServedLibrary indexes roots by a scan that knows of no data directory,
// as an index made before the bridge kept its own out may hold, and serves it
// with dataDir as the bridge's own.
func newServedLibrary(t *testing.T, roots []string, dataDir string) servedLibrary {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := manifest.NewScanner(roots, store, "").Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := servedLibrary{store: store, resolver: bridgefs.New(roots).WithDataDir(identifiedDataDir(t, dataDir))}
	adapter := newManifestLibraryAdapter(store, l.resolver, roots, formatgate.All(), testLogger())
	l.files = dlna.FileHandler(adapter, nil, nil, nil)
	srv := dlna.NewLoopbackServer(dlna.LoopbackConfig{
		Library: adapter, Roots: l.resolver.Roots, Enabled: func() bool { return true },
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	l.loopback = srv.BaseURL()
	if l.player, err = library.New(library.Config{Store: store, Paths: l.resolver}); err != nil {
		t.Fatal(err)
	}
	return l
}

// dlnaFile asks the DLNA file route for a track, or for one of its renditions
// by its trailing segment.
func (l servedLibrary) dlnaFile(rel, segment string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	l.files.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, dlna.FilePathPrefix+dlna.TrackID("", rel)+segment, nil))
	return rec
}

// requireIndexed fails unless the index holds rel: the premise of a refusal.
func (l servedLibrary) requireIndexed(t *testing.T, rel string) {
	t.Helper()
	if tr, err := l.store.GetTrack(context.Background(), rel); err != nil || tr == nil {
		t.Fatalf("premise: the index does not hold %s (%v)", rel, err)
	}
}

// requireRefused requires each reader to refuse rel, a file of the data
// directory, with its own answer. The loopback route answers one that leads
// out of every root as it answers any such file, 403 outside_library.
func (l servedLibrary) requireRefused(t *testing.T, rel, content string, outside bool) {
	t.Helper()
	wantStatus, wantCode := http.StatusNotFound, "not_found"
	if outside {
		wantStatus, wantCode = http.StatusForbidden, "outside_library"
	}
	if abs, _, err := l.resolver.ResolveChecked(rel); !errors.Is(err, bridgefs.ErrNotFound) {
		t.Errorf("ResolveChecked(%s) = %q, %v, want ErrNotFound", rel, abs, err)
	}
	if status, body, code := loopbackFetch(t, l.loopback, rel); status != wantStatus || code != wantCode {
		t.Errorf("the loopback route answers %s with %d %q, want %d %s", rel, status, body, wantStatus, wantCode)
	}
	if rec := l.dlnaFile(rel, ""); rec.Code != http.StatusNotFound || rec.Body.String() == content {
		t.Errorf("the DLNA file route answers %s with %d %q, want 404", rel, rec.Code, rec.Body)
	}
	c, err := l.player.Open(context.Background(), library.Reference(rel))
	if err == nil {
		_ = c.Closer.Close()
	}
	if up := (*engine.Unplayable)(nil); !errors.As(err, &up) || up.Reason != library.ReasonOutsideLibrary {
		t.Errorf("the player opens %s: %v, want it refused as %s", rel, err, library.ReasonOutsideLibrary)
	}
}

// requireServed requires each reader to serve rel's content.
func (l servedLibrary) requireServed(t *testing.T, rel, content string) {
	t.Helper()
	if _, _, err := l.resolver.ResolveChecked(rel); err != nil {
		t.Errorf("ResolveChecked(%s): %v", rel, err)
	}
	if status, body, _ := loopbackFetch(t, l.loopback, rel); status != http.StatusOK || string(body) != content {
		t.Errorf("the loopback route answers %s with %d %q, want it served", rel, status, body)
	}
	if rec := l.dlnaFile(rel, ""); rec.Code != http.StatusOK || rec.Body.String() != content {
		t.Errorf("the DLNA file route answers %s with %d %q, want it served", rel, rec.Code, rec.Body)
	}
	c, err := l.player.Open(context.Background(), library.Reference(rel))
	if err != nil {
		t.Errorf("the player opens %s: %v", rel, err)
		return
	}
	_ = c.Closer.Close()
}

// writeSpelled writes content at p, making the folders above it.
func writeSpelled(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// linkSpelled makes link lead to target, or skips where the host makes no
// symbolic link.
func linkSpelled(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
}

func TestAnotherSpellingIsRefusedWhereItIsServed(t *testing.T) {
	const track, held = "a track of the library", "a file of the data directory"
	for _, tc := range []struct {
		name    string
		outside bool // the file leads out of every root
		// at lays the data directory out beside or inside the library root
		// music, which holds a.flac, and answers the roots, the data directory
		// as configured, and the indexed paths of a.flac and of x.flac, which
		// lies in the data directory.
		at func(t *testing.T, tmp, music string) (roots []string, dataDir, beside, rel string)
	}{
		{"a link in a root", true, func(t *testing.T, tmp, music string) ([]string, string, string, string) {
			state := filepath.Join(tmp, "state")
			writeSpelled(t, filepath.Join(state, "x.flac"), held)
			linkSpelled(t, filepath.Join(state, "x.flac"), filepath.Join(music, "to-x.flac"))
			return []string{music}, state, "a.flac", "to-x.flac"
		}},
		{"a root that is a link to it", false, func(t *testing.T, tmp, music string) ([]string, string, string, string) {
			state, link := filepath.Join(tmp, "state"), filepath.Join(tmp, "library")
			writeSpelled(t, filepath.Join(state, "x.flac"), held)
			linkSpelled(t, state, link)
			return []string{music, link}, state, "music/a.flac", "library/x.flac"
		}},
		{"a root that is a link to the folder it is in", false, func(t *testing.T, tmp, music string) ([]string, string, string, string) {
			state, link := filepath.Join(music, "state"), filepath.Join(tmp, "library")
			writeSpelled(t, filepath.Join(state, "x.flac"), held)
			linkSpelled(t, music, link)
			return []string{link}, state, "a.flac", "state/x.flac"
		}},
		{"a data directory configured through a link", false, func(t *testing.T, tmp, music string) ([]string, string, string, string) {
			state, link := filepath.Join(music, "state"), filepath.Join(tmp, "configured")
			writeSpelled(t, filepath.Join(state, "x.flac"), held)
			linkSpelled(t, state, link)
			return []string{music}, link, "a.flac", "state/x.flac"
		}},
		{"a data directory configured in another case", false, func(t *testing.T, _, music string) ([]string, string, string, string) {
			state, other := filepath.Join(music, "state"), filepath.Join(music, "STATE")
			writeSpelled(t, filepath.Join(state, "x.flac"), held)
			if a, err := os.Stat(state); err != nil {
				t.Fatal(err)
			} else if b, err := os.Stat(other); err != nil || !os.SameFile(a, b) {
				t.Skip("this volume tells names apart by case")
			}
			return []string{music}, other, "a.flac", "state/x.flac"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			music := filepath.Join(tmp, "music")
			writeSpelled(t, filepath.Join(music, "a.flac"), track)
			roots, dataDir, beside, rel := tc.at(t, tmp, music)
			l := newServedLibrary(t, roots, dataDir)
			l.requireIndexed(t, rel)
			l.requireRefused(t, rel, held, tc.outside)
			l.requireServed(t, beside, track)
		})
	}

	t.Run("a rendition in it is served", func(t *testing.T) {
		const id, rendition = "upscaled-v2-176400-24", "a rendition of the track"
		music := filepath.Join(t.TempDir(), "music")
		state := filepath.Join(music, "state")
		writeSpelled(t, filepath.Join(music, "a.flac"), track)
		made := filepath.Join(state, "transcoded", "a-"+id+".flac")
		writeSpelled(t, made, rendition)
		l := newServedLibrary(t, []string{music}, state)
		info, err := os.Stat(filepath.Join(music, "a.flac"))
		if err != nil {
			t.Fatal(err)
		}
		if err := l.store.UpsertVariant(context.Background(), manifest.VariantRow{
			SourcePath: "a.flac", VariantID: id, SidecarPath: made, Format: "flac", SampleRate: 176400, BitsPerSample: 24,
			SizeBytes: int64(len(rendition)), SourceMTimeNS: info.ModTime().UnixNano(), SourceSize: info.Size(),
		}); err != nil {
			t.Fatal(err)
		}
		if rec := l.dlnaFile("a.flac", "/variant-"+id+".flac"); rec.Code != http.StatusOK || rec.Body.String() != rendition {
			t.Errorf("the DLNA file route answers the rendition with %d %q, want it served", rec.Code, rec.Body)
		}
	})

	t.Run("a link from one root inside it to a file in another is served", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "state")
		one, two := filepath.Join(state, "one"), filepath.Join(state, "two")
		writeSpelled(t, filepath.Join(state, "x.flac"), held)
		writeSpelled(t, filepath.Join(one, "a.flac"), track)
		writeSpelled(t, filepath.Join(two, "b.flac"), track)
		linkSpelled(t, filepath.Join(two, "b.flac"), filepath.Join(one, "near.flac"))
		linkSpelled(t, filepath.Join(state, "x.flac"), filepath.Join(one, "up.flac"))
		l := newServedLibrary(t, []string{one, two}, state)
		for _, rel := range []string{"one/a.flac", "two/b.flac", "one/near.flac"} {
			l.requireServed(t, rel, track)
		}
		l.requireIndexed(t, "one/up.flac")
		l.requireRefused(t, "one/up.flac", held, true)
	})
}
