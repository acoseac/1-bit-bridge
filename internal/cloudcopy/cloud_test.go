package cloudcopy_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// cloud is the owner's library in 1-bit Cloud: the real API with its receiver,
// upload manager and receipts, over TLS under the recorded library's name, and a
// wire before it that a test can hold, change or cut.
type cloud struct {
	t       *testing.T
	root    string // the library's folder
	token   string // of the home bridge's sign-in
	owner   string // the token's id
	signIns *auth.UploadStore
	manager *upload.Manager
	reach   func(*http.Transport)
	real    http.HandlerFunc // the library behind the wire
	http    *http.Client
	free    atomic.Int64                               // what its disk has free, past the reserve
	looks   atomic.Pointer[func(paths []string) error] // asked each time it looks whether its folder is there, nil for one that is

	mu    sync.Mutex
	wire  func(w http.ResponseWriter, r *http.Request, library http.Handler)
	asked []question
	names map[string]string // the name of each file of a session, by its id
}

// question is a request as the wire carried it, with the files of a check or a
// create, or a chunk's file and its bytes.
type question struct {
	what  string // asking
	files []asked
	file  string
	chunk string
}

// asking is what r asks a library for: capacity, check, and of a session create,
// list, status, chunk, commit and delete; "" for anything else.
func asking(r *http.Request) string {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/uploads/"), "/")
	return map[string]string{"GET capacity 1": "capacity", "POST check 1": "check", "POST sessions 1": "create", "GET sessions 1": "list",
		"GET sessions 2": "status", "PUT sessions 4": "chunk", "POST sessions 3": "commit", "DELETE sessions 2": "delete",
	}[fmt.Sprintf("%s %s %d", r.Method, parts[0], len(parts))]
}

type asked struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// answered is one file in a check's answer.
type answered struct {
	Path   string `json:"path"`
	State  string `json:"state"`
	SHA256 string `json:"sha256,omitempty"`
	Reason string `json:"reason,omitempty"`
}

const reserve = 1 << 20

// newCloud is a library with nothing in it and a terabyte free. Its own data
// directory lies inside it, as a folder called bridge-data.
func newCloud(t *testing.T) *cloud {
	t.Helper()
	c := &cloud{t: t, root: t.TempDir(), names: map[string]string{}}
	c.free.Store(1 << 40)
	dir := filepath.Join(c.root, "bridge-data")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(dir, 0o755))
	devices, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	must(err)
	c.signIns = auth.NewUploadStore(filepath.Join(dir, "upload-tokens.json"))
	c.renew("library-a")
	index := cloudcopy.OpenIndex(t, dir)
	own, err := fsutil.IdentifyDataDir(dir)
	must(err)
	c.manager = upload.NewManager(upload.Config{MaxFileBytes: 1 << 20, MinFreeBytes: reserve, ChunkBytes: aChunk}, func() []string { return []string{c.root} },
		upload.WithFreeBytes(func(string) (int64, error) {
			if free := c.free.Load(); free >= 0 {
				return free + reserve, nil
			}
			return 0, errors.New("this test's disk does not say")
		}),
		upload.WithRootGuard(func(paths []string) error {
			if looks := c.looks.Load(); looks != nil {
				return (*looks)(paths)
			}
			return nil
		}),
		upload.WithReceipts(index), upload.WithDataDir(own))
	stopping, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	unlimited := 0 // the limit counts by the wall clock, on which the waits of these tests take no time
	library := api.New(&config.Config{LibraryRoots: []string{c.root}, ListenAddress: ":7788", LibraryName: "Ada",
		Limits: config.LimitsConfig{Write: config.WriteLimitsConfig{RequestsPerMinute: &unlimited}}},
		devices, struct{ api.ManifestProvider }{}, "fp").WithUploadTokens(c.signIns)
	library.ReceiveUploads(api.UploadReceiving{Manager: c.manager, Stopping: stopping, Scan: func(string, []string) {}})
	t.Cleanup(library.DrainUploads)
	c.real = library.Handler().ServeHTTP
	c.reach = cloudcopy.ServeLibrary(t, c.wired(c.real))
	by := &http.Transport{DisableKeepAlives: true, ForceAttemptHTTP2: true}
	c.reach(by)
	c.http = &http.Client{Transport: by}
	return c
}

