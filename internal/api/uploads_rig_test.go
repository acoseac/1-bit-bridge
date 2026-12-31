package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// The steps of the upload manager a test can hold, by what it is about to ask.
const (
	stepLook    = "whether the library is there"
	stepRoom    = "how much room there is"
	stepClock   = "what time it is" // of a chunk: its bytes are synced
	stepRead    = "for receipts"
	stepReceipt = "for a receipt to be kept" // of a commit: the file is placed
)

// receivingBridge is a bridge that takes music from other bridges: the API over
// a library folder, the console's upload manager beside it, a paired device's
// token and the sign-ins of two bridges that may send.
type receivingBridge struct {
	*Server
	t                        *testing.T
	dir                      string // holds all of it
	mgr                      *upload.Manager
	root                     string // the library's folder
	signIns                  *auth.UploadStore
	signInsFile              string
	device, sender, stranger string // tokens
	shelf                    *shelf
	stop                     context.CancelFunc // begins the bridge's stop

	step atomic.Pointer[func(step string)] // told each step
	away atomic.Pointer[error]             // what the look at the library answers
	room atomic.Pointer[error]             // what the look at the room answers
	free atomic.Int64

	scans scansAsked
	do    func(*http.Request) (*http.Response, error)
}

// newReceivingBridge has the options of a manager over its own, so that a test
// can give it other receipts, or another look at the library.
func newReceivingBridge(t *testing.T, opts ...upload.Option) *receivingBridge {
	t.Helper()
	// The durable writer refuses a tmpfs, which a temporary folder often is.
	t.Cleanup(atomicwrite.SetMediumForTest(func(string) error { return nil }))
	dir := t.TempDir()
	b := &receivingBridge{t: t, dir: dir, root: filepath.Join(dir, "Music"), signInsFile: filepath.Join(dir, "upload-tokens.json")}
	b.free.Store(1 << 40)
	b.shelf = &shelf{kept: map[string]manifest.UploadReceipt{}, before: b.met}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(b.root, 0o755))
	devices, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	must(err)
	b.device, _, err = devices.Mint("Kitchen iPhone")
	must(err)
	b.signIns = auth.NewUploadStore(b.signInsFile)
	b.sender, _, err = b.signIns.Make("library-a", "Attic server")
	must(err)
	b.stranger, _, err = b.signIns.Make("library-b", "Cellar server")
	must(err)

	b.mgr = upload.NewManager(upload.Config{}, func() []string { return []string{b.root} }, append([]upload.Option{
		upload.WithFreeBytes(func(string) (int64, error) { return b.free.Load(), b.answer(stepRoom, &b.room) }),
		upload.WithRootGuard(func([]string) error { return b.answer(stepLook, &b.away) }),
		upload.WithClock(func() time.Time { b.met(stepClock); return time.Now() }),
		upload.WithReceipts(b.shelf),
	}, opts...)...)
	stopping, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	b.stop = stop
	b.Server = New(&config.Config{LibraryRoots: []string{b.root}, ListenAddress: ":7788", LibraryName: "Test"},
		devices, &fakeManifestProvider{tracksIndexed: 1}, "fp").WithUploadTokens(b.signIns)
	b.ReceiveUploads(UploadReceiving{Manager: b.mgr, Stopping: stopping, Scan: b.scans.ask})
	b.do = b.overNothing(b.Handler())
	return b
}

func (b *receivingBridge) met(step string) {
	if f := b.step.Load(); f != nil {
		(*f)(step)
	}
}

func (b *receivingBridge) answer(step string, with *atomic.Pointer[error]) error {
	b.met(step)
	if err := with.Load(); err != nil {
		return *err
	}
	return nil
}

// hold has f run at each step of that name from now on.
func (b *receivingBridge) hold(step string, f func()) {
	told := func(at string) {
		if at == step {
			f()
		}
	}
	b.step.Store(&told)
}

// scansAsked is what the commits had looked at again.
type scansAsked struct {
	mu    sync.Mutex
	asked []string
}

func (s *scansAsked) ask(root string, dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, filepath.Base(root)+": "+strings.Join(dirs, ", "))
}

func (s *scansAsked) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// shelf keeps receipts in memory and answers as the store does, a context that
// has ended included.
type shelf struct {
	mu     sync.Mutex
	kept   map[string]manifest.UploadReceipt // by path, there being one root
	before func(step string)
	broken error // what every call is answered with, nil for none
}

func (s *shelf) open(ctx context.Context) error {
	return errors.Join(ctx.Err(), s.broken)
}

func (s *shelf) PutUploadReceipt(ctx context.Context, r manifest.UploadReceipt) error {
	s.before(stepReceipt)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(ctx); err != nil {
		return err
	}
	s.kept[r.Path] = r
	return nil
}

func (s *shelf) MarkUploadStored(ctx context.Context, r manifest.UploadReceipt, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(ctx); err != nil || r.StoredAt != 0 || s.kept[r.Path] != r {
		return false, err
	}
	r.StoredAt = at.UnixNano()
	s.kept[r.Path] = r
	return true, nil
}

func (s *shelf) UploadReceipts(ctx context.Context, _ string, paths []string) (map[string]manifest.UploadReceipt, error) {
	s.before(stepRead)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	out := maps.Clone(s.kept)
	maps.DeleteFunc(out, func(p string, _ manifest.UploadReceipt) bool { return !slices.Contains(paths, p) })
	return out, nil
}

func (s *shelf) UnstoredUploadReceipts(context.Context, string, string, int) ([]manifest.UploadReceipt, error) {
	return nil, errors.New("no request goes through the receipts that are not stored")
}

