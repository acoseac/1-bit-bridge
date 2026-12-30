package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// uploadInstall is an install with one paired device and no upload token.
type uploadInstall struct {
	cfg, data, tokens, uploads string
	// phone is the device's raw token, device its row.
	phone  string
	device auth.Token
}

func newUploadInstall(t *testing.T) uploadInstall {
	t.Helper()
	cfg := writeValidConfig(t)
	return uploadInstallAt(t, cfg, filepath.Join(filepath.Dir(cfg), "data"))
}

// uploadInstallAt pairs the one device of the install whose config is at cfg
// and whose data directory is data.
func uploadInstallAt(t *testing.T, cfg, data string) uploadInstall {
	t.Helper()
	in := uploadInstall{cfg: cfg, data: data, tokens: filepath.Join(data, tokensFileName), uploads: filepath.Join(data, uploadTokensFileName)}
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := auth.OpenStore(in.tokens)
	if err != nil {
		t.Fatal(err)
	}
	if in.phone, in.device, err = store.Mint("Kitchen iPad"); err != nil {
		t.Fatal(err)
	}
	return in
}

// bridge runs `bridge words... --config <the install's> args...`.
func (in uploadInstall) bridge(t *testing.T, words string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runCapture(t, append(append(strings.Fields(words), "--config", in.cfg), args...)...)
}

// pairUpload makes an upload token as an operator's script does and reads it
// off the one line the command prints.
func (in uploadInstall) pairUpload(t *testing.T, grant, name string) (id, raw string) {
	t.Helper()
	stdout, stderr, code := in.bridge(t, "pair", "--upload-only", "--grant", grant, "--name", name)
	var line struct{ ID, Token string }
	if err := json.Unmarshal([]byte(stdout), &line); err != nil || code != 0 || line.ID == "" || line.Token == "" {
		t.Fatalf("pair --upload-only exited %d (%v), stdout %q, stderr %q", code, err, stdout, stderr)
	}
	return line.ID, line.Token
}

// uploadStore is the install's upload tokens as a server reads them.
func (in uploadInstall) uploadStore() *auth.UploadStore { return auth.NewUploadStore(in.uploads) }

// requireUpload fails the test unless raw is taken as the token with id, or,
// where id is "", unless it is unknown.
func (in uploadInstall) requireUpload(t *testing.T, raw, id string) {
	t.Helper()
	tok, err := in.uploadStore().Check(raw)
	if want := map[bool]error{true: auth.ErrNotFound}[id == ""]; tok.ID != id || !errors.Is(err, want) {
		t.Errorf("the upload check answers (%q, %v), want (%q, %v)", tok.ID, err, id, want)
	}
}

// writeTokenFile puts body at path, over what stands there.
func writeTokenFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Windows' ERROR_SHARING_VIOLATION and ERROR_LOCK_VIOLATION; the numbers mean
// something else on other systems.
const (
	windowsSharingViolation = syscall.Errno(32)
	windowsLockViolation    = syscall.Errno(33)
)

// requireNoRawTokenIn fails the test where any of raws is in one of said or in
// any file under dir. A running serve may still be writing its backup there: a
// file that goes away under the walk, or that Windows refuses while its writer
// has it open, starts the walk again, for ten seconds at most.
func requireNoRawTokenIn(t *testing.T, dir string, raws []string, said ...string) {
	t.Helper()
	for _, raw := range raws {
		if raw == "" {
			t.Fatal("a raw token to look for is empty: a premise of this test")
		}
		for _, s := range said {
			if strings.Contains(s, raw) {
				t.Errorf("a raw token was said: %q", s)
			}
		}
	}
	for giveUp := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		files, err := lookForRawTokens(t, dir, raws)
		busy := errors.Is(err, fs.ErrNotExist) || runtime.GOOS == "windows" && errors.Is(err, windowsSharingViolation)
		if busy && time.Now().Before(giveUp) {
			continue
		}
		if err != nil || files == 0 {
			t.Fatalf("read %d files under %s: %v", files, dir, err)
		}
		return
	}
}

// lookForRawTokens is one walk of requireNoRawTokenIn, and the files it read.
func lookForRawTokens(t *testing.T, dir string, raws []string) (files int, err error) {
	t.Helper()
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		if runtime.GOOS == "windows" && strings.HasSuffix(p, ".lock") && errors.Is(err, windowsLockViolation) {
			return nil // a running serve holds it, and Windows refuses a read of what is locked
		}
		files++
		for _, raw := range raws {
			if bytes.Contains(data, []byte(raw)) {
				t.Errorf("%s holds a raw token", p)
			}
		}
		return err
	})
	return files, err
}

