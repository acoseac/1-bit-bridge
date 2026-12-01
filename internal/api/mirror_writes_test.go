package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// The copy route's writes across what changes under them: the library hold,
// the signer's answers, the clock.

// setAt makes the hold state's at epoch, confirmed now.
func (f *mirrorHold) setAt(state directmedia.HoldState, epoch int64) {
	now := time.Now()
	f.p.Store(&directmedia.Snapshot{Hold: directmedia.Hold{State: state, Epoch: epoch, Since: now.Add(-time.Hour).UTC(),
		CheckedAt: now, ValidUntil: now.Add(time.Hour), Version: epoch}})
}

// heldSigner holds the first request to path until release is closed,
// saying so on held, and runs hook (where set) on every request; the rest
// is stubSigner's.
type heldSigner struct {
	*stubSigner
	path    string
	held    chan struct{}
	release chan struct{}
	once    sync.Once
	hook    func(path string)
}

func (h *heldSigner) Do(ctx context.Context, method, path string, body []byte, header http.Header) (*directmedia.Answer, error) {
	if h.hook != nil {
		h.hook(path)
	}
	if path == h.path {
		first := false
		h.once.Do(func() { first = true })
		if first {
			close(h.held)
			<-h.release
		}
	}
	return h.stubSigner.Do(ctx, method, path, body, header)
}

// holdAt makes f's signer hold its first request to path.
func holdAt(f *mirrorFixture, path string) *heldSigner {
	h := &heldSigner{stubSigner: f.signer, path: path, held: make(chan struct{}), release: make(chan struct{})}
	f.srv.mirror.Signer = h
	return h
}

func verifiedAnswer(size int64, sha string) *directmedia.Answer {
	return signerOK(`{"state":"verified","size":` + strconv.FormatInt(size, 10) + `,"sha256":"` + sha + `"}`)
}

// commitInBackground sends a commit while the signer holds its answer, and
// hands its answer on.
func commitInBackground(t *testing.T, f *mirrorFixture, token, body string) <-chan mirrorAnswer {
	done := make(chan mirrorAnswer, 1)
	go func() { done <- f.do(t, "POST", "/v1/mirror/commit", token, body) }()
	return done
}

// TestARedemptionWhileTheLibraryIsHeldSpendsNoCode: the library hold comes
// before the code: held is 403 library_held and unknown 503, each leaving
// the code to redeem once the hold is active again.
func TestARedemptionWhileTheLibraryIsHeldSpendsNoCode(t *testing.T) {
	f := newMirrorFixture(t, true)
	_, tok, err := f.sync.Mint("home")
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := f.codes.Issue(tok)
	if err != nil {
		t.Fatal(err)
	}
	redeem := func() mirrorAnswer { return f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`) }
	f.hold.set(directmedia.HoldHeld, "lapsed")
	held := redeem()
	wantMirrorAnswer(t, held, 403, "library_held")
	if held.header.Get(directmedia.HeaderErrorScope) != "library" {
		t.Errorf("library_held's scope: %v", held.header)
	}
	f.hold.set(directmedia.HoldUnknown)
	wantMirrorAnswer(t, redeem(), 503, "policy_unavailable")
	f.hold.set(directmedia.HoldActive)
	if a := redeem(); a.status != 200 {
		t.Fatalf("the code once the hold is active again: %d %s", a.status, a.raw)
	}
}

// TestACommitAdmittedBeforeAHoldIsRefusedAfterIt: a commit admitted at one
// epoch whose verification spans a hold placed and released (a new epoch)
// publishes nothing.
func TestACommitAdmittedBeforeAHoldIsRefusedAfterIt(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.hold.setAt(directmedia.HoldActive, 1)
	h := holdAt(f, "/v1/mirror/commit")
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, mshaA))
	done := commitInBackground(t, f, home, commitBody("o1", "A/1.flac", "v1", 100, mshaA))
	<-h.held
	f.hold.setAt(directmedia.HoldHeld, 2)
	f.hold.setAt(directmedia.HoldActive, 3)
	close(h.release)
	wantMirrorAnswer(t, <-done, 503, "policy_unavailable")
	if _, ok, _ := f.mstore.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac"); ok {
		t.Fatal("a commit admitted before the hold was published after it")
	}
}

// TestADelayedCommitOfAnEarlierObjectMovesNoFileBack: two files share o1,
// one moves on to o2; a commit of its o1 sent again late is refused, and
// the file stays at o2, which stays live.
func TestADelayedCommitOfAnEarlierObjectMovesNoFileBack(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	ctx := context.Background()
	steps := []struct {
		program, path, body string
		answer              *directmedia.Answer
	}{
		{"/v1/mirror/admit", "/v1/mirror/upload", uploadBody("A/1.flac", "v1", 100, mshaA),
			signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"` + capabilityExpiry() + `","partSize":33554432}`)},
		{"/v1/mirror/commit", "/v1/mirror/commit", commitBody("o1", "A/1.flac", "v1", 100, mshaA), verifiedAnswer(100, mshaA)},
		{"", "/v1/mirror/upload", uploadBody("B/1.flac", "v1", 100, mshaA), nil},
		{"/v1/mirror/admit", "/v1/mirror/upload", uploadBody("A/1.flac", "v2", 100, mshaB),
			signerOK(`{"objectId":"o2","url":"https://upload.example/u","expiresAt":"` + capabilityExpiry() + `","partSize":33554432}`)},
		{"/v1/mirror/commit", "/v1/mirror/commit", commitBody("o2", "A/1.flac", "v2", 100, mshaB), verifiedAnswer(100, mshaB)},
	}
	for _, s := range steps {
		if s.program != "" {
			f.signer.program(s.program, s.answer)
		}
		if a := f.do(t, "POST", s.path, home, s.body); a.status != 200 {
			t.Fatalf("%s %s: %d %s", s.path, s.body, a.status, a.raw)
		}
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/commit", home, commitBody("o1", "A/1.flac", "v1", 100, mshaA)), 409, "object_committed")
	e, ok, err := f.mstore.MirrorFileOf(ctx, "home", "Music", "A/1.flac")
	if err != nil || !ok || e.Version != "v2" || e.Object.ObjectID != "o2" {
		t.Fatalf("A/1.flac after the late commit: %+v %v %v", e, ok, err)
	}
	if o, ok, _ := f.mstore.MirrorObjectOf(ctx, "home", "o2"); !ok || o.PendingSince != 0 || o.Refs != 1 {
		t.Fatalf("o2 after the late commit: %+v", o)
	}
}

