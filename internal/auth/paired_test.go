package auth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// requirePaired requires what s answers of the pairing id: there with name, gone
// for an empty one, or failed for an error that is want.
func requirePaired(t *testing.T, what string, s *Store, id, name string, want error) {
	t.Helper()
	got, there, err := s.Paired(t.Context(), id)
	if got != name || there != (name != "") || !errors.Is(err, want) || (err == nil) != (want == nil) {
		t.Errorf("%s: the pairing is answered as (%q, %t, %v), want (%q, %t, %v)", what, got, there, err, name, name != "", want)
	}
}

// replaceUnnoticed puts data into the file at path and gives the file its date
// back, so that only its bytes tell it from before.
func replaceUnnoticed(t *testing.T, path string, data []byte) {
	t.Helper()
	was, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(data, 0)
	if err := errors.Join(err, f.Close(), os.Chtimes(path, was.ModTime(), was.ModTime())); err != nil {
		t.Fatal(err)
	}
	if now, err := os.Stat(path); err != nil || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) {
		t.Fatalf("the file shows that it was replaced (%v): %v of %d bytes, was %v of %d", err, now.ModTime(), now.Size(), was.ModTime(), was.Size())
	}
}

// TestWhatThePairingsIDsLookLike: the ids that Mint gives are a pairing's, and no
// other spelling is, an upload token's least of all.
func TestWhatThePairingsIDsLookLike(t *testing.T) {
	s, _ := newTmpStore(t)
	_, tok, err := s.Mint("phone")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{tok.ID: true, "0123456789ab": true, "": false, "up_0123456789ab": false, "0123456789a": false,
		"0123456789abc": false, "0123456789AB": false, "0123456789ag": false, "0123456789ab\n": false, " 0123456789ab": false} {
		if got := IsPairingID(id); got != want {
			t.Errorf("IsPairingID(%q) = %t, want %t", id, got, want)
		}
	}
}

// TestPairedReadsTheFileItself: where another file of the same size and date has
// come into the place of the one that the store knows, Paired says what that one
// holds, and the store goes on as it was.
func TestPairedReadsTheFileItself(t *testing.T) {
	s, path := newTmpStore(t)
	raw, tok, err := s.Mint("Ada's phone")
	if err != nil {
		t.Fatal(err)
	}
	requirePaired(t, "as it was minted", s, tok.ID, "Ada's phone", nil)
	known := s.List()
	replaceUnnoticed(t, path, bytes.ReplaceAll(readUploadFile(t, path), []byte(tok.ID), []byte("fedcba987654")))

	requirePaired(t, "in a file that lacks it", s, tok.ID, "", nil)
	requirePaired(t, "the one that came instead", s, "fedcba987654", "Ada's phone", nil)
	if got := s.List(); !reflect.DeepEqual(got, known) {
		t.Errorf("the store's own list is another one now:\n%+v\nwant\n%+v", got, known)
	}
	if _, ok := s.Validate(raw); !ok {
		t.Error("the store lets the device in no more, whose row it knows")
	}
}

