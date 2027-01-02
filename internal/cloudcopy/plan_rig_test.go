package cloudcopy

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// recordedHost is the host of RecordedURL, which no name server knows.
var recordedHost = strings.TrimPrefix(RecordedURL, "https://")

// ServeLibrary serves library over TLS as the host of RecordedURL, with a
// certificate for that name alone, and answers what has a transport find it
// there: the rule for a library's address has no exception for a test.
func ServeLibrary(t testing.TB, library http.Handler) (reach func(*http.Transport)) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	like := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{recordedHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, like, like, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(library)
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return func(by *http.Transport) {
		roots := x509.NewCertPool()
		if by.TLSClientConfig != nil && by.TLSClientConfig.RootCAs != nil {
			roots = by.TLSClientConfig.RootCAs.Clone()
		}
		roots.AddCert(cert)
		by.TLSClientConfig, by.Proxy = &tls.Config{RootCAs: roots}, nil
		by.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == recordedHost+":443" {
				addr = s.Listener.Addr().String()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
}

// emptyIndex is an index with nothing in it. It is made once and copied for each
// bridge of a test: making it is most of what such a bridge costs, and under the
// race detector more than a second.
var emptyIndex = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "index")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	at := manifest.DefaultDBPath(dir)
	store, err := manifest.OpenStore(at)
	if err != nil {
		return nil, err
	}
	if err := store.Close(); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(at + "-wal"); err == nil {
		return nil, errors.New("the closed index has a log still, which a copy would leave out")
	}
	return os.ReadFile(at)
})

