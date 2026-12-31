package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// receivingInstall is an install that another library may send music to: one
// paired device, that library's token, and a folder for the music.
type receivingInstall struct {
	uploadInstall
	lib    string
	sender string // the other library's raw token
}

func newReceivingInstall(t *testing.T) receivingInstall {
	t.Helper()
	persistentMedium(t)
	dir := t.TempDir()
	in := receivingInstall{lib: filepath.Join(dir, "Music"),
		uploadInstall: uploadInstallAt(t, filepath.Join(dir, "bridge.yaml"), filepath.Join(dir, "data"))}
	err := os.Mkdir(in.lib, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if in.sender, _, err = in.uploadStore().Make("library-a", "Attic server"); err != nil {
		t.Fatal(err)
	}
	return in
}

// receivingServe is `bridge serve` over such an install.
type receivingServe struct {
	servedBridge
	base, console string // the API, over TLS, and the console
	do            func(*http.Request) (*http.Response, error)
	client        *http.Client
}

// serve starts the install's bridge with yamlTail at the end of its settings and
// returns once the scan at its start is over, so that nothing but a scan of what
// arrives finds it. Another serve can follow over the same folders.
func (in receivingInstall) serve(t *testing.T, yamlTail string) receivingServe {
	t.Helper()
	lan, admin := holdLoopbackTCPAndUDP(t), holdLoopback(t)
	settings := "libraryRoots:\n  - " + in.lib + "\ndataDir: " + in.data + "\nadminAddress: " + admin.addr + "\n" + yamlTail
	if err := os.WriteFile(in.cfg, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	var scanner *manifest.Scanner
	opts := serveOpts{configPath: in.cfg, addrOverride: lan.addr, lanListener: lan.ln, lanPacket: lan.udp,
		adminListener: admin.ln, scannerBoot: func(s *manifest.Scanner) { scanner = s }}
	s := receivingServe{console: "http://" + admin.addr, client: &http.Client{Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	s.do = s.client.Do
	s.servedBridge = launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	waitForAdminReady(t, admin.addr, s.done, s.stderr)
	s.base = "https://" + s.addr
	untilServed(t, func() bool { return !scanner.LastFullScan().IsZero() }, "the scan at the start")
	return s
}

// uploadAnswer is what the API and the console answer about uploads, with the
// members these tests read.
type uploadAnswer struct {
	ID, Error string
	Files     []uploadedFile
}

type uploadedFile struct {
	ID, Path, State, SHA256 string
	Size                    int64
}

// ask makes one request, with token as its bearer where there is one, reads the
// answer into out and returns its status.
func (s receivingServe) ask(t *testing.T, method, url, token, body string, out any) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	if method == http.MethodPut {
		sum := sha256.Sum256([]byte(body))
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	}
	resp, err := s.do(req)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", method, url, err, s.stderr.String())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		t.Fatalf("%s %s = %d %q: %v", method, url, resp.StatusCode, raw, err)
	}
	return resp.StatusCode
}

// TestServeTakesMusicOnlyWhereItsSwitchSaysSo: upload.receiver opens the routes
// for another bridge whatever upload.enabled says, which is the console's, and
// the other way round; the variable outranks the file, and a demo bridge takes
// nothing. A route that is shut says so only to a token it would take.
func TestServeTakesMusicOnlyWhereItsSwitchSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name, settings, variable string
		receives                 bool
		console                  int // what the console answers a new upload of its own
	}{
		{"the receiver alone", "upload:\n  receiver: true\n", "", true, http.StatusForbidden},
		{"the console's uploads alone", "upload:\n  enabled: true\n  minFreeBytes: 1\n", "", false, http.StatusCreated},
		{"the variable and no setting", "", "true", true, http.StatusForbidden},
		{"the variable against the setting", "upload:\n  receiver: true\n", "false", false, http.StatusForbidden},
		{"a demo bridge", "upload:\n  receiver: true\ndemo:\n  enabled: true\n", "", false, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.variable != "" {
				t.Setenv("BRIDGE_UPLOAD_RECEIVER", tc.variable)
			}
			in := newReceivingInstall(t)
			s := in.serve(t, tc.settings)

			var health api.HealthResponse
			s.ask(t, http.MethodGet, s.base+"/v1/health", in.phone, "", &health)
			if got := slices.Contains(health.Features, "cloudCopyReceiverV1"); got != tc.receives {
				t.Errorf("health names the feature: %v, want %v (%v)", got, tc.receives, health.Features)
			}
			sender, word := http.StatusNotFound, "not_found"
			if tc.receives {
				sender, word = http.StatusOK, ""
			}
			const capacity, library = "/v1/uploads/capacity", "/v1/manifest"
			for _, c := range []struct {
				who, path, token string
				status           int
				word             string
			}{
				{"nobody", capacity, "", http.StatusUnauthorized, "unauthorized"},
				{"a device", capacity, in.phone, http.StatusUnauthorized, "unauthorized"},
				{"the other library", capacity, in.sender, sender, word},
				{"a device", library, in.phone, http.StatusOK, ""},
				{"the other library", library, in.sender, http.StatusUnauthorized, "unauthorized"},
			} {
				var got uploadAnswer
				if status := s.ask(t, http.MethodGet, s.base+c.path, c.token, "", &got); status != c.status || got.Error != c.word {
					t.Errorf("GET %s as %s = %d %q, want %d %q", c.path, c.who, status, got.Error, c.status, c.word)
				}
			}
			var got uploadAnswer
			if status := s.ask(t, http.MethodPost, s.console+"/api/upload/sessions", "", `{"files":[{"path":"Album/01.flac","size":4}]}`, &got); status != tc.console {
				t.Errorf("the console answers an upload of its own %d %q, want %d", status, got.Error, tc.console)
			}
		})
	}
}

