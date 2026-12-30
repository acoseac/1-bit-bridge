package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// uploadFile is a path for an upload-token file nobody has written yet.
func uploadFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "upload-tokens.json")
}

// makeUpload makes a token for grant and returns the raw token and its row.
func makeUpload(t *testing.T, s *UploadStore, grant string) (string, UploadToken) {
	t.Helper()
	raw, tok, err := s.Make(grant, "music box "+grant)
	if err != nil {
		t.Fatalf("make a token for %s: %v", grant, err)
	}
	return raw, tok
}

// readUploadFile is the file's bytes as they are.
func readUploadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeUploadFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// grantsIn are the grants the file holds, sorted, read by a store of its own.
func grantsIn(t *testing.T, path string) []string {
	t.Helper()
	tokens, err := NewUploadStore(path).List()
	if err != nil {
		t.Fatal(err)
	}
	grants := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		grants = append(grants, tok.Grant)
	}
	slices.Sort(grants)
	return grants
}

func requireTaken(t *testing.T, s *UploadStore, raw, what string) {
	t.Helper()
	if _, err := s.Check(raw); err != nil {
		t.Errorf("%s: the check answers %v, want the token taken", what, err)
	}
}

func requireUnknown(t *testing.T, s *UploadStore, raw, what string) {
	t.Helper()
	if tok, err := s.Check(raw); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrUploadTokensUnreadable) || tok != (UploadToken{}) {
		t.Errorf("%s: the check answers (%+v, %v), want no such token", what, tok, err)
	}
}

// requireNoStagedFile requires the directory to hold the file, its lock and
// nothing a write staged.
func requireNoStagedFile(t *testing.T, path, after string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if n := e.Name(); n != filepath.Base(path) && n != "."+filepath.Base(path)+".lock" {
			t.Errorf("%s: %s was left beside the upload tokens", after, n)
		}
	}
}

// uploadGiveUp is when a test stops waiting for an event: ten seconds before
// the test binary's deadline, or never without one.
func uploadGiveUp(t *testing.T) <-chan time.Time {
	deadline, ok := t.Deadline()
	if !ok {
		return nil
	}
	return time.After(max(time.Until(deadline)-10*time.Second, 0))
}

func waitForUpload[T any](t *testing.T, c <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-uploadGiveUp(t):
		t.Fatalf("%s never came", what)
	}
	return v
}

// parkUploadRename stops s's next write before its rename, its lock held and
// its bytes staged, until the returned release is called. The parked write
// waits outside the Once that says it is there, so the release never waits on
// anything it holds.
func parkUploadRename(t *testing.T, s *UploadStore) (parked <-chan struct{}, release func()) {
	t.Helper()
	at, free := make(chan struct{}), make(chan struct{})
	var arrived, released sync.Once
	hook := func(step string) error {
		if step == "rename" {
			arrived.Do(func() { close(at) })
			<-free
		}
		return nil
	}
	s.stepHook.Store(&hook)
	release = func() { released.Do(func() { close(free) }) }
	t.Cleanup(release)
	return at, release
}

// noticeUploadWait returns a channel closed when a write of s first finds the
// lock held by another.
func noticeUploadWait(s *UploadStore) <-chan struct{} {
	waits := make(chan struct{})
	var once sync.Once
	hook := func() { once.Do(func() { close(waits) }) }
	s.waitHook.Store(&hook)
	return waits
}

