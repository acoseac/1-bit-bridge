package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
	"github.com/acoseac/1-bit-bridge/internal/uploadhttp"
)

// enableUploads flips the live config the handlers read.
func enableUploads(t *testing.T, srv *Server) {
	t.Helper()
	cfg := config.Clone(srv.deps.CfgHolder.Load())
	cfg.Upload.Enabled = true
	srv.deps.CfgHolder.Store(cfg)
}

func putChunk(t *testing.T, h http.Handler, sid, fid string, offset int64, body []byte, digest []byte) (int, map[string]any) {
	t.Helper()
	url := "/api/upload/sessions/" + sid + "/files/" + fid + "?offset=" + strconv.FormatInt(offset, 10)
	req := httptest.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	req.Header.Set("Content-Type", "application/octet-stream")
	if digest != nil {
		req.Header.Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	}
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	out := map[string]any{}
	if rw.Body.Len() > 0 {
		_ = json.Unmarshal(rw.Body.Bytes(), &out)
	}
	return rw.Code, out
}

func createSession(t *testing.T, srv *Server, files []map[string]any, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"files": files}
	for k, v := range extra {
		body[k] = v
	}
	var out map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", body, &out)
	if code != http.StatusCreated {
		t.Fatalf("create session = %d, body %v", code, out)
	}
	return out
}

func firstFile(t *testing.T, sess map[string]any) map[string]any {
	t.Helper()
	files, _ := sess["files"].([]any)
	if len(files) == 0 {
		t.Fatal("session carries no files")
	}
	f, _ := files[0].(map[string]any)
	return f
}

// TestUploadDisabledByDefault — every route refuses until the operator opts in.
// Upload is an open WRITE endpoint; it holds the same line as every other
// feature that commits the operator to something.
func TestUploadDisabledByDefault(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/upload/sessions"},
		{"GET", "/api/upload/sessions"},
		{"GET", "/api/upload/sessions/abc"},
		{"POST", "/api/upload/sessions/abc/commit"},
		{"DELETE", "/api/upload/sessions/abc"},
	} {
		var out map[string]any
		var body any
		if tc.method == "POST" && tc.path == "/api/upload/sessions" {
			body = map[string]any{"files": []any{}}
		}
		code := doJSON(t, srv.Handler(), tc.method, tc.path, body, &out)
		if code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403 while uploads are off", tc.method, tc.path, code)
		}
	}
	code, _ := putChunk(t, srv.Handler(), "abc", "def", 0, []byte("x"), nil)
	if code != http.StatusForbidden {
		t.Errorf("PUT chunk = %d, want 403 while uploads are off", code)
	}
}

func TestUploadRoundTripCommitsIntoTheLibrary(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)

	body := []byte("some audio bytes")
	sess := createSession(t, srv, []map[string]any{
		{"path": "Pink Floyd/Dark Side/01 Speak to Me.flac", "size": len(body)},
	}, nil)
	if hint, _ := sess["chunkBytes"].(float64); int64(hint) != upload.DefaultChunkBytes {
		t.Errorf("chunkBytes hint = %v, want %d", sess["chunkBytes"], upload.DefaultChunkBytes)
	}
	f := firstFile(t, sess)
	sid, _ := sess["id"].(string)
	fid, _ := f["id"].(string)

	code, chunk := putChunk(t, srv.Handler(), sid, fid, 0, body, nil)
	if code != http.StatusOK {
		t.Fatalf("chunk = %d, body %v", code, chunk)
	}
	if off, _ := chunk["offset"].(float64); int(off) != len(body) {
		t.Fatalf("offset = %v, want %d", chunk["offset"], len(body))
	}
	if done, _ := chunk["complete"].(bool); !done {
		t.Error("file not reported complete after the final byte")
	}
	sum := sha256.Sum256(body)
	if got, _ := chunk["sha256"].(string); got != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %q, want %q", got, hex.EncodeToString(sum[:]))
	}

	var commit map[string]any
	code = doJSON(t, srv.Handler(), "POST", "/api/upload/sessions/"+sid+"/commit", nil, &commit)
	if code != http.StatusOK {
		t.Fatalf("commit = %d, body %v", code, commit)
	}
	if n, _ := commit["committed"].(float64); int(n) != 1 {
		t.Fatalf("committed = %v, want 1 (%v)", commit["committed"], commit)
	}
	if full, _ := commit["fullScan"].(bool); full {
		t.Error("a single-album commit escalated to a full scan")
	}
	dirs, _ := commit["scanDirs"].([]any)
	if len(dirs) != 1 || dirs[0] != "Pink Floyd/Dark Side" {
		t.Errorf("scanDirs = %v, want [Pink Floyd/Dark Side]", dirs)
	}

	dest := filepath.Join(cfg.LibraryRoots[0], "Pink Floyd", "Dark Side", "01 Speak to Me.flac")
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("committed file missing: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("committed bytes = %q, want %q", got, body)
	}
}