// TestServeTakesMusicFromAnotherBridge sends a song over TCP and its cover over
// HTTP/3. Both are stored, the song becomes a track with no scan but the one its
// commit asked for, and the bridge says the same of them after a restart that
// lost their receipts, as a power cut can: serve's pass at the start writes them
// again from the list that the ended session keeps.
func TestServeTakesMusicFromAnotherBridge(t *testing.T) {
	const on = "upload:\n  receiver: true\n  minFreeBytes: 1\n"
	music := []struct{ path, body string }{
		{"Band/Album/01 Song.flac", "not really a song"},
		{"Band/Album/cover.jpg", "not really a picture"},
	}
	var stored, checked []uploadedFile
	var declared []string
	for _, m := range music {
		sum := sha256.Sum256([]byte(m.body))
		f := uploadedFile{Path: m.path, State: "stored", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(m.body))}
		stored = append(stored, f)
		declared = append(declared, fmt.Sprintf(`{"path":%q,"size":%d}`, f.Path, f.Size))
		f.Size = 0 // the check answers with none
		checked = append(checked, f)
	}
	files := `{"files":[` + strings.Join(declared, ",") + `]}`

	in := newReceivingInstall(t)
	s := in.serve(t, on)
	check := func() []uploadedFile {
		var got uploadAnswer
		s.ask(t, http.MethodPost, s.base+"/v1/uploads/check", in.sender, files, &got)
		return got.Files
	}
	var session uploadAnswer
	if status := s.ask(t, http.MethodPost, s.base+"/v1/uploads/sessions", in.sender, files, &session); status != http.StatusCreated || len(session.Files) != 2 {
		t.Fatalf("the session = %d %+v, want 201 with both files", status, session)
	}
	at := "/v1/uploads/sessions/" + session.ID
	overHTTP3 := s
	overHTTP3.do = newLANHTTP3Client(t, in.data).tr.RoundTrip
	for i, by := range []receivingServe{s, overHTTP3} {
		var got uploadAnswer
		if status := by.ask(t, http.MethodPut, s.base+at+"/files/"+session.Files[i].ID+"?offset=0", in.sender, music[i].body, &got); status != http.StatusOK {
			t.Fatalf("the chunk of %s = %d %+v, want 200", music[i].path, status, got)
		}
	}
	commit := func() (int, []uploadedFile) {
		var got uploadAnswer
		return s.ask(t, http.MethodPost, s.base+at+"/commit", in.sender, "", &got), got.Files
	}
	if status, got := commit(); status != http.StatusOK || !slices.Equal(got, stored) {
		t.Fatalf("the commit = %d %+v, want %+v", status, got, stored)
	}
	for _, m := range music {
		if got, err := os.ReadFile(filepath.Join(in.lib, filepath.FromSlash(m.path))); string(got) != m.body {
			t.Errorf("%s holds %q (%v), want %q", m.path, got, err, m.body)
		}
	}
	waitForTracksIndexed(t, s.client, s.console, 1, s.stderr)
	if got := check(); !slices.Equal(got, checked) {
		t.Errorf("the check says %+v, want %+v", got, checked)
	}
	var sessions []uploadAnswer
	if status := s.ask(t, http.MethodGet, s.base+"/v1/uploads/sessions", in.sender, "", &sessions); status != http.StatusOK || len(sessions) != 0 {
		t.Errorf("the sessions = %d %+v, want none: this one has ended", status, sessions)
	}

	stopServed(t, s.servedBridge)
	if gone, err := openRawStore(t, in.data).Exec(`DELETE FROM upload_receipts`); err != nil {
		t.Fatal(err)
	} else if n, err := gone.RowsAffected(); n != 2 || err != nil {
		t.Fatalf("%d receipts were there to lose (%v), want 2", n, err)
	}
	s = in.serve(t, on)
	var last []uploadedFile
	giveUp := serveGiveUp(t)
	for last = check(); !slices.Equal(last, checked); last = check() {
		select {
		case <-giveUp:
			t.Fatalf("after the restart the check says %+v, want %+v", last, checked)
		case <-time.After(250 * time.Millisecond): // the route's rate
		}
	}
	if status, got := commit(); status != http.StatusOK || !slices.Equal(got, stored) {
		t.Errorf("the commit asked again = %d %+v, want %+v", status, got, stored)
	}
}