// TestTheTwoKindsOfTokenNeverMix: a device's token is no upload token, an
// upload token is no device's, and each id says which it is.
func TestTheTwoKindsOfTokenNeverMix(t *testing.T) {
	dir := t.TempDir()
	devices, err := OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	uploads := NewUploadStore(filepath.Join(dir, "upload-tokens.json"))
	deviceRaw, device, err := devices.Mint("phone")
	if err != nil {
		t.Fatal(err)
	}
	uploadRaw, upload := makeUpload(t, uploads, "box")

	if got, err := uploads.Check(uploadRaw); err != nil || got != upload {
		t.Errorf("the upload token is checked as (%+v, %v), want its own row %+v", got, err, upload)
	}
	if got, ok := devices.Validate(deviceRaw); !ok || got.ID != device.ID {
		t.Errorf("the device's token is checked as (%+v, %t), want its own row", got, ok)
	}
	requireUnknown(t, uploads, deviceRaw, "a device's token at the upload check")
	if got, ok := devices.Validate(uploadRaw); ok {
		t.Errorf("Validate takes an upload token, as %+v", got)
	}
	if !IsUploadID(upload.ID) || IsUploadID(device.ID) {
		t.Errorf("IsUploadID(%q) = %t and IsUploadID(%q) = %t, want true for the upload token's alone",
			upload.ID, IsUploadID(upload.ID), device.ID, IsUploadID(device.ID))
	}
	// Neither store writes the other's file.
	if data := readUploadFile(t, filepath.Join(dir, "tokens.json")); bytes.Contains(data, []byte(uploadIDPrefix)) || bytes.Contains(data, []byte(upload.Hash)) {
		t.Errorf("tokens.json holds the upload token:\n%s", data)
	}
}

