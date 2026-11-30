package manifest

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The copy route's index (backlog B1): mirror_objects (v63) and
// mirror_files (v64).

func openMirrorTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// sha is a digest of the copy's shape made from one character.
func sha(c byte) string { return strings.Repeat(string(c), 64) }

func place(path, version string) MirrorPlacement {
	return MirrorPlacement{Root: "Music", Path: path, Version: version}
}

// mustRecord records the publication of id as a commit does before it asks
// the signer, unless the bridge holds the object (a replay records nothing).
func mustRecord(t *testing.T, s *Store, bridge, id string, p MirrorPlacement, size int64, digest string) {
	t.Helper()
	if _, ok, err := s.MirrorObjectOf(context.Background(), bridge, id); err != nil || ok {
		return
	}
	if err := s.MirrorRecord(context.Background(), MirrorPublication{BridgeID: bridge, ObjectID: id, Generation: 1,
		Placement: p, Size: size, SHA256: digest}); err != nil {
		t.Fatalf("record %s/%s: %v", bridge, id, err)
	}
}

func objectOf(t *testing.T, s *Store, bridge, id string) MirrorObject {
	t.Helper()
	o, ok, err := s.MirrorObjectOf(context.Background(), bridge, id)
	if err != nil || !ok {
		t.Fatalf("object %s/%s: ok %v, err %v", bridge, id, ok, err)
	}
	return o
}

func mustPublish(t *testing.T, s *Store, bridge, id string, p MirrorPlacement, size int64, digest string) []MirrorObjectKey {
	t.Helper()
	mustRecord(t, s, bridge, id, p, size, digest)
	released, err := s.MirrorPublish(context.Background(), nil, bridge, id, p, size, digest)
	if err != nil {
		t.Fatalf("publish %s/%s: %v", bridge, id, err)
	}
	return released
}

