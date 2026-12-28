package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// What bridge restore's notice says is at a path the restored settings look
// for the certificate or its key at.
const (
	saidNone    = "none there"
	saidAnother = "another one there"
	saidSame    = "the same as this pair's"
	saidUnread  = "could not be read"
)

// What the notice says a start now does.
const (
	saidMakes  = "A start now makes a new certificate at the settings' paths, and phones paired with this pair refuse it."
	saidFails  = "A start now fails: only one of the settings' two files is there."
	saidUses   = "A start now uses the settings' two files, or fails if that key does not match that certificate."
	saidRefuse = " Phones paired with this pair refuse any other certificate."
)

// tlsPlace is a certificate's path and its key's as a bridge.yaml names them:
// $base stands for the fixture's folder and $data for its data directory, and
// a relative path starts from bridge.yaml's folder. The zero tlsPlace names
// neither, so the pair lies in the data directory.
type tlsPlace struct{ cert, key string }

// tlsOld is where the machine that is gone kept its pair, tlsHere where this
// one keeps its own, and tlsData the data directory's two paths written out.
var (
	tlsOld  = tlsPlace{"$base/old/bridge.crt", "$base/old/bridge.key"}
	tlsHere = tlsPlace{"$base/here/bridge.crt", "$base/here/bridge.key"}
	tlsData = tlsPlace{"$data/server.crt", "$data/server.key"}
)

// tlsRestore is a restore to come on ddNew's install: the snapshot's
// bridge.yaml names one place for the TLS pair, and the one here another. pair
// and fingerprint are the pair this install has once restored, and other is
// the fingerprint of another pair, whose files leave puts in a place.
type tlsRestore struct {
	*ddInstall
	pair        [2][]byte
	fingerprint string
	other       string
}

// newTLSRestore is ddNew's install, its bridge.yaml in a folder with a space
// in its name, as macOS's default has one: a snapshot taken while that file
// named captured, holding a pair made there where withPair, and then the file
// naming here.
func newTLSRestore(t *testing.T, captured, here tlsPlace, withPair bool) *tlsRestore {
	t.Helper()
	r := &tlsRestore{ddInstall: ddNew(t, "bridge settings/bridge.yaml")}
	if withPair {
		r.fingerprint, r.pair = r.mint(t, captured)
	}
	r.captured = []byte(r.settings(captured, "captured"))
	ddWrite(t, r.cfg, string(r.captured))
	cfg, err := config.Load(r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	src := buildBackupSources(cfg, r.cfg)
	src.DataDir = filepath.Join(r.base, "snaps")
	dir, err := backup.Snapshot(context.Background(), src)
	if err == nil {
		err = os.Rename(dir, r.snap)
	}
	if err != nil {
		t.Fatal(err)
	}
	ddWrite(t, r.cfg, r.settings(here, "live"))
	ddTargets(t, r.ddInstall)
	return r
}

// expand is p with the fixture's folders in it.
func (r *tlsRestore) expand(p string) string {
	return filepath.FromSlash(strings.NewReplacer("$base", r.base, "$data", r.d1).Replace(p))
}

// at is p's two paths in full.
func (r *tlsRestore) at(p tlsPlace) (cert, key string) {
	if p == (tlsPlace{}) {
		p = tlsData
	}
	full := func(p string) string {
		if p = r.expand(p); !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(r.cfg), p)
		}
		return p
	}
	return full(p.cert), full(p.key)
}

// settings is a bridge.yaml of r's library and data directory that names p.
func (r *tlsRestore) settings(p tlsPlace, note string) string {
	lines := ddDataDir(r.d1)
	if p != (tlsPlace{}) {
		lines += "tlsCertPath: " + strconv.Quote(r.expand(p.cert)) + "\ntlsKeyPath: " + strconv.Quote(r.expand(p.key)) + "\n"
	}
	return r.yaml(lines, note)
}