// TestPairUploadOnlyPrintsOneLineAndNothingElse: a script reads the token off
// stdout, so stdout is one line of JSON with an id and a token, and every other
// word is on stderr. The token is taken by the upload check and by no other, the
// file of the paired devices is byte for byte as it was, and the raw token is in
// no file and in no log line.
func TestPairUploadOnlyPrintsOneLineAndNothingElse(t *testing.T) {
	rec := loggingtest.Record(t)
	in := newUploadInstall(t)
	before := mustRead(t, in.tokens)
	stdout, stderr, code := in.bridge(t, "pair", "--upload-only", "--grant", "box_1-a", "--name", "Old bridge")
	m := regexp.MustCompile(`^\{"id":"(up_[0-9a-f]+)","token":"([A-Za-z0-9_-]{43})"\}\n$`).FindStringSubmatch(stdout)
	if code != 0 || m == nil {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and one line of JSON", code, stdout, stderr)
	}
	id, raw := m[1], m[2]
	in.requireUpload(t, raw, id)
	if tok, err := in.uploadStore().Get(id); err != nil || tok.Name != "Old bridge" || tok.Grant != "box_1-a" {
		t.Errorf("the row is %+v (%v), want the name and the grant as given", tok, err)
	}
	if stderr == "" {
		t.Error("nothing on stderr says what was made")
	}
	if got := mustRead(t, in.tokens); got != before {
		t.Errorf("%s changed:\n%s", tokensFileName, got)
	}
	devices, err := auth.OpenStore(in.tokens)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := devices.Validate(raw); ok {
		t.Error("an upload token is taken as a paired device's")
	}
	in.requireUpload(t, in.phone, "")
	requireNoRawTokenIn(t, filepath.Dir(in.cfg), []string{raw}, append(rec.All(), stderr)...)
}

// TestPairUploadOnlyAgainReplacesTheToken: the caller of pair --upload-only runs
// it again when it does not know how the last run ended, so a second run for one
// grant leaves one token, the one printed last, and another grant's as it was.
func TestPairUploadOnlyAgainReplacesTheToken(t *testing.T) {
	in := newUploadInstall(t)
	otherID, other := in.pairUpload(t, "other", "Another box")
	firstID, first := in.pairUpload(t, "box", "Old bridge")
	secondID, second := in.pairUpload(t, "box", "Old bridge, again")
	if firstID == secondID || first == second {
		t.Fatalf("two runs printed one token: %s", firstID)
	}
	in.requireUpload(t, first, "")
	in.requireUpload(t, second, secondID)
	in.requireUpload(t, other, otherID)
	if list, err := in.uploadStore().List(); err != nil || len(list) != 2 {
		t.Errorf("the file holds %+v (%v), want one token a grant", list, err)
	}
}