// TestAPublicationTakesAReferenceAndAReplayChangesNoCount: a commit inserts
// the object with one reference from its file; the same commit sent again
// changes no count; a second file of the same digest deduplicates to it, a
// reference more and no object; the dedupe sent again changes nothing.
func TestAPublicationTakesAReferenceAndAReplayChangesNoCount(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	if o := objectOf(t, s, "home", "o1"); o.Refs != 1 || o.PendingSince != 0 {
		t.Fatalf("after a publication and its replay: refs %d, pending %d, want 1 and 0", o.Refs, o.PendingSince)
	}
	for i := 0; i < 2; i++ {
		deduped, released, err := s.MirrorDedupe(ctx, nil, "home", place("B/1.flac", "v9"), 100, sha('a'))
		if err != nil || !deduped || len(released) != 0 {
			t.Fatalf("dedupe %d: deduped %v, released %v, err %v", i, deduped, released, err)
		}
	}
	if o := objectOf(t, s, "home", "o1"); o.Refs != 2 {
		t.Fatalf("after a dedupe and its replay: refs %d, want 2", o.Refs)
	}
	us, err := s.MirrorUsage(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 1 || us[0].Objects != 1 || us[0].Files != 2 || us[0].VerifiedBytes != 100 {
		t.Fatalf("usage = %+v, want one object of 100 bytes serving two files", us)
	}
}

// TestADedupeOfADigestNoLiveObjectHoldsWritesNothing.
func TestADedupeOfADigestNoLiveObjectHoldsWritesNothing(t *testing.T) {
	s := openMirrorTestStore(t)
	deduped, _, err := s.MirrorDedupe(context.Background(), nil, "home", place("A/1.flac", "v1"), 100, sha('a'))
	if err != nil || deduped {
		t.Fatalf("deduped %v, err %v, want neither", deduped, err)
	}
	if _, ok, _ := s.MirrorFileOf(context.Background(), "home", "Music", "A/1.flac"); ok {
		t.Fatal("a dedupe that found nothing wrote a file row")
	}
	if _, _, err := s.MirrorDedupe(context.Background(), nil, "home", place("A/1.flac", "v1"), 101, sha('a')); err != nil {
		t.Fatal(err)
	}
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	if _, _, err := s.MirrorDedupe(context.Background(), nil, "home", place("B/1.flac", "v1"), 101, sha('a')); !errors.Is(err, ErrMirrorSizeMismatch) {
		t.Fatalf("a dedupe of the digest at another size: %v, want ErrMirrorSizeMismatch", err)
	}
}

// TestACommitMovesTheFileAndReleasesTheOldObjectAtZero: a file published
// again with a new object points at it; the old object, which no other file
// serves, reaches 0 once and is pending deletion, listed until it is
// acknowledged, never deduplicated again.
func TestACommitMovesTheFileAndReleasesTheOldObjectAtZero(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	released := mustPublish(t, s, "home", "o2", place("A/1.flac", "v2"), 120, sha('b'))
	if !slices.Equal(released, []MirrorObjectKey{{"home", "o1"}}) {
		t.Fatalf("released = %v, want home/o1", released)
	}
	e, ok, err := s.MirrorFileOf(ctx, "home", "Music", "A/1.flac")
	if err != nil || !ok || e.Object.ObjectID != "o2" || e.Version != "v2" {
		t.Fatalf("the file = %+v (ok %v, err %v), want o2 at v2", e, ok, err)
	}
	if o := objectOf(t, s, "home", "o1"); o.Refs != 0 || o.PendingSince == 0 {
		t.Fatalf("the old object: refs %d, pending %d, want 0 and pending", o.Refs, o.PendingSince)
	}
	deduped, _, err := s.MirrorDedupe(ctx, nil, "home", place("C/1.flac", "v1"), 100, sha('a'))
	if err != nil || deduped {
		t.Fatalf("a dedupe took the object pending deletion: deduped %v, err %v", deduped, err)
	}
	pend, err := s.MirrorPendingDeletions(ctx)
	if err != nil || len(pend) != 1 || pend[0].ObjectID != "o1" {
		t.Fatalf("pending deletions = %+v, err %v, want o1", pend, err)
	}
	// Listed again, as a lost listing would be.
	if pend2, _ := s.MirrorPendingDeletions(ctx); len(pend2) != 1 {
		t.Fatalf("listed again: %+v", pend2)
	}
	if _, err := s.MirrorPublish(ctx, nil, "home", "o1", place("D/1.flac", "v1"), 100, sha('a')); !errors.Is(err, ErrMirrorObjectPending) {
		t.Fatalf("publishing an object pending deletion: %v, want ErrMirrorObjectPending", err)
	}
	removed, live, err := s.MirrorAcknowledgeDeleted(ctx, []MirrorObjectKey{{"home", "o1"}, {"home", "o2"}, {"home", "gone"}})
	if err != nil || removed != 1 || !slices.Equal(live, []MirrorObjectKey{{"home", "o2"}}) {
		t.Fatalf("acknowledged %d, live %v, err %v, want 1 and o2 refused", removed, live, err)
	}
	if removed, live, err := s.MirrorAcknowledgeDeleted(ctx, []MirrorObjectKey{{"home", "o1"}}); err != nil || removed != 0 || len(live) != 0 {
		t.Fatalf("acknowledged again: %d, %v, %v, want nothing and no error", removed, live, err)
	}
	if pend3, _ := s.MirrorPendingDeletions(ctx); len(pend3) != 0 {
		t.Fatalf("pending after the acknowledgement: %+v", pend3)
	}
}

// TestASecondObjectOfOneDigestIsPendingAtOnce: two uploads of one content,
// each verified, both committed: the second file points at the first
// object, and the second object is pending deletion at once.
func TestASecondObjectOfOneDigestIsPendingAtOnce(t *testing.T) {
	s := openMirrorTestStore(t)
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	released := mustPublish(t, s, "home", "o2", place("B/1.flac", "v1"), 100, sha('a'))
	if !slices.Equal(released, []MirrorObjectKey{{"home", "o2"}}) {
		t.Fatalf("released = %v, want home/o2", released)
	}
	if e, _, _ := s.MirrorFileOf(context.Background(), "home", "Music", "B/1.flac"); e.Object.ObjectID != "o1" {
		t.Fatalf("the second file is served from %q, want o1", e.Object.ObjectID)
	}
	if o := objectOf(t, s, "home", "o1"); o.Refs != 2 {
		t.Fatalf("o1 refs %d, want 2", o.Refs)
	}
}

// TestADropReachesZeroOnceAndIsIdempotent: the files of a root, a folder
// and a path, and every file of a bridge, each drop taking its references
// and marking each object it took to 0, once: a drop that finds nothing
// changes nothing.
func TestADropReachesZeroOnceAndIsIdempotent(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	mustPublish(t, s, "home", "o2", place("A/B/2.flac", "v1"), 100, sha('b'))
	mustPublish(t, s, "home", "o3", place("AB/3.flac", "v1"), 100, sha('c'))
	if _, _, err := s.MirrorDedupe(ctx, nil, "home", place("Z/1.flac", "v1"), 100, sha('a')); err != nil {
		t.Fatal(err)
	}
	dropped, marked, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", Root: "Music", Path: "A"})
	if err != nil || dropped != 2 || !slices.Equal(marked, []MirrorObjectKey{{"home", "o2"}}) {
		t.Fatalf("drop of A: dropped %d, marked %v, err %v, want 2 and o2 (o1 still serves Z, AB is no folder of A)", dropped, marked, err)
	}
	if dropped, marked, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", Root: "Music", Path: "A"}); err != nil || dropped != 0 || len(marked) != 0 {
		t.Fatalf("the drop again: dropped %d, marked %v, err %v, want nothing", dropped, marked, err)
	}
	dropped, marked, err = s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", All: true})
	if err != nil || dropped != 2 || !slices.Equal(marked, []MirrorObjectKey{{"home", "o1"}, {"home", "o3"}}) {
		t.Fatalf("drop --all: dropped %d, marked %v, err %v", dropped, marked, err)
	}
	if o := objectOf(t, s, "home", "o2"); o.Refs != 0 {
		t.Fatalf("o2 refs %d after every drop", o.Refs)
	}
	if dropped, marked, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", Root: "Music"}); err != nil || dropped != 0 || len(marked) != 0 {
		t.Fatalf("a drop of an empty copy: %d, %v, %v", dropped, marked, err)
	}
}