// mint makes a new pair at p, and answers its fingerprint and its two files.
func (r *tlsRestore) mint(t *testing.T, p tlsPlace) (fingerprint string, pair [2][]byte) {
	t.Helper()
	cert, key := r.at(p)
	if err := servertls.Generate(cert, key, "localhost"); err != nil {
		t.Fatal(err)
	}
	info, err := servertls.Inspect(cert)
	if err != nil {
		t.Fatal(err)
	}
	return info.Fingerprint, [2][]byte{readFileT(t, cert), readFileT(t, key)}
}

// leave makes what is at p's two paths what cert and key say of them: a file
// said to be none there is removed, and its folder with it once that is empty,
// as on a new machine; another one there is another pair's (one pair's where
// both are), and any other is left as it is.
func (r *tlsRestore) leave(t *testing.T, p tlsPlace, cert, key string) {
	t.Helper()
	other, files := r.mint(t, tlsPlace{"$base/other/bridge.crt", "$base/other/bridge.key"})
	r.other = other
	atCert, atKey := r.at(p)
	for n, f := range []struct{ path, says string }{{atCert, cert}, {atKey, key}} {
		switch f.says {
		case saidNone:
			if err := os.Remove(f.path); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Dir(f.path)) // refused while it holds a file
		case saidAnother:
			ddWrite(t, f.path, string(files[n]))
		}
	}
}

// found is what is at p's two paths, each file's bytes or why it has none.
func (r *tlsRestore) found(p tlsPlace) string {
	var out strings.Builder
	cert, key := r.at(p)
	for _, path := range []string{cert, key} {
		b, err := os.ReadFile(path)
		fmt.Fprintf(&out, "%q %v\n", b, err)
	}
	return out.String()
}

// start is what bridge serve's start does now for its pair, by serve's own
// function on the two paths it takes from r's bridge.yaml.
func (r *tlsRestore) start(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	cert, key := resolveCertPaths(cfg)
	_, fingerprint, err := servertls.LoadOrGenerateWithOptions(cert, key, servertls.GenerateOptions{})
	switch {
	case err != nil:
		return "fails"
	case fingerprint == r.fingerprint:
		return "uses this pair"
	case fingerprint == r.other:
		return "uses the other pair"
	}
	return "makes a new pair"
}

// notice is all bridge restore prints where the restored settings name look,
// with what cert and key say at its two paths, and this install's pair lies at
// have; says is what a start now does, "" where the notice cannot tell.
func (r *tlsRestore) notice(look, have tlsPlace, cert, key, says string) string {
	lookCert, lookKey := r.at(look)
	haveCert, haveKey := r.at(have)
	lines := []string{
		"Restore complete. Don't start the bridge yet.",
		"The restored settings look for the certificate and key at:",
		"  certificate: " + lookCert + " (" + cert + ")",
		"  key:         " + lookKey + " (" + key + ")",
		"The pair this install has (the snapshot's, where it held one) is at:",
		"  certificate: " + haveCert,
		"  key:         " + haveKey,
	}
	if says != "" {
		lines = append(lines, says)
	}
	if cert == saidAnother {
		quoted := "'" + r.cfg + "'"
		if runtime.GOOS == "windows" {
			quoted = `"` + r.cfg + `"`
		}
		lines = append(lines, "Another program may look after the settings' certificate, so first check which certificate the phones know: `bridge cert info --config "+quoted+"` prints the one the settings select.")
	}
	lines = append(lines, "To keep this pair, set both tlsCertPath and tlsKeyPath in "+r.cfg+" to its two paths before you start the bridge.")
	return strings.Join(lines, "\n") + "\n"
}

// requireRestored requires this install's pair at have, and the snapshot's
// bridge.yaml, each byte for byte.
func (r *tlsRestore) requireRestored(t *testing.T, have tlsPlace) {
	t.Helper()
	cert, key := r.at(have)
	for n, path := range []string{cert, key} {
		if !bytes.Equal(readFileT(t, path), r.pair[n]) {
			t.Errorf("%s does not hold this install's pair after the restore", path)
		}
	}
	if got := readFileT(t, r.cfg); !bytes.Equal(got, r.captured) {
		t.Errorf("bridge.yaml after the restore:\n%s\nwant the snapshot's:\n%s", got, r.captured)
	}
}