// TestEachFormOfThePairingsFile: only a whole list proves a pairing gone. Where
// any part of the file is not what a write of the store leaves, nothing is known of
// any pairing, one whose own row is sound among them, and the error quotes neither
// the file nor its path.
func TestEachFormOfThePairingsFile(t *testing.T) {
	s, path := newTmpStore(t)
	_, tok, err := s.Mint("Ada's phone")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := s.Mint("Ben's phone")
	if err != nil {
		t.Fatal(err)
	}
	good := readUploadFile(t, path)
	replace := func(old, with string) []byte {
		if n := bytes.Count(good, []byte(old)); n != 1 {
			t.Fatalf("the file holds %q %d times, want once:\n%s", old, n, good)
		}
		return bytes.Replace(good, []byte(old), []byte(with), 1)
	}
	for name, c := range map[string]struct {
		file []byte
		is   string
		err  error
	}{
		"as it was written":        {good, "Ada's phone", nil},
		"a list of none":           {[]byte("[]\n"), "", nil},
		"a list without it":        {bytes.ReplaceAll(good, []byte(tok.ID), []byte("fedcba987654")), "", nil},
		"zero bytes":               {nil, "", ErrPairingsUnreadable},
		"white space alone":        {[]byte(" \n"), "", ErrPairingsUnreadable},
		"null":                     {[]byte("null\n"), "", ErrPairingsUnreadable},
		"an object":                {[]byte("{}\n"), "", ErrPairingsUnreadable},
		"half of it":               {good[:len(good)/2], "", ErrPairingsUnreadable},
		"something after the list": {append(bytes.Clone(good), "[]"...), "", ErrPairingsUnreadable},
		"a row that is null":       {append(bytes.TrimRight(bytes.Clone(good), "]\n "), ", null]"...), "", ErrPairingsUnreadable},
		"a row without an id":      {replace(`"id": "`+other.ID+`",`, ""), "", ErrPairingsUnreadable},
		"a row with an empty id":   {replace(`"id": "`+other.ID+`"`, `"id": ""`), "", ErrPairingsUnreadable},
		"a row without a hash":     {replace(`"hash": "`+other.Hash+`",`, ""), "", ErrPairingsUnreadable},
		"a date that is none":      {replace(other.CreatedAt.Format(time.RFC3339Nano), "Ben's birthday"), "", ErrPairingsUnreadable},
		"its own id cut short":     {replace(`"id": "`+tok.ID, `"id": "`+tok.ID[:7]), "", ErrPairingsUnreadable},
		"its own hash cut short":   {replace(tok.Hash, tok.Hash[:40]), "", ErrPairingsUnreadable},
		"an id a digit short":      {replace(`"id": "`+other.ID, `"id": "`+other.ID[:11]), "", ErrPairingsUnreadable},
		"an id a digit long":       {replace(`"id": "`+other.ID, `"id": "`+other.ID+"0"), "", ErrPairingsUnreadable},
		"an id that is no number":  {replace(`"id": "`+other.ID, `"id": "`+other.ID[:11]+"g"), "", ErrPairingsUnreadable},
		"an upload token's id":     {replace(`"id": "`+other.ID, `"id": "up_`+other.ID), "", ErrPairingsUnreadable},
		"a hash a digit short":     {replace(other.Hash, other.Hash[:63]), "", ErrPairingsUnreadable},
		"a hash a digit long":      {replace(other.Hash, other.Hash+"0"), "", ErrPairingsUnreadable},
		"a hash with a capital":    {replace(other.Hash, other.Hash[:63]+"A"), "", ErrPairingsUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			writeUploadFile(t, path, c.file)
			requirePaired(t, name, s, tok.ID, c.is, c.err)
			_, _, err := s.Paired(t.Context(), tok.ID)
			for _, part := range []string{"Ben", tok.ID[:7], other.ID[:7], path} {
				if err != nil && strings.Contains(err.Error(), part) {
					t.Errorf("the error says what the file holds, or where it lies: %v", err)
				}
			}
		})
	}
	t.Run("a folder in its place", func(t *testing.T) {
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(path) })
		requirePaired(t, "a folder", s, tok.ID, "", ErrPairingsUnreadable)
		if _, _, err := s.Paired(t.Context(), tok.ID); strings.Contains(fsutil.ErrorWithoutPath(err), path) {
			t.Errorf("without its path the error says %q", fsutil.ErrorWithoutPath(err))
		}
	})
	t.Run("a file that may not be read", func(t *testing.T) {
		writeUploadFile(t, path, good)
		makeTokenFileUnreadable(t, path)
		requirePaired(t, "without leave", s, tok.ID, "", ErrPairingsUnreadable)
	})
}

