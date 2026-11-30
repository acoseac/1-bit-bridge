//go:build linux

package mirror

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The copy's work against the signer's fake (directmediatest) on the real
// transport (directmedia.Signer), which reads peers' credentials on Linux
// alone.

// holdFacts is a state reader whose library hold the test sets.
type holdFacts struct {
	p atomic.Pointer[directmedia.Snapshot]
}

func (f *holdFacts) Snapshot() *directmedia.Snapshot { return f.p.Load() }
func (f *holdFacts) HoldAdmits(epoch int64) bool {
	return f.Snapshot().Hold.AdmitsAt(epoch, time.Now())
}

// set makes the hold state's, confirmed now, or confirmed past the bound
// where stale is set.
func (f *holdFacts) set(state directmedia.HoldState, stale bool, reasons ...string) {
	now := time.Now()
	checked := now
	if stale {
		checked = now.Add(-directmedia.ConfirmBound - time.Second)
	}
	h := directmedia.Hold{State: state, Reasons: reasons, Epoch: 1, Since: now.Add(-time.Hour).UTC(),
		CheckedAt: checked, ValidUntil: now.Add(time.Hour), Version: 1}
	if state == directmedia.HoldUnknown {
		h = directmedia.Hold{State: state, Reason: directmedia.ReasonMissing}
	}
	f.p.Store(&directmedia.Snapshot{Hold: h})
}

type serviceRig struct {
	svc    *Service
	facts  *holdFacts
	store  *manifest.Store
	signer *directmediatest.Signer
}

func newServiceRig(t *testing.T, answers ...directmediatest.Answer) *serviceRig {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sig := directmediatest.Start(t, answers...)
	facts := &holdFacts{}
	facts.set(directmedia.HoldActive, false)
	return &serviceRig{
		svc: &Service{
			Facts: facts, Signer: &directmedia.Signer{Socket: sig.Socket, UID: os.Getuid()}, Store: store, Links: linkedLinks{},
			CapabilityHost: "media.example", UploadHost: "upload.example",
		},
		facts: facts, store: store, signer: sig,
	}
}

func answer(status int, body string) directmediatest.Answer {
	return directmediatest.Answer{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
}

func refusal(status int, code string, extra ...string) directmediatest.Answer {
	h := http.Header{"Content-Type": {"application/json"}, directmedia.HeaderErrorCode: {code}}
	for i := 0; i+1 < len(extra); i += 2 {
		h.Set(extra[i], extra[i+1])
	}
	return directmediatest.Answer{Status: status, Header: h, Body: `{"error":"` + code + `","message":"m"}`}
}

func soon() string { return time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339) }

func uploadCapability(id string) directmediatest.Answer {
	return answer(200, `{"objectId":"`+id+`","url":"https://upload.example/u?t=1","expiresAt":"`+soon()+`","partSize":33554432}`)
}