// TestPairUploadOnlySaysWhenAWriteOfItsLineFails: the token is made before its
// line is written and kept nowhere else, so where that write returns an error, as
// on a full disk, the command is exit 1 with the cause and the way on: the same
// command again replaces the token nobody has. A closed pipe is not this case: on
// Unix it normally ends the process by a signal, and nothing is said.
func TestPairUploadOnlySaysWhenAWriteOfItsLineFails(t *testing.T) {
	in := newUploadInstall(t)
	var stderr bytes.Buffer
	code := pairCmd([]string{"--config", in.cfg, "--upload-only", "--grant", "box", "--name", "Old bridge"}, fullDisk{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "no space left on device") || !strings.Contains(stderr.String(), "run the same command again") {
		t.Errorf("exit %d, stderr %q; want 1, the cause and what to do", code, stderr.String())
	}
	_, raw := in.pairUpload(t, "box", "Old bridge")
	if list, err := in.uploadStore().List(); err != nil || len(list) != 1 {
		t.Errorf("after the second run the file holds %+v (%v), want one token", list, err)
	}
	requireNoRawTokenIn(t, in.data, []string{raw}, stderr.String())
}

// fullDisk answers every write with an error, as a full disk does.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// TestPairRefusesWhatWouldMakeAnotherToken: every call that does not say plainly
// which of the two kinds it means is exit 2 with nothing on stdout, and not a
// file in the data directory changes. A --grant given empty is what a script's
// unset variable makes of it, and it must not make a device's token.
func TestPairRefusesWhatWouldMakeAnotherToken(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"upload-only with no grant", []string{"--upload-only", "--name", "box"}, "--grant"},
		{"a grant with no upload-only", []string{"--grant", "box", "--name", "box"}, "--upload-only"},
		{"an empty grant with no upload-only", []string{"--grant", "", "--name", "box"}, "--upload-only"},
		{"a grant with upload-only off", []string{"--upload-only=false", "--grant", "box", "--name", "box"}, "--upload-only"},
		{"an empty grant", []string{"--upload-only", "--grant", "", "--name", "box"}, "--grant"},
		{"a grant with a space", []string{"--upload-only", "--grant", "two words", "--name", "box"}, "--grant"},
		{"a grant too long", []string{"--upload-only", "--grant", strings.Repeat("g", 65), "--name", "box"}, "--grant"},
		{"no name", []string{"--upload-only", "--grant", "box"}, "--name"},
		{"an empty name", []string{"--upload-only", "--grant", "box", "--name", ""}, "--name"},
		{"a word after the flags", []string{"--upload-only", "--grant", "box", "--name", "box", "stray"}, `"stray"`},
		{"a word before --grant", []string{"--upload-only", "--name", "box", "stray", "--grant", "box"}, `"stray"`},
		{"a word after a device's flags", []string{"--name", "Hall iPhone", "stray"}, `"stray"`},
		{"a device with no name", nil, "--name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := newUploadInstall(t)
			in.pairUpload(t, "standing", "A box paired before")
			before := strayTree(t, in.data)
			stdout, stderr, code := in.bridge(t, "pair", c.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, c.says) {
				t.Errorf("pair %q: exit %d, stdout %q, stderr %q; want 2, nothing, and %s named", c.args, code, stdout, stderr, c.says)
			}
			if after := strayTree(t, in.data); after != before {
				t.Errorf("pair %q changed the data directory:\n%s", c.args, strayChanges(before, after))
			}
		})
	}
}

// TestEveryFlagOfPairIsDecidedForBothKinds: pair has no flag today that is a
// device's alone. One that is added later is refused beside --upload-only, or
// taken there on purpose; either way it is named here.
func TestEveryFlagOfPairIsDecidedForBothKinds(t *testing.T) {
	_, help, code := runCapture(t, "pair", "-h")
	var flags []string
	for _, m := range regexp.MustCompile(`(?m)^  -([a-z-]+)`).FindAllStringSubmatch(help, -1) {
		flags = append(flags, m[1])
	}
	if want := []string{"config", "grant", "name", "upload-only"}; code != 2 || !slices.Equal(flags, want) {
		t.Errorf("pair -h exits %d and lists %v, want 2 and %v: decide what a new flag means beside --upload-only", code, flags, want)
	}
}

// listedDevices is a file of two paired devices, every member of a row that the
// list prints in it once set and once not, and listedTable what `bridge token
// list` prints of it, captured before there were upload tokens.
const (
	listedDevices = `[
  {"id":"0123456789ab","name":"Kitchen iPad","hash":"0123456789ab","createdAt":"2026-12-01T10:00:00Z","lastUsedAt":"2026-12-02T11:30:00Z"},
  {"id":"ba9876543210","name":"Hall iPhone 15","hash":"ba9876543210","createdAt":"2026-12-03T08:15:00Z","rotatedAt":"2026-12-04T09:00:00Z","expiresAt":"2027-01-01T00:00:00Z"}
]`
	listedTable = "ID            NAME            CREATED               LAST USED             ROTATED               EXPIRES\n" +
		"0123456789ab  Kitchen iPad    2026-12-01T10:00:00Z  2026-12-02T11:30:00Z  —                     never\n" +
		"ba9876543210  Hall iPhone 15  2026-12-03T08:15:00Z  never                 2026-12-04T09:00:00Z  2027-01-01T00:00:00Z\n"
	noDevices = "No paired tokens. Run `bridge pair --name <device>` to mint one.\n"

	// listedUpload is an upload token's row, and its hash 64 hex digits.
	listedUpload = `[{"id":"up_00c0ffee00c0","name":"Old bridge","hash":"00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee","createdAt":"2026-12-05T07:00:00Z","grant":"box"}]`
)