// renew gives the bridge at home a new token, of the permission called grant. From
// now on a request with the one before fails the test.
func (c *cloud) renew(grant string) {
	c.t.Helper()
	token, made, err := c.signIns.Make(grant, "Ada's Mac")
	if err != nil {
		c.t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token, c.owner = token, made.ID
}

func (c *cloud) wired(library http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		q := question{what: asking(r)}
		switch q.what {
		case "check", "create":
			var body struct{ Files []asked }
			if err := json.Unmarshal(data, &body); err != nil || r.Header.Get("Content-Type") != "application/json" {
				c.t.Errorf("a %s with no JSON object: %v", q.what, err)
			}
			q.files = body.Files
		case "chunk":
			q.file, q.chunk = path.Base(r.URL.Path), string(data)
		}
		c.mu.Lock()
		token, wire := c.token, c.wire
		c.asked = append(c.asked, q)
		c.mu.Unlock()
		if r.Host != "t2e351ff6a2.cloud.example" || r.Header.Get("Authorization") != "Bearer "+token {
			c.t.Errorf("%q is asked of %q with the token %q", q.what, r.Host, r.Header.Get("Authorization"))
		}
		if wire == nil {
			wire = func(w http.ResponseWriter, r *http.Request, library http.Handler) { library.ServeHTTP(w, r) }
		}
		if q.what != "create" && q.what != "list" {
			wire(w, r, library)
			return
		}
		seen := httptest.NewRecorder() // the files' names are known before their first chunk comes
		wire(seen, r, library)
		c.learn(seen.Body.Bytes())
		maps.Copy(w.Header(), seen.Header())
		w.WriteHeader(seen.Code)
		_, _ = w.Write(seen.Body.Bytes())
	}
}

// learn keeps the names of the files in a session, or in a list of them.
func (c *cloud) learn(answer []byte) {
	var one struct{ Files []struct{ ID, Path string } }
	all := []struct{ Files []struct{ ID, Path string } }{}
	if json.Unmarshal(answer, &all) != nil && json.Unmarshal(answer, &one) == nil {
		all = append(all, one)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range all {
		for _, f := range s.Files {
			c.names[f.ID] = f.Path
		}
	}
}

// chunks are those of each file that have come over the wire since the last look, in their
// order.
func (c *cloud) chunks() map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string][]string{}
	for _, q := range c.asked {
		if name := c.names[q.file]; q.what == "chunk" {
			out[name] = append(out[name], q.chunk)
		}
	}
	return out
}

// sent is how many bytes of each file have come over the wire since the last look.
func (c *cloud) sent() map[string]int64 {
	out := map[string]int64{}
	for name, chunks := range c.chunks() {
		out[name] = int64(len(strings.Join(chunks, "")))
	}
	return out
}

// creates are the files of every session that was asked for since the last look, in
// their order.
func (c *cloud) creates() (out [][]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range c.asked {
		if q.what == "create" {
			var names []string
			for _, f := range q.files {
				names = append(names, f.Path)
			}
			out = append(out, names)
		}
	}
	return out
}

// sessions are those of the bridge at home that have not ended, for any goroutine.
func (c *cloud) sessions() []*upload.Session {
	c.mu.Lock()
	owner := c.owner
	c.mu.Unlock()
	list, err := c.manager.Receiver(owner).List()
	if err != nil {
		c.t.Error(err)
	}
	return list
}

// files is what the library holds: every file by its name, but for its own.
func (c *cloud) files() map[string]string {
	c.t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(c.root, func(p string, e os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case e.IsDir() && (e.Name() == "bridge-data" || e.Name() == upload.StagingDirName):
			return filepath.SkipDir
		case e.IsDir():
			return nil
		}
		data, err := os.ReadFile(p)
		name, _ := filepath.Rel(c.root, p)
		out[filepath.ToSlash(name)] = string(data)
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// on has the wire carry every request from now on, nil for unchanged.
func (c *cloud) on(wire func(w http.ResponseWriter, r *http.Request, library http.Handler)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wire = wire
}

// answers has the wire answer what (asking) in the library's place, by each of do in
// turn, nil for the library itself; the last one stays.
func (c *cloud) answers(what string, do ...http.HandlerFunc) {
	var mu sync.Mutex
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) != what {
			library.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		now := do[0]
		if len(do) > 1 {
			do = do[1:]
		}
		mu.Unlock()
		if now == nil {
			library.ServeHTTP(w, r)
			return
		}
		now(w, r)
	})
}