// TestTheConsoleAndAnotherBridgeSeeOnlyTheirOwnUploads: with both switches on one
// manager serves them, and neither lists or finds an upload of the other's.
func TestTheConsoleAndAnotherBridgeSeeOnlyTheirOwnUploads(t *testing.T) {
	in := newReceivingInstall(t)
	s := in.serve(t, "upload:\n  enabled: true\n  receiver: true\n  minFreeBytes: 1\n")
	sides := []struct{ who, sessions, token, id string }{
		{who: "the console", sessions: s.console + "/api/upload/sessions"},
		{who: "another bridge", sessions: s.base + "/v1/uploads/sessions", token: in.sender},
	}
	for i, side := range sides {
		var got uploadAnswer
		if status := s.ask(t, http.MethodPost, side.sessions, side.token, `{"files":[{"path":"Album/01.flac","size":4}]}`, &got); status != http.StatusCreated {
			t.Fatalf("%s: a new upload = %d %+v, want 201", side.who, status, got)
		}
		sides[i].id = got.ID
	}
	for i, side := range sides {
		var own []uploadAnswer
		if status := s.ask(t, http.MethodGet, side.sessions, side.token, "", &own); status != http.StatusOK || len(own) != 1 || own[0].ID != side.id {
			t.Errorf("%s lists %d %+v, want its own upload %s alone", side.who, status, own, side.id)
		}
		var got uploadAnswer
		if status := s.ask(t, http.MethodGet, side.sessions+"/"+sides[1-i].id, side.token, "", &got); status != http.StatusNotFound {
			t.Errorf("%s asks for the other's upload: %d %+v, want 404", side.who, status, got)
		}
	}
}