// TestAnUploadTokensFileIsJudgedWhole: anything in the file that no write of
// the store puts there refuses every token, one that was good a moment ago
// included, without calling it unknown; no writer touches the file; and once
// it is whole again the same store takes the token.
func TestAnUploadTokensFileIsJudgedWhole(t *testing.T) {
	path := uploadFile(t)
	s := NewUploadStore(path)
	raw, tok := makeUpload(t, s, "box")
	_, second := makeUpload(t, s, "attic")
	good := readUploadFile(t, path)

	// Each case is the good file, whose rows are both sound, with one thing
	// wrong.
	replace := func(old, with string) []byte {
		if n := bytes.Count(good, []byte(old)); n != 1 {
			t.Fatalf("the file holds %q %d times, want once:\n%s", old, n, good)
		}
		return bytes.Replace(good, []byte(old), []byte(with), 1)
	}
	device, err := json.Marshal([]any{tok, second, Token{ID: "0123456789ab", Name: "phone", Hash: strings.Repeat("ab", 32), CreatedAt: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	for name, damaged := range map[string][]byte{
		"empty":                    {},
		"white space alone":        []byte(" \n"),
		"null":                     []byte("null\n"),
		"an object":                []byte("{}\n"),
		"a string":                 []byte("\"up_\"\n"),
		"a list of strings":        []byte(`["` + tok.Hash + `"]`),
		"cut short":                good[:len(good)/2],
		"something after the list": append(bytes.Clone(good), "[]"...),
		"an id without the prefix": replace(tok.ID, strings.TrimPrefix(tok.ID, uploadIDPrefix)),
		"a hash of 63 digits":      replace(tok.Hash, tok.Hash[1:]),
		"a hash that is no hex":    replace(tok.Hash, "z"+tok.Hash[1:]),
		"no hash":                  replace(tok.Hash, ""),
		"no grant":                 replace(`"box"`, `""`),
		"a grant outside the rule": replace(`"grant": "box"`, `"grant": "box "`),
		"a grant of 65 characters": replace(`"grant": "box"`, `"grant": "`+strings.Repeat("a", 65)+`"`),
		"a grant twice":            replace(`"grant": "box"`, `"grant": "attic"`),
		"an id twice":              replace(tok.ID, second.ID),
		"a device's row copied in": device,
		"a row that is null":       append(bytes.TrimRight(bytes.Clone(good), "]\n "), ", null]"...),
	} {
		t.Run(name, func(t *testing.T) {
			writeUploadFile(t, path, good)
			requireTaken(t, s, raw, "the good file")

			writeUploadFile(t, path, damaged)
			for what, answer := range map[string]func() error{
				"the check of a token that was good": func() error { _, err := s.Check(raw); return err },
				"the check of one nobody made":       func() error { _, err := s.Check("nobody's"); return err },
				"the list":                           func() error { _, err := s.List(); return err },
				"the look-up by id":                  func() error { _, err := s.Get(tok.ID); return err },
				"a make":                             func() error { _, _, err := s.Make("new", "new box"); return err },
				"a make for the same grant":          func() error { _, _, err := s.Make("box", "new box"); return err },
				"a revoke by id":                     func() error { return s.Revoke(tok.ID) },
				"a revoke by grant":                  func() error { return s.RevokeGrant("box") },
			} {
				if err := answer(); !errors.Is(err, ErrUploadTokensUnreadable) || errors.Is(err, ErrNotFound) {
					t.Errorf("%s over the damaged file = %v, want ErrUploadTokensUnreadable and never ErrNotFound", what, err)
				}
			}
			if got := readUploadFile(t, path); !bytes.Equal(got, damaged) {
				t.Errorf("the damaged file was written over:\n%s", got)
			}
			requireNoStagedFile(t, path, "writes refused over a damaged file")

			writeUploadFile(t, path, good)
			requireTaken(t, s, raw, "the file whole again, with no restart")
		})
	}
}

// TestAnUploadTokensFileThatIsNotThereHoldsNoToken: missing and `[]` are both
// "no such token", also straight after a check that took one; and the last
// token's revoke leaves `[]`, over which the next make works.
func TestAnUploadTokensFileThatIsNotThereHoldsNoToken(t *testing.T) {
	path := uploadFile(t)
	s := NewUploadStore(path)
	requireUnknown(t, s, "nobody's", "a file never written")
	if tokens, err := s.List(); err != nil || len(tokens) != 0 {
		t.Errorf("the list with no file = (%v, %v), want none and no error", tokens, err)
	}

	raw, tok := makeUpload(t, s, "box")
	requireTaken(t, s, raw, "the token made")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, s, raw, "the file gone after a good check")
	for what, revoke := range map[string]error{"by id": s.Revoke(tok.ID), "by grant": s.RevokeGrant("box")} {
		if !errors.Is(revoke, ErrNotFound) {
			t.Errorf("a revoke %s with no file = %v, want ErrNotFound", what, revoke)
		}
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a revoke with no file made one (%v)", err)
	}

	raw, tok = makeUpload(t, s, "box")
	if err := s.Revoke(tok.ID); err != nil {
		t.Fatal(err)
	}
	if got := readUploadFile(t, path); string(got) != "[]\n" {
		t.Errorf("the last token's revoke left %q, want an empty list", got)
	}
	requireUnknown(t, s, raw, "the last token revoked")
	if tokens, err := s.List(); err != nil || len(tokens) != 0 {
		t.Errorf("the list of an empty file = (%v, %v), want none and no error", tokens, err)
	}
	raw, _ = makeUpload(t, s, "box")
	requireTaken(t, s, raw, "a token made over the empty list")
}

// TestARevokeWhereThereIsNoDirectoryMakesNone: a revoke repeated on a bridge
// that was never set up, or whose data directory went, answers that there is
// none and leaves no directory and no lock file behind.
func TestARevokeWhereThereIsNoDirectoryMakesNone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := NewUploadStore(filepath.Join(dir, "upload-tokens.json"))
	if err := s.RevokeGrant("box"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoke with no directory = %v, want ErrNotFound", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a revoke with no directory made one (%v)", err)
	}
	raw, _ := makeUpload(t, s, "box") // the first command of a fresh install
	requireTaken(t, s, raw, "a token made where there was no directory")
}