func readCapability(size int64) directmediatest.Answer {
	return answer(200, `{"url":"https://media.example/m?t=1","expiresAt":"`+soon()+`","size":`+itoa(size)+`}`)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func upload(path, version string, size int64, sha string) UploadRequest {
	return UploadRequest{Root: "Music", Path: path, Version: version, Size: size, SHA256: sha}
}

func commit(id, path, version string, size int64, sha string) CommitRequest {
	return CommitRequest{ObjectID: id, Root: "Music", Path: path, Version: version, Size: size, SHA256: sha}
}

var shaA, shaB = strings.Repeat("a", 64), strings.Repeat("b", 64)

// requestBody is the JSON body of the fake's request n.
func (r *serviceRig) requestBody(t *testing.T, n int) map[string]any {
	t.Helper()
	reqs := r.signer.Requests()
	if len(reqs) <= n {
		t.Fatalf("the signer got %d request(s), want a request %d", len(reqs), n+1)
	}
	_, body, _ := strings.Cut(string(reqs[n]), "\r\n\r\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("request %d's body %q: %v", n+1, body, err)
	}
	return m
}

func (r *serviceRig) publish(t *testing.T, bridge, id, path, version string, size int64, sha string) {
	t.Helper()
	p := manifest.MirrorPlacement{Root: "Music", Path: path, Version: version}
	if err := r.store.MirrorRecord(context.Background(), manifest.MirrorPublication{BridgeID: bridge, ObjectID: id, Generation: 1,
		Placement: p, Size: size, SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.MirrorPublish(context.Background(), nil, bridge, id, p, size, sha); err != nil {
		t.Fatal(err)
	}
}

// linkedLinks links every bridge at generation 1 by the token "t".
type linkedLinks struct{}

func (linkedLinks) LinkOf(string) (string, int64, bool) { return "t", 1, true }

// link is bridge's link as linkedLinks holds it.
func link(bridge string) Link { return Link{BridgeID: bridge, TokenID: "t", Generation: 1} }

func wantRefusal(t *testing.T, f *Failure, want Refusal) {
	t.Helper()
	if f == nil || f.Refusal != want {
		t.Fatalf("failure = %+v, want refusal %d", f, want)
	}
}

// TestADedupeAddsAReferenceAndAsksTheSignerNothing.
func TestADedupeAddsAReferenceAndAsksTheSignerNothing(t *testing.T) {
	r := newServiceRig(t)
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	a, f := r.svc.Upload(context.Background(), link("home"), upload("B/1.flac", "v1", 100, shaA), "rid")
	if f != nil || !a.Deduped {
		t.Fatalf("answer %+v, failure %+v, want deduped", a, f)
	}
	if n := len(r.signer.Requests()); n != 0 {
		t.Fatalf("the signer was asked %d time(s) for a dedupe", n)
	}
	o, _, _ := r.store.MirrorObjectOf(context.Background(), "home", "o1")
	if o.Refs != 2 {
		t.Fatalf("refs %d, want 2", o.Refs)
	}
}

// TestAFreshUploadIsTheSignersAdmission: the request names the token's
// bridge, the size and the digest, no object id, and no tenant, key or
// lifetime; the capability is the upload host's.
func TestAFreshUploadIsTheSignersAdmission(t *testing.T) {
	r := newServiceRig(t, uploadCapability("obj-9"))
	a, f := r.svc.Upload(context.Background(), link("home"), upload("A/1.flac", "v1", 100, shaA), "rid-1")
	if f != nil || a.Deduped || a.Capability.ObjectID != "obj-9" || a.Capability.PartSize != 33554432 {
		t.Fatalf("answer %+v, failure %+v", a, f)
	}
	req := string(r.signer.Requests()[0])
	if !strings.HasPrefix(req, "POST /v1/mirror/admit HTTP/1.1\r\n") || !strings.Contains(req, "X-Request-ID: rid-1\r\n") {
		t.Fatalf("the request:\n%s", req)
	}
	body := r.requestBody(t, 0)
	if len(body) != 4 || body["bridgeId"] != "home" || body["size"] != float64(100) || body["sha256"] != shaA || body["objectId"] != nil {
		t.Fatalf("the admission's body = %v", body)
	}
}

// TestTheSignersQuotaRefusalIsPlanFull: with its figures.
func TestTheSignersQuotaRefusalIsPlanFull(t *testing.T) {
	r := newServiceRig(t, directmediatest.Answer{Status: 403,
		Header: http.Header{directmedia.HeaderErrorCode: {"plan_full"}, "Content-Type": {"application/json"}},
		Body:   `{"error":"plan_full","message":"m","quotaBytes":2000,"verifiedBytes":1990,"reservedBytes":"x"}`})
	_, f := r.svc.Upload(context.Background(), link("home"), upload("A/1.flac", "v1", 100, shaA), "")
	wantRefusal(t, f, RefusalPlanFull)
	if f.Plan.QuotaBytes == nil || *f.Plan.QuotaBytes != 2000 || *f.Plan.VerifiedBytes != 1990 || f.Plan.ReservedBytes != nil {
		t.Fatalf("figures = %+v", f.Plan)
	}
}

// TestAResumedUploadNamesItsReservation: the admission names the object id;
// a reservation the signer no longer holds is reservation_gone; an id the
// bridge has published is refused before the signer is asked.
func TestAResumedUploadNamesItsReservation(t *testing.T) {
	r := newServiceRig(t, uploadCapability("obj-1"), refusal(404, "reservation_not_found"))
	req := upload("A/1.flac", "v1", 100, shaA)
	req.ObjectID = "obj-1"
	if a, f := r.svc.Upload(context.Background(), link("home"), req, ""); f != nil || a.Capability.ObjectID != "obj-1" {
		t.Fatalf("a resumed upload: %+v, %+v", a, f)
	}
	if body := r.requestBody(t, 0); body["objectId"] != "obj-1" {
		t.Fatalf("the admission named %v", body["objectId"])
	}
	_, f := r.svc.Upload(context.Background(), link("home"), req, "")
	wantRefusal(t, f, RefusalReservationGone)
	r.publish(t, "home", "obj-2", "B/1.flac", "v1", 100, shaB)
	req.ObjectID = "obj-2"
	before := len(r.signer.Requests())
	_, f = r.svc.Upload(context.Background(), link("home"), req, "")
	wantRefusal(t, f, RefusalObjectCommitted)
	if len(r.signer.Requests()) != before {
		t.Fatal("the signer was asked for a published object's upload")
	}
}

// TestTheLibraryHoldComesFirstOnEveryRoute: held or deleting is
// library_held, unknown or unconfirmed policy_unavailable, before a row, a
// dedupe or the signer: a missing row while held is library_held, a stale
// version while unknown policy_unavailable, and nothing is written.
func TestTheLibraryHoldComesFirstOnEveryRoute(t *testing.T) {
	r := newServiceRig(t)
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		set   func()
		refus Refusal
	}{
		{"held", func() { r.facts.set(directmedia.HoldHeld, false, "lapsed") }, RefusalLibraryHeld},
		{"deleting", func() { r.facts.set(directmedia.HoldDeleting, false) }, RefusalLibraryHeld},
		{"unknown", func() { r.facts.set(directmedia.HoldUnknown, false) }, RefusalPolicyUnavailable},
		{"active and unconfirmed", func() { r.facts.set(directmedia.HoldActive, true) }, RefusalPolicyUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.set()
			_, f := r.svc.Upload(ctx, link("home"), upload("B/1.flac", "v1", 100, shaA), "")
			wantRefusal(t, f, c.refus)
			wantRefusal(t, r.svc.Commit(ctx, link("home"), commit("o1", "C/1.flac", "v1", 100, shaA), ""), c.refus)
			wantRefusal(t, r.svc.Abort(ctx, link("home"), "obj-x", ""), c.refus)
			_, f = r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "home", Root: "Music", Path: "missing.flac", Version: "v1"}, "")
			wantRefusal(t, f, c.refus)
			_, f = r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "home", Root: "Music", Path: "A/1.flac", Version: "stale"}, "")
			wantRefusal(t, f, c.refus)
		})
	}
	if n := len(r.signer.Requests()); n != 0 {
		t.Fatalf("the signer was asked %d time(s) under a hold", n)
	}
	for _, p := range []string{"B/1.flac", "C/1.flac"} {
		if _, ok, _ := r.store.MirrorFileOf(ctx, "home", "Music", p); ok {
			t.Fatalf("%s was written under a hold", p)
		}
	}
	if o, _, _ := r.store.MirrorObjectOf(ctx, "home", "o1"); o.Refs != 1 {
		t.Fatalf("o1 refs %d under a hold", o.Refs)
	}
}

