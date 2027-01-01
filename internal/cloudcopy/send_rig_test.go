package cloudcopy_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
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
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// The library in these tests is a real one: a bridge's upload manager, its
// receipts' database and its routes, on TLS. Between it and the bridge that
// sends lies a line, which a test can break at every request.

const aChunk = 64 << 10 // the library's, and the least this bridge sends at a time

// versionHeader is on every answer of a bridge, whatever it says.
const versionHeader = "X-Bridge-Protocol"

// must ends the test over an error, which only the test's own goroutine can.
func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// should fails the test over an error, on whichever goroutine: a trick runs on
// one of the line's.
func should(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

// attic is the library that receives.
type attic struct {
	t      testing.TB
	root   string
	mgr    *upload.Manager
	tokens *auth.UploadStore
	owner  string // the token's id
	token  string
	srv    *httptest.Server
	log    *loggingtest.Recorder // of the whole process, both sides of the line

	free  atomic.Int64
	ahead atomic.Int64                               // how far its clock is ahead, in nanoseconds
	looks atomic.Pointer[func(paths []string) error] // asked each time it looks whether its folder is there
}

// emptyDatabase is a bridge's database with nothing in it. Making one takes
// longer than most tests here, so it is made once and every attic has a copy.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "cloudcopy")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	at := manifest.DefaultDBPath(dir)
	store, err := manifest.OpenStore(at)
	if err == nil {
		err = store.Close()
	}
	if err != nil {
		return nil, err
	}
	return os.ReadFile(at)
})

func newAttic(t testing.TB) *attic {
	t.Helper()
	dir := t.TempDir()
	empty, err := emptyDatabase()
	must(t, err)
	must(t, os.WriteFile(manifest.DefaultDBPath(dir), empty, 0o600))
	a := &attic{t: t, root: filepath.Join(dir, "Music"), tokens: auth.NewUploadStore(filepath.Join(dir, "upload-tokens.json"))}
	a.free.Store(1 << 40)
	must(t, os.Mkdir(a.root, 0o755))
	devices, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	must(t, err)
	token, made, err := a.tokens.Make("grant-1", "Home")
	must(t, err)
	a.token, a.owner, a.log = token, made.ID, loggingtest.Record(t)
	t.Cleanup(func() {
		if said := a.log.Carrying(token); len(said) > 0 {
			t.Errorf("the token is in the log: %q", said)
		}
	})
	store, err := manifest.OpenStore(manifest.DefaultDBPath(dir))
	must(t, err)
	t.Cleanup(func() { _ = store.Close() })
	a.mgr = upload.NewManager(upload.Config{ChunkBytes: aChunk}, func() []string { return []string{a.root} },
		upload.WithFreeBytes(func(string) (int64, error) { return a.free.Load(), nil }),
		upload.WithClock(func() time.Time { return time.Now().Add(time.Duration(a.ahead.Load())) }),
		upload.WithRootGuard(func(paths []string) error {
			if f := a.looks.Load(); f != nil {
				return (*f)(paths)
			}
			return nil
		}),
		upload.WithReceipts(store))
	stopping, stop := context.WithCancel(context.Background())
	often := 1 << 20
	cfg := &config.Config{LibraryRoots: []string{a.root}, ListenAddress: ":7788", LibraryName: "Attic"}
	cfg.Limits.Write = config.WriteLimitsConfig{RequestsPerMinute: &often, Burst: &often}
	routes := api.New(cfg, devices, manifest.NewProvider(store, nil), "fp").WithUploadTokens(a.tokens)
	routes.ReceiveUploads(api.UploadReceiving{Manager: a.mgr, Stopping: stopping, Scan: func(string, []string) {}})
	a.srv = httptest.NewUnstartedServer(routes.Handler())
	a.srv.EnableHTTP2 = true
	a.srv.StartTLS()
	t.Cleanup(func() {
		stop()
		a.srv.Close()
		routes.DrainUploads()
	})
	return a
}

// holds is what stands in the library under name, "" for nothing.
func (a *attic) holds(name string) string {
	data, _ := os.ReadFile(filepath.Join(a.root, filepath.FromSlash(name)))
	return string(data)
}