// TestTokenListShowsBothKinds: an upload token has a row of its own that says
// what it can do, with a dash for the last use nobody records. Without one the
// list is what it was before there were any, to the letter. A file that cannot
// be read is said on stderr and is exit 1, beside the rows of the other file, so
// a list that lacks rows never reads as a whole one, nor as "No paired tokens".
func TestTokenListShowsBothKinds(t *testing.T) {
	const bothTable = "ID               NAME                                      CREATED               LAST USED             ROTATED               EXPIRES\n" +
		"0123456789ab     Kitchen iPad                              2026-12-01T10:00:00Z  2026-12-02T11:30:00Z  —                     never\n" +
		"ba9876543210     Hall iPhone 15                            2026-12-03T08:15:00Z  never                 2026-12-04T09:00:00Z  2027-01-01T00:00:00Z\n" +
		"up_00c0ffee00c0  Old bridge (can add music, nothing else)  2026-12-05T07:00:00Z  —                     —                     never\n"
	const uploadTable = "ID               NAME                                      CREATED               LAST USED  ROTATED  EXPIRES\n" +
		"up_00c0ffee00c0  Old bridge (can add music, nothing else)  2026-12-05T07:00:00Z  —          —        never\n"
	const absent = "\x00"
	for _, c := range []struct {
		name             string
		devices, uploads string
		stdout           string
		code             int
		says             []string
	}{
		{"devices alone", listedDevices, absent, listedTable, 0, nil},
		{"devices, and a file of no upload token", listedDevices, "[]", listedTable, 0, nil},
		{"nothing at all", absent, absent, noDevices, 0, nil},
		{"nothing in either file", "[]", "[]", noDevices, 0, nil},
		{"both kinds", listedDevices, listedUpload, bothTable, 0, nil},
		{"an upload token alone", absent, listedUpload, uploadTable, 0, nil},
		{"devices, and an upload file cut short", listedDevices, listedUpload[:40], listedTable, 1, []string{"the upload tokens cannot be read", uploadTokensFileName}},
		{"no device, and an empty upload file", absent, "", "", 1, []string{"the upload tokens cannot be read", uploadTokensFileName}},
		{"no device, and a null upload file", "[]", "null", "", 1, []string{"the upload tokens cannot be read", uploadTokensFileName}},
		{"a damaged file of devices", `[{"id"`, absent, "", 1, []string{"open token store: "}},
		{"a damaged file of devices, and an upload token", `[{"id"`, listedUpload, uploadTable, 1, []string{"open token store: "}},
		{"both damaged", `[{"id"`, "null", "", 1, []string{"open token store: ", "the upload tokens cannot be read"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := newUploadInstall(t)
			for path, body := range map[string]string{in.tokens: c.devices, in.uploads: c.uploads} {
				if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				if body != absent {
					writeTokenFile(t, path, body)
				}
			}
			before := strayTree(t, in.data)
			stdout, stderr, code := in.bridge(t, "token list")
			if code != c.code || stdout != c.stdout {
				t.Errorf("exit %d, want %d, and stdout:\n%s\nwant:\n%s", code, c.code, stdout, c.stdout)
			}
			if (stderr == "") != (len(c.says) == 0) {
				t.Errorf("stderr %q, want something said: %v", stderr, len(c.says) != 0)
			}
			for _, says := range c.says {
				if !strings.Contains(stderr, says) {
					t.Errorf("stderr %q does not say %q", stderr, says)
				}
			}
			if after := strayTree(t, in.data); after != before {
				t.Errorf("a list changed the data directory:\n%s", strayChanges(before, after))
			}
		})
	}
}