// TestAVerifiedCommitPublishesAndReleasesTheEarlierObject.
func TestAVerifiedCommitPublishesAndReleasesTheEarlierObject(t *testing.T) {
	r := newServiceRig(t, answer(200, `{"state":"verified","size":120,"sha256":"`+shaB+`"}`))
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	if f := r.svc.Commit(context.Background(), link("home"), commit("o2", "A/1.flac", "v2", 120, shaB), ""); f != nil {
		t.Fatalf("commit: %+v", f)
	}
	body := r.requestBody(t, 0)
	if body["bridgeId"] != "home" || body["objectId"] != "o2" || body["size"] != float64(120) || body["sha256"] != shaB {
		t.Fatalf("the commit's request = %v", body)
	}
	e, _, _ := r.store.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac")
	if e.Object.ObjectID != "o2" || e.Version != "v2" {
		t.Fatalf("the file = %+v, want o2 at v2", e)
	}
	o1, _, _ := r.store.MirrorObjectOf(context.Background(), "home", "o1")
	if o1.Refs != 0 || o1.PendingSince == 0 {
		t.Fatalf("the earlier object = %+v, want pending deletion at 0", o1)
	}
}

// earlierStillServed asks for A/1.flac at v1 and wants o1's capability: the
// file's earlier copy, untouched.
// listedForDeletion fails unless the bridge lists id for deletion, pending
// with no reference: a verified object no file will point at.
func (r *serviceRig) listedForDeletion(t *testing.T, id string) {
	t.Helper()
	if o, ok, err := r.store.MirrorObjectOf(context.Background(), "home", id); err != nil || !ok || o.PendingSince == 0 || o.Refs != 0 {
		t.Fatalf("%s: %+v, ok %v, err %v; want it listed for deletion", id, o, ok, err)
	}
}