// put has another program lay a file into the library.
func (a *attic) put(name, body string) {
	a.t.Helper()
	at := filepath.Join(a.root, filepath.FromSlash(name))
	should(a.t, os.MkdirAll(filepath.Dir(at), 0o755))
	should(a.t, os.WriteFile(at, []byte(body), 0o644))
}

// loses has another program take a file out of the library.
func (a *attic) loses(name string) {
	a.t.Helper()
	should(a.t, os.Remove(filepath.Join(a.root, filepath.FromSlash(name))))
}

// sessions are those of the sender's token that have not ended.
func (a *attic) sessions() []*upload.Session {
	a.t.Helper()
	list, err := a.mgr.Receiver(a.owner).List()
	should(a.t, err)
	return list
}

// parts are the staged files, by the library file each is to become.
func (a *attic) parts() map[string]string {
	out := map[string]string{}
	for _, s := range a.sessions() {
		for _, f := range s.Files {
			_ = filepath.WalkDir(filepath.Join(a.root, upload.StagingDirName), func(p string, _ os.DirEntry, _ error) error {
				if strings.Contains(p, s.ID) && strings.HasSuffix(p, f.ID+upload.PartSuffix) {
					out[f.Path] = p
				}
				return nil
			})
		}
	}
	return out
}

// reply is an answer on its way.
type reply struct {
	status int
	header http.Header
	body   []byte
}

// heard is one request as the line saw it.
type heard struct {
	what   string // create, list, status, chunk, commit or delete
	file   string // a chunk's, by its id
	offset int64
	size   int64
	proto  int
}

// line lies between the two bridges and passes on what no test told it to
// break.
type line struct {
	t     testing.TB
	attic *attic
	srv   *httptest.Server

	mu     sync.Mutex
	plan   map[string][]trick // by request, in order, each for one of them
	asked  []heard
	names  map[string]string // a file's id and its path
	twins  bool              // a create went twice: the library has a session nobody heard of
	dialed int               // the connections the sender has made
	open   int               // and has now
	up     func()            // ends the time of the request under way
}

// leg is one request on that line, and a trick is what becomes of it.
type leg struct {
	*line
	what     string
	w        http.ResponseWriter
	r        *http.Request
	body     []byte
	nameless bool // its answer loses versionHeader
}

type trick func(*leg)

func newLine(t testing.TB, a *attic, http2 bool) *line {
	t.Helper()
	l := &line{t: t, attic: a, plan: map[string][]trick{}, names: map[string]string{}}
	l.srv = httptest.NewUnstartedServer(l)
	l.srv.EnableHTTP2 = http2
	l.srv.Config.ConnState = func(_ net.Conn, now http.ConnState) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch now {
		case http.StateNew:
			l.dialed, l.open = l.dialed+1, l.open+1
		case http.StateClosed:
			l.open--
		}
	}
	l.srv.StartTLS()
	t.Cleanup(l.srv.Close)
	return l
}

// on plans what becomes of the next requests of a kind, one after the other.
func (l *line) on(what string, tricks ...trick) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.plan[what] = append(l.plan[what], tricks...)
}

func (l *line) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	what := asking(r)
	h := heard{what: what, size: r.ContentLength, proto: r.ProtoMajor}
	if what == "" || what == "capacity" || what == "check" || r.Header.Get("Authorization") != "Bearer "+l.attic.token {
		l.t.Errorf("a request that is none of the session's, or without its token: %s %s", r.Method, r.URL.Path)
	}
	if strings.Contains(r.URL.String()+fmt.Sprint(r.Trailer), l.attic.token) {
		l.t.Error("the token is outside its header")
	}
	kind, digest := r.Header.Get("Content-Type"), r.Header.Get("Content-Digest")
	if want := map[string]string{"create": "application/json", "chunk": "application/octet-stream"}[what]; kind != want ||
		strings.HasPrefix(digest, "sha-256=:") != (what == "chunk") {
		l.t.Errorf("a %s calls its body %q and has the digest %q", what, kind, digest)
	}
	if what == "chunk" {
		h.file = path.Base(r.URL.Path)
		h.offset, _ = strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	}
	l.mu.Lock()
	l.asked = append(l.asked, h)
	do := trick(pass)
	if plan := l.plan[what]; len(plan) > 0 {
		do, l.plan[what] = plan[0], plan[1:]
	}
	l.mu.Unlock()
	do(&leg{line: l, what: what, w: w, r: r})
}