// TestEachFormThatTheStoreHasWrittenIsWhole: a list that an earlier version left is as
// good as one of this version's. Of the two files here one is the first version's, of
// April 2026, and one that of the first that could give a device a new token, which is
// another hash under the same id: each was written by that version's own code.
func TestEachFormThatTheStoreHasWrittenIsWhole(t *testing.T) {
	s, path := newTmpStore(t)
	for version, c := range map[string]struct{ file, ada, ben string }{
		"the first version": {`[
  {
    "id": "0e6280f0aa37",
    "name": "Ada's phone",
    "hash": "0e6280f0aa3704e79b2a6cd6328c1d1e298b15f867fb485868a5763f01d10b48",
    "createdAt": "2027-01-02T03:10:57.101290735Z",
    "lastUsedAt": "0001-01-01T00:00:00Z"
  },
  {
    "id": "2cfdbeccc728",
    "name": "Ben's phone",
    "hash": "2cfdbeccc728a46c0b924bfa23a2d7bc64a3c605716e19131504545416978df3",
    "createdAt": "2027-01-02T03:10:57.101413525Z",
    "lastUsedAt": "0001-01-01T00:00:00Z"
  }
]
`, "0e6280f0aa37", "2cfdbeccc728"},
		"the first that gave a new token": {`[
  {
    "id": "4c2fa610d1f4",
    "name": "Ada's phone",
    "hash": "fd51233a72b64ef86b45c4e6608fd2b27f2ce80f7aec892e0db770b888bc3c3d",
    "createdAt": "2027-01-02T03:10:57.318847336Z",
    "lastUsedAt": "0001-01-01T00:00:00Z",
    "lastClientVersionAt": "0001-01-01T00:00:00Z",
    "rotatedAt": "2027-01-02T03:10:57.319120158Z"
  },
  {
    "id": "a1233c1f0e7c",
    "name": "Ben's phone",
    "hash": "a1233c1f0e7cc38ac5eeb16db670153bf2467b31f50a98d0a6f55f2c24b962c1",
    "createdAt": "2027-01-02T03:10:57.318979644Z",
    "lastUsedAt": "0001-01-01T00:00:00Z",
    "lastClientVersionAt": "0001-01-01T00:00:00Z",
    "rotatedAt": "0001-01-01T00:00:00Z"
  }
]
`, "4c2fa610d1f4", "a1233c1f0e7c"},
	} {
		writeUploadFile(t, path, []byte(c.file))
		requirePaired(t, version, s, c.ada, "Ada's phone", nil)
		requirePaired(t, version, s, c.ben, "Ben's phone", nil)
		requirePaired(t, version+", another one", s, "0123456789ab", "", nil)
	}
	// This version's own, over the last of them: one more device, and a new token and an end for it.
	later := time.Now().Add(time.Hour)
	_, tok, err := s.Mint("Cleo's phone")
	if err == nil {
		_, _, err = s.Rotate(tok.ID)
	}
	if err == nil {
		_, err = s.SetExpiry(tok.ID, &later)
	}
	if err != nil {
		t.Fatal(err)
	}
	requirePaired(t, "this version", s, tok.ID, "Cleo's phone", nil)
	for _, was := range s.List() {
		requirePaired(t, "beside this version's row", s, was.ID, was.Name, nil)
	}
}

// TestAPairingsFileThatIsNotThere: one look that finds no file proves nothing. The
// second, a few seconds later, decides, and where nobody can wait for it there is no
// answer.
func TestAPairingsFileThatIsNotThere(t *testing.T) {
	for name, c := range map[string]struct {
		meanwhile func(path string, was []byte) error
		is        string
		err       error
	}{
		"back by the second look": {func(path string, was []byte) error { return os.WriteFile(path, was, 0o600) }, "Ada's phone", nil},
		"still not there":         {func(string, []byte) error { return nil }, "", nil},
		"back, and empty":         {func(path string, _ []byte) error { return os.WriteFile(path, nil, 0o600) }, "", ErrPairingsUnreadable},
		"nobody waits":            {func(string, []byte) error { return context.Canceled }, "", context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			s, path := newTmpStore(t)
			_, tok, err := s.Mint("Ada's phone")
			if err != nil {
				t.Fatal(err)
			}
			was, waits := readUploadFile(t, path), 0
			s.SetMissingWaitForTest(func(context.Context) error { waits++; return c.meanwhile(path, was) })
			requirePaired(t, "with its file", s, tok.ID, "Ada's phone", nil)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if waits != 0 {
				t.Errorf("a file that is there was waited for")
			}
			requirePaired(t, name, s, tok.ID, c.is, c.err)
			if waits != 1 {
				t.Errorf("waited %d times for the file, want once", waits)
			}
		})
	}
	t.Run("by the clock", func(t *testing.T) {
		s, _ := newTmpStore(t)
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			requirePaired(t, "with no file", s, "0123456789ab", "", nil)
			if waited := time.Since(began); waited != missingWait {
				t.Errorf("waited %v between the two looks, want %v", waited, missingWait)
			}
			ctx, cancel := context.WithTimeout(t.Context(), missingWait/2)
			defer cancel()
			if _, there, err := s.Paired(ctx, "0123456789ab"); there || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a caller that gave up between the two looks is answered (%t, %v), want no answer", there, err)
			}
		})
	})
}