func TestUploadOffsetMismatchReturns409WithTheActualOffset(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	sess := createSession(t, srv, []map[string]any{{"path": "x.flac", "size": 100}}, nil)
	sid, _ := sess["id"].(string)
	fid, _ := firstFile(t, sess)["id"].(string)

	if code, out := putChunk(t, srv.Handler(), sid, fid, 0, make([]byte, 40), nil); code != http.StatusOK {
		t.Fatalf("first chunk = %d (%v)", code, out)
	}
	code, out := putChunk(t, srv.Handler(), sid, fid, 99, []byte("x"), nil)
	if code != http.StatusConflict {
		t.Fatalf("mismatched offset = %d, want 409 (%v)", code, out)
	}
	if off, _ := out["offset"].(float64); int(off) != 40 {
		t.Errorf("409 body offset = %v, want 40 — without it the client has to guess", out["offset"])
	}
}

func TestContentDigestMismatchDoesNotAdvanceOffset(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	sess := createSession(t, srv, []map[string]any{{"path": "x.flac", "size": 8}}, nil)
	sid, _ := sess["id"].(string)
	fid, _ := firstFile(t, sess)["id"].(string)

	wrong := sha256.Sum256([]byte("not what we sent"))
	code, _ := putChunk(t, srv.Handler(), sid, fid, 0, []byte("abcd"), wrong[:])
	if code != http.StatusBadRequest {
		t.Fatalf("digest mismatch = %d, want 400", code)
	}
	var st map[string]any
	doJSON(t, srv.Handler(), "GET", "/api/upload/sessions/"+sid, nil, &st)
	if off, _ := firstFile(t, st)["offset"].(float64); off != 0 {
		t.Fatalf("offset advanced to %v after a rejected chunk; the client cannot recover by re-sending", off)
	}
	right := sha256.Sum256([]byte("abcd"))
	if code, out := putChunk(t, srv.Handler(), sid, fid, 0, []byte("abcd"), right[:]); code != http.StatusOK {
		t.Fatalf("re-send after a rejected chunk = %d (%v)", code, out)
	}
}

func TestUploadDeclaredBytesOverSessionCapReturns413(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	var out map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"maxBytes": 1000,
		"files": []any{
			map[string]any{"path": "a.flac", "size": 600},
			map[string]any{"path": "b.flac", "size": 600},
		},
	}, &out)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-cap session = %d, want 413 (%v)", code, out)
	}
}

// TestUploadInsufficientSpaceReturns507WithReclaimable — the 507 carries what a
// purge could return, which is what lets the UI offer "empty trash and resume"
// instead of reporting a dead end.
func TestUploadInsufficientSpaceReturns507WithReclaimable(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	srv.deps.Upload = upload.NewManager(upload.Config{}, srv.deps.Scanner.Roots,
		upload.WithFreeBytes(func(string) (int64, error) { return 1 << 20, nil }),
		upload.WithReclaimable(func(string) int64 { return 7 << 20 }),
	)
	var out map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"files": []any{map[string]any{"path": "a.flac", "size": 1 << 20}},
	}, &out)
	if code != http.StatusInsufficientStorage {
		t.Fatalf("full disk = %d, want 507 (%v)", code, out)
	}
	if got, _ := out["reclaimableBytes"].(float64); int64(got) != 7<<20 {
		t.Errorf("reclaimableBytes = %v, want %d", out["reclaimableBytes"], 7<<20)
	}
}