// whole reads the request's body, once.
func (l *leg) whole() []byte {
	if l.body == nil {
		l.body, _ = io.ReadAll(l.r.Body)
	}
	return l.body
}

// ask passes the request on to the library, which goes on with it whether or
// not the sender still waits.
func (l *leg) ask() reply {
	req, err := http.NewRequest(l.r.Method, l.attic.srv.URL+l.r.URL.RequestURI(), bytes.NewReader(l.whole()))
	if err != nil {
		l.t.Error(err)
		return reply{status: http.StatusBadGateway}
	}
	req.Header = l.r.Header.Clone()
	resp, err := l.attic.srv.Client().Do(req)
	if err != nil {
		l.t.Errorf("the library did not answer the line: %v", err)
		return reply{status: http.StatusBadGateway}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		l.t.Error(err)
	}
	got := reply{resp.StatusCode, resp.Header, body}
	l.learn(got)
	return got
}

// learn keeps which id stands for which file.
func (l *leg) learn(got reply) {
	var s struct {
		Files []struct{ ID, Path string }
	}
	if json.Unmarshal(got.body, &s) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, f := range s.Files {
		if f.ID != "" {
			l.names[f.ID] = f.Path
		}
	}
}

// give answers the sender with the first n bytes of r, all of them where n is
// negative; the length it says is always the whole one's.
func (l *leg) give(r reply, n int) {
	for _, k := range []string{"Content-Type", "Retry-After", "Location", versionHeader} {
		if v := r.header.Get(k); v != "" && !(l.nameless && k == versionHeader) {
			l.w.Header().Set(k, v)
		}
	}
	if len(r.body) > 0 {
		l.w.Header().Set("Content-Length", strconv.Itoa(len(r.body)))
	}
	l.w.WriteHeader(r.status)
	if n < 0 {
		n = len(r.body)
	}
	_, _ = l.w.Write(r.body[:n])
	if n < len(r.body) {
		_ = http.NewResponseController(l.w).Flush()
	}
}

// broken breaks the connection, or the one stream of it.
func broken() { panic(http.ErrAbortHandler) }

func pass(l *leg) { l.give(l.ask(), -1) }

// swallowed never reaches the library.
func swallowed(l *leg) { l.whole(); broken() }

// unanswered reaches it, and the answer never comes back.
func unanswered(l *leg) { l.ask(); broken() }

// halved reaches it, and half its answer comes back.
func halved(l *leg) {
	got := l.ask()
	l.give(got, len(got.body)/2)
	broken()
}

// tooLong has the time of the request run out, and waits until the sender has
// given it up.
func (l *leg) tooLong() {
	l.mu.Lock()
	up := l.up
	l.mu.Unlock()
	if up == nil {
		l.t.Error("the request has no time that could run out")
		broken()
	}
	up()
	<-l.r.Context().Done()
	broken()
}

// stalled lets one byte of the answer through, and then nothing until the
// request's time is up. In the moment before that the byte arrives; should it
// not, the request ends the same way.
func stalled(l *leg) {
	l.give(l.ask(), 1)
	time.Sleep(50 * time.Millisecond)
	l.tooLong()
}

// twice sends the request twice and passes on the second answer.
func twice(l *leg) {
	l.ask()
	l.mu.Lock()
	l.twins = l.twins || l.what == "create"
	l.mu.Unlock()
	pass(l)
}

// before has f done before the request reaches the library, meanwhile after
// that and before the answer comes back.
func before(f func()) trick { return func(l *leg) { f(); pass(l) } }

func meanwhile(f func()) trick {
	return func(l *leg) {
		got := l.ask()
		f()
		l.give(got, -1)
	}
}

// well is the status of each request that the library did as it was asked.
var well = map[string]int{"create": 201, "list": 200, "status": 200, "chunk": 200, "commit": 200, "delete": 204}

// said is an answer in the library's place, status 0 being the one of a request
// that went well. It has a bridge's header, whatever else is wrong with it.
func said(status int, body string, headers ...string) trick {
	return func(l *leg) {
		l.whole()
		status := cmp.Or(status, well[l.what])
		h := http.Header{"Content-Type": {"application/json"}, versionHeader: {"1"}}
		for i := 0; i+1 < len(headers); i += 2 {
			h.Set(headers[i], headers[i+1])
		}
		l.give(reply{status, h, []byte(body)}, -1)
	}
}