// requireNotice restores r's snapshot and requires exit 0, the notice and
// nothing else, the files at look's two paths as they were, and what
// requireRestored asks. The command a notice gives is one a shell reads as
// written and prints the certificate the settings select.
func (r *tlsRestore) requireNotice(t *testing.T, look, have tlsPlace, cert, key, says string) {
	t.Helper()
	before := r.found(look)
	code, out, errOut := runRestoreYes(t, r.cfg, r.snap)
	if want := r.notice(look, have, cert, key, says); code != 0 || out != want || errOut != "" {
		t.Errorf("bridge restore = %d, want 0\nstdout:\n%s\nwant:\n%s\nstderr:\n%s", code, out, want, errOut)
	}
	if r.found(look) != before {
		t.Error("the restore changed the files where the restored settings look for the pair")
	}
	r.requireRestored(t, have)
	if cert != saidAnother {
		return
	}
	var info, infoErr strings.Builder
	if code := certInfoCmd([]string{"--config", r.cfg}, &info, &infoErr); code != 0 || !strings.Contains(info.String(), "Fingerprint: "+r.other+"\n") {
		t.Errorf("bridge cert info = %d, want 0 and the fingerprint %s\nstdout:\n%s\nstderr:\n%s", code, r.other, info.String(), infoErr.String())
	}
	requireAShellReadsTheAdvisedCommandAs(t, out, "bridge", "cert", "info", "--config", r.cfg)
}

// requireAdvice follows the notice's advice, both settings set to the two
// paths of this install's pair, at have, and requires a start to use that
// pair and to make and change no file.
func (r *tlsRestore) requireAdvice(t *testing.T, have tlsPlace) {
	t.Helper()
	if have == (tlsPlace{}) {
		have = tlsData
	}
	ddWrite(t, r.cfg, r.settings(have, "the advice followed"))
	r.requireStartUsesThisPair(t)
}

// requireStartUsesThisPair requires a start to use this install's pair, and to
// make and change no file.
func (r *tlsRestore) requireStartUsesThisPair(t *testing.T) {
	t.Helper()
	before := treeOf(t, r.base)
	if got := r.start(t); got != "uses this pair" {
		t.Errorf("a start %s, want it to use this pair", got)
	}
	if after := treeOf(t, r.base); !slices.Equal(after, before) {
		t.Errorf("a start changed %v", ddChanged(after, before))
	}
}

// requireAsBefore restores r's snapshot and requires exit 0 and, as all it
// prints, the one line a restore has always ended with.
func (r *tlsRestore) requireAsBefore(t *testing.T) {
	t.Helper()
	code, out, errOut := runRestoreYes(t, r.cfg, r.snap)
	if want := "Restore complete. Start the bridge service.\n"; code != 0 || out != want || errOut != "" {
		t.Errorf("bridge restore = %d, want 0\nstdout:\n%s\nwant:\n%s\nstderr:\n%s", code, out, want, errOut)
	}
}