// TestSessionCreateFlagsExistingBasenameSizeMatches is the pre-flight for the
// overlapping-upload case: an album folder uploaded earlier, then the artist
// folder containing it. The paths differ so nothing collides, both copies land,
// and the shallower one wins the duplicate election — so warning up front is
// the only place it can be prevented.
func TestSessionCreateFlagsExistingBasenameSizeMatches(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)

	body := []byte("existing audio")
	existing := "Dark Side/01 Speak to Me.flac"
	// The row's file is on disk, as an indexed library's is: a root holding no
	// content under rows the index holds reads as a volume not mounted, and no
	// upload is staged there (backlog B776).
	seedLibraryFile(t, cfg.LibraryRoots[0], existing, string(body))
	if err := srv.deps.Manifest.UpsertTrack(t.Context(), &manifest.Track{
		Path: existing, Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}

	sess := createSession(t, srv, []map[string]any{
		{"path": "Pink Floyd/Dark Side/01 Speak to Me.flac", "size": len(body)},
		{"path": "Pink Floyd/Dark Side/02 Breathe.flac", "size": 999},
	}, nil)
	files, _ := sess["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("want 2 files, got %d", len(files))
	}
	f0, _ := files[0].(map[string]any)
	if got, _ := f0["duplicateOf"].(string); got != existing {
		t.Errorf("duplicateOf = %q, want %q — the operator gets no warning about the overlap", got, existing)
	}
	f1, _ := files[1].(map[string]any)
	if got, _ := f1["duplicateOf"].(string); got != "" {
		t.Errorf("an unrelated file was flagged as a duplicate: %q", got)
	}
}