// OpenIndex opens the index of the bridge whose data directory is dir, an empty
// one where there is none yet.
func OpenIndex(t testing.TB, dir string) *manifest.Store {
	t.Helper()
	empty, err := emptyIndex()
	if err != nil {
		t.Fatal(err)
	}
	at := manifest.DefaultDBPath(dir)
	if _, err := os.Lstat(at); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(at, empty, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := manifest.OpenStore(at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// PlanVersion is the version of the database that this release reads.
const PlanVersion = planVersion

// Setup is a Home before its sign-in.
type Setup struct {
	Token   string                // what lets it add music to its library
	Reach   func(*http.Transport) // finds the library (ServeLibrary)
	Folders []string              // the library folders, below Home.Music; one called Music where none is named
	DataDir string                // the bridge's data directory, below Home.Music too; one apart where none is
	Phone   string                // what the phone is called that signs in and is Rig.By; the console where none is
}

// Home is a bridge at home with music on its disks, an index, and a good
// sign-in to a library, before a clock the test holds.
type Home struct {
	*Rig
	Music    string   // the folder that the library folders are in
	Roots    []string // these, by their paths
	Store    *manifest.Store
	Scanner  *manifest.Scanner
	Resolver *bridgefs.Resolver
	Playing  atomic.Int64 // the streams under way

	// Over, where the test has a console, reads the answer of one of its GETs
	// for the plan or the copy into its second argument: the state and the pages
	// below are then what the console says, not what the job does.
	Over func(route string, into any)

	data  fsutil.DataDir
	seams []func(*seams)                              // what the planner has otherwise than production's
	steps atomic.Pointer[func(string)]                // On
	disks atomic.Pointer[func(string)]                // Touches
	opens atomic.Pointer[func(string, Handle) Handle] // Opens
	fails atomic.Pointer[func() error]                // Fails
	came  atomic.Pointer[string]                      // Came
}

// NewHome is a Home that has signed in, and has no music yet.
func NewHome(t testing.TB, s Setup) *Home {
	t.Helper()
	h := &Home{Rig: NewRig(t), Music: t.TempDir()}
	h.Reach, h.through = s.Reach, func(by http.RoundTripper) http.RoundTripper { return told{by, h} }
	h.seams = append(h.seams, h.copies)
	if s.DataDir != "" {
		h.Dir = filepath.Join(h.Music, filepath.FromSlash(s.DataDir))
	}
	if len(s.Folders) == 0 {
		s.Folders = []string{"Music"}
	}
	for _, name := range s.Folders {
		h.Roots = append(h.Roots, filepath.Join(h.Music, filepath.FromSlash(name)))
	}
	for _, dir := range append([]string{h.Dir}, h.Roots...) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.Open()
	h.Start()
	h.Rests()
	if s.Phone != "" {
		h.By, _ = h.Pair(s.Phone)
	}
	h.Enter(s.Token)
	return h
}

// Enter signs h in, from no sign-in at all, with token for its library, and under the
// permission called grant where it is not to be the recorded one.
func (h *Home) Enter(token string, grant ...string) {
	h.t.Helper()
	h.Script.Forget()
	h.Script.Answer("ack")
	h.Script.On(PathAsk, h.Script.Recorded("ask", RecordedGrant, cmp.Or(append(grant, RecordedGrant)...)))
	h.Script.On(PathRedeem, h.Script.Recorded("redeem, approved", RecordedToken, token))
	h.SignIn()
	h.Waits(5 * time.Second)
	h.Pass(5 * time.Second)
	h.Rests()
	h.Asks("upload-grants", "redeem", "ack")
	h.Is(StateSignedIn, "")
}

// Open opens the index and what reads it, as a bridge's start does.
func (h *Home) Open() {
	h.t.Helper()
	data, err := fsutil.IdentifyDataDir(h.Dir)
	if err != nil {
		h.t.Fatal(err)
	}
	h.data, h.Store = data, OpenIndex(h.t, h.Dir)
	h.Scanner = manifest.NewScanner(h.Roots, h.Store, "")
	h.Scanner.SetDataDir(data)
	h.Resolver = bridgefs.New(h.Roots).WithDataDir(data)
}

// Start is Rig.Start, and the new planner has what the test gave the last.
func (h *Home) Start() *Job {
	h.t.Helper()
	job := h.Rig.Start()
	job.mu.Lock()
	defer job.mu.Unlock()
	for _, change := range h.seams {
		change(&job.plans.seams)
	}
	return job
}

func (h *Home) seam(change func(*seams)) {
	h.seams = append(h.seams, change)
	h.Job.mu.Lock()
	defer h.Job.mu.Unlock()
	change(&h.Job.plans.seams)
}

// Walk has list list each folder from the next plan on; what production does it
// with is passed on to it.
func (h *Home) Walk(list func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error) {
	h.seam(func(s *seams) {
		s.walk = func(dir string, fn fs.WalkDirFunc) error { return list(fsutil.WalkConfigured, dir, fn) }
	})
}

// Hide has the listings leave out what is at names, from the next plan on and
// with no error, though it is there and can be opened.
func (h *Home) Hide(names ...string) {
	h.Walk(func(real func(string, fs.WalkDirFunc) error, dir string, fn fs.WalkDirFunc) error {
		return real(dir, func(at string, e fs.DirEntry, err error) error {
			switch {
			case !slices.ContainsFunc(names, func(name string) bool { return at == h.At(name) }):
				return fn(at, e, err)
			case e.IsDir():
				return fs.SkipDir
			}
			return nil
		})
	})
}

// Look has a disk waited for no longer than d, from the next plan on.
func (h *Home) Look(d time.Duration) { h.seam(func(s *seams) { s.look = d }) }

// Search has first come before each look for the songs that no listing held, on
// the goroutine that looks, from the next plan on.
func (h *Home) Search(first func()) { h.seam(func(s *seams) { s.search = first }) }

// At is the path on the disk of name, a path below the folder Music with
// slashes: the library folder first.
func (h *Home) At(name string) string { return filepath.Join(h.Music, filepath.FromSlash(name)) }

// Put writes a file at name (At).
func (h *Home) Put(name, body string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.At(name)), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.At(name), []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// Remove takes what is at name off the disk, a folder with all it holds.
func (h *Home) Remove(name string) {
	h.t.Helper()
	if err := os.RemoveAll(h.At(name)); err != nil {
		h.t.Fatal(err)
	}
}

// Move renames what is at from to name, as a disk that is mounted elsewhere is.
func (h *Home) Move(from, name string) {
	h.t.Helper()
	if err := os.Rename(h.At(from), h.At(name)); err != nil {
		h.t.Fatal(err)
	}
}

// Link makes a link at name to what is at target, where this host lets a test
// make one.
func (h *Home) Link(target, name string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.At(name)), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Symlink(h.At(target), h.At(name)); err != nil {
		h.t.Skipf("no links here: %v", err)
	}
}

// Library is the library path of what is at name: below its library folder,
// with that folder's name in front where the bridge has several.
func (h *Home) Library(name string) string {
	h.t.Helper()
	for _, root := range h.Roots {
		if rel, err := filepath.Rel(root, h.At(name)); err == nil && filepath.IsLocal(rel) {
			if len(h.Roots) > 1 {
				rel = filepath.Join(filepath.Base(root), rel)
			}
			return filepath.ToSlash(rel)
		}
	}
	h.t.Fatalf("%s lies in no library folder", name)
	return ""
}

// Index has the index know the songs at names, as a scan would leave them: what
// is on the disk there is read for its size alone.
func (h *Home) Index(names ...string) {
	h.t.Helper()
	var rows []*manifest.Track
	for _, name := range names {
		rows = append(rows, h.Row(name))
	}
	h.Add(rows...)
}

// Row is the index's row for the song at name, titled as the file is called.
func (h *Home) Row(name string) *manifest.Track {
	h.t.Helper()
	p, size := h.Library(name), int64(1)
	if info, err := os.Stat(h.At(name)); err == nil {
		size = info.Size()
	}
	folder, file := filepath.Split(filepath.FromSlash(name))
	return &manifest.Track{Path: p, Size: size, ModTime: time.Unix(1_700_000_000, 0), Codec: strings.ToUpper(strings.TrimPrefix(filepath.Ext(file), ".")),
		Title: strings.TrimSuffix(file, filepath.Ext(file)), Album: filepath.Base(folder), AlbumArtist: "The Band", Artist: "The Band"}
}

// Add puts rows into the index.
func (h *Home) Add(rows ...*manifest.Track) {
	h.t.Helper()
	if err := h.Store.UpsertTrackBatch(context.Background(), rows); err != nil {
		h.t.Fatal(err)
	}
}

// Songs puts a song at each of names, with a body of its own, and has the index
// know it.
func (h *Home) Songs(names ...string) {
	h.t.Helper()
	for _, name := range names {
		h.Put(name, "the song "+name)
	}
	h.Index(names...)
}

// Here is what the console gives a plan of this bridge.
func (h *Home) Here() Here {
	return Here{Store: h.Store, Scanner: h.Scanner, Resolver: h.Resolver, Playing: h.Playing.Load}
}

// Plan begins a plan of the library folders called names.
func (h *Home) Plan(names ...string) {
	h.t.Helper()
	h.Choose(Choice{Kind: ChoiceSources, IDs: names, Names: names})
}

// Choose begins a plan of c, whose library folders are those of now.
func (h *Home) Choose(c Choice) {
	h.t.Helper()
	c.From = h.Resolver.Snapshot()
	if err := h.As(h.By).Plan(h.Here(), c); err != nil {
		h.t.Fatalf("the plan is refused: %v", err)
	}
}

// Status is what the console says of the plan now, or would.
func (h *Home) Status() (st PlanStatus) {
	if h.Over != nil {
		h.Over("plan", &st)
		return st
	}
	return Heard(h.As(h.By).PlanStatus(context.Background(), h.Here()))
}

// Page is a part of a group of the plan called plan, as Status is the state.
func (h *Home) Page(plan, group, after string) (p PlanPage, err error) {
	if h.Over != nil {
		h.Over("plan/files?plan="+url.QueryEscape(plan)+"&group="+url.QueryEscape(group)+"&after="+url.QueryEscape(after), &p)
		return p, nil
	}
	return h.As(h.By).PlanFiles(context.Background(), h.Here(), plan, group, after)
}

// Ended waits until no plan is being made, and answers what became of the last.
func (h *Home) Ended() PlanStatus {
	h.t.Helper()
	for by := time.Now().Add(giveUp); ; time.Sleep(2 * time.Millisecond) {
		st := h.Status()
		if st.State != PlanMaking {
			return st
		}
		if time.Now().After(by) {
			h.t.Fatalf("the plan is still being made: %+v", st)
		}
	}
}

// Stopped requires that the plan stops for reason, about folder, in words that
// name no place on this bridge's disks.
func (h *Home) Stopped(reason, folder string) PlanStatus {
	h.t.Helper()
	st := h.Ended()
	if st.State != PlanStopped || st.Reason != reason || st.Folder != folder {
		h.t.Fatalf("the plan is %q for %q about %q, want stopped for %q about %q: %+v", st.State, st.Reason, st.Folder, reason, folder, st)
	}
	if st.Message == "" || st.Next == "" || strings.Contains(st.Message, "%s") || !strings.Contains(st.Message, folder) ||
		strings.Contains(st.Message+st.Next, h.Music) || st.Groups != nil || st.Complete != nil || st.Room != nil {
		h.t.Errorf("a plan that has stopped says %+v", st)
	}
	return st
}

// Files are the groups of a plan that hold something, each of their files by the
// name of its library folder and its path in it. A correction has its song
// behind it.
type Files = map[string][]string

// Ready requires that the plan becomes ready, and answers what each of its
// groups holds, read page by page as the console gives them out. It holds that
// to the status: every count and every sum, a stable order, and no file in two
// groups.
func (h *Home) Ready() (PlanStatus, Files) {
	h.t.Helper()
	st := h.Ended()
	if st.State != PlanReady {
		h.t.Fatalf("the plan is %q for %q about %q, want ready: %+v", st.State, st.Reason, st.Folder, st)
	}
	groups := st.Groups
	if len(groups) != len(planGroups) || st.ID == "" {
		h.t.Errorf("the status of the plan %q names %d groups, want all %d", st.ID, len(groups), len(planGroups))
	}
	if st.MayNotBothFit != nil {
		groups = append(slices.Clone(groups), *st.MayNotBothFit)
	}
	out, in := Files{}, map[string]string{}
	for _, g := range groups {
		var count, bytes int64
		for after, last := "", ""; ; {
			page, err := h.Page(st.ID, g.Group, after)
			if err != nil || page.Plan != st.ID || page.Group != g.Group || len(page.Files) > pageOf || page.Next != "" && len(page.Files) != pageOf {
				h.t.Fatalf("a page of %s: %v, %d files, next %q", g.Group, err, len(page.Files), page.Next)
			}
			for _, f := range page.Files {
				count, bytes = count+1, plus(bytes, f.Bytes)
				if f.Path < last {
					h.t.Errorf("%s: %q comes after %q", g.Group, f.Path, last)
				}
				last = f.Path
				name := f.Path
				if f.Source != "" {
					name = f.Source + "/" + f.Path
				}
				if g.Group == GroupMayNotFit && !slices.Contains(out[GroupToSend], name) {
					h.t.Errorf("%s may not fit beside another, and is not to be sent", name)
				} else if other, twice := in[name]; g.Group != GroupMayNotFit && twice && other != g.Group {
					h.t.Errorf("%s is in %s and in %s", name, other, g.Group)
				}
				if g.Group != GroupMayNotFit {
					in[name] = g.Group
				}
				if f.Song != "" {
					name += " of " + f.Song
				}
				out[g.Group] = append(out[g.Group], name)
			}
			if after = page.Next; after == "" {
				break
			}
		}
		if count != g.Count || bytes != g.Bytes || g.Message == "" {
			h.t.Errorf("%s holds %d files of %d bytes, and the status says %+v", g.Group, count, bytes, g)
		}
	}
	return st, out
}

// Holds requires that a plan becomes ready whose files are want, and answers its
// status.
func (h *Home) Holds(want Files) PlanStatus {
	h.t.Helper()
	st, got := h.Ready()
	if !reflect.DeepEqual(got, want) {
		h.t.Errorf("the plan holds\n%v\nwant\n%v", got, want)
	}
	return st
}

// Restored is what a restore in place leaves behind: the bridge was stopped for
// it, and its index is another one now, while the sign-in and the plan are where
// they were.
func (h *Home) Restored() {
	h.t.Helper()
	h.Stop()
	if err := h.Store.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := manifest.ResetBackupEpoch(manifest.DefaultDBPath(h.Dir)); err != nil {
		h.t.Fatal(err)
	}
	h.Open()
	h.Start()
	h.Rests()
}
