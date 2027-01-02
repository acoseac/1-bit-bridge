package atlasharvest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBookletSink is an in-memory BookletSink recording verdicts + tags.
type fakeBookletSink struct {
	universe  []string
	toCheck   []string // returned by BookletsToCheck
	toFetch   []BookletFetchItem
	toRepair  []BookletFetchItem
	available map[string]string // mbid → etag recorded available
	missed    map[string]int    // mbid → miss count
	tags      map[string]string // mbid → last stamped tag
	fetched   []string
	failed    []string // MarkBookletFetchFailed calls, in order
	unavail   []string
	gcSeen    []string // universes DeleteBookletsNotIn saw
	gcOrphans []string // what it returns

	// calls records the ORDER of the availability / tag writes so the
	// "stamp the tag before marking available" contract can be
	// asserted; failTagStamp injects a stamp failure to prove the
	// release is left un-marked (and so stays in the check queue).
	calls        []string
	failTagStamp bool

	// markFetchFailedErr is returned by MarkBookletFetchFailed under a LIVE
	// ctx, so a test can prove a genuine stamp failure is still logged.
	markFetchFailedErr error
}

func newFakeBookletSink() *fakeBookletSink {
	return &fakeBookletSink{
		available: map[string]string{},
		missed:    map[string]int{},
		tags:      map[string]string{},
	}
}

func (f *fakeBookletSink) DistinctAlbumReleaseMBIDs(context.Context) ([]string, error) {
	return f.universe, nil
}
func (f *fakeBookletSink) BookletsToCheck(_ context.Context, candidates []string, _ int) ([]string, error) {
	if f.toCheck != nil {
		return f.toCheck, nil
	}
	return candidates, nil
}
func (f *fakeBookletSink) UpsertBookletAvailability(_ context.Context, mbid string, available bool, etag string, _ int64) error {
	if available {
		f.calls = append(f.calls, "available:"+mbid)
		f.available[mbid] = etag
	} else {
		f.missed[mbid]++
	}
	return nil
}
func (f *fakeBookletSink) SetBookletTagAndBumpIndex(_ context.Context, mbid, tag string) (int64, error) {
	f.calls = append(f.calls, "tag:"+mbid)
	if f.failTagStamp {
		return 0, errors.New("injected tag-stamp failure")
	}
	f.tags[mbid] = tag
	return 1, nil
}
func (f *fakeBookletSink) BookletsToFetch(_ context.Context, limit, _ int) ([]BookletFetchItem, error) {
	if limit < len(f.toFetch) {
		return f.toFetch[:limit], nil
	}
	return f.toFetch, nil
}

// BookletTagsToRepair and LibraryWatermark are the tag repair's two reads.
// The library has a watermark only while a test puts something to repair in
// it, so a tick of any other test runs no repair.
func (f *fakeBookletSink) BookletTagsToRepair(context.Context) ([]BookletFetchItem, error) {
	return f.toRepair, nil
}
func (f *fakeBookletSink) LibraryWatermark(context.Context) (int64, bool, error) {
	return 1, len(f.toRepair) > 0, nil
}
func (f *fakeBookletSink) MarkBookletFetched(_ context.Context, mbid string) error {
	f.fetched = append(f.fetched, mbid)
	return nil
}
func (f *fakeBookletSink) MarkBookletFetchFailed(ctx context.Context, mbid string) error {
	f.failed = append(f.failed, mbid)
	// Mirror the real store: SQLite's ExecContext surfaces the ctx error, so
	// during shutdown this write fails for every in-flight booklet — which is
	// exactly what the log-gating branch exists to keep out of the journal.
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.markFetchFailedErr
}
func (f *fakeBookletSink) MarkBookletUnavailable(_ context.Context, mbid string) error {
	f.unavail = append(f.unavail, mbid)
	return nil
}
func (f *fakeBookletSink) DeleteBookletsNotIn(_ context.Context, universe []string) ([]string, error) {
	f.gcSeen = append(f.gcSeen, strings.Join(universe, ","))
	return f.gcOrphans, nil
}

// fakeBookletFiles is an in-memory BookletFileStore.
type fakeBookletFiles struct {
	mu      sync.Mutex
	files   map[string][]byte
	writes  int // WriteBooklet calls, the ones that stored nothing included
	removed []string
}