// code is a refusal in the library's form.
func code(status int, word string, headers ...string) trick {
	return said(status, `{"error":"`+word+`","message":"in words"}`, headers...)
}

// nameless is what do answers, without the header: somebody on the way wrote it,
// or passed it on with parts of it left out.
func nameless(do trick) trick { return func(l *leg) { l.nameless = true; do(l) } }

// altered passes the library's answer on as change has left it: an object, or
// the first one of a list.
func altered(change func(map[string]any)) trick {
	return func(l *leg) {
		got := l.ask()
		var whole any
		should(l.t, json.Unmarshal(got.body, &whole))
		one, _ := whole.(map[string]any)
		if list, _ := whole.([]any); len(list) > 0 {
			one, _ = list[0].(map[string]any)
		}
		if one == nil {
			l.t.Errorf("there is nothing to alter in the answer %d %s", got.status, got.body)
			broken()
		}
		change(one)
		got.body, _ = json.Marshal(whole)
		l.give(got, -1)
	}
}

// files are an answer's, for a change to reach into.
func files(in map[string]any) []map[string]any {
	var out []map[string]any
	list, _ := in["files"].([]any)
	for _, f := range list {
		out = append(out, f.(map[string]any))
	}
	return out
}

// endless is an answer that begins with start and then goes on with more for as
// long as somebody reads.
func endless(start, more string) trick {
	return func(l *leg) {
		l.whole()
		l.w.Header().Set("Content-Type", "application/json")
		l.w.Header().Set(versionHeader, "1")
		l.w.WriteHeader(well[l.what])
		_, err := io.WriteString(l.w, start)
		for part := strings.Repeat(more, 1+64<<10/len(more)); err == nil; {
			_, err = io.WriteString(l.w, part)
		}
		broken()
	}
}

// spoiled has one byte of the body arrive as another.
func spoiled(l *leg) { l.whole()[0] ^= 1; pass(l) }

// requests is every request so far by its kind; a chunk names its file's last
// letters and its offset in chunks.
func (l *line) requests() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, h := range l.asked {
		if h.what != "chunk" {
			out = append(out, h.what)
			continue
		}
		name := path.Base(l.names[h.file])
		out = append(out, fmt.Sprintf("%s@%d", strings.TrimSuffix(name, path.Ext(name)), h.offset/aChunk))
	}
	return strings.Join(out, " ")
}

// forget empties the list of requests.
func (l *line) forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = nil
}

// home is the bridge that sends: a folder of music, a sign-in, a disk that
// keeps the record, and a clock that never waits.
type home struct {
	t    testing.TB
	dir  string
	root *os.Root
	line *line

	mu      sync.Mutex
	library cloudcopy.Library
	signIn  string
	out     bool // signed out, whatever the other two still say

	open    int                      // the files that are open now
	record  *cloudcopy.SessionRecord // as the disk has it
	saves   []cloudcopy.SessionRecord
	refuses func(cloudcopy.SessionRecord) error // the disk, for a save that fails
	waits   []time.Duration
	whys    []string // of each wait, its kind and its cause
	moved   int      // how often the engine said that something has
	now     func() time.Time
	at      func(step string) // told each step of the engine, on its goroutine, before it is taken
	next    func() error      // what it is answered before it opens a file, where a test has something to say
	trust   *tls.Config
}