// TestAnUploadTokensFileThatCannotBeReadRefusesEveryToken: a file this process
// may not open is no "no such token": its tokens may be good, so the answer is
// an error for each, until it opens again. Each case has a store of its own, and
// that store took the token just before, so one that falls back on its last good
// read takes it again and fails in every case.
func TestAnUploadTokensFileThatCannotBeReadRefusesEveryToken(t *testing.T) {
	for name, fault := range map[string]func(t *testing.T, path string) (mend func(good []byte)){
		"a directory in its place": func(t *testing.T, path string) func([]byte) {
			if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
				t.Fatal(err)
			}
			return func(good []byte) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				writeUploadFile(t, path, good)
			}
		},
		"a file this user may not read": func(t *testing.T, path string) func([]byte) {
			makeTokenFileUnreadable(t, path)
			return func([]byte) {
				if err := os.Chmod(path, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := uploadFile(t)
			s := NewUploadStore(path)
			raw, tok := makeUpload(t, s, "box")
			good := readUploadFile(t, path)
			requireTaken(t, s, raw, "the good file")

			mend := fault(t, path)
			requireUploadsUnreadable(t, s, raw, tok.ID)

			mend(good)
			if got := readUploadFile(t, path); !bytes.Equal(got, good) {
				t.Errorf("the unreadable file was written over:\n%s", got)
			}
			requireTaken(t, s, raw, "the file readable again")
		})
	}
}

// requireUploadsUnreadable requires every answer of s to say that its file
// cannot be read, and none that a token is unknown.
func requireUploadsUnreadable(t *testing.T, s *UploadStore, raw, id string) {
	t.Helper()
	_, checked := s.Check(raw)
	_, listed := s.List()
	_, _, made := s.Make("new", "new box")
	for what, err := range map[string]error{"the check": checked, "the list": listed, "a make": made, "a revoke": s.Revoke(id)} {
		if !errors.Is(err, ErrUploadTokensUnreadable) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s over a file that cannot be read = %v, want ErrUploadTokensUnreadable", what, err)
		}
	}
}

// TestEveryCheckReadsTheUploadTokensFile: a change that leaves the file's size
// and time as they were is seen at the next check, both ways: another token in
// its place, and damage. A store that skips a read whose stat did not change,
// as the devices' does, answers from its copy here.
func TestEveryCheckReadsTheUploadTokensFile(t *testing.T) {
	path := uploadFile(t)
	s := NewUploadStore(path)
	raw, tok := makeUpload(t, s, "box")
	good := readUploadFile(t, path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	otherRaw, otherHash, err := newSecret()
	if err != nil {
		t.Fatal(err)
	}
	swapped := bytes.Replace(good, []byte(tok.Hash), []byte(otherHash), 1)
	damaged := bytes.Replace(good, []byte(uploadIDPrefix), []byte("xx_"), 1)

	put := func(data []byte) {
		t.Helper()
		// In place, so the file's identity stays too.
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(data, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if now, err := os.Stat(path); err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
			t.Fatalf("the file's stat moved (%v, %v): this case shows nothing", now, err)
		}
	}
	requireTaken(t, s, raw, "the token made")

	put(swapped)
	requireUnknown(t, s, raw, "another token in its place, the stat as it was")
	requireTaken(t, s, otherRaw, "the token in its place")

	put(damaged)
	if _, err := s.Check(raw); !errors.Is(err, ErrUploadTokensUnreadable) {
		t.Errorf("the check over damage with the stat as it was = %v, want ErrUploadTokensUnreadable", err)
	}

	put(good)
	requireTaken(t, s, raw, "the good file back, the stat as it was")
}

// TestATokenForAGrantThatHasOneReplacesIt: one row a grant, the old raw token
// unknown and the new one taken, and the other grants as they were.
func TestATokenForAGrantThatHasOneReplacesIt(t *testing.T) {
	path := uploadFile(t)
	s := NewUploadStore(path)
	atticRaw, attic := makeUpload(t, s, "attic")
	oldRaw, old := makeUpload(t, s, "box")
	newRaw, made := makeUpload(t, s, "box")

	requireUnknown(t, s, oldRaw, "the token replaced")
	requireTaken(t, s, newRaw, "the token in its place")
	requireTaken(t, s, atticRaw, "another grant's token")
	if got := grantsIn(t, path); !slices.Equal(got, []string{"attic", "box"}) {
		t.Errorf("the file holds the grants %v, want attic and box, once each", got)
	}
	if got, err := s.Get(attic.ID); err != nil || got != attic {
		t.Errorf("another grant's row = (%+v, %v), want it as it was", got, err)
	}
	if got, err := s.Get(made.ID); err != nil || got != made {
		t.Errorf("the new row = (%+v, %v), want %+v", got, err, made)
	}
	if err := s.Revoke(old.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoke by the replaced id = %v, want ErrNotFound", err)
	}

	if err := s.RevokeGrant("box"); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, s, newRaw, "the grant revoked")
	requireTaken(t, s, atticRaw, "another grant's token beside a revoke")
	if err := s.RevokeGrant("box"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the grant revoked twice = %v, want ErrNotFound", err)
	}
}