// TestPreflightHintDoesNotBlockTheUpload — the pre-flight WARNS, it does not
// decide. A track legitimately on both an album and a compilation is a real
// library, and that case belongs to serve-time duplicate suppression.
func TestPreflightHintDoesNotBlockTheUpload(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)
	body := []byte("dupe")
	// On disk as its row says, for TestSessionCreateFlagsExistingBasenameSizeMatches'
	// reason.
	seedLibraryFile(t, cfg.LibraryRoots[0], "Other/x.flac", string(body))
	if err := srv.deps.Manifest.UpsertTrack(t.Context(), &manifest.Track{
		Path: "Other/x.flac", Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	sess := createSession(t, srv, []map[string]any{{"path": "New/x.flac", "size": len(body)}}, nil)
	sid, _ := sess["id"].(string)
	f := firstFile(t, sess)
	if got, _ := f["duplicateOf"].(string); got == "" {
		t.Fatal("fixture wrong: the file was not flagged, so this test proves nothing")
	}
	fid, _ := f["id"].(string)
	if code, out := putChunk(t, srv.Handler(), sid, fid, 0, body, nil); code != http.StatusOK {
		t.Fatalf("a flagged file could not be uploaded: %d (%v)", code, out)
	}
	var commit map[string]any
	doJSON(t, srv.Handler(), "POST", "/api/upload/sessions/"+sid+"/commit", nil, &commit)
	if n, _ := commit["committed"].(float64); int(n) != 1 {
		t.Fatalf("a flagged file was not committed: %v", commit)
	}
	if _, err := os.Stat(filepath.Join(cfg.LibraryRoots[0], "New", "x.flac")); err != nil {
		t.Errorf("flagged file did not land: %v", err)
	}
}

// TestUploadRoutesAreNotInAuthBypassList — public installs gate every /api/*
// route behind an admin session. An upload route slipping into the bypass list
// would be an unauthenticated write endpoint on a public bridge.
func TestUploadRoutesAreNotInAuthBypassList(t *testing.T) {
	for _, p := range []string{
		"/api/upload/sessions",
		"/api/upload/sessions/abc",
		"/api/upload/sessions/abc/files/def",
		"/api/upload/sessions/abc/commit",
	} {
		if isAuthBypassPath(p) {
			t.Errorf("%s bypasses the admin session gate", p)
		}
	}
}

func TestParseContentDigestSHA256(t *testing.T) {
	sum := sha256.Sum256([]byte("hello"))
	b64 := base64.StdEncoding.EncodeToString(sum[:])

	got, err := uploadhttp.ParseContentDigest("sha-256=:" + b64 + ":")
	if err != nil || !bytes.Equal(got, sum[:]) {
		t.Errorf("well-formed digest: got %x err %v", got, err)
	}
	// Parameters on the member are ignored, per RFC 8941 §3.1.2.
	got, err = uploadhttp.ParseContentDigest("sha-256=:" + b64 + ":;q=1")
	if err != nil || !bytes.Equal(got, sum[:]) {
		t.Errorf("digest with a parameter: got %x err %v", got, err)
	}
	// Other algorithms are ignored rather than refused, per RFC 9530.
	got, err = uploadhttp.ParseContentDigest("sha-512=:" + b64 + ":")
	if err != nil || got != nil {
		t.Errorf("unknown algorithm should be ignored: got %x err %v", got, err)
	}
	if got, err := uploadhttp.ParseContentDigest(""); err != nil || got != nil {
		t.Errorf("absent header: got %x err %v", got, err)
	}
	for _, bad := range []string{
		"sha-256=" + b64,          // not a byte sequence
		"sha-256=:not-base64!!!:", // undecodable
		"sha-256=:" + base64.StdEncoding.EncodeToString([]byte("short")) + ":",
	} {
		if _, err := uploadhttp.ParseContentDigest(bad); err == nil {
			t.Errorf("malformed digest %q was accepted", bad)
		}
	}
}

// TestReadOnlyLibraryReturns503NotA500 — a deployment that cannot accept
// uploads as configured is not a server fault, and the operator needs the
// cause in the response rather than in a log they have no reason to open.
func TestReadOnlyLibraryReturns503NotA500(t *testing.T) {
	if runtime.GOOS == "windows" {
		// os.Chmod on Windows sets only the read-only ATTRIBUTE, and that does
		// not stop files being created inside a directory — so a 0o500 fixture
		// is simply writable there and MkdirAll succeeds. Reproducing this
		// would need an ACL edit via icacls, which this repo deliberately
		// avoids shelling out to. The CLASSIFICATION itself is covered on every
		// platform by TestClassifyStagingError*.
		t.Skip("Chmod cannot make a directory unwritable on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode bits this fixture relies on")
	}
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)
	root := cfg.LibraryRoots[0]
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

	var out map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"files": []any{map[string]any{"path": "A/x.flac", "size": 1}},
	}, &out)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (%v)", code, out)
	}
	if got, _ := out["error"].(string); got != "library_read_only" {
		t.Errorf("error code = %q, want library_read_only", got)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "read-write") && !strings.Contains(msg, "cannot write") {
		t.Errorf("the message does not say what to do: %q", msg)
	}
}

