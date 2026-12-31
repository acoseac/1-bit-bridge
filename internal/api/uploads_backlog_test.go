package api

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// unconfirmed is what the library index says of the receipts that wait for a proof
// document: they are of so many bytes.
type unconfirmed struct{ bytes atomic.Int64 }

func (u *unconfirmed) UnprovenUploads(context.Context, string) (bytes, oldest int64, err error) {
	return u.bytes.Load(), 1, nil
}

func (*unconfirmed) ProveUploadsByDocument(context.Context, string) (int64, error) { return 0, nil }

func (*unconfirmed) UnprovenUploadReceipts(context.Context, string, int64, string, int) ([]manifest.UploadReceipt, error) {
	return nil, nil
}

func (*unconfirmed) DropUploadReceipt(context.Context, manifest.UploadReceipt) (bool, error) {
	return false, nil
}

// TestTooMuchUnconfirmedMusicHoldsBackMore: where a proof document says what is stored,
// the capacity names the bytes that wait for it. At the limit a new session and a commit
// are told to come back in a minute, and nothing else is. Once less waits, the commit
// that was held back brings its files in.
func TestTooMuchUnconfirmedMusicHoldsBackMore(t *testing.T) {
	const capacity = "/v1/uploads/capacity"
	plain := newReceivingBridge(t)
	if got := plain.ask(plain.sender, "GET", capacity, nil); got.code != http.StatusOK || strings.Contains(got.body, "backlogBytes") {
		t.Errorf("a bridge that asks for no proof answers %v, want nothing of what waits for one", got)
	}

	var waits unconfirmed
	b := newReceivingBridge(t, upload.WithStagingDir(t.TempDir()),
		upload.WithReceiverProof(filepath.Join(t.TempDir(), "proof.json"), 1000, &waits))
	says := func(want int64) {
		t.Helper()
		if got := answered[uploadCapacityDTO](t, b.ask(b.sender, "GET", capacity, nil), http.StatusOK); got.BacklogBytes == nil || *got.BacklogBytes != want {
			t.Errorf("the capacity is %+v, want %d bytes that wait", got, want)
		}
	}
	comeBack := func(what string, r reply) {
		t.Helper()
		r.refused(t, http.StatusTooManyRequests, "backlog_full")
		if got := r.header.Get("Retry-After"); got != "60" {
			t.Errorf("%s may be tried again after %q, want 60 seconds", what, got)
		}
	}
	says(0)
	f, g := song{"Album/01.flac", "first"}, song{"Album/02.flac", "second"}
	sess := b.sent(t, f)
	open := answered[uploadSessionDTO](t, b.create(b.sender, g), http.StatusCreated)

	waits.bytes.Store(1000)
	says(1000)
	comeBack("a new session", b.create(b.sender, song{"Album/03.flac", "third"}))
	comeBack("a commit", b.commit(b.sender, sess.ID))
	if got := b.inLibrary(f.path); got != "" {
		t.Errorf("the library has %q after a commit that was held back", got)
	}
	b.commit(b.stranger, sess.ID).refused(t, http.StatusNotFound, "not_found")
	b.commit(b.sender, noSession).refused(t, http.StatusNotFound, "not_found")
	for what, r := range map[string]reply{
		"a chunk":   b.put(b.sender, open.ID, open.Files[0].ID, 0, strings.NewReader(g.body), g.body),
		"a session": b.status(b.sender, sess.ID),
		"a check":   b.check(b.sender, f),
	} {
		if r.code != http.StatusOK {
			t.Errorf("%s is answered %v at the limit, want it as ever", what, r)
		}
	}

	waits.bytes.Store(999)
	for what, sid := range map[string]string{f.body: sess.ID, g.body: open.ID} {
		if got := statesOf(b.commit(b.sender, sid)); got != upload.StateReceived {
			t.Errorf("the commit of %q once less waits is %q, want %q", what, got, upload.StateReceived)
		}
	}
	if got := b.inLibrary(f.path) + b.inLibrary(g.path); got != f.body+g.body {
		t.Errorf("the library has %q, want both files", got)
	}
}