// holds has the library's next answer to what (asking) wait until it is let go; the
// ones after it do not.
func (c *cloud) holds(what string) *cloudcopy.Held {
	held := cloudcopy.NewHeld(c.real)
	c.answers(what, held.ServeHTTP, nil)
	return held
}

// does has the library do what it is next asked for (asking), and its answer wait until
// it is let go.
func (c *cloud) does(what string) *cloudcopy.Held {
	seen := httptest.NewRecorder()
	held := cloudcopy.NewHeld(func(w http.ResponseWriter, _ *http.Request) {
		maps.Copy(w.Header(), seen.Header())
		w.WriteHeader(seen.Code)
		_, _ = w.Write(seen.Body.Bytes())
	})
	c.answers(what, func(w http.ResponseWriter, r *http.Request) {
		c.real(seen, r)
		held.ServeHTTP(w, r)
	}, nil)
	return held
}

// changes has the wire change what the library answers a check with.
func (c *cloud) changes(change func([]answered) []answered) {
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if asking(r) != "check" {
			library.ServeHTTP(w, r)
			return
		}
		seen := httptest.NewRecorder()
		library.ServeHTTP(seen, r)
		var body struct {
			Files []answered `json:"files"`
		}
		if err := json.Unmarshal(seen.Body.Bytes(), &body); err != nil || seen.Code != http.StatusOK {
			c.t.Errorf("the library answers %d %s", seen.Code, seen.Body)
		}
		body.Files = change(body.Files)
		maps.Copy(w.Header(), seen.Header())
		w.Header().Del("Content-Length")
		_ = json.NewEncoder(w).Encode(body)
	})
}

// says has the wire answer a check with state for each file.
func (c *cloud) says(state func(path string) string) {
	c.changes(func(files []answered) []answered {
		for i := range files {
			files[i] = answered{Path: files[i].Path, State: state(files[i].Path)}
		}
		return files
	})
}

// late has the library say received of a file that it has stored, for as long as yet is
// true of it.
func (c *cloud) late(yet func(name string) bool) {
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if what := asking(r); what != "check" && what != "commit" {
			library.ServeHTTP(w, r)
			return
		}
		seen := httptest.NewRecorder()
		library.ServeHTTP(seen, r)
		maps.Copy(w.Header(), seen.Header())
		if seen.Code != http.StatusOK {
			w.WriteHeader(seen.Code)
			_, _ = w.Write(seen.Body.Bytes())
			return
		}
		var body struct {
			Files []map[string]any `json:"files"`
		}
		if err := json.Unmarshal(seen.Body.Bytes(), &body); err != nil {
			c.t.Errorf("the library answers %s", seen.Body)
		}
		for _, f := range body.Files {
			if f["state"] == upload.StateStored && yet(f["path"].(string)) {
				f["state"] = upload.StateReceived
			}
		}
		w.Header().Del("Content-Length")
		_ = json.NewEncoder(w).Encode(body)
	})
}

// was is every question so far (asking), and forgets them.
func (c *cloud) was() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, q := range c.asked {
		out = append(out, q.what)
	}
	c.asked = nil
	return out
}

// count is how many questions these are, and last the last of them.
func (c *cloud) count() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.asked) }

func (c *cloud) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.asked) == 0 {
		return ""
	}
	return c.asked[len(c.asked)-1].what
}

// heard is whether what is among these questions.
func (c *cloud) heard(what string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.asked, func(q question) bool { return q.what == what })
}

// checks are the files of every check so far, in the order asked.
func (c *cloud) checks() [][]asked {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out [][]asked
	for _, q := range c.asked {
		if q.what == "check" {
			out = append(out, q.files)
		}
	}
	return out
}