func newHome(t testing.TB, l *line) *home {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	must(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return &home{t: t, dir: dir, root: root, line: l, signIn: "sign-in 1", at: func(string) {}, now: time.Now,
		library: cloudcopy.Library{URL: cloudcopy.Named(l.srv.URL), Token: cloudcopy.NewSecret(l.attic.token)},
		trust:   l.srv.Client().Transport.(*http.Transport).TLSClientConfig}
}

// pair is a library and a home with a line between them, which speaks HTTP/2.
func pair(t testing.TB) (*attic, *line, *home) { t.Helper(); return pairOver(t, true) }

// pairOver is pair, over HTTP/1.1 where http2 is false.
func pairOver(t testing.TB, http2 bool) (*attic, *line, *home) {
	t.Helper()
	a := newAttic(t)
	l := newLine(t, a, http2)
	return a, l, newHome(t, l)
}

func (h *home) path(name string) string { return filepath.Join(h.dir, filepath.FromSlash(name)) }

// write lays a file into the home's folder.
func (h *home) write(name, body string) {
	h.t.Helper()
	should(h.t, os.MkdirAll(filepath.Dir(h.path(name)), 0o755))
	should(h.t, os.WriteFile(h.path(name), []byte(body), 0o644))
}

// music is a song of size bytes that is no other's.
func music(name string, size int) string {
	return strings.Repeat(name+"|", size/(len(name)+1)+1)[:size]
}

// opened is a file until it is closed.
type opened struct {
	cloudcopy.Handle
	by *home
}

func (o opened) Close() error { o.by.open--; return o.Handle.Close() }

// opens opens a file as the engine's caller has to.
func (h *home) opens(name string) (cloudcopy.Handle, error) {
	f, _, err := fsutil.OpenAsFileIn(h.root, name)
	if err != nil {
		return nil, err
	}
	h.open++
	return opened{f, h}, nil
}

// file is the file under name as the caller sees it now.
func (h *home) file(name string) cloudcopy.BatchFile {
	out := cloudcopy.BatchFile{Name: name, Open: func() (cloudcopy.Handle, error) { return h.opens(name) }}
	if f, err := h.opens(name); err == nil {
		out.Seen, _ = f.Stat()
		_ = f.Close()
	}
	return out
}

func (h *home) batch(names ...string) []cloudcopy.BatchFile {
	out := make([]cloudcopy.BatchFile, len(names))
	for i, name := range names {
		out[i] = h.file(name)
	}
	return out
}

// within gives a request its time, which is up when a trick says so
// (leg.tooLong) and never before, however slow the host is. The real limits are
// TestEveryRequestHasItsLimit's.
func (h *home) within(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	ctx, up := context.WithCancel(ctx)
	h.line.mu.Lock()
	defer h.line.mu.Unlock()
	h.line.up = up
	return ctx, up
}

// died is what a step throws to end the bridge where it stands.
type died struct{}

// send runs the engine over a batch, from the record the disk has, and holds
// every run to what is true of all of them.
func (h *home) send(ctx context.Context, batch []cloudcopy.BatchFile) (results []cloudcopy.Result, err error) {
	h.t.Helper()
	given, saved := h.record, len(h.saves)
	was, _ := json.Marshal(given)
	defer func() {
		switch p := recover(); p {
		case nil:
			h.holds(batch, results, err, h.saves[saved:])
		case died{}:
			err = errDied
		default:
			panic(p)
		}
		if h.open != 0 {
			h.t.Errorf("%d files are still open", h.open)
			h.open = 0
		}
		if now, _ := json.Marshal(given); !bytes.Equal(now, was) {
			h.t.Errorf("the run changed the record it was given from %s to %s", was, now)
		}
	}()
	return cloudcopy.Send(ctx, cloudcopy.Batch{
		Files: batch,
		Library: func() (cloudcopy.Library, string, bool) {
			h.at("ask")
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.library, h.signIn, !h.out
		},
		Record: h.record,
		SaveRecord: func(rec cloudcopy.SessionRecord) error {
			h.at("save")
			if h.refuses != nil {
				if err := h.refuses(rec); err != nil {
					return err
				}
			}
			h.record, h.saves = &rec, append(h.saves, rec)
			h.at("saved")
			return nil
		},
		Next: func(context.Context) error {
			h.at("next")
			if h.next != nil {
				return h.next()
			}
			return nil
		},
		Pause: func(context.Context) { h.at("pause") },
		Sleep: func(_ context.Context, d time.Duration, why cloudcopy.SessionError) {
			if h.waits = append(h.waits, d); len(h.waits) > 1000 {
				h.t.Fatalf("the run waits for ever; it asked %.300s …", h.line.requests())
			}
			h.whys = append(h.whys, string(why.Kind)+" "+why.Cause)
			h.at("sleep")
		},
		Moved: func() { h.moved++ },
		Now:   func() time.Time { return h.now() },
	}.Tested(h.trust, h.within))
}

var errDied = errors.New("the bridge died")

// holds is what has to be true after every run, whatever was broken: a file
// called copied is in the library as it is at home now, a run that is done
// leaves no session of its own behind and has written down what it answers,
// and nobody was told the token.
func (h *home) holds(batch []cloudcopy.BatchFile, results []cloudcopy.Result, err error, saves []cloudcopy.SessionRecord) {
	h.t.Helper()
	if err == nil && len(saves) > 0 {
		for i, f := range saves[len(saves)-1].Files {
			if f.Outcome != results[i].Outcome || f.Reason != results[i].Reason || !f.At.Equal(results[i].At) {
				h.t.Errorf("the last save says %q (%s) of %s at %s, and the run %+v", f.Outcome, f.Reason, f.Name, f.At, results[i])
			}
		}
	}
	if len(results) != len(batch) {
		h.t.Fatalf("%d results for %d files", len(results), len(batch))
	}
	for i, r := range results {
		// A file without an outcome has no time either, which a run that is done
		// leaves none of.
		if r.At.IsZero() && (err == nil || r.Outcome != cloudcopy.OutcomeUnknown) || r.At.After(h.now()) {
			h.t.Errorf("%s is %s at %s", batch[i].Name, r.Outcome, r.At)
		}
		if r.Outcome != cloudcopy.OutcomeCopied {
			continue
		}
		// Never a plain read: what is called copied may be a named pipe by now.
		here, readErr := fsutil.ReadAsFile(h.path(batch[i].Name))
		if there := h.line.attic.holds(batch[i].Name); readErr != nil || there != string(here) {
			h.t.Errorf("%s is called copied: %d bytes in the library, %d at home (%v), and not the same", batch[i].Name, len(there), len(here), readErr)
		}
	}
	if err == nil && h.record != nil {
		h.line.mu.Lock()
		twins := h.line.twins
		h.line.mu.Unlock()
		for _, s := range h.line.attic.sessions() {
			// One that a create made which somebody on the way sent twice holds
			// nothing, and the library removes it after a day.
			empty := !slices.ContainsFunc(s.Files, func(f upload.FileStatus) bool { return f.Offset > 0 })
			if s.Files[0].Fingerprint == h.record.Mark && !(twins && empty) {
				h.t.Errorf("the run is done and its session is still there, with %+v", s.Files)
			}
		}
	}
	record, _ := json.Marshal(h.saves)
	if said := fmt.Sprintf("%v %+v %#v %s %q", err, results, results, record, h.whys); strings.Contains(said, h.line.attic.token) {
		h.t.Errorf("the token is in what the run leaves: %s", said)
	}
}

// outcomes are a run's, in order.
func outcomes(results []cloudcopy.Result) string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = string(r.Outcome)
	}
	return strings.Join(out, " ")
}