func (r *serviceRig) earlierStillServed(t *testing.T) {
	t.Helper()
	r.signer.Program(readCapability(100))
	before := len(r.signer.Requests())
	c, f := r.svc.MediaURL(context.Background(), MediaURLRequest{BridgeID: "home", Root: "Music", Path: "A/1.flac", Version: "v1"}, "")
	if f != nil || c.SHA256 != shaA || c.Size != 100 {
		t.Fatalf("the earlier copy: %+v, %+v", c, f)
	}
	if body := r.requestBody(t, before); body["objectId"] != "o1" {
		t.Fatalf("the read named %v, want o1", body["objectId"])
	}
}

// TestAVerifyingCommitPublishesNothingAndTheEarlierCopyIsServed.
func TestAVerifyingCommitPublishesNothingAndTheEarlierCopyIsServed(t *testing.T) {
	r := newServiceRig(t, directmediatest.Answer{Status: 200, Header: http.Header{"Retry-After": {"7"}}, Body: `{"state":"verifying"}`})
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	f := r.svc.Commit(context.Background(), link("home"), commit("o2", "A/1.flac", "v2", 120, shaB), "")
	wantRefusal(t, f, RefusalVerificationPending)
	if f.RetryAfter != 7 {
		t.Fatalf("Retry-After %d, want 7", f.RetryAfter)
	}
	if _, ok, _ := r.store.MirrorObjectOf(context.Background(), "home", "o2"); ok {
		t.Fatal("a commit still verifying published its object")
	}
	r.earlierStillServed(t)
}

// TestAMismatchedCommitPublishesNothingAndTheEarlierCopyIsServed: the
// verifier's mismatch publishes nothing, and its object is listed for
// deletion.
func TestAMismatchedCommitPublishesNothingAndTheEarlierCopyIsServed(t *testing.T) {
	r := newServiceRig(t, answer(200, `{"state":"mismatch"}`))
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	wantRefusal(t, r.svc.Commit(context.Background(), link("home"), commit("o2", "A/1.flac", "v2", 120, shaB), ""), RefusalDigestMismatch)
	r.listedForDeletion(t, "o2")
	r.earlierStillServed(t)
}

// TestAVerifiedAnswerOfOtherBytesIsAMismatch: a record that says verified
// with another digest, or another size, than the commit declares publishes
// nothing, and lists its object for deletion: the bridge holds the record to
// the declaration itself.
func TestAVerifiedAnswerOfOtherBytesIsAMismatch(t *testing.T) {
	for name, body := range map[string]string{
		"another digest": `{"state":"verified","size":120,"sha256":"` + strings.Repeat("c", 64) + `"}`,
		"another size":   `{"state":"verified","size":121,"sha256":"` + shaB + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newServiceRig(t, answer(200, body))
			r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
			wantRefusal(t, r.svc.Commit(context.Background(), link("home"), commit("o2", "A/1.flac", "v2", 120, shaB), ""), RefusalDigestMismatch)
			r.listedForDeletion(t, "o2")
			r.earlierStillServed(t)
		})
	}
}

// TestADeletingHoldFencesACommitAlreadyVerified: the hold moves to
// deleting while the signer answers verified: the publication refuses
// inside its transaction, and nothing is published.
func TestADeletingHoldFencesACommitAlreadyVerified(t *testing.T) {
	release := make(chan struct{})
	a := answer(200, `{"state":"verified","size":120,"sha256":"`+shaB+`"}`)
	a.Hold = release
	r := newServiceRig(t, a)
	done := make(chan *Failure, 1)
	go func() {
		done <- r.svc.Commit(context.Background(), link("home"), commit("o2", "A/1.flac", "v1", 120, shaB), "")
	}()
	deadline := time.Now().Add(10 * time.Second)
	for len(r.signer.Requests()) == 0 {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("the commit never reached the signer")
		}
		time.Sleep(time.Millisecond)
	}
	r.facts.set(directmedia.HoldDeleting, false)
	close(release)
	select {
	case f := <-done:
		wantRefusal(t, f, RefusalLibraryHeld)
	case <-time.After(10 * time.Second):
		t.Fatal("the commit did not answer")
	}
	if _, ok, _ := r.store.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac"); ok {
		t.Fatal("a commit verified as the hold moved to deleting published the file")
	}
}