// TestInsufficientSpaceReportsWhatTheTrashHolds — `reclaimableBytes` exists so
// the UI can turn a dead end into "empty the trash and resume", and every real
// 507 answered 0.
//
// `upload.WithReclaimable` had NO production caller: cmd/bridge built the
// upload manager twenty lines before the trash manager existed, so the option
// could not be passed, and the package's field comment still read "Nil until
// PR 5 wires it". Both existing tests pass the option explicitly, which is
// exactly why they were green while the operator was told there was nothing to
// reclaim at the moment there was.
//
// Driven through the real handler: a test that constructs the manager with the
// option is the shape that hid this.
func TestInsufficientSpaceReportsWhatTheTrashHolds(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)
	root := cfg.LibraryRoots[0]

	// A full volume, and 40 GB sitting in the trash.
	const inTrash = int64(40 << 30)
	srv.deps.Upload = upload.NewManager(
		upload.Config{MinFreeBytes: 1 << 30},
		func() []string { return []string{root} },
		upload.WithFreeBytes(func(string) (int64, error) { return 0, nil }),
		upload.WithReclaimable(func(string) int64 { return inTrash }),
	)

	var res map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"root":  filepath.Base(root),
		"files": []map[string]any{{"path": "A/B/x.flac", "size": 1 << 20}},
	}, &res)
	if code != http.StatusInsufficientStorage {
		t.Fatalf("status = %d, want 507 (%v)", code, res)
	}
	got, _ := res["reclaimableBytes"].(float64)
	if int64(got) != inTrash {
		t.Errorf("reclaimableBytes = %v, want %d — the operator is told there is nothing "+
			"to reclaim at the moment there is", res["reclaimableBytes"], inTrash)
	}
}

func TestASplicedUploadWithADeclaredDigestIsNotCommitted(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	enableUploads(t, srv)
	h := srv.Handler()
	whole := bytes.Repeat([]byte("B"), 64)
	sum := sha256.Sum256(whole)
	sess := createSession(t, srv, []map[string]any{{
		"path":   "Album/01.flac",
		"size":   64,
		"digest": hex.EncodeToString(sum[:]),
	}}, nil)
	f := firstFile(t, sess)
	sid, _ := sess["id"].(string)
	fid, _ := f["id"].(string)
	first := bytes.Repeat([]byte("A"), 32)
	second := bytes.Repeat([]byte("B"), 32)
	d1 := sha256.Sum256(first)
	d2 := sha256.Sum256(second)
	code, _ := putChunk(t, h, sid, fid, 0, first, d1[:])
	if code != http.StatusOK {
		t.Fatalf("first chunk = %d", code)
	}
	code, body := putChunk(t, h, sid, fid, 32, second, d2[:])
	if code != http.StatusBadRequest || body["error"] != "digest_mismatch" {
		t.Fatalf("completing chunk = %d %v, want 400 digest_mismatch", code, body)
	}
	var commit map[string]any
	code = doJSON(t, h, "POST", "/api/upload/sessions/"+sid+"/commit", nil, &commit)
	if says := "1 file could not be added to the library: Album/01.flac (incomplete)."; code != http.StatusConflict ||
		commit["error"] != "upload_incomplete" || commit["message"] != says {
		t.Fatalf("commit = %d %v, want 409 upload_incomplete, %q", code, commit, says)
	}
	dest := filepath.Join(cfg.LibraryRoots[0], "Album", "01.flac")
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("spliced file landed in the library: %v", err)
	}
}

func TestUploadSessionListsTheResumeIdentity(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	h := srv.Handler()
	fp := strings.Repeat("ab", 64)
	digest := strings.Repeat("cd", 32)
	sess := createSession(t, srv, []map[string]any{{
		"path":        "Album/01.flac",
		"size":        64,
		"digest":      strings.ToUpper(digest),
		"modified":    int64(1_700_000_000_000),
		"fingerprint": strings.ToUpper(fp),
	}}, nil)
	f := firstFile(t, sess)
	if f["digest"] != digest || f["fingerprint"] != fp || f["modified"] != float64(1_700_000_000_000) {
		t.Fatalf("create file = %v", f)
	}
	var listed []map[string]any
	code := doJSON(t, h, "GET", "/api/upload/sessions", nil, &listed)
	if code != http.StatusOK || len(listed) != 1 {
		t.Fatalf("list = %d %v", code, listed)
	}
	files, _ := listed[0]["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("listed files = %v", listed[0]["files"])
	}
	got, _ := files[0].(map[string]any)
	if got["digest"] != digest || got["fingerprint"] != fp || got["modified"] != float64(1_700_000_000_000) {
		t.Fatalf("listed file = %v", got)
	}
}

