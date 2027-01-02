package atlasharvest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// olderBooklet is the PDF the store holds of the release before a fetch.
const olderBooklet = "%PDF-1.3\nthe booklet before this one\n"

// fetchTheBooklet runs one sweep of the booklet downloads against an Atlas
// that answers the release's booklet with answer, over a store that holds an
// older one.
func fetchTheBooklet(t *testing.T, answer http.HandlerFunc) (*fakeBookletSink, *fakeBookletFiles, *loggingtest.Recorder) {
	t.Helper()
	sink, files := newFakeBookletSink(), newFakeBookletFiles()
	sink.toFetch = []BookletFetchItem{{ReleaseMBID: cancelRelease, Etag: "etag-2"}}
	files.files[cancelRelease] = []byte(olderBooklet)
	c := bookletTestClient(t, atlasFake(t, answer), sink, files)
	rec := loggingtest.Record(t)
	if err := c.fetchBooklets(context.Background()); err != nil {
		t.Fatalf("the sweep ended with %v", err)
	}
	return sink, files, rec
}

// sendBody answers with body, whole.
func sendBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

// TestABookletThatIsNoPDFIsAFailedFetch: an answer that does not hold %PDF-
// within its first 1024 bytes is a failed fetch like any other. Nothing
// reaches the store, so an older booklet of the release stays as it is, and
// the attempt is recorded. A PDF whose transfer ends within those bytes is one
// too: what came of it is no booklet.
func TestABookletThatIsNoPDFIsAFailedFetch(t *testing.T) {
	const tail = "1.7\nthe rest of the file\n"
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"a web page", sendBody("<!DOCTYPE html><html><body>Not now.</body></html>")},
		{"nothing", sendBody("")},
		{"four bytes", sendBody("%PDF")},
		{"a header that ends at byte 1024", sendBody(strings.Repeat(" ", 1020) + "%PDF-" + tail)},
		{"a header that begins at byte 1024", sendBody(strings.Repeat(" ", 1024) + "%PDF-" + tail)},
		{"a PDF cut off in its first bytes", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "4096")
			_, _ = io.WriteString(w, "%PDF-"+tail)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, files, rec := fetchTheBooklet(t, tc.answer)

			if got := string(files.files[cancelRelease]); files.writes != 0 || len(files.removed) != 0 || got != olderBooklet {
				t.Errorf("the store was written %d times, %q removed, and holds %d bytes, %.40q; want it left alone, with the older booklet",
					files.writes, files.removed, len(got), got)
			}
			if !slices.Equal(sink.failed, []string{cancelRelease}) {
				t.Errorf("failed fetches = %q, want the release once", sink.failed)
			}
			if len(sink.fetched) != 0 || len(sink.unavail) != 0 || len(sink.tags) != 0 {
				t.Errorf("fetched %q, unavailable %q, tags %q; want none of them", sink.fetched, sink.unavail, sink.tags)
			}
			mustReportOnce(t, rec, "atlasharvest.booklet_fetch_failed")
		})
	}
}

// TestABookletWhoseHeaderIsWithinItsFirst1024BytesIsStoredWhole: some real
// files have a few bytes in front of their header, and PDF readers look for it
// within the same stretch. Whatever was looked at is stored with the rest,
// byte for byte, in a file shorter than that stretch as well.
func TestABookletWhoseHeaderIsWithinItsFirst1024BytesIsStoredWhole(t *testing.T) {
	var rest bytes.Buffer
	for i := range 5000 {
		rest.WriteByte(byte(i % 251))
	}
	for _, tc := range []struct{ name, body string }{
		{"at byte 0", "%PDF-1.7\n" + rest.String()},
		{"after a byte order mark", "\xef\xbb\xbf%PDF-1.7\n" + rest.String()},
		{"ending at byte 1023", rest.String()[:1019] + "%PDF-1.7\n" + rest.String()},
		{"in a file of a few bytes", "%PDF-1.7\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, files, rec := fetchTheBooklet(t, sendBody(tc.body))

			if got := files.files[cancelRelease]; string(got) != tc.body {
				t.Errorf("the store holds %d bytes that differ from the %d sent", len(got), len(tc.body))
			}
			if !slices.Equal(sink.fetched, []string{cancelRelease}) || len(sink.failed) != 0 {
				t.Errorf("fetched %q, failed %q; want the release fetched once", sink.fetched, sink.failed)
			}
			if got := rec.Failures(); len(got) != 0 {
				t.Errorf("a booklet that was stored is logged as a failure:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// TestABookletOverTheCapLeavesTheStoredOne: a booklet of exactly the cap is
// stored whole. With one byte more it is a failed fetch like any other, and
// the store keeps the booklet of an earlier fetch, which nothing replaces or
// removes meanwhile.
func TestABookletOverTheCapLeavesTheStoredOne(t *testing.T) {
	for _, tc := range []struct {
		name            string
		size            int
		stored          int
		fetched, failed []string
	}{
		{"the cap", maxBookletBytes, maxBookletBytes, []string{cancelRelease}, nil},
		{"one byte more", maxBookletBytes + 1, len(olderBooklet), nil, []string{cancelRelease}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, files, rec := fetchTheBooklet(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "%PDF-")
				_, _ = io.CopyN(w, zeros{}, int64(tc.size-len("%PDF-")))
			})

			got := files.files[cancelRelease]
			if len(got) != tc.stored || !bytes.HasPrefix(got, []byte("%PDF-")) {
				t.Errorf("the store holds %d bytes, %.8q; want a PDF of %d", len(got), got, tc.stored)
			}
			if tc.failed != nil {
				if string(got) != olderBooklet {
					t.Errorf("the store holds %.40q, want the older booklet", got)
				}
				mustReportOnce(t, rec, "atlasharvest.booklet_fetch_failed")
			}
			if len(files.removed) != 0 {
				t.Errorf("%q removed from the store, want nothing", files.removed)
			}
			if !slices.Equal(sink.fetched, tc.fetched) || !slices.Equal(sink.failed, tc.failed) {
				t.Errorf("fetched %q, failed %q; want %q and %q", sink.fetched, sink.failed, tc.fetched, tc.failed)
			}
		})
	}
}

// zeros is a body of zeros without an end.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