// TestAdjacentBridgeIDsNeverCross: abc and abcd, one digest each: a drop, a
// dedupe and a usage of one never reach the other's objects or files.
func TestAdjacentBridgeIDsNeverCross(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "abc", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	mustPublish(t, s, "abcd", "o1", place("A/1.flac", "v1"), 200, sha('b'))
	if deduped, _, err := s.MirrorDedupe(ctx, nil, "abcd", place("B/1.flac", "v1"), 100, sha('a')); err != nil || deduped {
		t.Fatalf("abcd deduplicated to abc's object: %v, %v", deduped, err)
	}
	if _, ok, _ := s.MirrorFileOf(ctx, "abc", "Music", "B/1.flac"); ok {
		t.Fatal("abcd's dedupe wrote abc's file")
	}
	us, err := s.MirrorUsage(ctx, "abc")
	if err != nil || len(us) != 1 || us[0].VerifiedBytes != 100 || us[0].Files != 1 {
		t.Fatalf("abc's usage = %+v, err %v", us, err)
	}
	dropped, marked, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "abc", All: true})
	if err != nil || dropped != 1 || !slices.Equal(marked, []MirrorObjectKey{{"abc", "o1"}}) {
		t.Fatalf("abc's drop: %d, %v, %v", dropped, marked, err)
	}
	if o := objectOf(t, s, "abcd", "o1"); o.Refs != 1 || o.PendingSince != 0 {
		t.Fatalf("abcd's object after abc's drop: %+v", o)
	}
}