func newFakeBookletFiles() *fakeBookletFiles {
	return &fakeBookletFiles{files: map[string][]byte{}}
}

func (f *fakeBookletFiles) WriteBooklet(mbid string, r io.Reader) error {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if err != nil {
		return err
	}
	f.files[mbid] = b
	return nil
}

func (f *fakeBookletFiles) RemoveBooklet(mbid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, mbid)
	f.removed = append(f.removed, mbid)
	return nil
}

// bookletTestClient builds a Client whose harvest legs are quiet (recent
// submit, drained results) so ticks exercise only the booklet loops.
//
// atlas is the fake Atlas, a TLS server as the real one is (the store holds
// an https base or none), and the client trusts its certificate. Nil for a
// test that makes no request: the credential then names a host no request
// is ever sent to.
func bookletTestClient(t *testing.T, atlas *httptest.Server, sink *fakeBookletSink, files *fakeBookletFiles) *Client {
	t.Helper()
	state := mustOpenState(t, filepath.Join(t.TempDir(), "state.json"))
	c := &Client{State: state, MBIDs: &fakeMBIDs{}, Sink: &fakeSink{}, Booklets: sink}
	base := "https://atlas.invalid"
	if atlas != nil {
		base, c.HTTP = atlas.URL, atlas.Client()
	}
	if err := state.SetCredential("test-token", base, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := state.SetLastSubmit(state.Snapshot().AtlasBaseURL, time.Now()); err != nil {
		t.Fatal(err)
	}
	if files != nil {
		c.BookletFiles = files
	}
	return c
}

// quietResults answers the poll leg with an empty page.
func quietResults(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/v1/atlas/harvest/results" {
		_ = json.NewEncoder(w).Encode(resultsResponse{})
		return true
	}
	return false
}

func TestBookletCheckCycleRecordsVerdictsAndStampsTags(t *testing.T) {
	const (
		relAvail = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		relMiss  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	pdf := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("x"), 64)...)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		switch {
		case r.URL.Path == "/v1/atlas/harvest/booklets/check":
			var body bookletsCheckRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{Booklets: []bookletsCheckItem{
				{MBID: relAvail, Etag: "etag-1", Bytes: int64(len(pdf))},
			}})
		case strings.HasPrefix(r.URL.Path, "/v1/atlas/release/") && strings.HasSuffix(r.URL.Path, "/booklet"):
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(pdf)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.universe = []string{relAvail, relMiss}
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: relAvail, Etag: "etag-1"}}
	files := newFakeBookletFiles()
	c := bookletTestClient(t, srv, sink, files)

	c.tick(context.Background())

	if got := sink.available[relAvail]; got != "etag-1" {
		t.Errorf("available[%s] = %q, want etag-1", relAvail, got)
	}
	if sink.missed[relMiss] != 1 {
		t.Errorf("missed[%s] = %d, want 1", relMiss, sink.missed[relMiss])
	}
	if sink.tags[relAvail] != "etag-1" {
		t.Errorf("tag stamped = %q, want etag-1", sink.tags[relAvail])
	}
	if _, tagged := sink.tags[relMiss]; tagged {
		t.Error("miss row got a tag stamp, want none")
	}
	// The fetch sweep downloaded the available PDF + marked it.
	if !bytes.Equal(files.files[relAvail], pdf) {
		t.Errorf("fetched bytes = %d, want %d", len(files.files[relAvail]), len(pdf))
	}
	if len(sink.fetched) != 1 || sink.fetched[0] != relAvail {
		t.Errorf("fetched marks = %v", sink.fetched)
	}
	// GC ran over the same universe.
	if len(sink.gcSeen) != 1 || sink.gcSeen[0] != relAvail+","+relMiss {
		t.Errorf("gc universes = %v", sink.gcSeen)
	}
	// The check stamp persisted → a second tick doesn't re-check.
	if st := c.State.Snapshot(); st.LastBookletCheckAt.IsZero() {
		t.Error("LastBookletCheckAt not stamped after a successful cycle")
	}
}