// TestTokenRevokeFindsTheFileByTheID: an id says which file its token is in, so
// each revoke takes one row out of that file and leaves the other file's bytes
// alone. The last upload token's revoke leaves a file that the next pair adds to.
func TestTokenRevokeFindsTheFileByTheID(t *testing.T) {
	in := newUploadInstall(t)
	firstID, first := in.pairUpload(t, "one", "Box one")
	secondID, second := in.pairUpload(t, "two", "Box two")

	devices := mustRead(t, in.tokens)
	stdout, stderr, code := in.bridge(t, "token revoke", firstID)
	if want := "Token " + firstID + " revoked. Nothing can add music with it any more.\n"; code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0, %q and nothing", code, stdout, stderr, want)
	}
	in.requireUpload(t, first, "")
	in.requireUpload(t, second, secondID)
	if got := mustRead(t, in.tokens); got != devices {
		t.Errorf("the revoke of an upload token changed %s:\n%s", tokensFileName, got)
	}

	stdout, stderr, code = in.bridge(t, "token revoke", firstID)
	if code != 1 || stdout != "" || stderr != "revoke: token not found\n" {
		t.Errorf("a second revoke of it: exit %d, stdout %q, stderr %q; want 1 and that it is not found", code, stdout, stderr)
	}

	uploads := mustRead(t, in.uploads)
	stdout, stderr, code = in.bridge(t, "token revoke", in.device.ID)
	if want := "Token " + in.device.ID + " revoked. The device will need a fresh pair to reconnect.\n"; code != 0 || stdout != want || stderr != "" {
		t.Errorf("a device's: exit %d, stdout %q, stderr %q; want 0, %q and nothing", code, stdout, stderr, want)
	}
	if got := mustRead(t, in.uploads); got != uploads {
		t.Errorf("the revoke of a device's token changed %s:\n%s", uploadTokensFileName, got)
	}

	if _, stderr, code = in.bridge(t, "token revoke", secondID); code != 0 {
		t.Errorf("the last upload token's revoke: exit %d, %s", code, stderr)
	}
	in.requireUpload(t, second, "")
	thirdID, third := in.pairUpload(t, "three", "Box three")
	in.requireUpload(t, third, thirdID)
}

// TestTokenRevokeByGrantMayBeRepeated: whoever revokes by the grant runs the
// command again after a crash, so a grant with no token is a success that
// changes nothing, and makes no file where there is none.
func TestTokenRevokeByGrantMayBeRepeated(t *testing.T) {
	in := newUploadInstall(t)
	before := strayTree(t, in.data)
	stdout, stderr, code := in.bridge(t, "token revoke", "--grant", "box")
	if want := "Grant box has no token.\n"; code != 0 || stdout != want || stderr != "" {
		t.Errorf("with no file: exit %d, stdout %q, stderr %q; want 0, %q and nothing", code, stdout, stderr, want)
	}
	if _, err := os.Stat(in.uploads); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a revoke made %s (%v), or more:\n%s", uploadTokensFileName, err, strayChanges(before, strayTree(t, in.data)))
	}

	_, raw := in.pairUpload(t, "box", "Old bridge")
	otherID, other := in.pairUpload(t, "other", "Another box")
	stdout, stderr, code = in.bridge(t, "token revoke", "--grant", "box")
	if want := "The token of grant box is revoked. Nothing can add music with it any more.\n"; code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0, %q and nothing", code, stdout, stderr, want)
	}
	in.requireUpload(t, raw, "")
	in.requireUpload(t, other, otherID)

	after := mustRead(t, in.uploads)
	if stdout, stderr, code = in.bridge(t, "token revoke", "--grant", "box"); code != 0 || stdout != "Grant box has no token.\n" {
		t.Errorf("again: exit %d, stdout %q, stderr %q; want 0 and that there is none", code, stdout, stderr)
	}
	if got := mustRead(t, in.uploads); got != after {
		t.Errorf("a revoke that found no token rewrote the file:\n%s", got)
	}
}

// TestTokenRevokeRefusesACallThatNamesNoOneToken: an id beside a grant, a grant
// given empty and one no pair could have made are exit 2, before anything is
// opened: nothing in the data directory changes.
func TestTokenRevokeRefusesACallThatNamesNoOneToken(t *testing.T) {
	in := newUploadInstall(t)
	id, raw := in.pairUpload(t, "box", "Old bridge")
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"an id and a grant", []string{"--grant", "box", id}, "not both"},
		{"a device's id and a grant", []string{"--grant", "box", in.device.ID}, "not both"},
		{"an empty grant", []string{"--grant", ""}, "--grant"},
		{"an empty grant and an id", []string{"--grant", "", id}, "not both"},
		{"a grant with a space", []string{"--grant", "two words"}, "--grant"},
		{"a grant too long", []string{"--grant", strings.Repeat("g", 65)}, "--grant"},
		{"neither", nil, "missing token ID argument"},
	} {
		before := strayTree(t, in.data)
		stdout, stderr, code := in.bridge(t, "token revoke", c.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, c.says) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2, nothing, and %q said", c.name, code, stdout, stderr, c.says)
		}
		if after := strayTree(t, in.data); after != before {
			t.Errorf("%s changed the data directory:\n%s", c.name, strayChanges(before, after))
		}
	}
	in.requireUpload(t, raw, id)
}