// TestADedupeRacingADropNeverTakesAPendingObject: drops of the one file of
// an object and dedupes of its digest, run together, each one transaction:
// whichever comes first, a dedupe never points a file at an object pending
// deletion, and every live object's count is its files'.
func TestADedupeRacingADropNeverTakesAPendingObject(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	for round := 0; round < 20; round++ {
		id := "o" + strings.Repeat("x", round+1)
		mustPublish(t, s, "home", id, place("A/1.flac", "v1"), 100, sha('a'))
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, _, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", Root: "Music", Path: "A/1.flac"}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, _, err := s.MirrorDedupe(ctx, nil, "home", place("B/1.flac", "v1"), 100, sha('a')); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		e, ok, err := s.MirrorFileOf(ctx, "home", "Music", "B/1.flac")
		if err != nil {
			t.Fatal(err)
		}
		if ok && e.Object.PendingSince != 0 {
			t.Fatalf("round %d: the dedupe took an object pending deletion", round)
		}
		if _, _, err := s.MirrorDrop(ctx, MirrorDropScope{BridgeID: "home", All: true}); err != nil {
			t.Fatal(err)
		}
	}
	var mismatched int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mirror_objects o WHERE refs != (SELECT COUNT(*) FROM mirror_files f WHERE f.bridge_id = o.bridge_id AND f.object_id = o.object_id)`).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Fatalf("%d object(s) whose count is not their files'", mismatched)
	}
}

// TestTheFenceRefusesInsideTheTransaction: an admit that refuses writes
// nothing, a dedupe's and a publication's alike.
func TestTheFenceRefusesInsideTheTransaction(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	fence := errors.New("held")
	refuse := func() error { return fence }
	if _, _, err := s.MirrorDedupe(ctx, refuse, "home", place("B/1.flac", "v1"), 100, sha('a')); !errors.Is(err, fence) {
		t.Fatalf("dedupe: %v, want the fence's", err)
	}
	if _, err := s.MirrorPublish(ctx, refuse, "home", "o2", place("A/1.flac", "v2"), 120, sha('b')); !errors.Is(err, fence) {
		t.Fatalf("publish: %v, want the fence's", err)
	}
	e, _, _ := s.MirrorFileOf(ctx, "home", "Music", "A/1.flac")
	if e.Object.ObjectID != "o1" || e.Version != "v1" {
		t.Fatalf("the file after refused writes: %+v", e)
	}
	if _, ok, _ := s.MirrorObjectOf(ctx, "home", "o2"); ok {
		t.Fatal("a refused publication inserted its object")
	}
	if o := objectOf(t, s, "home", "o1"); o.Refs != 1 {
		t.Fatalf("o1 refs %d after refused writes", o.Refs)
	}
}

// TestUsageCountsEachObjectOnce: three files served from two objects, one
// object pending deletion: the verified bytes are the live objects', each
// once, and the pending bytes apart.
func TestUsageCountsEachObjectOnce(t *testing.T) {
	s := openMirrorTestStore(t)
	ctx := context.Background()
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 100, sha('a'))
	for _, p := range []string{"B/1.flac", "C/1.flac"} {
		if _, _, err := s.MirrorDedupe(ctx, nil, "home", MirrorPlacement{Root: "Other", Path: p, Version: "v1"}, 100, sha('a')); err != nil {
			t.Fatal(err)
		}
	}
	mustPublish(t, s, "home", "o2", place("D/1.flac", "v1"), 30, sha('b'))
	mustPublish(t, s, "home", "o3", place("D/1.flac", "v2"), 40, sha('c'))
	us, err := s.MirrorUsage(ctx, "home")
	if err != nil || len(us) != 1 {
		t.Fatalf("usage %+v, err %v", us, err)
	}
	u := us[0]
	if u.VerifiedBytes != 140 || u.Objects != 2 || u.Files != 4 || u.PendingBytes != 30 || u.PendingObjects != 1 {
		t.Fatalf("usage = %+v, want 140 bytes in 2 objects, 4 files, 30 pending in 1", u)
	}
	if len(u.Roots) != 2 || u.Roots[0] != (MirrorRootFiles{"Music", 2}) || u.Roots[1] != (MirrorRootFiles{"Other", 2}) {
		t.Fatalf("roots = %+v", u.Roots)
	}
	if u.LastCommitAt == 0 {
		t.Fatal("no last commit")
	}
}

// TestTheDedupeAsksThePartialIndex: the dedupe's and the publication's
// lookup by digest carry the partial index's predicate, so the planner
// searches the index (sqlite.md's rule).
func TestTheDedupeAsksThePartialIndex(t *testing.T) {
	s := openMirrorTestStore(t)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT object_id, size FROM mirror_objects WHERE bridge_id = ? AND sha256 = ? AND pending_since = 0`, "home", sha('a'))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if got := strings.Join(plan, "; "); !strings.Contains(got, "idx_mirror_objects_live_sha") {
		t.Fatalf("the dedupe's plan does not use the partial index: %s", got)
	}
}