// TestWhatAMakeRefuses: no name, and a grant outside the rule, before anything
// is made.
func TestWhatAMakeRefuses(t *testing.T) {
	path := uploadFile(t)
	s := NewUploadStore(path)
	for _, grant := range []string{"", " ", "a b", "a/b", "ä", "box\n", strings.Repeat("a", 65)} {
		if raw, _, err := s.Make(grant, "box"); err == nil || raw != "" {
			t.Errorf("a make for the grant %q = %v, want it refused", grant, err)
		}
	}
	if _, _, err := s.Make("box", ""); err == nil {
		t.Error("a make with no name was taken")
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 0 {
		t.Errorf("refused makes left %v (%v)", entries, err)
	}
	for _, grant := range []string{"a", "A-z_09", strings.Repeat("a", 64)} {
		if _, _, err := s.Make(grant, "box"); err != nil {
			t.Errorf("a make for the grant %q = %v", grant, err)
		}
	}
}

// uploadWriteSteps are the steps of one write, as a make that goes through
// reaches them.
func uploadWriteSteps(t *testing.T) []string {
	t.Helper()
	s := NewUploadStore(uploadFile(t))
	var steps []string
	hook := func(step string) error { steps = append(steps, step); return nil }
	s.stepHook.Store(&hook)
	makeUpload(t, s, "box")
	if len(steps) == 0 || steps[len(steps)-1] != "rename" {
		t.Fatalf("a write went through the steps %v, want the rename last", steps)
	}
	return steps
}

// TestAWriteThatStopsAtAnyStepLeavesTheOldFileOrTheNew: whichever step of a
// write fails, the file holds exactly what it held, the old token works and
// nothing staged is left; and at each step before the rename has landed
// another process still reads the old file whole, which is what a crash there
// leaves.
func TestAWriteThatStopsAtAnyStepLeavesTheOldFileOrTheNew(t *testing.T) {
	broken := errors.New("the disk went away")
	for _, failing := range uploadWriteSteps(t) {
		for what, write := range map[string]func(*UploadStore) error{
			"a make for a grant that has a token": func(s *UploadStore) error { _, _, err := s.Make("box", "new box"); return err },
			"a revoke":                            func(s *UploadStore) error { return s.RevokeGrant("box") },
		} {
			t.Run(failing+"/"+what, func(t *testing.T) {
				path := uploadFile(t)
				s := NewUploadStore(path)
				raw, _ := makeUpload(t, s, "box")
				before := readUploadFile(t, path)
				seen := 0
				hook := func(step string) error {
					seen++
					if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
						t.Errorf("before the step %q the file holds (%v)\n%s\nwant it as it was", step, err, got)
					}
					if step == failing {
						return broken
					}
					return nil
				}
				s.stepHook.Store(&hook)
				if err := write(s); !errors.Is(err, broken) || errors.Is(err, ErrNotFound) {
					t.Errorf("%s whose step %q fails = %v, want that failure", what, failing, err)
				}
				if seen == 0 {
					t.Fatal("the write reached no step")
				}
				s.stepHook.Store(nil)

				if got := readUploadFile(t, path); !bytes.Equal(got, before) {
					t.Errorf("the file after a write that failed:\n%s\nwant it as it was:\n%s", got, before)
				}
				requireNoStagedFile(t, path, "a write that failed")
				requireTaken(t, s, raw, "the old token after a write that failed")
				if err := write(s); err != nil {
					t.Errorf("%s once the disk is back = %v", what, err)
				}
				requireUnknown(t, s, raw, "the old token once the write has landed")
			})
		}
	}
}