func TestBookletCheckToleratesPreBookletAtlas(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound) // old Atlas: no booklets endpoint
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.universe = []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	c := bookletTestClient(t, srv, sink, nil)
	c.tick(context.Background())

	// No verdicts, no credential wipe, and the stamp advanced so the next
	// attempt waits a full interval instead of retrying every tick.
	if len(sink.available) != 0 || len(sink.missed) != 0 {
		t.Errorf("verdicts recorded against a 404 endpoint: %v / %v", sink.available, sink.missed)
	}
	st := c.State.Snapshot()
	if st.Token == "" {
		t.Error("credential was wiped by a pre-booklet Atlas 404 — must only happen on 401/403")
	}
	if st.LastBookletCheckAt.IsZero() {
		t.Error("LastBookletCheckAt not stamped on endpoint-missing")
	}
}

func TestBookletFetch404FlipsUnavailableAndClearsTag(t *testing.T) {
	const rel = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path == "/v1/atlas/harvest/booklets/check" {
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{})
			return
		}
		w.WriteHeader(http.StatusNotFound) // booklet gone upstream
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: rel, Etag: "etag-1"}}
	files := newFakeBookletFiles()
	c := bookletTestClient(t, srv, sink, files)
	c.tick(context.Background())

	if len(sink.unavail) != 1 || sink.unavail[0] != rel {
		t.Errorf("unavailable marks = %v, want [%s]", sink.unavail, rel)
	}
	if tag, ok := sink.tags[rel]; !ok || tag != "" {
		t.Errorf("tag = (%q, %v), want cleared (empty stamp)", tag, ok)
	}
	if len(sink.fetched) != 0 {
		t.Errorf("fetched marks = %v, want none", sink.fetched)
	}
}

func TestBookletFetchRefusesOversizedPDF(t *testing.T) {
	const rel = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path == "/v1/atlas/harvest/booklets/check" {
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{})
			return
		}
		// Stream past the cap. The bytes begin as a PDF does, so it is the
		// cap that refuses them.
		w.Header().Set("Content-Type", "application/pdf")
		chunk := bytes.Repeat([]byte("y"), 1<<20)
		copy(chunk, "%PDF-")
		total := 0
		for total <= maxBookletBytes+1 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			total += len(chunk)
		}
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: rel, Etag: "e"}}
	files := newFakeBookletFiles()
	c := bookletTestClient(t, srv, sink, files)
	logs := captureLogs(c)
	c.tick(context.Background())

	if want := fmt.Sprintf("exceeds %d byte cap", maxBookletBytes); !strings.Contains(logs.String(), want) {
		t.Errorf("the failed fetch does not say %q:\n%s", want, logs.String())
	}
	if len(sink.fetched) != 0 {
		t.Errorf("oversized PDF was marked fetched")
	}
	files.mu.Lock()
	_, present := files.files[rel]
	files.mu.Unlock()
	if present {
		t.Error("oversized PDF left a partial file in the store, want none")
	}
}

// TestBookletGCSkippedWhileScanInProgress pins B46: the orphan GC is skipped
// while a library scan is running, because a wipe+rescan (admin root add/remove)
// leaves DistinctAlbumReleaseMBIDs returning a NON-empty-but-partial universe
// (fs tracks wiped, UPnP-routed albums still present) that would otherwise GC
// every filesystem album's booklet. A nil hook (production default) runs GC as
// before.
func TestBookletGCSkippedWhileScanInProgress(t *testing.T) {
	const rel = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	sink := newFakeBookletSink()
	c := &Client{Booklets: sink, ScanInProgress: func() bool { return true }}

	c.gcBooklets(context.Background(), []string{rel})
	if len(sink.gcSeen) != 0 {
		t.Fatalf("GC ran during a scan; DeleteBookletsNotIn saw %v", sink.gcSeen)
	}

	// No scan in progress → GC runs normally.
	c.ScanInProgress = func() bool { return false }
	c.gcBooklets(context.Background(), []string{rel})
	if len(sink.gcSeen) != 1 {
		t.Fatalf("GC must run when no scan is in progress; gcSeen = %v", sink.gcSeen)
	}

	// nil hook (production default) → GC runs (prior behavior).
	c.ScanInProgress = nil
	c.gcBooklets(context.Background(), []string{rel})
	if len(sink.gcSeen) != 2 {
		t.Fatalf("nil ScanInProgress must run GC; gcSeen = %v", sink.gcSeen)
	}
}

