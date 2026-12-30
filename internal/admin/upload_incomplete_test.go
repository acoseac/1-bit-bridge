package admin

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// A commit that could not add every file keeps its upload (backlog B2008). The
// console answers it as a refusal, for which the upload page offers Try again.

// aFolderInTheWay puts a folder under the name of the file at rel, which stops
// the rename that brings the file in. It answers where, and that rename's
// failure in the words an answer may carry; the error itself, a real one, names
// the library.
func aFolderInTheWay(t *testing.T, root, rel string) (at, words string) {
	t.Helper()
	at = filepath.Join(root, filepath.FromSlash(rel))
	from := filepath.Join(t.TempDir(), "staged")
	if err := cmp.Or(os.MkdirAll(at, 0o755), os.WriteFile(from, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	var failed *os.LinkError
	if err := os.Rename(from, at); !errors.As(err, &failed) || !strings.Contains(err.Error(), root) {
		t.Fatalf("a rename onto a folder answers %v, want a *os.LinkError that names the library", err)
	}
	return at, failed.Op + ": " + failed.Err.Error()
}

// aFileInTheWay puts a file under the name of the folder of the file at rel,
// which stops the making of that folder, and answers as aFolderInTheWay does.
func aFileInTheWay(t *testing.T, root, rel string) (at, words string) {
	t.Helper()
	at = filepath.Join(root, filepath.FromSlash(path.Dir(rel)))
	if err := os.WriteFile(at, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var failed *os.PathError
	if err := os.MkdirAll(at, 0o755); !errors.As(err, &failed) || !strings.Contains(err.Error(), root) {
		t.Fatalf("a folder made where a file is answers %v, want a *os.PathError that names the library", err)
	}
	return at, failed.Op + ": " + failed.Err.Error()
}

// TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt: 409 upload_incomplete
// says how many files were added and how many were not, and names the first of
// those, by its path in the library and with the reason, and no path of the
// host. The folder that gained a file is scanned on that answer too, and no
// other. The upload stays, and once nothing is in the way its next commit, with
// nothing sent for it, adds what is missing, and that is scanned as well.
func TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt(t *testing.T) {
	song := silence(400)
	for _, tc := range []struct {
		name          string
		added, missed []string
		inTheWay      func(t *testing.T, root, rel string) (at, words string)
		says          string
	}{
		{"one of three", []string{"Added/01.wav", "Added/02.wav"}, []string{"Missed/01.wav"}, aFolderInTheWay,
			"2 files were added to the library. 1 could not be: Missed/01.wav (%s)."},
		{"two of three", []string{"Added/01.wav"}, []string{"Missed/01.wav", "Missed Too/01.wav"}, aFileInTheWay,
			"1 file was added to the library. 2 could not be, the first: Missed/01.wav (%s)."},
		{"the only one", nil, []string{"Missed/01.wav"}, aFileInTheWay,
			"1 file could not be added to the library: Missed/01.wav (%s)."},
		{"both", nil, []string{"Missed/01.wav", "Missed Too/01.wav"}, aFolderInTheWay,
			"2 files could not be added to the library, the first: Missed/01.wav (%s)."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, cfg, _ := newTestServer(t)
			enableUploads(t, srv)
			h, root := srv.Handler(), cfg.LibraryRoots[0]
			// On the disk and in no index, so a scan of more than the folder that
			// gained a file shows.
			seedLibraryFile(t, root, "Elsewhere/01.wav", string(song))

			var decls []map[string]any
			for _, rel := range slices.Concat(tc.added, tc.missed) {
				decls = append(decls, map[string]any{"path": rel, "size": len(song)})
			}
			// One that replaces files gets as far as the rename: any other finds
			// the folder there first, and passes the file over.
			sess := createSession(t, srv, decls, map[string]any{"overwrite": true})
			sid, _ := sess["id"].(string)
			files, _ := sess["files"].([]any)
			for _, f := range files {
				fid, _ := f.(map[string]any)["id"].(string)
				if code, body := putChunk(t, h, sid, fid, 0, song, nil); code != http.StatusOK {
					t.Fatalf("chunk = %d, %v", code, body)
				}
			}
			var inTheWay []string
			var words string
			for _, rel := range tc.missed {
				var at string
				at, words = tc.inTheWay(t, root, rel)
				inTheWay = append(inTheWay, at)
			}

			commit := func() (code int, body map[string]any) {
				code = doJSON(t, h, http.MethodPost, "/api/upload/sessions/"+sid+"/commit", nil, &body)
				srvBgScansWait(t, srv)
				return code, body
			}
			requireIndexed := func(at string, want ...string) {
				t.Helper()
				slices.Sort(want)
				if got, err := srv.deps.Manifest.TrackPaths(t.Context()); err != nil || !slices.Equal(got, want) {
					t.Errorf("%s the index holds %q (%v), want %q", at, got, err, want)
				}
			}
			says := fmt.Sprintf(tc.says, words)
			if code, body := commit(); code != http.StatusConflict || body["error"] != "upload_incomplete" || body["message"] != says {
				t.Errorf("the commit that leaves files out = %d, %v, want 409 upload_incomplete, %q", code, body, says)
			}
			requireIndexed("after it", tc.added...)
			if code := doJSON(t, h, http.MethodGet, "/api/upload/sessions/"+sid, nil, nil); code != http.StatusOK {
				t.Errorf("the upload reads as %d after it, want it kept", code)
			}

			for _, at := range inTheWay {
				if err := os.Remove(at); err != nil {
					t.Fatal(err)
				}
			}
			if code, body := commit(); code != http.StatusOK || body["committed"] != float64(len(tc.missed)) ||
				body["skipped"] != float64(len(tc.added)) || body["failed"] != 0.0 {
				t.Errorf("the next commit = %d, %v, want 200 with %d added and %d there already", code, body, len(tc.missed), len(tc.added))
			}
			requireIndexed("in the end", slices.Concat(tc.added, tc.missed)...)
			if code := doJSON(t, h, http.MethodGet, "/api/upload/sessions/"+sid, nil, nil); code != http.StatusNotFound {
				t.Errorf("the upload reads as %d in the end, want it over", code)
			}
		})
	}
}

// TestAFileACommitLeftOutIsAddedFromThePage: a commit adds the first file of two
// and not the second. The page gives the bridge's reason, offers Try again and
// keeps the upload on its list. Try again, and the same files chosen again, each
// finish it in the same session, which leaves the list with the commit that
// answers 200: a file that could not be brought in is sent nothing more, and one
// whose uploaded copy was damaged is sent again from its start, alone.
func TestAFileACommitLeftOutIsAddedFromThePage(t *testing.T) {
	script, node := ownershipScript(t)
	const missed = "1 file was added to the library. 1 could not be: " + ownershipOtherPath + " ("
	every := []ownershipPut{{0, 200}, {8, 200}, {16, 200}} // the second file's chunks
	for _, left := range []struct {
		name  string
		out   func(t *testing.T, rig *ownershipRig) []ownershipRule // has the second file left out
		says  string                                                // how the bridge's answer begins
		again []ownershipPut                                        // what is sent after it
	}{
		{"a file in the way of its folder", func(_ *testing.T, rig *ownershipRig) []ownershipRule {
			folder := filepath.Join(rig.root, path.Dir(ownershipOtherPath))
			return []ownershipRule{
				{Kind: "commit", Nth: 1, Before: func() error { return os.WriteFile(folder, nil, 0o644) }},
				{Kind: "commit", Nth: 2, Before: func() error {
					if !srvBgScansJoin(rig.srv, bgScansWaitBound) {
						return errors.New("the first commit's scan did not end")
					}
					return os.Remove(folder)
				}},
			}
		}, missed, nil},
		{"its uploaded copy damaged", func(t *testing.T, rig *ownershipRig) []ownershipRule {
			// Copied into the library, and so compared with what was sent.
			staging := t.TempDir()
			rig.srv.deps.Upload = upload.NewManager(upload.Config{ChunkBytes: ownershipChunk}, rig.srv.deps.Scanner.Roots,
				upload.WithStagingDir(staging),
				upload.WithSameVolume(func(string, string) (bool, error) { return false, nil }),
				upload.WithFreeBytes(func(string) (int64, error) { return 1 << 40, nil }),
				upload.WithRootGuard(rig.srv.deps.Scanner.WriteGuard(rig.srv.deps.ScanCtx)))
			return []ownershipRule{{Kind: "commit", Nth: 1, Before: func() error {
				sid := rig.sessionsMade()[0]
				copies, _ := filepath.Glob(filepath.Join(staging, "*", sid, rig.fileIDOf(sid, ownershipOtherPath)+upload.PartSuffix))
				if len(copies) != 1 {
					return fmt.Errorf("the second file's uploaded copy is not in one place: %q", copies)
				}
				return os.WriteFile(copies[0], []byte(strings.ToUpper(ownershipOther)), 0o600)
			}}}
		}, missed + "its uploaded copy has changed, so it has to be sent again).", every},
	} {
		for _, then := range []struct{ name, script string }{
			{"Try again", "two-files-try-again"}, {"the same files", "two-files-same-files"},
		} {
			t.Run(left.name+"/"+then.name, func(t *testing.T) {
				rig := newOwnershipRig(t)
				rig.mu.Lock() // which each request takes before the console has it
				rig.rules = left.out(t, rig)
				rig.mu.Unlock()
				got := runOwnershipCase(t, rig, script, node, then.script)

				var asked []string
				for _, r := range rig.requests() {
					if r.Kind != "list" && r.Kind != "other" {
						asked = append(asked, fmt.Sprint(r.Kind, " ", r.Status))
					}
				}
				sent := func(n int) []string { return slices.Repeat([]string{"put 200"}, n) }
				want := slices.Concat([]string{"create 201"}, sent(len(carryOnEveryChunk)+len(every)), []string{"commit 409", "read 200"},
					sent(len(left.again)), []string{"commit 200"})
				if !slices.Equal(asked, want) {
					t.Errorf("the page asked %q, want %q", asked, want)
				}
				sid := rig.sessionsMade()[0]
				rig.requireFilePuts(t, sid, rig.fileIDOf(sid, ownershipPath), ownershipOld, carryOnEveryChunk)
				rig.requireFilePuts(t, sid, rig.fileIDOf(sid, ownershipOtherPath), ownershipOther, slices.Concat(every, left.again))

				var refused struct{ Error, Message string }
				answer := rig.of("commit", sid)[0].Answer
				if err := json.Unmarshal(answer, &refused); err != nil || refused.Error != "upload_incomplete" || !strings.HasPrefix(refused.Message, left.says) {
					t.Errorf("the first commit answers %s (%v), want upload_incomplete, %q", answer, err, left.says)
				}
				why := strings.TrimSuffix(refused.Message, ".")
				requireFailed(t, "once the file was left out", got.Shown["failed"], why, sid)
				requireFailed(t, "once the page has read its list back", got.Shown["read"], why, sid)
				requireAdded(t, "in the end", got.Shown["final"], "1 added · 1 skipped (already present)")
				requireOnList(t, "in the end", got.Shown["final"])
				rig.requireFile(t, ownershipPath, ownershipOld)
				rig.requireFile(t, ownershipOtherPath, ownershipOther)
			})
		}
	}
}
