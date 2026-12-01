package manifest

import (
	"context"
	"testing"
)

// TestADropOfAFolderWrittenWithItsSlashDropsWhatIsBelowIt: a drop's path
// names a folder with or without its trailing slash, the files below it
// dropped either way; a path of slashes alone names nothing and is refused,
// dropping nothing.
func TestADropOfAFolderWrittenWithItsSlashDropsWhatIsBelowIt(t *testing.T) {
	s := openMirrorTestStore(t)
	mustPublish(t, s, "home", "o1", place("jazz/miles.flac", "v1"), 10, sha('a'))
	mustPublish(t, s, "home", "o2", place("rock/a.flac", "v1"), 10, sha('b'))
	dropped, marked, err := s.MirrorDrop(context.Background(), MirrorDropScope{BridgeID: "home", Root: "Music", Path: "jazz/"})
	if err != nil || dropped != 1 || len(marked) != 1 {
		t.Fatalf("a drop of jazz/: dropped %d, marked %v, err %v; want its one file", dropped, marked, err)
	}
	if _, _, err := s.MirrorDrop(context.Background(), MirrorDropScope{BridgeID: "home", Root: "Music", Path: "/"}); err == nil {
		t.Fatal("a drop of a path of slashes alone was taken")
	}
	if o := objectOf(t, s, "home", "o2"); o.Refs != 1 || o.PendingSince != 0 {
		t.Fatalf("the other folder's object after the refused drop: %+v", o)
	}
}

// TestAnObjectsFiguresHoldTheirSigns: an object's references, its pending
// mark and its size are never below 0 in the table, whatever writes them.
func TestAnObjectsFiguresHoldTheirSigns(t *testing.T) {
	s := openMirrorTestStore(t)
	mustPublish(t, s, "home", "o1", place("A/1.flac", "v1"), 10, sha('a'))
	for _, stmt := range []string{
		`UPDATE mirror_objects SET refs = -1`,
		`UPDATE mirror_objects SET pending_since = -1`,
		`UPDATE mirror_objects SET size = -1`,
	} {
		if _, err := s.db.Exec(stmt); err == nil {
			t.Errorf("%s was taken", stmt)
		}
	}
}
