//go:build linux

package directmedia

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A state directory the trust check takes, made by the test's own UID: the
// way's elements and the directory are mode 0555 and each file 0444, so the
// kernel refuses this process's writes to every one of them, and the trust
// check judges for a bridge UID that is not the test's (Trust.BridgeUID)
// from the fixture's top directory (Trust.Root), with the test's UID among
// the owners, standing for signerUID. A file is replaced as the control
// plane replaces one, by a rename over it.

type fixture struct {
	t      *testing.T
	base   string
	top    string
	dir    string
	uid    int
	bridge int
	owners []int
	root   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the trust check's fixtures need writes the kernel refuses to this UID, and root's are never refused")
	}
	base := t.TempDir()
	f := &fixture{t: t, base: base, top: filepath.Join(base, "top"), uid: os.Geteuid()}
	f.dir = filepath.Join(f.top, "a", "state")
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.bridge = f.uid + 1_000_000
	f.owners = []int{0, f.uid}
	f.root = f.top
	// Registered after TempDir's own, so it runs first and the removal can
	// enter every directory.
	t.Cleanup(func() {
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	f.seal()
	return f
}

// ways is every directory from the top to the state directory.
func (f *fixture) ways() []string {
	return []string{f.top, filepath.Join(f.top, "a"), f.dir}
}

func (f *fixture) unseal() {
	for _, d := range f.ways() {
		_ = os.Chmod(d, 0o755)
	}
}

func (f *fixture) seal() {
	for _, d := range f.ways() {
		if err := os.Chmod(d, 0o555); err != nil && !os.IsNotExist(err) {
			f.t.Fatal(err)
		}
	}
}

// put writes body as name in the state directory, mode 0444, renamed over
// whatever was there.
func (f *fixture) put(name string, body []byte) {
	f.t.Helper()
	f.unseal()
	defer f.seal()
	tmp := filepath.Join(f.dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, body, 0o444); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(f.dir, name)); err != nil {
		f.t.Fatal(err)
	}
}

// putJSON is put of v, compact.
func (f *fixture) putJSON(name string, v any) {
	f.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(name, raw)
}

// remove takes name out of the state directory.
func (f *fixture) remove(name string) {
	f.t.Helper()
	f.unseal()
	defer f.seal()
	if err := os.Remove(filepath.Join(f.dir, name)); err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
}

// chmod sets p's mode, the way unsealed around it.
func (f *fixture) chmod(p string, mode os.FileMode) {
	f.t.Helper()
	f.unseal()
	defer f.seal()
	if err := os.Chmod(p, mode); err != nil {
		f.t.Fatal(err)
	}
}

// link makes name in the state directory a link to a copy of what it held.
func (f *fixture) link(name string) {
	f.t.Helper()
	f.unseal()
	defer f.seal()
	p := filepath.Join(f.dir, name)
	target := filepath.Join(f.base, name+".target")
	raw, err := os.ReadFile(p)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(target, raw, 0o444); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		f.t.Fatal(err)
	}
}

// trust is the fixture's seam of the trust check.
func (f *fixture) trust() Trust {
	b := f.bridge
	return Trust{BridgeUID: &b, Root: f.root}
}

// reader is a Reader of the fixture's state directory on clock c.
func (f *fixture) reader(c *clock, directMedia bool) *Reader {
	return New(Config{StateDir: f.dir, DirectMedia: directMedia, Owners: f.owners, Now: c.Now, Trust: f.trust()})
}

// clock is a clock the test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// ts is t as the control plane writes a time.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// markerDoc is a marker of migration m.
func markerDoc(m Migration) map[string]any {
	return map[string]any{"schema": 1, "migration": string(m), "since": "2026-11-24T11:00:00Z"}
}

// policyDoc is a policy at version, issued at now for ten minutes.
func policyDoc(now time.Time, version int64, mode DeliveryMode) map[string]any {
	return map[string]any{
		"schema": 1, "version": version, "issuedAt": ts(now), "validUntil": ts(now.Add(10 * time.Minute)),
		"inventoryGeneration": 7, "deliveryMode": string(mode),
		"legacyCutoff":       map[string]any{"since": "2027-02-01T00:00:00Z", "minClientVersion": "2.4"},
		"publicationPending": []any{map[string]any{"path": "Artist/Album/01 New Track.flac", "variant": nil}},
	}
}

// holdDoc is a library hold at version, issued at now for ten minutes.
func holdDoc(now time.Time, version int64, state HoldState, reasons []string, epoch int64) map[string]any {
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{
		"schema": 1, "version": version, "issuedAt": ts(now), "validUntil": ts(now.Add(10 * time.Minute)),
		"libraryHold": map[string]any{
			"state": string(state), "reasons": reasons, "epoch": epoch, "since": "2026-11-24T10:00:00Z",
		},
	}
}