// TestTokenRevokeTakesOneGrantACall: of two --grant the flag package keeps the
// last, so the first one's token would stand while the command exits 0. A second
// one is refused, the same word twice included, and no token is revoked. The call
// with one grant answers 0, and 0 again when it is made again.
func TestTokenRevokeTakesOneGrantACall(t *testing.T) {
	in := newUploadInstall(t)
	boxID, box := in.pairUpload(t, "box", "Old bridge")
	otherID, other := in.pairUpload(t, "other", "Another box")
	in.requireOneGrantACall(t, tokenRevokeCmd)
	in.requireUpload(t, box, boxID)
	in.requireUpload(t, other, otherID)
	for _, call := range []string{"one grant", "the same call again"} {
		var stdout, stderr bytes.Buffer
		if code := tokenRevokeCmd([]string{"--config", in.cfg, "--grant", "box"}, &stdout, &stderr); code != 0 {
			t.Errorf("%s: exit %d, stderr %q; want 0", call, code, stderr.String())
		}
	}
	in.requireUpload(t, box, "")
	in.requireUpload(t, other, otherID)
}

// TestPairUploadOnlyTakesOneGrantACall: the same rule where a token is made, so
// neither grant gets one and neither loses the one it has.
func TestPairUploadOnlyTakesOneGrantACall(t *testing.T) {
	in := newUploadInstall(t)
	boxID, box := in.pairUpload(t, "box", "Old bridge")
	otherID, other := in.pairUpload(t, "other", "Another box")
	in.requireOneGrantACall(t, pairCmd, "--upload-only", "--name", "A box")
	in.requireUpload(t, box, boxID)
	in.requireUpload(t, other, otherID)
}

// requireOneGrantACall runs cmd with two --grant and then args, and fails the
// test unless it is exit 2 with nothing on stdout and, on stderr, one line that
// says a call takes one grant, and every file of the install's data directory is
// byte for byte as it was.
func (in uploadInstall) requireOneGrantACall(t *testing.T, cmd func(args []string, stdout, stderr io.Writer) int, args ...string) {
	t.Helper()
	for _, grants := range [][2]string{{"box", "other"}, {"other", "box"}, {"box", "box"}, {"", "box"}, {"box", ""}} {
		before := strayTree(t, in.data)
		var stdout, stderr bytes.Buffer
		code := cmd(append([]string{"--config", in.cfg, "--grant", grants[0], "--grant", grants[1]}, args...), &stdout, &stderr)
		line, more, _ := strings.Cut(stderr.String(), "\n")
		if code != 2 || stdout.Len() != 0 || !strings.Contains(line, "one grant for each call") || more != "" {
			t.Errorf("grants %q: exit %d, stdout %q, stderr %q; want 2, nothing, and one line that says one grant for each call",
				grants, code, stdout.String(), stderr.String())
		}
		if after := strayTree(t, in.data); after != before {
			t.Errorf("grants %q changed the data directory:\n%s", grants, strayChanges(before, after))
		}
	}
}

// TestAnUploadTokenIsNeitherRotatedNorGivenAnExpiry: it can only be revoked, and
// rotate and expire say so whether the token is there or not, exit 2, and change
// nothing.
func TestAnUploadTokenIsNeitherRotatedNorGivenAnExpiry(t *testing.T) {
	in := newUploadInstall(t)
	id, raw := in.pairUpload(t, "box", "Old bridge")
	for _, args := range [][]string{
		{"token rotate", id},
		{"token rotate", "up_000000000000"},
		{"token expire", "--in", "24h", id},
		{"token expire", "--clear", id},
		{"token expire", id},
	} {
		before := strayTree(t, in.data)
		stdout, stderr, code := in.bridge(t, args[0], args[1:]...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "can only be revoked") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2, nothing, and that it can only be revoked", args, code, stdout, stderr)
		}
		if after := strayTree(t, in.data); after != before {
			t.Errorf("%q changed the data directory:\n%s", args, strayChanges(before, after))
		}
	}
	in.requireUpload(t, raw, id)
}