// TestTheMediaURLIsACapabilityForExactlyTheRowsObject: no copy is
// not_found, another version object_changed, and the capability names the
// row's object, its size and its digest.
func TestTheMediaURLIsACapabilityForExactlyTheRowsObject(t *testing.T) {
	r := newServiceRig(t, readCapability(100))
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	r.publish(t, "home", "o2", "B/1.flac", "v1", 200, shaB)
	ctx := context.Background()
	_, f := r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "home", Root: "Music", Path: "Z.flac", Version: "v1"}, "")
	wantRefusal(t, f, RefusalNotFound)
	_, f = r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "home", Root: "Music", Path: "A/1.flac", Version: "v2"}, "")
	wantRefusal(t, f, RefusalObjectChanged)
	_, f = r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "homes", Root: "Music", Path: "A/1.flac", Version: "v1"}, "")
	wantRefusal(t, f, RefusalNotFound)
	c, f := r.svc.MediaURL(ctx, MediaURLRequest{BridgeID: "home", Root: "Music", Path: "A/1.flac", Version: "v1"}, "")
	if f != nil || c.URL != "https://media.example/m?t=1" || c.Size != 100 || c.SHA256 != shaA {
		t.Fatalf("capability %+v, failure %+v", c, f)
	}
	body := r.requestBody(t, 0)
	if len(body) != 2 || body["bridgeId"] != "home" || body["objectId"] != "o1" {
		t.Fatalf("the read's request = %v", body)
	}
}

// TestACapabilityTheChecksRefuseIsMediaUnavailable: a read capability of
// another host than directMedia.capabilityHost, of an expiry out of bounds
// or of another size, and an upload capability of another host than
// mirror.uploadHost, each refused before any URL is handed on.
func TestACapabilityTheChecksRefuseIsMediaUnavailable(t *testing.T) {
	late := time.Now().Add(11 * time.Minute).UTC().Format(time.RFC3339)
	for name, a := range map[string]directmediatest.Answer{
		"another host":       answer(200, `{"url":"https://upload.example/m","expiresAt":"`+soon()+`","size":100}`),
		"an expiry too late": answer(200, `{"url":"https://media.example/m","expiresAt":"`+late+`","size":100}`),
		"an expiry gone":     answer(200, `{"url":"https://media.example/m","expiresAt":"2020-01-01T00:00:00Z","size":100}`),
		"another size":       answer(200, `{"url":"https://media.example/m","expiresAt":"`+soon()+`","size":101}`),
		"no https":           answer(200, `{"url":"http://media.example/m","expiresAt":"`+soon()+`","size":100}`),
		"a body unread":      answer(200, `{"url":`),
	} {
		t.Run("read, "+name, func(t *testing.T) {
			r := newServiceRig(t, a)
			r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
			c, f := r.svc.MediaURL(context.Background(), MediaURLRequest{BridgeID: "home", Root: "Music", Path: "A/1.flac", Version: "v1"}, "")
			wantRefusal(t, f, RefusalMediaUnavailable)
			if c.URL != "" {
				t.Fatal("a refused capability's URL was handed on")
			}
		})
	}
	t.Run("upload, the media host", func(t *testing.T) {
		r := newServiceRig(t, answer(200, `{"objectId":"o9","url":"https://media.example/u","expiresAt":"`+soon()+`","partSize":33554432}`))
		_, f := r.svc.Upload(context.Background(), link("home"), upload("A/1.flac", "v1", 100, shaA), "")
		wantRefusal(t, f, RefusalMediaUnavailable)
	})
	t.Run("upload, a published object's id", func(t *testing.T) {
		r := newServiceRig(t, uploadCapability("o1"))
		r.publish(t, "home", "o1", "B/1.flac", "v1", 50, shaB)
		_, f := r.svc.Upload(context.Background(), link("home"), upload("A/1.flac", "v1", 100, shaA), "")
		wantRefusal(t, f, RefusalMediaUnavailable)
	})
}