// TestUploadTokensAreWrittenForTheirOwnerAlone: 0600, and as root the owner of
// the file replaced, given before the bytes are there, and the lock file with
// it; the new file on a fresh install takes its directory's, as fsutil gives
// it.
func TestUploadTokensAreWrittenForTheirOwnerAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file takes its directory's ACL on Windows; no mode and no owner is given there")
	}
	const dirUID, dirGID = 4300, 4301
	const fileUID, fileGID = 4242, 4243
	path := uploadFile(t)
	lockPath := filepath.Join(filepath.Dir(path), ".upload-tokens.json.lock")
	s := NewUploadStore(path)
	makeUpload(t, s, "box")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil { // what a careless restore leaves
		t.Fatal(err)
	}

	changes, restore := fsutil.SimulateRootOwnersForTest(func(p string) (int, int) {
		if p == path {
			return fileUID, fileGID
		}
		return dirUID, dirGID
	})
	defer restore()
	hook := func(step string) error {
		given := slices.ContainsFunc(changes(), func(c fsutil.OwnerChange) bool { return c.Dst == path })
		if step == "write" && !given {
			t.Error("the bytes were written before the staged file had its owner")
		}
		return nil
	}
	s.stepHook.Store(&hook)
	makeUpload(t, s, "box")

	got := map[string]fsutil.OwnerChange{}
	for _, c := range changes() {
		got[c.Dst] = c
	}
	want := map[string]fsutil.OwnerChange{
		path:     {Dst: path, UID: fileUID, GID: fileGID},
		lockPath: {Dst: lockPath, UID: fileUID, GID: fileGID},
	}
	if !maps.Equal(got, want) {
		t.Errorf("owners given = %+v, want %+v", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the file's mode = %v, want 0600", info.Mode().Perm())
	}
}