func TestUploadCreateRejectsAMalformedFingerprint(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	var body map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"files": []map[string]any{{
			"path": "Album/01.flac", "size": 64, "fingerprint": "zz",
		}},
	}, &body)
	if code != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("create = %d %v", code, body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "malformed fingerprint") {
		t.Fatalf("message = %q", msg)
	}
}

func TestUploadCreateRejectsANegativeModified(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	var body map[string]any
	code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions", map[string]any{
		"files": []map[string]any{{
			"path": "Album/01.flac", "size": 64, "modified": -1,
		}},
	}, &body)
	if code != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("create = %d %v", code, body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "negative modified") {
		t.Fatalf("message = %q", msg)
	}
}

// TestUploadSessionCarriesItsPick: a session's pick, the console's mark of the
// whole choice it was made from, is in the create's answer, in the list and in
// the session's own read, as it was sent. Where none was sent the key is in
// none of the three.
func TestUploadSessionCarriesItsPick(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	h := srv.Handler()
	mark := strings.Repeat("0a", 32)
	marked := createSession(t, srv, []map[string]any{{"path": "Album/01.flac", "size": 64}}, map[string]any{"pick": mark})
	plain := createSession(t, srv, []map[string]any{{"path": "Album/02.flac", "size": 64}}, nil)

	check := func(from string, sess map[string]any) {
		t.Helper()
		pick, has := sess["pick"]
		switch sess["id"] {
		case marked["id"]:
			if pick != mark {
				t.Errorf("%s: the pick is %v, want %q as it was sent", from, pick, mark)
			}
		case plain["id"]:
			if has {
				t.Errorf("%s: a session made with no pick has the key: %v", from, pick)
			}
		default:
			t.Errorf("%s: a session nobody made: %v", from, sess)
		}
	}
	check("the create", marked)
	check("the create", plain)
	var listed []map[string]any
	if code := doJSON(t, h, "GET", "/api/upload/sessions", nil, &listed); code != http.StatusOK || len(listed) != 2 {
		t.Fatalf("list = %d %v, want both sessions", code, listed)
	}
	for _, sess := range listed {
		check("the list", sess)
	}
	for _, id := range []any{marked["id"], plain["id"]} {
		var sess map[string]any
		if code := doJSON(t, h, "GET", "/api/upload/sessions/"+id.(string), nil, &sess); code != http.StatusOK {
			t.Fatalf("read = %d %v", code, sess)
		}
		check("the read", sess)
	}
}

// TestUploadCreateRefusesAMalformedPick: a pick that is not 64 lowercase hex
// characters refuses the whole request, whose file is good, with 400, and no
// session is made.
func TestUploadCreateRefusesAMalformedPick(t *testing.T) {
	srv, _, _ := newTestServer(t)
	enableUploads(t, srv)
	h := srv.Handler()
	good := strings.Repeat("0a", 32)
	for name, pick := range map[string]string{
		"empty": "", "short": good[1:], "long": good + "0", "uppercase": strings.ToUpper(good), "not hex": good[1:] + "g",
	} {
		var body map[string]any
		code := doJSON(t, h, "POST", "/api/upload/sessions", map[string]any{
			"files": []map[string]any{{"path": "Album/01.flac", "size": 64}}, "pick": pick,
		}, &body)
		msg, _ := body["message"].(string)
		if code != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.Contains(msg, "pick") {
			t.Errorf("create with a pick that is %s = %d %v, want 400 invalid_request naming it", name, code, body)
		}
	}
	var listed []map[string]any
	if code := doJSON(t, h, "GET", "/api/upload/sessions", nil, &listed); code != http.StatusOK || len(listed) != 0 {
		t.Errorf("after the refusals the list = %d %v, want none", code, listed)
	}
}
