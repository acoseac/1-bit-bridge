package api

import (
	"context"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/mirror"
)

// The copy's contracts across a link's end, a restart and one digest
// uploaded twice.

func uploadAnswer(id string) *directmedia.Answer {
	return signerOK(`{"objectId":"` + id + `","url":"https://upload.example/u","expiresAt":"` + capabilityExpiry() + `","partSize":33554432}`)
}

func readAnswer(size string) *directmedia.Answer {
	return signerOK(`{"url":"https://media.example/m?t=1","expiresAt":"` + capabilityExpiry() + `","size":` + size + `}`)
}

// copyFile uploads and commits path as a home bridge does, the signer
// admitting it as id and verifying it whole.
func (f *mirrorFixture) copyFile(t *testing.T, token, path, version string, sha, id string) {
	t.Helper()
	f.signer.program("/v1/mirror/admit", uploadAnswer(id))
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, sha))
	if a := f.do(t, "POST", "/v1/mirror/upload", token, uploadBody(path, version, 100, sha)); a.status != 200 || a.body["objectId"] != id {
		t.Fatalf("the upload of %s: %d %s", path, a.status, a.raw)
	}
	if a := f.do(t, "POST", "/v1/mirror/commit", token, commitBody(id, path, version, 100, sha)); a.status != 200 {
		t.Fatalf("the commit of %s: %d %s", path, a.status, a.raw)
	}
}

// relink ends bridge's link and links it again with a new code, answering
// the new link's token.
func (f *mirrorFixture) relink(t *testing.T, bridge string) string {
	t.Helper()
	if _, err := f.sync.RevokeBridge(bridge); err != nil {
		t.Fatal(err)
	}
	return f.syncToken(t, bridge)
}

// restart closes the copy's store and opens it again, as a restart of the
// bridge does, answering the copy's work over it.
func (f *mirrorFixture) restart(t *testing.T) *mirror.Service {
	t.Helper()
	_ = f.mstore.Close()
	s, err := manifest.OpenStore(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	f.mstore = s
	return &mirror.Service{Facts: f.hold, Signer: f.signer, Store: s, Links: f.sync,
		CapabilityHost: "media.example", UploadHost: "upload.example"}
}

func (f *mirrorFixture) pendingDeletions(t *testing.T) []string {
	t.Helper()
	p, err := f.mstore.MirrorPendingDeletions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, o := range p {
		out = append(out, o.BridgeID+"/"+o.ObjectID)
	}
	return out
}

// TestAnUnredeemedCodeLeavesAKeptCopyLinked: a code issued for a bridge
// whose copy is kept, and never redeemed, ends nothing: its token
// authenticates nothing, the link's own token goes on, and the copy is
// served.
func TestAnUnredeemedCodeLeavesAKeptCopyLinked(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.copyFile(t, home, "A/1.flac", "v1", mshaA, "o1")
	minted, tok, err := f.sync.Mint("home")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.codes.Issue(tok); err != nil {
		t.Fatal(err)
	}
	f.signer.program("/v1/mirror/read", readAnswer("100"))
	if a := f.do(t, "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "A/1.flac", "v1")); a.status != 200 {
		t.Fatalf("the kept copy beside an unredeemed code: %d %s", a.status, a.raw)
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", minted, uploadBody("B/1.flac", "v1", 100, mshaB)), 401, "unauthorized")
	if a := f.do(t, "GET", "/v1/mirror/status", home, ""); a.status != 200 {
		t.Fatalf("the link's own token beside an unredeemed code: %d %s", a.status, a.raw)
	}
}

// TestAMintPausedAcrossAnUnlinkAndARelinkIsRefused: a read capability asked
// for while the bridge's link ends and is made again is refused once the
// signer answers; a mint while the bridge has no link is refused at once; one
// begun under the new link is served.
func TestAMintPausedAcrossAnUnlinkAndARelinkIsRefused(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.copyFile(t, home, "A/1.flac", "v1", mshaA, "o1")
	media := mediaBody("home", "A/1.flac", "v1")
	h := holdAt(f, "/v1/mirror/read")
	f.signer.program("/v1/mirror/read", readAnswer("100"))
	done := make(chan mirrorAnswer, 1)
	go func() { done <- f.do(t, "POST", "/v1/mirror/media-url", f.full, media) }()
	<-h.held
	if _, err := f.sync.RevokeBridge("home"); err != nil {
		t.Fatal(err)
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/media-url", f.full, media), 410, "copy_unlinked")
	f.syncToken(t, "home")
	close(h.release)
	wantMirrorAnswer(t, <-done, 410, "copy_unlinked")
	if a := f.do(t, "POST", "/v1/mirror/media-url", f.full, media); a.status != 200 {
		t.Fatalf("a mint under the new link: %d %s", a.status, a.raw)
	}
}

// TestACommitPausedAcrossAnUnlinkAndARelinkIsRefused: a commit the signer
// verifies while the bridge's link ends and is made again publishes nothing,
// its object listed for deletion, and the old token reaches nothing.
func TestACommitPausedAcrossAnUnlinkAndARelinkIsRefused(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.signer.program("/v1/mirror/admit", uploadAnswer("o1"))
	if a := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA)); a.status != 200 {
		t.Fatalf("the upload: %d %s", a.status, a.raw)
	}
	h := holdAt(f, "/v1/mirror/commit")
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, mshaA))
	done := commitInBackground(t, f, home, commitBody("o1", "A/1.flac", "v1", 100, mshaA))
	<-h.held
	f.relink(t, "home")
	close(h.release)
	wantMirrorAnswer(t, <-done, 410, "copy_unlinked")
	if _, ok, _ := f.mstore.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac"); ok {
		t.Fatal("a commit of a link ended meanwhile was published")
	}
	if got := f.pendingDeletions(t); !slices.Equal(got, []string{"home/o1"}) {
		t.Fatalf("pending deletions %v, want home/o1", got)
	}
	wantMirrorAnswer(t, f.do(t, "GET", "/v1/mirror/status", home, ""), 401, "unauthorized")
}