// TestAVerifiedObjectAHoldRefusesIsPublishedByARetry: the signer verified
// the object and the hold refused its publication; once the hold is active
// again the home bridge's retry meets the signer's reservation_not_found,
// asks the outcome and publishes it.
func TestAVerifiedObjectAHoldRefusesIsPublishedByARetry(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.hold.setAt(directmedia.HoldActive, 1)
	h := holdAt(f, "/v1/mirror/commit")
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, mshaA), signerRefusal(404, "reservation_not_found"))
	f.signer.program("/v1/mirror/outcome", verifiedAnswer(100, mshaA))
	body := commitBody("o1", "A/1.flac", "v1", 100, mshaA)
	done := commitInBackground(t, f, home, body)
	<-h.held
	f.hold.setAt(directmedia.HoldHeld, 2)
	close(h.release)
	wantMirrorAnswer(t, <-done, 403, "library_held")
	f.hold.setAt(directmedia.HoldActive, 3)
	if a := f.do(t, "POST", "/v1/mirror/commit", home, body); a.status != 200 {
		t.Fatalf("the retry once the hold is active again: %d %s", a.status, a.raw)
	}
	if e, ok, _ := f.mstore.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac"); !ok || e.Object.ObjectID != "o1" {
		t.Fatalf("A/1.flac after the retry: %+v %v", e, ok)
	}
}

// TestAVerifiedObjectADeletingHoldRefusesIsPendingDeletion: the signer
// verified the object and a deleting hold refused its publication: the
// object is listed for the deletion helper at once.
func TestAVerifiedObjectADeletingHoldRefusesIsPendingDeletion(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.hold.setAt(directmedia.HoldActive, 1)
	h := holdAt(f, "/v1/mirror/commit")
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, mshaA))
	done := commitInBackground(t, f, home, commitBody("o1", "A/1.flac", "v1", 100, mshaA))
	<-h.held
	f.hold.setAt(directmedia.HoldDeleting, 2)
	close(h.release)
	wantMirrorAnswer(t, <-done, 403, "library_held")
	pending, err := f.mstore.MirrorPendingDeletions(context.Background())
	if err != nil || len(pending) != 1 || pending[0].BridgeID != "home" || pending[0].ObjectID != "o1" {
		t.Fatalf("pending deletions: %+v, %v; want home/o1", pending, err)
	}
}

// TestACapabilityThatExpiresWhileTheSignerAnswersIsRefused: a capability is
// held to its expiry at the time the signer's answer comes back, not at the
// time the request went out.
func TestACapabilityThatExpiresWhileTheSignerAnswersIsRefused(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	start := time.Now()
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	f.srv.mirror.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	expiry := start.Add(5 * time.Minute).UTC().Format(time.RFC3339)
	h := holdAt(f, "")
	h.hook = func(path string) {
		if path == "/v1/mirror/admit" || path == "/v1/mirror/read" {
			clock.Add(int64(10 * time.Minute))
		}
	}
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"`+expiry+`","partSize":33554432}`))
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA)), 503, "media_unavailable")
}

// TestAnUploadOfASmallFileTakesAPartOfItsOwnSize: a file below the multipart
// minimum goes up as one part, its part size its own.
func TestAnUploadOfASmallFileTakesAPartOfItsOwnSize(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"`+capabilityExpiry()+`","partSize":307200}`))
	a := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 307200, mshaA))
	if a.status != 200 || a.body["partSize"] != float64(307200) {
		t.Fatalf("a small file's upload: %d %s", a.status, a.raw)
	}
}

// TestAnAdmissionTheChecksRefuseReleasesItsReservation: a fresh reservation
// whose capability the bridge refuses is released at the signer.
func TestAnAdmissionTheChecksRefuseReleasesItsReservation(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://other.example/u","expiresAt":"`+capabilityExpiry()+`","partSize":33554432}`))
	f.signer.program("/v1/mirror/abort", signerOK(`{"state":"released"}`))
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA)), 503, "media_unavailable")
	for _, r := range f.signer.requests() {
		if r.path == "/v1/mirror/abort" && r.body["objectId"] == "o1" && r.body["bridgeId"] == "home" {
			return
		}
	}
	t.Fatalf("no release of o1 among the signer's requests: %+v", f.signer.requests())
}