// TestTheSignersOtherAnswersAreMapped: its limits, its state, its refusal
// of the bridge's request and no answer at all.
func TestTheSignersOtherAnswersAreMapped(t *testing.T) {
	for name, c := range map[string]struct {
		a     directmediatest.Answer
		want  Refusal
		retry int
	}{
		"429":                 {refusal(429, "rate_limited", "Retry-After", "40"), RefusalRateLimited, 40},
		"503 media":           {refusal(503, "media_unavailable", "Retry-After", "9"), RefusalMediaUnavailable, 9},
		"503 policy":          {refusal(503, "policy_unavailable"), RefusalPolicyUnavailable, 0},
		"403 library_held":    {refusal(403, "library_held", directmedia.HeaderErrorScope, "library"), RefusalLibraryHeld, 0},
		"400 bad_request":     {refusal(400, "bad_request"), RefusalInternal, 0},
		"418":                 {refusal(418, "teapot"), RefusalMediaUnavailable, 0},
		"closed unread":       {directmediatest.Answer{CloseUnread: true}, RefusalMediaUnavailable, 0},
		"200 of another form": {answer(200, `[]`), RefusalMediaUnavailable, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newServiceRig(t, c.a)
			_, f := r.svc.Upload(context.Background(), link("home"), upload("A/1.flac", "v1", 100, shaA), "")
			wantRefusal(t, f, c.want)
			if f.RetryAfter != c.retry {
				t.Fatalf("Retry-After %d, want %d", f.RetryAfter, c.retry)
			}
		})
	}
}

// TestABridgesRequestsNameItsOwnBridge: abc's upload, commit and the record
// asked of its object ask the signer for abc alone, and abc's commit of an
// object abcd published is the signer's question about abc, which holds no
// such reservation or object; abc's abort of it then names no reservation.
func TestABridgesRequestsNameItsOwnBridge(t *testing.T) {
	r := newServiceRig(t, uploadCapability("o5"), refusal(404, "reservation_not_found"), refusal(404, "reservation_not_found"))
	r.publish(t, "abcd", "o7", "A/1.flac", "v1", 100, shaB)
	ctx := context.Background()
	if _, f := r.svc.Upload(ctx, link("abc"), upload("A/1.flac", "v1", 100, shaA), ""); f != nil {
		t.Fatal(f)
	}
	wantRefusal(t, r.svc.Commit(ctx, link("abc"), commit("o7", "A/1.flac", "v1", 100, shaB), ""), RefusalReservationGone)
	wantRefusal(t, r.svc.Abort(ctx, link("abc"), "o7", ""), RefusalReservationGone)
	for i := 0; i < 3; i++ {
		if b := r.requestBody(t, i); b["bridgeId"] != "abc" {
			t.Fatalf("request %d named %v", i+1, b["bridgeId"])
		}
	}
	if _, ok, _ := r.store.MirrorFileOf(ctx, "abc", "Music", "A/1.flac"); ok {
		t.Fatal("abc's commit of abcd's object published a file of abc's")
	}
	if o, _, _ := r.store.MirrorObjectOf(ctx, "abcd", "o7"); o.Refs != 1 {
		t.Fatalf("abcd's object refs %d after abc's requests", o.Refs)
	}
}

// TestTheStatusShowsTheHoldAndNeverRefusesForIt: held with its reasons, and
// the signer not asked; active, the signer's figures.
func TestTheStatusShowsTheHoldAndNeverRefusesForIt(t *testing.T) {
	r := newServiceRig(t, answer(200, `{"quotaBytes":2000,"reservedBytes":30}`))
	r.publish(t, "home", "o1", "A/1.flac", "v1", 100, shaA)
	r.facts.set(directmedia.HoldHeld, false, "fair_use", "lapsed")
	a, f := r.svc.Status(context.Background(), "home", "")
	if f != nil || a.Hold.State != directmedia.HoldHeld || len(a.Hold.Reasons) != 2 || a.Signer.QuotaBytes != nil {
		t.Fatalf("held: %+v, %+v", a, f)
	}
	if n := len(r.signer.Requests()); n != 0 {
		t.Fatalf("the signer was asked %d time(s) while held", n)
	}
	r.facts.set(directmedia.HoldActive, false)
	a, f = r.svc.Status(context.Background(), "", "")
	if f != nil || a.Hold.State != directmedia.HoldActive || a.Signer.QuotaBytes == nil || *a.Signer.ReservedBytes != 30 {
		t.Fatalf("active: %+v, %+v", a, f)
	}
	if len(a.Bridges) != 1 || a.Bridges[0].VerifiedBytes != 100 {
		t.Fatalf("bridges = %+v", a.Bridges)
	}
	if !strings.HasPrefix(string(r.signer.Requests()[0]), "GET /v1/mirror/usage HTTP/1.1\r\n") {
		t.Fatalf("the usage request:\n%s", r.signer.Requests()[0])
	}
	r.facts.set(directmedia.HoldActive, true)
	if a, _ = r.svc.Status(context.Background(), "", ""); a.Hold.State != directmedia.HoldUnknown || a.Hold.Since != (time.Time{}) {
		t.Fatalf("an unconfirmed hold: %+v", a.Hold)
	}
}