// has puts a file into the library that no bridge has sent.
func (c *cloud) has(name, body string) {
	c.t.Helper()
	at := filepath.Join(c.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(body), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

// loses takes a file out of the library, whose receipt stays.
func (c *cloud) loses(name string) {
	c.t.Helper()
	if err := os.Remove(filepath.Join(c.root, filepath.FromSlash(name))); err != nil {
		c.t.Fatal(err)
	}
}

// got sends a file into the library as a bridge does, whose receipt it then has.
func (c *cloud) got(name, body string) {
	c.t.Helper()
	var session struct {
		ID    string
		Files []struct{ ID string }
	}
	c.sends(http.MethodPost, "sessions", map[string]any{"files": []asked{{name, int64(len(body))}}}, http.StatusCreated, &session)
	c.sends(http.MethodPut, "sessions/"+session.ID+"/files/"+session.Files[0].ID+"?offset=0", body, http.StatusOK, nil)
	var done struct{ Files []answered }
	c.sends(http.MethodPost, "sessions/"+session.ID+"/commit", nil, http.StatusOK, &done)
	if len(done.Files) != 1 || done.Files[0].State != upload.StateStored {
		c.t.Fatalf("%s is sent, and the library says %+v", name, done.Files)
	}
	c.was()
}

func (c *cloud) sends(method, route string, body any, status int, out any) {
	c.t.Helper()
	data, chunk := []byte(nil), false
	switch b := body.(type) {
	case nil:
	case string:
		data, chunk = []byte(b), true
	default:
		var err error
		if data, err = json.Marshal(body); err != nil {
			c.t.Fatal(err)
		}
	}
	r, err := http.NewRequest(method, cloudcopy.RecordedURL+"/v1/uploads/"+route, bytes.NewReader(data))
	if err != nil {
		c.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	if chunk {
		sum := sha256.Sum256(data)
		r.Header.Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	} else if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err = io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		c.t.Fatalf("%s %s: %d %s %v, want %d", method, route, res.StatusCode, data, err, status)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			c.t.Fatal(err)
		}
	}
}

// home is a bridge that is signed in to this library, with these library folders
// (Setup.Folders).
func (c *cloud) home(folders ...string) *cloudcopy.Home {
	c.t.Helper()
	return c.homeOf("", folders...)
}

// homeOf is home with a sign-in that a phone called phone made.
func (c *cloud) homeOf(phone string, folders ...string) *cloudcopy.Home {
	c.t.Helper()
	return cloudcopy.NewHome(c.t, cloudcopy.Setup{Token: c.token, Reach: c.reach, Folders: folders, Phone: phone})
}

// wrote is an answer with the header that a bridge's API gives each of its own,
// whatever is in it. One that a test writes without it (cloudcopy.Raw) is
// somebody else's.
func wrote(status int, body string, headers ...string) http.HandlerFunc {
	h := map[string]string{"Content-Type": "application/json", versionHeader: "1"}
	for i := 0; i+1 < len(headers); i += 2 {
		h[headers[i]] = headers[i+1]
	}
	return cloudcopy.Raw(status, h, body)
}

// refusal is an answer as the bridge's API writes one that is no 200.
func refusal(status int, code string, headers ...string) http.HandlerFunc {
	return wrote(status, fmt.Sprintf(`{"error":%q,"message":"words of the library's"}`, code), headers...)
}

// consoleOf is the console of h over HTTP, with h's settings on the disk, and what
// h says of its plan from now on is what that console answers. It scans nothing:
// the songs of these tests are no audio, and the index has them as h put them
// there.
func consoleOf(t *testing.T, h *cloudcopy.Home) *console {
	t.Helper()
	noScan, end := context.WithCancel(context.Background())
	end()
	c := newConsole(t, h.Job, func(cfg *config.Config, deps *admin.Deps) {
		cfg.LibraryRoots, cfg.DataDir = slices.Clone(h.Roots), h.Dir
		deps.Manifest, deps.Scanner, deps.Resolver, deps.InflightSessions = h.Store, h.Scanner, h.Resolver, h.Playing.Load
		deps.ScanCtx, deps.Auth = noScan, h.Phones
		lock, err := config.LockFile(deps.CfgPath)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Unlock()
		if err := cfg.Save(lock); err != nil {
			t.Fatal(err)
		}
	})
	h.Over = func(route string, into any) {
		t.Helper()
		status, header, body := c.send(http.MethodGet, "/api/cloud-copy/"+route, "", "")
		if err := json.Unmarshal([]byte(body), into); err != nil || status != http.StatusOK || header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s answers %d %v %s (%v)", route, status, header, body, err)
		}
	}
	return c
}

// under is every file below dir on the disk, by its path with slashes, with its
// size and time: what a plan must leave as it was.
// Each is asked itself, not the listing that names it: on Windows a listing can
// have an older time of a folder than the folder has.
func under(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s %v %d %v", strings.TrimPrefix(filepath.ToSlash(p), filepath.ToSlash(dir)), info.Mode(), info.Size(), info.ModTime()))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