// TestTwoWritersOfTheUploadTokensLoseNothing holds one store's write just
// before its rename, its bytes built from what it read, and starts another's.
// The lock belongs to the open file, so two stores exclude each other as two
// processes do. The second waits, and builds from what the first wrote: with
// no lock, or with one taken after the read, one of the two changes is lost,
// and a revoke lost is a revoked token that works.
func TestTwoWritersOfTheUploadTokensLoseNothing(t *testing.T) {
	type raws struct{ first, second string }
	makes := func(grant string, raw func(*raws) *string) func(*UploadStore, *raws) error {
		return func(s *UploadStore, r *raws) (err error) {
			*raw(r), _, err = s.Make(grant, "music box "+grant)
			return err
		}
	}
	revokes := func(grant string) func(*UploadStore, *raws) error {
		return func(s *UploadStore, _ *raws) error { return s.RevokeGrant(grant) }
	}
	first := func(r *raws) *string { return &r.first }
	second := func(r *raws) *string { return &r.second }

	for name, tc := range map[string]struct {
		parked, waiting func(*UploadStore, *raws) error
		want            []string
		judge           func(*testing.T, *UploadStore, raws, string)
	}{
		"two makes for different grants": {
			parked: makes("attic", first), waiting: makes("cellar", second),
			want: []string{"attic", "cellar", "kept"},
			judge: func(t *testing.T, s *UploadStore, r raws, kept string) {
				requireTaken(t, s, r.first, "the first make's token")
				requireTaken(t, s, r.second, "the second make's token")
			},
		},
		"a make held, a revoke of another grant waiting": {
			parked: makes("attic", first), waiting: revokes("kept"),
			want: []string{"attic"},
			judge: func(t *testing.T, s *UploadStore, r raws, kept string) {
				requireTaken(t, s, r.first, "the make's token")
				requireUnknown(t, s, kept, "the token revoked beside a make")
			},
		},
		"a revoke held, a make for another grant waiting": {
			parked: revokes("kept"), waiting: makes("cellar", second),
			want: []string{"cellar"},
			judge: func(t *testing.T, s *UploadStore, r raws, kept string) {
				requireTaken(t, s, r.second, "the make's token")
				requireUnknown(t, s, kept, "the token revoked beside a make")
			},
		},
		"two makes for the same grant": {
			parked: makes("attic", first), waiting: makes("attic", second),
			want: []string{"attic", "kept"},
			judge: func(t *testing.T, s *UploadStore, r raws, kept string) {
				requireUnknown(t, s, r.first, "the first make's token, replaced by the second")
				requireTaken(t, s, r.second, "the second make's token")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := uploadFile(t)
			a, b := NewUploadStore(path), NewUploadStore(path)
			b.lockWait = time.Hour // the test ends the wait, not the store
			kept, _ := makeUpload(t, a, "kept")
			parked, release := parkUploadRename(t, a)
			waits := noticeUploadWait(b)

			var made raws
			firstDone, secondDone := make(chan error, 1), make(chan error, 1)
			go func() { firstDone <- tc.parked(a, &made) }()
			waitForUpload(t, parked, "the first write's rename")
			go func() { secondDone <- tc.waiting(b, &made) }()
			select {
			case <-waits:
			case err := <-secondDone:
				t.Errorf("the second write answered (%v) while the first held the lock", err)
				secondDone <- err
			case <-uploadGiveUp(t):
				t.Fatal("the second write neither waited for the lock nor answered")
			}
			requireTaken(t, b, kept, "a check beside a write that holds the lock")
			release()
			if err := waitForUpload(t, firstDone, "the first write's answer"); err != nil {
				t.Errorf("the first write = %v", err)
			}
			if err := waitForUpload(t, secondDone, "the second write's answer"); err != nil {
				t.Errorf("the second write = %v", err)
			}

			if got := grantsIn(t, path); !slices.Equal(got, tc.want) {
				t.Errorf("the file holds the grants %v, want %v", got, tc.want)
			}
			tc.judge(t, a, made, kept)
			requireNoStagedFile(t, path, "two writers")
		})
	}
}