// becomes runs the engine over a batch to its end and requires the outcomes.
func (h *home) becomes(want string, batch []cloudcopy.BatchFile) []cloudcopy.Result {
	h.t.Helper()
	results, err := h.send(context.Background(), batch)
	if err != nil || outcomes(results) != want {
		h.t.Fatalf("the run ended with %v and %+v, want %s; it asked %s", err, results, want, h.line.requests())
	}
	return results
}

// stops runs the engine over a batch and requires that it ends early, for this
// kind of reason.
func (h *home) stops(want cloudcopy.Kind, batch []cloudcopy.BatchFile) (*cloudcopy.SessionError, []cloudcopy.Result) {
	h.t.Helper()
	results, err := h.send(context.Background(), batch)
	var why *cloudcopy.SessionError
	if !errors.As(err, &why) || why.Kind != want {
		h.t.Fatalf("the run ended with %v and %+v, want %s; it asked %s", err, results, want, h.line.requests())
	}
	return why, results
}

// asks requires exactly these requests since the last look.
func (l *line) asks(want string) {
	l.t.Helper()
	if got := l.requests(); got != want {
		l.t.Fatalf("the bridge asked\n  %s\nwant\n  %s", got, want)
	}
	l.forget()
}

// sent is every chunk so far, and how often it was sent.
func (l *line) sent() map[string]int {
	out := map[string]int{}
	for r := range strings.FieldsSeq(l.requests()) {
		if strings.Contains(r, "@") {
			out[r]++
		}
	}
	return out
}

func sorted(m map[string]int) []string { return slices.Sorted(maps.Keys(m)) }