// TestADamagedFileOfDevicesStopsNoUploadToken: neither the making of an upload
// token nor its revoke, by id or by grant, opens the paired devices' file, so a
// damaged one stops none of them and is byte for byte what it was. A device's
// own commands say what they always said of it.
func TestADamagedFileOfDevicesStopsNoUploadToken(t *testing.T) {
	const damaged = `[{"id":"0123`
	in := newUploadInstall(t)
	writeTokenFile(t, in.tokens, damaged)
	firstID, first := in.pairUpload(t, "one", "Box one")
	in.requireUpload(t, first, firstID)
	if _, stderr, code := in.bridge(t, "token revoke", firstID); code != 0 {
		t.Errorf("a revoke by id: exit %d, %s", code, stderr)
	}
	_, second := in.pairUpload(t, "two", "Box two")
	if _, stderr, code := in.bridge(t, "token revoke", "--grant", "two"); code != 0 {
		t.Errorf("a revoke by grant: exit %d, %s", code, stderr)
	}
	in.requireUpload(t, first, "")
	in.requireUpload(t, second, "")
	for _, args := range [][]string{{"pair", "--name", "Hall iPhone"}, {"token revoke", in.device.ID}, {"token rotate", in.device.ID}} {
		if stdout, stderr, code := in.bridge(t, args[0], args[1:]...); code != 1 || stdout != "" || !strings.HasPrefix(stderr, "open token store: ") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want 1 and that the token store does not open", args, code, stdout, stderr)
		}
	}
	if got := mustRead(t, in.tokens); got != damaged {
		t.Errorf("%s was rewritten: %q", tokensFileName, got)
	}
}

// TestADamagedFileOfUploadTokensIsLeftToItsOwner: pair --upload-only and both
// revokes fail with exit 1 and name the file and what is wrong with it, print no
// token, and leave its bytes alone. A paired device is made and revoked as ever.
func TestADamagedFileOfUploadTokensIsLeftToItsOwner(t *testing.T) {
	in := newUploadInstall(t)
	id, raw := in.pairUpload(t, "box", "Old bridge")
	whole := mustRead(t, in.uploads)
	damaged := strings.Replace(whole, `"up_`, `"`, 1)
	writeTokenFile(t, in.uploads, damaged)
	for _, args := range [][]string{
		{"pair", "--upload-only", "--grant", "another", "--name", "Another box"},
		{"token revoke", id},
		{"token revoke", "--grant", "box"},
	} {
		stdout, stderr, code := in.bridge(t, args[0], args[1:]...)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "the upload tokens cannot be read") || !strings.Contains(stderr, uploadTokensFileName) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want 1, nothing, and the file named", args, code, stdout, stderr)
		}
	}
	if got := mustRead(t, in.uploads); got != damaged {
		t.Errorf("a damaged file was rewritten:\n%s", got)
	}
	if _, stderr, code := in.bridge(t, "pair", "--name", "Hall iPhone"); code != 0 {
		t.Errorf("a device's pair beside it: exit %d, %s", code, stderr)
	}
	if _, stderr, code := in.bridge(t, "token revoke", in.device.ID); code != 0 {
		t.Errorf("a device's revoke beside it: exit %d, %s", code, stderr)
	}
	writeTokenFile(t, in.uploads, whole)
	in.requireUpload(t, raw, id)
}

// TestTheUploadTokenCommandsLeaveNoRawToken: over the whole of what the commands
// do with upload tokens, their refusals and failures among it, the raw token is
// on the one line of stdout that is for it: in no other output, no log line and
// no file.
func TestTheUploadTokenCommandsLeaveNoRawToken(t *testing.T) {
	rec := loggingtest.Record(t)
	in := newUploadInstall(t)
	id, first := in.pairUpload(t, "box", "Old bridge")
	_, second := in.pairUpload(t, "box", "Old bridge")
	otherID, third := in.pairUpload(t, "other", "Another box")
	var said []string
	for _, args := range [][]string{
		{"token list"},
		{"token rotate", id},
		{"token expire", "--in", "1h", id},
		{"token revoke", id},
		{"token revoke", "--grant", "box"},
		{"token revoke", otherID},
		{"token list"},
	} {
		stdout, stderr, code := in.bridge(t, args[0], args[1:]...)
		said = append(said, stdout, stderr, fmt.Sprint(code))
	}
	requireNoRawTokenIn(t, filepath.Dir(in.cfg), []string{first, second, third}, append(said, rec.All()...)...)
}