// TestNoUploadTokenIsWrittenWithoutTheLock: held by another past the wait,
// refused, or on storage that gives none, a make and a revoke write nothing
// and say why. The console's credentials go on where the storage keeps no
// locks; here two unlocked writers would bring a revoked token back.
func TestNoUploadTokenIsWrittenWithoutTheLock(t *testing.T) {
	refused := errors.New("not today")
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, s *UploadStore, path string)
		want    error
		says    string
	}{
		"held by another past the wait": {
			arrange: func(t *testing.T, s *UploadStore, path string) {
				s.lockWait = 50 * time.Millisecond
				holder, err := fsutil.OpenLockFile(filepath.Dir(path), ".upload-tokens.json.lock")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = holder.Close() })
				if err := fsutil.TryLock(holder); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrUploadTokensBusy,
			says: "another bridge process is writing the upload tokens; try again",
		},
		"storage that gives none": {
			arrange: func(t *testing.T, s *UploadStore, path string) {
				s.tryLock = func(*os.File) error {
					return &os.PathError{Op: "lock", Path: "x.lock", Err: noLocksErrno}
				}
			},
			want: ErrUploadTokensNoLock,
			says: "the storage gave no lock for the upload tokens, and they are never written without one",
		},
		"refused": {
			arrange: func(t *testing.T, s *UploadStore, path string) {
				s.tryLock = func(*os.File) error { return refused }
			},
			want: refused,
			says: "the upload tokens' lock could not be taken",
		},
		"a lock file that cannot be opened": {
			arrange: func(t *testing.T, s *UploadStore, path string) {
				lockPath := filepath.Join(filepath.Dir(path), ".upload-tokens.json.lock")
				if err := os.Remove(lockPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(lockPath, 0o700); err != nil {
					t.Fatal(err)
				}
			},
			says: "the upload tokens' lock could not be opened",
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := uploadFile(t)
			s := NewUploadStore(path)
			raw, tok := makeUpload(t, s, "box")
			before := readUploadFile(t, path)
			tc.arrange(t, s, path)

			_, _, made := s.Make("new", "new box")
			_, _, again := s.Make("box", "new box")
			for what, err := range map[string]error{
				"a make": made, "a make for the same grant": again,
				"a revoke by id": s.Revoke(tok.ID), "a revoke by grant": s.RevokeGrant("box"),
				"a revoke of a grant with none": s.RevokeGrant("nobody"),
			} {
				if err == nil || errors.Is(err, ErrNotFound) || (tc.want != nil && !errors.Is(err, tc.want)) || !strings.Contains(err.Error(), tc.says) {
					t.Errorf("%s with the lock %s = %v, want it to say %q", what, name, err, tc.says)
				}
			}
			if got := readUploadFile(t, path); !bytes.Equal(got, before) {
				t.Errorf("the file was written without the lock:\n%s", got)
			}
			requireNoStagedFile(t, path, "writes that never had the lock")
			requireTaken(t, s, raw, "a check, which needs no lock")
		})
	}
}

// TestNoUploadTokenIsLoggedNamedOrKept: the raw token is in the answer of the
// make alone. No line is logged at all, no error names it, and no file beside
// the store holds it.
func TestNoUploadTokenIsLoggedNamedOrKept(t *testing.T) {
	rec := loggingtest.Record(t)
	path := uploadFile(t)
	s := NewUploadStore(path)
	first, _ := makeUpload(t, s, "box")
	broken := errors.New("the disk went away")
	hook := func(step string) error {
		if step == "rename" {
			return broken
		}
		return nil
	}
	s.stepHook.Store(&hook)
	failedRaw, failedTok, err := s.Make("box", "new box")
	if !errors.Is(err, broken) || failedRaw != "" || failedTok != (UploadToken{}) {
		t.Errorf("a make that failed answers (%q, %+v, %v), want no token beside its error", failedRaw, failedTok, err)
	}
	s.stepHook.Store(nil)
	second, _ := makeUpload(t, s, "box")
	writeUploadFile(t, path, []byte("null"))
	_, unreadable := s.Check(second)
	_, unknown := NewUploadStore(uploadFile(t)).Check(second)
	for _, err := range []error{err, unreadable, unknown} {
		for _, raw := range []string{first, second} {
			if err == nil || strings.Contains(err.Error(), raw) {
				t.Errorf("an error names the raw token, or is none: %v", err)
			}
		}
	}
	if got := rec.All(); len(got) != 0 {
		t.Errorf("the upload tokens' store logged %q; its callers log what it returns", got)
	}

	writeUploadFile(t, path, []byte("[]"))
	third, _ := makeUpload(t, s, "box")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data := readUploadFile(t, filepath.Join(filepath.Dir(path), e.Name()))
		for _, raw := range []string{first, second, third} {
			if bytes.Contains(data, []byte(raw)) {
				t.Errorf("%s holds a raw token:\n%s", e.Name(), data)
			}
		}
	}
}