// heldReceipts is the receipts table with its next row held back.
type heldReceipts struct {
	*manifest.Store
	once        sync.Once
	came, letGo chan struct{}
}

func (h *heldReceipts) PutUploadReceipt(ctx context.Context, r manifest.UploadReceipt) error {
	h.once.Do(func() { close(h.came) })
	<-h.letGo
	return h.Store.PutUploadReceipt(ctx, r)
}

// TestAStopWaitsForACommitUnderWay: a commit goes on without its request, so no
// server's shutdown waits for it. What serve joins before it closes the library's
// index does: a commit is held as it writes its receipt, and the join is over
// only once it has ended.
func TestAStopWaitsForACommitUnderWay(t *testing.T) {
	in := newReceivingInstall(t)
	store, err := manifest.OpenStore(manifest.DefaultDBPath(in.data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	devices, err := auth.OpenStore(in.tokens)
	if err != nil {
		t.Fatal(err)
	}
	receipts := &heldReceipts{Store: store, came: make(chan struct{}), letGo: make(chan struct{})}
	mgr := upload.NewManager(upload.Config{MinFreeBytes: 1}, func() []string { return []string{in.lib} }, upload.WithReceipts(receipts))
	srv := api.New(&config.Config{ListenAddress: ":7788", LibraryName: "T", LibraryRoots: []string{in.lib}}, devices, nil, "fp").
		WithUploadTokens(in.uploadStore())

	ctx, stop := context.WithCancel(context.Background())
	var join sync.WaitGroup
	joined := make(chan struct{})
	startUploadReceiver(ctx, &join, srv, mgr, newScansSeen(t), func() {})
	go func() { defer close(joined); join.Wait() }()
	drainLoopOnCleanup(t, stop, joined, "what serve joins of the receiver")
	web := httptest.NewServer(srv.Handler())
	t.Cleanup(web.Close)
	var once sync.Once
	letGo := func() { once.Do(func() { close(receipts.letGo) }) }
	t.Cleanup(letGo)

	s := receivingServe{servedBridge: servedBridge{stderr: &safeBuffer{}}, do: web.Client().Do}
	var session uploadAnswer
	if status := s.ask(t, http.MethodPost, web.URL+"/v1/uploads/sessions", in.sender, `{"files":[{"path":"Album/01.flac","size":4}]}`, &session); status != http.StatusCreated || len(session.Files) != 1 {
		t.Fatalf("the session = %d %+v, want 201 with the file", status, session)
	}
	at := web.URL + "/v1/uploads/sessions/" + session.ID
	var chunk uploadAnswer
	if status := s.ask(t, http.MethodPut, at+"/files/"+session.Files[0].ID+"?offset=0", in.sender, "song", &chunk); status != http.StatusOK {
		t.Fatalf("the chunk = %d %+v, want 200", status, chunk)
	}
	leaving, leave := context.WithCancel(t.Context())
	commit, err := http.NewRequestWithContext(leaving, http.MethodPost, at+"/commit", nil)
	if err != nil {
		t.Fatal(err)
	}
	commit.Header.Set("Authorization", "Bearer "+in.sender)
	left := make(chan error, 1)
	go func() {
		resp, err := web.Client().Do(commit)
		if err == nil {
			_ = resp.Body.Close()
		}
		left <- err
	}()
	reached(t, receipts.came, "the commit's receipt")
	leave()
	if err := <-left; err == nil {
		t.Fatal("the sender has an answer while its commit is held")
	}

	stop()
	select {
	case <-joined:
		t.Error("what serve joins is over while a commit still writes to the index")
	case <-time.After(200 * time.Millisecond):
	}
	letGo()
	reached(t, joined, "the end of what serve joins")
	if got, err := os.ReadFile(filepath.Join(in.lib, "Album", "01.flac")); string(got) != "song" {
		t.Errorf("the file holds %q (%v), want what was sent", got, err)
	}
}

// scansSeen stands in for the library's scanner. It says which folder each scan
// is of as it begins, "all" for the whole library; a test can hold the scans and
// have one fail.
type scansSeen struct {
	dir   string // holds the libraries A and B
	began chan string
	hold  chan struct{} // where it is set, a scan goes on at a receive
	fails map[string]error
}

// newScansSeen makes the folders given, each as its library and its path there.
func newScansSeen(t *testing.T, folders ...string) *scansSeen {
	t.Helper()
	s := &scansSeen{dir: t.TempDir(), began: make(chan string, 64)}
	for _, f := range folders {
		if err := os.MkdirAll(filepath.Join(s.dir, filepath.FromSlash(f)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *scansSeen) Scan(ctx context.Context) (int, error) { return s.scan(ctx, "all") }

func (s *scansSeen) ScanSubtree(ctx context.Context, dir string) (int, error) {
	rel, err := filepath.Rel(s.dir, dir)
	if err != nil {
		return 0, err
	}
	return s.scan(ctx, filepath.ToSlash(rel))
}

func (s *scansSeen) scan(ctx context.Context, what string) (int, error) {
	s.began <- what
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return 0, s.fails[what]
}

// next fails the test unless the next scan is of want.
func (s *scansSeen) next(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-s.began:
		if got != want {
			t.Fatalf("the next scan is of %q, want %q", got, want)
		}
	case <-serveGiveUp(t):
		t.Fatalf("no scan came, want one of %q", want)
	}
}

// startScans runs the scans of received music over s until stop, or the test's
// end. told counts how often the player's catalogue was called stale.
func startScans(t *testing.T, s *scansSeen) (scans *receivedScans, told *atomic.Int64, stop context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	told = new(atomic.Int64)
	scans = &receivedScans{scanner: s, scanned: func() { told.Add(1) }, wake: make(chan struct{}, 1)}
	ended := make(chan struct{})
	go func() { defer close(ended); scans.run(ctx) }()
	drainLoopOnCleanup(t, stop, ended, "the scans of received music")
	return scans, told, stop, ended
}

// TestReceivedMusicIsScannedFolderByFolder: what is asked for while a scan runs
// holds nobody up and is not lost: the folders of both libraries are scanned after
// it, one at a time, and none but them.
func TestReceivedMusicIsScannedFolderByFolder(t *testing.T) {
	s := newScansSeen(t, "A/First", "A/Band/One/CD1", "A/Band/Two", "B/Solo")
	s.hold = make(chan struct{})
	a, b := filepath.Join(s.dir, "A"), filepath.Join(s.dir, "B")
	scans, told, _, _ := startScans(t, s)

	scans.ask(a, []string{"First"})
	s.next(t, "A/First")
	scans.ask(b, []string{"Solo"})
	scans.ask(a, []string{"Band/Two", "Band/One/CD1", "Band/One"})
	if got := told.Load(); got != 0 || len(s.began) != 0 {
		t.Errorf("beside the scan that is held, %d were over and %d had begun, want none", got, len(s.began))
	}
	close(s.hold)
	for _, want := range []string{"B/Solo", "A/Band/One", "A/Band/Two"} {
		s.next(t, want)
	}
	scans.ask(a, []string{"First"})
	s.next(t, "A/First") // and nothing came between
	untilServed(t, func() bool { return told.Load() == 5 }, "the player's catalogue to be called stale after each of the five")
}

// TestReceivedMusicThatCannotBeNarrowedDownIsOneFullScan: that scan takes every
// library in, so what was asked for before it began has no scan of its own.
func TestReceivedMusicThatCannotBeNarrowedDownIsOneFullScan(t *testing.T) {
	var wide []string
	for i := range upload.MaxSubtreeScans + 1 {
		wide = append(wide, fmt.Sprintf("Band %d", i))
	}
	for name, dirs := range map[string][]string{
		"more folders than are scanned one by one": wide,
		"a file beside the folders":                {"."},
		"a folder that is not there any more":      {"Gone"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScansSeen(t, "A/First", "B/Solo")
			s.hold = make(chan struct{})
			a, b := filepath.Join(s.dir, "A"), filepath.Join(s.dir, "B")
			scans, told, _, _ := startScans(t, s)
			scans.ask(a, []string{"First"})
			s.next(t, "A/First")
			scans.ask(a, dirs)
			scans.ask(b, []string{"Solo"})
			close(s.hold)
			s.next(t, "all")
			scans.ask(a, []string{"First"})
			s.next(t, "A/First")
			untilServed(t, func() bool { return told.Load() == 2 }, "the player's catalogue to be called stale after both folders")
		})
	}
}

// TestAStopEndsTheScansOfReceivedMusic: a stop ends the scan under way and those
// still to come, is no failure of theirs, and who asks for one afterwards is not
// held up.
func TestAStopEndsTheScansOfReceivedMusic(t *testing.T) {
	logs := loggingtest.Record(t)
	s := newScansSeen(t, "A/First", "A/Second", "B/Solo")
	s.hold = make(chan struct{})
	scans, _, stop, done := startScans(t, s)
	scans.ask(filepath.Join(s.dir, "B"), []string{"Solo"})
	s.next(t, "B/Solo")
	scans.ask(filepath.Join(s.dir, "A"), []string{"First", "Second"})
	stop()
	reached(t, done, "the end of the scans")
	scans.ask(filepath.Join(s.dir, "A"), []string{"First"})
	if len(s.began) != 0 {
		t.Errorf("after the stop a scan began of %q", <-s.began)
	}
	for _, r := range logs.Records() {
		if r.Level >= slog.LevelWarn {
			t.Errorf("the stop is logged as a failure: %q", loggingtest.Strings(r))
		}
	}
}

// TestAFailedScanOfReceivedMusicIsLoggedByItsFolder: with its folder's path in
// the library and nothing of where the library lies, and the next folder is
// scanned all the same. A scan that a change of the library's folders ended is
// not one that failed.
func TestAFailedScanOfReceivedMusicIsLoggedByItsFolder(t *testing.T) {
	logs := loggingtest.Record(t)
	s := newScansSeen(t, "A/Band/Broken", "A/Band/Ended", "A/Band/Moved", "A/Band/Whole")
	broken, moved := filepath.Join(s.dir, "A", "Band", "Broken"), filepath.Join(s.dir, "A", "Band", "Moved")
	s.fails = map[string]error{
		"A/Band/Broken": fmt.Errorf("walk: %w", &fs.PathError{Op: "open", Path: broken, Err: fs.ErrPermission}),
		"A/Band/Ended":  context.Canceled,
		"A/Band/Moved":  fmt.Errorf("dir %q is not under any configured library root", moved), // the scanner's own words
	}
	scans, told, _, _ := startScans(t, s)
	scans.ask(filepath.Join(s.dir, "A"), []string{"Band/Broken", "Band/Ended", "Band/Moved", "Band/Whole"})
	for _, want := range []string{"A/Band/Broken", "A/Band/Ended", "A/Band/Moved", "A/Band/Whole"} {
		s.next(t, want)
	}
	untilServed(t, func() bool { return told.Load() == 4 }, "the four scans to be over")
	var failed []string
	for _, r := range logs.Records() {
		if r.Level >= slog.LevelWarn {
			failed = append(failed, strings.Join(loggingtest.Strings(r), " "))
		}
	}
	for i, want := range [][]string{{"Band/Broken", fs.ErrPermission.Error()}, {"Band/Moved", "is not under any configured library root"}} {
		if len(failed) != 2 || !strings.Contains(failed[i], want[0]) || !strings.Contains(failed[i], want[1]) {
			t.Fatalf("the log says %q, want two lines, each with its folder and why; not line %d", failed, i+1)
		}
	}
	for _, where := range []string{s.dir, strings.Trim(strconv.Quote(s.dir), `"`)} {
		if strings.Contains(strings.Join(failed, " "), where) {
			t.Errorf("the log says where the library lies: %q", failed)
		}
	}
}