// TestBridgeRestoreSaysItsSettingsLookElsewhereForThePair (backlog B1812): a
// restore writes the TLS pair where the bridge.yaml in place before it keeps
// one, then puts back a bridge.yaml that can name other paths. The restore
// goes through, and in place of "Start the bridge service." says what is at
// those paths, where the pair is, what a start now does and how to keep the
// pair: here the advice, followed, has serve's own function use the pair the
// phones know, and on the restored settings that function does what was said.
// Before it, the restore said to start the bridge, which made a new
// certificate the phones refused.
func TestBridgeRestoreSaysItsSettingsLookElsewhereForThePair(t *testing.T) {
	onlyKey := tlsPlace{tlsData.cert, tlsOld.key}
	onlyCert := tlsPlace{tlsOld.cert, tlsData.key}
	for _, c := range []struct {
		name           string
		captured, here tlsPlace
		cert, key      string // what is at captured's two paths
		says, does     string // what a start now does, as said and in fact
	}{
		{"custom paths there and the defaults here", tlsOld, tlsPlace{}, saidNone, saidNone, saidMakes, "makes a new pair"},
		{"the defaults there and custom paths here", tlsPlace{}, tlsHere, saidAnother, saidAnother, saidUses + saidRefuse, "uses the other pair"},
		{"two custom places", tlsOld, tlsHere, saidNone, saidNone, saidMakes, "makes a new pair"},
		{"only the key's path, and none there", onlyKey, tlsPlace{}, saidSame, saidNone, saidFails, "fails"},
		{"only the certificate's path, and none there", onlyCert, tlsPlace{}, saidNone, saidSame, saidFails, "fails"},
		{"only the key's path, and another there", onlyKey, tlsPlace{}, saidSame, saidAnother, saidUses, "fails"},
		{"only the certificate's path, and another there", onlyCert, tlsPlace{}, saidAnother, saidSame, saidUses + saidRefuse, "fails"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTLSRestore(t, c.captured, c.here, true)
			r.leave(t, c.captured, c.cert, c.key)
			r.requireNotice(t, c.captured, c.here, c.cert, c.key, c.says)
			r.requireAdvice(t, c.here)
			ddWrite(t, r.cfg, string(r.captured))
			if got := r.start(t); got != c.does {
				t.Errorf("a start on the restored settings %s, want %s", got, c.does)
			}
		})
	}
}

// TestBridgeRestoreEndsAsBeforeWhereItsSettingsLeadToThePair: where a start
// uses this install's pair with the settings as restored, whatever way they
// name it, the restore ends in the words it always had.
func TestBridgeRestoreEndsAsBeforeWhereItsSettingsLeadToThePair(t *testing.T) {
	for _, c := range []struct {
		name           string
		captured, here tlsPlace
		kept, linked   bool // captured's two files stay, or become links to the pair's
	}{
		{name: "the same defaults"},
		{name: "the same custom paths", captured: tlsHere, here: tlsHere},
		{name: "the defaults written out", captured: tlsData},
		{name: "a relative and an absolute spelling", captured: tlsPlace{"tls/bridge.crt", "tls/bridge.key"},
			here: tlsPlace{"$base/bridge settings/tls/bridge.crt", "$base/bridge settings/tls/bridge.key"}},
		{name: "links to the pair's two files", captured: tlsOld, linked: true},
		{name: "the pair still in place", captured: tlsOld, kept: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTLSRestore(t, c.captured, c.here, true)
			if !c.kept {
				r.leave(t, c.captured, saidNone, saidNone)
			}
			if c.linked {
				linkCert, linkKey := r.at(c.captured)
				cert, key := r.at(c.here)
				ddMkdir(t, filepath.Dir(linkCert))
				ddLink(t, cert, linkCert)
				ddLink(t, key, linkKey)
			}
			r.requireAsBefore(t)
			r.requireRestored(t, c.here)
			r.requireStartUsesThisPair(t)
		})
	}
}