// overNothing asks h in this goroutine, with no server around it.
func (b *receivingBridge) overNothing(h http.Handler) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		r.RequestURI, r.RemoteAddr = r.URL.RequestURI(), "192.0.2.1:1234"
		if r.Body == nil {
			r.Body = http.NoBody
		}
		w := &deadlined{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(w, r)
		return w.Result(), nil
	}
}

// deadlined is a recorder that takes the deadlines a server's own writer does.
type deadlined struct{ *httptest.ResponseRecorder }

func (*deadlined) SetReadDeadline(time.Time) error  { return nil }
func (*deadlined) SetWriteDeadline(time.Time) error { return nil }

// reply is what the bridge answered, or that no answer came.
type reply struct {
	code   int
	header http.Header
	body   string
	err    error
}

func (r reply) String() string {
	if r.err != nil {
		return "no answer: " + r.err.Error()
	}
	return fmt.Sprintf("%d %s", r.code, r.body)
}

// ask sends one request with token, "" for none, and headers as pairs.
func (b *receivingBridge) ask(token, method, path string, body io.Reader, headers ...string) reply {
	return b.askUntil(context.Background(), token, method, path, body, headers...)
}

func (b *receivingBridge) askUntil(ctx context.Context, token, method, path string, body io.Reader, headers ...string) reply {
	r, err := http.NewRequestWithContext(ctx, method, "http://bridge"+path, body)
	if err != nil {
		return reply{err: err}
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	if slow, ok := body.(*slowBody); ok {
		r.ContentLength = slow.says
	}
	res, err := b.do(r)
	if err != nil {
		return reply{err: err}
	}
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	if strings.Contains(string(got), b.dir) {
		b.t.Errorf("the answer to %s %s names a path of this host: %s", method, path, got)
	}
	return reply{code: res.StatusCode, header: res.Header, body: string(got), err: err}
}

// answered is the body of an answer with that status, and ends the test at any
// other.
func answered[T any](t *testing.T, r reply, code int) T {
	t.Helper()
	var out T
	if r.err != nil || r.code != code {
		t.Fatalf("the bridge answered %v, want %d", r, code)
	}
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatalf("the bridge answered %v: %v", r, err)
	}
	return out
}

// refused says that r is not that status with that code.
func (r reply) refused(t *testing.T, status int, code string) {
	t.Helper()
	var out ErrorResponse
	_ = json.Unmarshal([]byte(r.body), &out)
	if r.err != nil || r.code != status || out.Error != code || out.Message == "" {
		t.Errorf("the bridge answered %v, want %d %s", r, status, code)
	}
}

// song is a file of the bridge that sends.
type song struct{ path, body string }

func (f song) sum() string {
	sum := sha256.Sum256([]byte(f.body))
	return hex.EncodeToString(sum[:])
}

// contentDigest is the header a chunk of these bytes comes with.
func contentDigest(chunk string) string {
	sum := sha256.Sum256([]byte(chunk))
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

// namedFiles is the body that names files, as a check does.
func namedFiles(files ...song) io.Reader {
	type asked struct {
		Path string `json:"path"`
		Size int    `json:"size"`
	}
	list := make([]asked, len(files))
	for i, f := range files {
		list[i] = asked{f.path, len(f.body)}
	}
	out, err := json.Marshal(map[string]any{"files": list})
	if err != nil {
		panic(err)
	}
	return strings.NewReader(string(out))
}

func (b *receivingBridge) check(token string, files ...song) reply {
	return b.ask(token, "POST", "/v1/uploads/check", namedFiles(files...))
}

func (b *receivingBridge) create(token string, files ...song) reply {
	return b.ask(token, "POST", "/v1/uploads/sessions", namedFiles(files...))
}

// noSession is an id as the bridge makes them, of no session. One of another shape
// is asked of no disk.
var noSession = strings.Repeat("0", 32)

func (b *receivingBridge) status(token, sid string) reply {
	return b.ask(token, "GET", "/v1/uploads/sessions/"+sid, nil)
}

func (b *receivingBridge) commit(token, sid string) reply {
	return b.ask(token, "POST", "/v1/uploads/sessions/"+sid+"/commit", nil)
}

// put sends a chunk whose digest is that of all, which is body to its end.
func (b *receivingBridge) put(token, sid, fid string, offset int, body io.Reader, all string) reply {
	return b.ask(token, "PUT", fmt.Sprintf("/v1/uploads/sessions/%s/files/%s?offset=%d", sid, fid, offset), body,
		"Content-Digest", contentDigest(all))
}

// sent is a session of the sender's that holds the whole of every file.
func (b *receivingBridge) sent(t *testing.T, files ...song) uploadSessionDTO {
	t.Helper()
	sess := answered[uploadSessionDTO](t, b.create(b.sender, files...), http.StatusCreated)
	for i, f := range files {
		got := answered[uploadChunkDTO](t, b.put(b.sender, sess.ID, sess.Files[i].ID, 0, strings.NewReader(f.body), f.body), http.StatusOK)
		if want := (uploadChunkDTO{Offset: int64(len(f.body)), Size: int64(len(f.body)), Complete: true, SHA256: f.sum()}); got != want {
			t.Fatalf("the chunk of %s is answered %+v, want %+v", f.path, got, want)
		}
	}
	return sess
}

// statesOf are the states a check or a commit answered with, in order.
func statesOf(r reply) string {
	var out uploadCommitDTO
	if r.err != nil || r.code != http.StatusOK || json.Unmarshal([]byte(r.body), &out) != nil {
		return r.String()
	}
	states := make([]string, len(out.Files))
	for i, f := range out.Files {
		states[i] = f.State
	}
	return strings.Join(states, " ")
}

// inLibrary is what stands in the library at path, "" for nothing.
func (b *receivingBridge) inLibrary(path string) string {
	got, _ := os.ReadFile(filepath.Join(b.root, filepath.FromSlash(path)))
	return string(got)
}