// TestARestartSettlesThePublicationsTheSignerKept: a commit recorded, the
// signer's verification taken and its reply lost to a restart, is settled at
// the next start by the signer's record of the object: published, or kept
// while the hold is held and published once it is released, or listed for
// deletion where the hold is being deleted, the link ended or was made
// again, or the file was placed again before the restart.
func TestARestartSettlesThePublicationsTheSignerKept(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		before func(t *testing.T, f *mirrorFixture, home string)
		served string
		listed bool
	}{
		{"the signer kept it", nil, "o1", false},
		{"a hold held, then released", func(t *testing.T, f *mirrorFixture, _ string) { f.hold.setAt(directmedia.HoldHeld, 2) }, "o1", false},
		{"a hold being deleted", func(t *testing.T, f *mirrorFixture, _ string) { f.hold.setAt(directmedia.HoldDeleting, 2) }, "", true},
		{"an unlink", func(t *testing.T, f *mirrorFixture, _ string) { _, _ = f.sync.RevokeBridge("home") }, "", true},
		{"a relink", func(t *testing.T, f *mirrorFixture, _ string) { f.relink(t, "home") }, "", true},
		{"a newer placement of the file", func(t *testing.T, f *mirrorFixture, home string) {
			f.copyFile(t, home, "A/1.flac", "v2", mshaB, "o9")
		}, "o9", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMirrorFixture(t, true)
			home := f.syncToken(t, "home")
			_, gen, _ := f.sync.LinkOf("home")
			f.hold.setAt(directmedia.HoldActive, 1)
			if err := f.mstore.MirrorRecord(ctx, manifest.MirrorPublication{BridgeID: "home", ObjectID: "o1", Generation: gen,
				Placement: manifest.MirrorPlacement{Root: "Music", Path: "A/1.flac", Version: "v1"}, Size: 100, SHA256: mshaA}); err != nil {
				t.Fatal(err)
			}
			if c.before != nil {
				c.before(t, f, home)
			}
			svc := f.restart(t)
			f.signer.program("/v1/mirror/commit", signerRefusal(404, "reservation_not_found"))
			f.signer.program("/v1/mirror/outcome", verifiedAnswer(100, mshaA))
			svc.Recover(ctx)
			if c.name == "a hold held, then released" {
				if e, ok, _ := f.mstore.MirrorFileOf(ctx, "home", "Music", "A/1.flac"); ok {
					t.Fatalf("published while the hold is held: %+v", e)
				}
				f.hold.setAt(directmedia.HoldActive, 3)
				svc.Recover(ctx)
			}
			e, ok, err := f.mstore.MirrorFileOf(ctx, "home", "Music", "A/1.flac")
			if err != nil || ok != (c.served != "") || ok && e.Object.ObjectID != c.served {
				t.Fatalf("A/1.flac after the restart: %+v, ok %v, err %v; want %q", e, ok, err, c.served)
			}
			if got := f.pendingDeletions(t); slices.Contains(got, "home/o1") != c.listed {
				t.Fatalf("pending deletions %v; home/o1 listed: want %v", got, c.listed)
			}
			if left, _ := f.mstore.MirrorPublications(ctx); len(left) != 0 {
				t.Fatalf("publications left recorded: %+v", left)
			}
		})
	}
}