// TestBridgeRestoreOfASnapshotWithoutThePair: a snapshot that holds no pair
// leaves this install's files as they are, and the restore speaks of a pair
// only where both files are here.
func TestBridgeRestoreOfASnapshotWithoutThePair(t *testing.T) {
	for _, c := range []struct {
		name      string
		cert, key bool // which of the pair's two files this install has
	}{
		{"no pair here", false, false},
		{"its certificate alone here", true, false},
		{"its key alone here", false, true},
		{"a pair here", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTLSRestore(t, tlsOld, tlsPlace{}, false)
			r.fingerprint, r.pair = r.mint(t, tlsPlace{})
			if c.cert && c.key {
				r.requireNotice(t, tlsOld, tlsPlace{}, saidNone, saidNone, saidMakes)
				r.requireAdvice(t, tlsPlace{})
				return
			}
			cert, key := r.at(tlsPlace{})
			for path, here := range map[string]bool{cert: c.cert, key: c.key} {
				if here {
					continue
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			before := r.found(tlsPlace{})
			r.requireAsBefore(t)
			if r.found(tlsPlace{}) != before {
				t.Error("the restore changed this install's files, which the snapshot does not hold")
			}
		})
	}
}

// TestBridgeRestoreReadsNoFileOverOneMiBWhereItsSettingsLook (backlog B1812): a
// path the restored settings name can hold any file. One of more than 1 MiB is
// said not to be readable (readSmallFile), so no start is forecast over it.
func TestBridgeRestoreReadsNoFileOverOneMiBWhereItsSettingsLook(t *testing.T) {
	r := newTLSRestore(t, tlsOld, tlsPlace{}, true)
	r.leave(t, tlsOld, saidNone, saidNone)
	cert, _ := r.at(tlsOld)
	ddMkdir(t, filepath.Dir(cert))
	ddWrite(t, cert, strings.Repeat("x", 1<<20+1))
	r.requireNotice(t, tlsOld, tlsPlace{}, saidUnread, saidNone, "")
}

// TestARefusedBridgeRestoreSaysNothingOfThePair: a restore that is refused,
// here for a snapshot whose settings select another data directory, prints
// neither that it is complete nor the notice, though its settings look
// elsewhere for the pair this install has.
func TestARefusedBridgeRestoreSaysNothingOfThePair(t *testing.T) {
	r := newTLSRestore(t, tlsOld, tlsPlace{}, true)
	selected := r.d1
	r.d1 = filepath.Join(r.base, "another data directory")
	r.mint(t, tlsPlace{})
	ddWrite(t, r.cfg, r.settings(tlsPlace{}, "live"))
	code, out, errOut := runRestoreYes(t, r.cfg, r.snap)
	ddRefused(t, code, out, errOut, fmt.Sprintf(ddMismatch, r.d1, selected))
	if out != "" {
		t.Errorf("a refused restore printed:\n%s", out)
	}
}

// TestBridgeRestoreNamesItsConfigByItsFullPath: the notice's command and its
// advice name bridge.yaml in full where --config named it from the working
// directory, since they may be followed in another.
func TestBridgeRestoreNamesItsConfigByItsFullPath(t *testing.T) {
	r := newTLSRestore(t, tlsPlace{}, tlsHere, true)
	r.leave(t, tlsPlace{}, saidAnother, saidAnother)
	chdir(t, r.base)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	named := filepath.Join("bridge settings", "bridge.yaml")
	r.cfg = filepath.Join(dir, named)
	code, out, errOut := runRestoreYes(t, named, r.snap)
	if want := r.notice(tlsPlace{}, tlsHere, saidAnother, saidAnother, saidUses+saidRefuse); code != 0 || out != want || errOut != "" {
		t.Errorf("bridge restore --config %s = %d, want 0\nstdout:\n%s\nwant:\n%s\nstderr:\n%s", named, code, out, want, errOut)
	}
}

// TestBridgeRestoreSaysItIsCompleteBeforeItLooksForThePair: "Restore
// complete." is out before anything after it reads a file, so a read that
// waits holds up the rest of the words and never that one. The pair stands at
// the settings' paths until those words are out, and the look that follows
// them finds it gone.
func TestBridgeRestoreSaysItIsCompleteBeforeItLooksForThePair(t *testing.T) {
	r := newTLSRestore(t, tlsOld, tlsPlace{}, true)
	var stdout, stderr strings.Builder
	said := false
	watched := &hookWriter{dst: &stdout, onWrite: func([]byte) {
		if !said && strings.Contains(stdout.String(), "Restore complete.") {
			said = true
			r.leave(t, tlsOld, saidNone, saidNone)
		}
	}}
	code := restoreCmd(context.Background(), []string{"--config", r.cfg, "--yes", r.snap}, strings.NewReader(""), watched, &stderr)
	if want := r.notice(tlsOld, tlsPlace{}, saidNone, saidNone, saidMakes); code != 0 || stdout.String() != want || stderr.String() != "" {
		t.Errorf("bridge restore = %d, want 0\nstdout:\n%s\nwant:\n%s\nstderr:\n%s", code, stdout.String(), want, stderr.String())
	}
}