// TestBookletFetch401WipesCredential pins Q45: a 401/403 on the booklet FETCH
// endpoint wipes the credential (via handleErr), matching the check/poll legs.
// Pre-fix fetchBookletPDF classified 401/403 as errUnauthorized but the sole
// caller swallowed it, so the credential-wipe never fired from the fetch path.
func TestBookletFetch401WipesCredential(t *testing.T) {
	const rel = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path == "/v1/atlas/harvest/booklets/check" {
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{})
			return
		}
		// The booklet FETCH endpoint rejects the token.
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: rel, Etag: "e"}}
	files := newFakeBookletFiles()
	c := bookletTestClient(t, srv, sink, files)
	c.tick(context.Background())

	if tok := c.State.Snapshot().Token; tok != "" {
		t.Errorf("token = %q, want cleared — a 401 on the booklet FETCH must wipe the credential", tok)
	}
	if len(sink.fetched) != 0 {
		t.Errorf("fetched marks = %v, want none after a 401", sink.fetched)
	}
}

func TestNudgeBookletFetchPrioritizes(t *testing.T) {
	const (
		relTapped = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		relQueued = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	var served []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path == "/v1/atlas/harvest/booklets/check" {
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/atlas/release/") {
			parts := strings.Split(r.URL.Path, "/")
			served = append(served, parts[4])
			_, _ = w.Write([]byte("%PDF-1.4"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sink := newFakeBookletSink()
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: relQueued, Etag: "e"}}
	files := newFakeBookletFiles()
	c := bookletTestClient(t, srv, sink, files)
	c.NudgeBookletFetch(relTapped)
	c.tick(context.Background())

	if len(served) < 2 || served[0] != relTapped {
		t.Errorf("serve order = %v, want the nudged MBID first", served)
	}
}

// bookletCheckOnlyServer answers the check endpoint with a single
// available release and nothing else — enough to drive one tick
// through the hit branch.
func bookletCheckOnlyServer(t *testing.T, mbid, etag string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if quietResults(w, r) {
			return
		}
		if r.URL.Path == "/v1/atlas/harvest/booklets/check" {
			_ = json.NewEncoder(w).Encode(bookletsCheckResponse{Booklets: []bookletsCheckItem{
				{MBID: mbid, Etag: etag, Bytes: 1024},
			}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The wire tag must be stamped BEFORE the release is marked available.
//
// BookletsToCheck only re-queues rows with available = 0, so
// availability is the latch that removes a release from the check
// rotation. Marking it first meant a failing tag stamp left the row
// available = 1 with NO tag — permanently outside the queue, with the
// booklet invisible to iOS and no recovery short of a manual DB edit.
func TestBookletCheck_StampsTagBeforeMarkingAvailable(t *testing.T) {
	const rel = "11111111-1111-4111-8111-111111111111"
	srv := bookletCheckOnlyServer(t, rel, "etag-1")

	sink := newFakeBookletSink()
	sink.universe = []string{rel}
	c := bookletTestClient(t, srv, sink, newFakeBookletFiles())

	c.tick(context.Background())

	want := []string{"tag:" + rel, "available:" + rel}
	if len(sink.calls) != 2 || sink.calls[0] != want[0] || sink.calls[1] != want[1] {
		t.Fatalf("write order = %v, want %v — availability is the latch that "+
			"removes a release from the check queue, so it must be written LAST",
			sink.calls, want)
	}
}

// A failing tag stamp must leave the release un-marked, so the next
// cycle re-queues it rather than stranding it outside the rotation.
func TestBookletCheck_TagStampFailureLeavesReleaseUnavailable(t *testing.T) {
	const rel = "22222222-2222-4222-8222-222222222222"
	srv := bookletCheckOnlyServer(t, rel, "etag-1")

	sink := newFakeBookletSink()
	sink.universe = []string{rel}
	sink.failTagStamp = true
	c := bookletTestClient(t, srv, sink, newFakeBookletFiles())

	c.tick(context.Background())

	if _, marked := sink.available[rel]; marked {
		t.Fatal("release was marked available even though the tag stamp failed: " +
			"BookletsToCheck will never re-queue it, so the booklet is stranded")
	}
}