// TestAnOldAcknowledgementNeverRemovesTheLiveObjectOfItsDigest: a file's last
// reference dropped, the same bytes uploaded again before the deletion helper
// acknowledged the old object, and the old acknowledgement delivered twice:
// the acknowledgement names the old object's id alone, so the new object
// stays live, served and counted once.
func TestAnOldAcknowledgementNeverRemovesTheLiveObjectOfItsDigest(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	ctx := context.Background()
	f.copyFile(t, home, "A/1.flac", "v1", mshaA, "o1")
	if _, marked, err := f.mstore.MirrorDrop(ctx, manifest.MirrorDropScope{BridgeID: "home", All: true}); err != nil || len(marked) != 1 {
		t.Fatalf("the drop: %v, %v", marked, err)
	}
	f.copyFile(t, home, "A/1.flac", "v1", mshaA, "o2")
	for i := 0; i < 2; i++ {
		if _, live, err := f.mstore.MirrorAcknowledgeDeleted(ctx, []manifest.MirrorObjectKey{{BridgeID: "home", ObjectID: "o1"}}); err != nil || len(live) != 0 {
			t.Fatalf("the acknowledgement %d: live %v, err %v", i+1, live, err)
		}
	}
	if o, ok, _ := f.mstore.MirrorObjectOf(ctx, "home", "o2"); !ok || o.PendingSince != 0 || o.Refs != 1 {
		t.Fatalf("the new object after the old acknowledgement: %+v %v", o, ok)
	}
	if u, err := f.mstore.MirrorUsage(ctx, "home"); err != nil || len(u) != 1 || u[0].Objects != 1 || u[0].VerifiedBytes != 100 {
		t.Fatalf("usage %+v, %v; want one object of 100 bytes", u, err)
	}
	f.signer.program("/v1/mirror/read", readAnswer("100"))
	if a := f.do(t, "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "A/1.flac", "v1")); a.status != 200 {
		t.Fatalf("the new object's media URL: %d %s", a.status, a.raw)
	}
	reqs := f.signer.requests()
	if last := reqs[len(reqs)-1]; last.path != "/v1/mirror/read" || last.body["objectId"] != "o2" {
		t.Fatalf("the read named %v", last.body)
	}
}

// TestTwoFirstCommitsOfOneDigestKeepOneObject: two files of one digest
// uploaded before either is committed take two object ids, and their
// commits, both in flight, keep one: the one published second is pending
// deletion from its own transaction, and once the store is opened again both
// files read the one kept, usage counts it once, and the deletions list the
// other's exact id.
func TestTwoFirstCommitsOfOneDigestKeepOneObject(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	ctx := context.Background()
	f.signer.program("/v1/mirror/admit", uploadAnswer("o1"), uploadAnswer("o2"))
	for _, p := range []string{"A/1.flac", "B/1.flac"} {
		if a := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody(p, "v1", 100, mshaA)); a.status != 200 || a.body["state"] != "upload" {
			t.Fatalf("the upload of %s: %d %s", p, a.status, a.raw)
		}
	}
	h := holdAt(f, "/v1/mirror/commit")
	f.signer.program("/v1/mirror/commit", verifiedAnswer(100, mshaA))
	first := commitInBackground(t, f, home, commitBody("o1", "A/1.flac", "v1", 100, mshaA))
	<-h.held
	if a := f.do(t, "POST", "/v1/mirror/commit", home, commitBody("o2", "B/1.flac", "v1", 100, mshaA)); a.status != 200 {
		t.Fatalf("the second commit: %d %s", a.status, a.raw)
	}
	close(h.release)
	if a := <-first; a.status != 200 {
		t.Fatalf("the first commit: %d %s", a.status, a.raw)
	}
	f.restart(t)
	for _, p := range []string{"A/1.flac", "B/1.flac"} {
		if e, ok, err := f.mstore.MirrorFileOf(ctx, "home", "Music", p); err != nil || !ok || e.Object.ObjectID != "o2" {
			t.Fatalf("%s reads %+v, ok %v, err %v; want o2", p, e, ok, err)
		}
	}
	if u, err := f.mstore.MirrorUsage(ctx, "home"); err != nil || len(u) != 1 || u[0].Objects != 1 || u[0].VerifiedBytes != 100 {
		t.Fatalf("usage %+v, %v; want one object of 100 bytes", u, err)
	}
	if got := f.pendingDeletions(t); !slices.Equal(got, []string{"home/o1"}) {
		t.Fatalf("pending deletions %v, want home/o1", got)
	}
}

// TestAnUploadPausedAcrossAnUnlinkIsRefusedAndReleased: an upload whose
// link ends while the signer admits it is refused, and the reservation the
// signer made for it released.
func TestAnUploadPausedAcrossAnUnlinkIsRefusedAndReleased(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	h := holdAt(f, "/v1/mirror/admit")
	f.signer.program("/v1/mirror/admit", uploadAnswer("o1"))
	f.signer.program("/v1/mirror/abort", signerOK(`{"state":"released"}`))
	done := make(chan mirrorAnswer, 1)
	go func() { done <- f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA)) }()
	<-h.held
	if _, err := f.sync.RevokeBridge("home"); err != nil {
		t.Fatal(err)
	}
	close(h.release)
	wantMirrorAnswer(t, <-done, 410, "copy_unlinked")
	for _, r := range f.signer.requests() {
		if r.path == "/v1/mirror/abort" && r.body["objectId"] == "o1" {
			return
		}
	}
	t.Fatalf("no release of o1 among the signer's requests: %+v", f.signer.requests())
}