// TestTheEndOfAPairingIsTold: whoever asked for it is told once of each pairing
// that this process ends, when the file has that and the store's lock is free
// again, and of nothing else that becomes of a pairing.
func TestTheEndOfAPairingIsTold(t *testing.T) {
	s, _ := newTmpStore(t)
	_, tok, err := s.Mint("Ada's phone")
	if err != nil {
		t.Fatal(err)
	}
	told := 0
	s.OnPairingEnd(func() {
		told++
		if !s.mu.TryLock() {
			t.Error("told while the store's lock is held")
			return
		}
		s.mu.Unlock()
		requirePaired(t, "when it is told", s, tok.ID, "", nil)
	})
	expire := func(at time.Time) func() error {
		return func() error { _, err := s.SetExpiry(tok.ID, &at); return err }
	}
	for _, step := range []struct {
		what string
		do   func() error
		told int
		err  error
	}{
		{"another device is paired", func() error { _, _, err := s.Mint("Ben's phone"); return err }, 0, nil},
		{"its secret is rotated", func() error { _, _, err := s.Rotate(tok.ID); return err }, 0, nil},
		{"it is to end in an hour", expire(time.Now().Add(time.Hour)), 0, nil},
		{"it is to end never", func() error { _, err := s.SetExpiry(tok.ID, nil); return err }, 0, nil},
		{"its end is the zero time, which is none", expire(time.Time{}), 0, nil},
		{"an unknown one is to end", func() error { now := time.Now(); _, err := s.SetExpiry("0123456789ab", &now); return err }, 0, ErrNotFound},
		{"it ended a second ago", expire(time.Now().Add(-time.Second)), 1, nil},
		{"it is removed", func() error { return s.Revoke(tok.ID) }, 1, nil},
		{"it is removed again", func() error { return s.Revoke(tok.ID) }, 0, ErrNotFound},
	} {
		told = 0
		if err := step.do(); !errors.Is(err, step.err) || (err == nil) != (step.err == nil) {
			t.Fatalf("%s: %v, want %v", step.what, err, step.err)
		}
		if told != step.told {
			t.Errorf("%s: told %d times, want %d", step.what, told, step.told)
		}
	}
}

// TestAPairingThatCouldNotBeEndedIsNotTold: a removal and an expiry that the disk
// did not take have ended nothing.
func TestAPairingThatCouldNotBeEndedIsNotTold(t *testing.T) {
	s, _ := newTmpStore(t)
	_, tok, err := s.Mint("Ada's phone")
	if err != nil {
		t.Fatal(err)
	}
	s.OnPairingEnd(func() { t.Error("told of the end of a pairing that stands") })
	full := errors.New("the disk is full")
	prev := atomicwrite.SetRenameFuncForTest(func(string, string) error { return full })
	defer atomicwrite.SetRenameFuncForTest(prev)
	past := time.Now().Add(-time.Second)
	if _, err := s.SetExpiry(tok.ID, &past); !errors.Is(err, full) {
		t.Errorf("the expiry answers %v, want %v", err, full)
	}
	if err := s.Revoke(tok.ID); !errors.Is(err, full) {
		t.Errorf("the removal answers %v, want %v", err, full)
	}
	requirePaired(t, "after both", s, tok.ID, "Ada's phone", nil)
}

// TestAPairingWhoseTimeHasPassedIsGone goes by the rule that Validate lets a
// device in by.
func TestAPairingWhoseTimeHasPassedIsGone(t *testing.T) {
	s, _ := newTmpStore(t)
	raw, tok, err := s.Mint("Ada's phone")
	if err != nil {
		t.Fatal(err)
	}
	past, later := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for _, c := range []struct {
		what string
		at   *time.Time
		is   string
	}{{"in an hour", &later, "Ada's phone"}, {"a minute ago", &past, ""}, {"never", nil, "Ada's phone"}, {"the zero time", new(time.Time), "Ada's phone"}} {
		if _, err := s.SetExpiry(tok.ID, c.at); err != nil {
			t.Fatal(err)
		}
		requirePaired(t, c.what, s, tok.ID, c.is, nil)
		if _, ok := s.Validate(raw); ok != (c.is != "") {
			t.Errorf("%s: a request is let in: %t, want what Paired says", c.what, ok)
		}
	}
}
