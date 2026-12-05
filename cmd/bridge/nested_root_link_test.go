package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// linkNestLayout makes, in a temporary folder resolved first (backlog B796: no
// link of the host's on the way), music/keeper.flac, other/jazz, music2,
// outside, music/usb as usb says ("dir" holding Band/old.flac, "bare", "none",
// "dangling": a link to nothing, "file") and links (name, target; "." the folder).
func linkNestLayout(t *testing.T, usb string, links ...[2]string) string {
	t.Helper()
	base, err := fsutil.ResolveLinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"music/keeper.flac"}
	mkdirsUnder(t, base, "music", "other/jazz", "music2", "outside")
	switch usb {
	case "dir":
		mkdirsUnder(t, base, "music/usb/Band")
		files = append(files, "music/usb/Band/old.flac")
	case "bare":
		mkdirsUnder(t, base, "music/usb")
	case "file":
		files = append(files, "music/usb")
	case "dangling":
		links = append(links, [2]string{"music/usb", "external/absent"})
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(base, filepath.FromSlash(f)), []byte("not a real flac"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range links {
		linkCacheDirOrSkip(t, filepath.Join(base, filepath.FromSlash(l[1])), filepath.Join(base, filepath.FromSlash(l[0])))
	}
	return base
}

// mkdirsUnder makes each of dirs, a slash-separated path below base.
func mkdirsUnder(t *testing.T, base string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(base, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// linkNestConfig writes base/bridge.yaml naming roots, each below base, and
// the data dir base/data, which it does not make, with a public install's
// settings where public; it returns the config's path and the data dir's.
func linkNestConfig(t *testing.T, base string, public bool, roots ...string) (string, string) {
	t.Helper()
	abs := make([]string, len(roots))
	for i, r := range roots {
		abs[i] = filepath.Join(base, filepath.FromSlash(r))
	}
	tail := map[bool]string{true: "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\nautocert:\n  domain: bridge.example.com\n"}[public]
	cfgPath, data := filepath.Join(base, "bridge.yaml"), filepath.Join(base, "data")
	writeLayoutConfigLeaving(t, cfgPath, data, abs, abs, tail)
	return cfgPath, data
}

// runOver runs serve over cfgPath, with an --addr it refuses (its last refusal
// before its data dir), or else bridge scan; it returns the exit and stderr.
func runOver(serve bool, cfgPath string) (int, string) {
	var stdout, stderr bytes.Buffer
	if serve {
		return runServe(context.Background(), serveOpts{configPath: cfgPath, addrOverride: "notaport"}, &stdout, &stderr), stderr.String()
	}
	return scanCmd(context.Background(), []string{"--config", cfgPath}, &stdout, &stderr), stderr.String()
}

// requireNestRefusal fails unless a run that exited code refused, on stderr,
// roots one inside another through a link, naming folder as the path to
// configure, BRIDGE_LIBRARY_ROOTS and directMedia.libraryRoot.
func requireNestRefusal(t *testing.T, code int, stderr, folder string) {
	t.Helper()
	for _, want := range []string{"configure it as " + folder, "BRIDGE_LIBRARY_ROOTS", "directMedia.libraryRoot"} {
		if code == 0 || !strings.Contains(stderr, want) || strings.Contains(stderr, "invalid --addr") {
			t.Errorf("exit %d, and stderr does not refuse the roots saying %q: %s", code, want, stderr)
		}
	}
}

// TestServeRefusesLinkNestedRoots: serve refuses, before its data dir, roots
// one inside another through a link, in either order, a linked outer root
// over its child's own path, and a child inside through a link that changes
// its tail; every other layout reaches its --addr refusal, the last before the
// data dir. Public serve warns of a root it cannot reach and asks the same (a
// dangling link proves nothing); loopback refuses that root first. The roots
// in effect are BRIDGE_LIBRARY_ROOTS's, as bridge doctor says too. Before B796
// every pair reached --addr.
func TestServeRefusesLinkNestedRoots(t *testing.T) {
	const addr, access = "invalid --addr", "config: libraryRoots["
	alias := [][2]string{{"alias", "music"}}
	for _, tc := range []struct {
		name, usb     string
		links         [][2]string
		roots         []string
		public, warns bool
		refuse, stop  string // the folder a refusal names, or where serve stops
	}{
		{name: "the alias child after its outer root", usb: "dir", links: alias, roots: []string{"music", "alias/usb"}, refuse: "music/usb"},
		{name: "the alias child before its outer root", usb: "dir", links: alias, roots: []string{"alias/usb", "music"}, refuse: "music/usb"},
		{name: "a linked outer root over its child's own path", usb: "dir", links: alias, roots: []string{"alias", "music/usb"}, refuse: "alias/usb"},
		{name: "a child inside through a link that changes its tail", usb: "dir", links: [][2]string{{"music/link", "music"}}, roots: []string{"music", "music/link/usb"}, refuse: "music/usb"},
		{name: "nested roots by their own paths", usb: "dir", roots: []string{"music", "music/usb"}, stop: addr},
		{name: "disjoint roots one of them a link", usb: "dir", links: [][2]string{{"jazzlink", "other"}}, roots: []string{"music", "jazzlink"}, stop: addr},
		{name: "a shared link above both", usb: "dir", links: [][2]string{{"shared", "."}}, roots: []string{"shared/music", "shared/music/usb"}, stop: addr},
		{name: "the sibling prefix music2", usb: "dir", roots: []string{"music", "music2"}, stop: addr},
		{name: "a child linking outside", usb: "dir", links: [][2]string{{"music/ext", "outside"}}, roots: []string{"music", "music/ext"}, stop: addr},
		{name: "the folder in another case mounted", usb: "dir", roots: []string{"music", "music/USB"}, public: true, stop: addr},
		{name: "the folder in another case bare", usb: "bare", roots: []string{"music", "music/USB"}, public: true, stop: addr},
		{name: "the folder in another case missing", usb: "none", roots: []string{"music", "music/USB"}, public: true, stop: addr},
		{name: "public a missing child under the alias", usb: "none", links: alias, roots: []string{"music", "alias/usb"}, public: true, warns: true, refuse: "music/usb"},
		{name: "public a file at the child's place", usb: "file", links: alias, roots: []string{"music", "alias/usb"}, public: true, warns: true, refuse: "music/usb"},
		{name: "public a dangling child link", usb: "dangling", links: alias, roots: []string{"music", "alias/usb"}, public: true, warns: true, stop: addr},
		{name: "public an unrelated root not there", usb: "dir", roots: []string{"music", "other/absent"}, public: true, warns: true, stop: addr},
		{name: "loopback a missing child under the alias", usb: "none", links: alias, roots: []string{"music", "alias/usb"}, stop: access},
		{name: "loopback a dangling child link", usb: "dangling", links: alias, roots: []string{"music", "alias/usb"}, stop: access},
		{name: "loopback an unrelated root not there", usb: "dir", roots: []string{"music", "other/absent"}, stop: access},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			base := linkNestLayout(t, tc.usb, tc.links...)
			cfgPath, data := linkNestConfig(t, base, tc.public, tc.roots...)
			code, stderr := runOver(true, cfgPath)
			if tc.refuse != "" {
				requireNestRefusal(t, code, stderr, filepath.Join(base, filepath.FromSlash(tc.refuse)))
			} else if code != 2 || !strings.Contains(stderr, tc.stop) {
				t.Errorf("serve exited %d, not at %q: %s", code, tc.stop, stderr)
			}
			if _, err := os.Stat(data); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("serve made its data dir %s before its refusal: %v", data, err)
			}
			if tc.warns && len(rec.Carrying("library root not accessible at startup")) == 0 {
				t.Errorf("public serve did not warn of the root it cannot reach: %q", rec.All())
			}
		})
	}
	// An alias to another spelling of the outer root, NFD's of an NFC name or
	// another case: one folder where the volume takes the two for one (APFS,
	// a volume that folds case), refused; else two, the other populated.
	for _, sp := range [][2]string{{"caf\xc3\xa9", "cafe\xcc\x81"}, {"music", "MUSIC"}} {
		t.Run("an alias to another spelling of "+sp[0], func(t *testing.T) {
			base := linkNestLayout(t, "dir")
			outerDir, spelled := filepath.Join(base, sp[0]), filepath.Join(base, sp[1])
			mkdirsUnder(t, outerDir, "usb")
			outer, _ := os.Stat(outerDir)
			other, err := os.Stat(spelled)
			one := err == nil && os.SameFile(outer, other)
			if !one {
				mkdirsUnder(t, spelled, "usb/Band")
				err = os.WriteFile(filepath.Join(spelled, "usb", "Band", "other.flac"), []byte("not a real flac"), 0o644)
				if other, _ = os.Stat(spelled); err != nil || other == nil || os.SameFile(outer, other) {
					t.Fatalf("%q is neither %q's folder nor one of its own: %v", sp[1], sp[0], err)
				}
			}
			t.Logf("the volume takes %q and %q for one folder: %v", sp[0], sp[1], one)
			linkCacheDirOrSkip(t, spelled, filepath.Join(base, "alias"))
			cfgPath, _ := linkNestConfig(t, base, false, sp[0], "alias/usb")
			if code, stderr := runOver(true, cfgPath); one {
				requireNestRefusal(t, code, stderr, filepath.Join(outerDir, "usb"))
			} else if code != 2 || !strings.Contains(stderr, addr) {
				t.Errorf("serve exited %d over an alias to another folder, not at its --addr: %s", code, stderr)
			}
		})
	}
	t.Run("BRIDGE_LIBRARY_ROOTS over good YAML", func(t *testing.T) {
		p := doctor.NewRootProbes()
		holdClock(p)
		standInCLIProbes(t, p)
		base := linkNestLayout(t, "dir", alias...)
		usb, child := filepath.Join(base, "music", "usb"), filepath.Join(base, "alias", "usb")
		cfgPath, _ := linkNestConfig(t, base, false, "music", "music/usb")
		for _, inner := range []string{child, usb} {
			t.Setenv("BRIDGE_LIBRARY_ROOTS", filepath.Join(base, "music")+string(os.PathListSeparator)+inner)
			code, stderr := runOver(true, cfgPath)
			status, said := runDoctorJSON(t, cfgPath, "nested-root-links")
			if inner == usb {
				if code != 2 || !strings.Contains(stderr, addr) || status != "" {
					t.Errorf("over the corrected variable serve exited %d (%s) and bridge doctor said %q, %q", code, stderr, status, said)
				}
				continue
			}
			requireNestRefusal(t, code, stderr, usb)
			for _, want := range []string{child, "configure it as " + usb, "BRIDGE_LIBRARY_ROOTS", "directMedia.libraryRoot"} {
				if status != "fail" || !strings.Contains(said, want) {
					t.Errorf("bridge doctor's nested-root-links line is %q, %q, without %q", status, said, want)
				}
			}
		}
	})
}

// requireRowsAsIndexed fails unless data's store holds each track and folder
// row, none counted missing, and its deletion journal names nothing.
func requireRowsAsIndexed(t *testing.T, data string, tracks, folders []string) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(manifest.DefaultDBPath(data), "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for query, paths := range map[string][]string{
		"SELECT missing_count FROM tracks WHERE path = ?":  tracks,
		"SELECT missing_count FROM folders WHERE path = ?": folders,
	} {
		for _, p := range paths {
			var missed int
			if err := db.QueryRow(query, p).Scan(&missed); err != nil || missed != 0 {
				t.Errorf("%s %q: missed %d (%v), want a row no scan counted missing", query, p, missed, err)
			}
		}
	}
	var deleted int
	if err := db.QueryRow("SELECT COUNT(*) FROM manifest_deletions").Scan(&deleted); err != nil || deleted != 0 {
		t.Errorf("the deletion journal holds %d rows (%v), want none", deleted, err)
	}
}

// TestScanRefusesLinkNestedRootsBeforeReaping: bridge scan indexes music and
// music/usb by their own paths; the config then names the child through the
// alias and the volume goes (a bare mount point, or no folder), and each of
// three scans refuses before it opens the store, every row as it was. Before
// B796 the three passed and the third reaped the outer root's copy. The child
// by its own path is scanned, its rows spared; a scan whose data dir is not
// made yet refuses before it makes one.
func TestScanRefusesLinkNestedRootsBeforeReaping(t *testing.T) {
	tracks := []string{"music/keeper.flac", "music/usb/Band/old.flac", "usb/Band/old.flac"}
	folders := []string{"music/usb/Band", "usb/Band"}
	for _, tc := range []struct {
		name, usb, child string
		refuse           bool
	}{
		{"a bare mount point under the alias", "bare", "alias/usb", true},
		{"no folder under the alias", "none", "alias/usb", true},
		{"a file at the mount point under the alias", "file", "alias/usb", true},
		{"no folder by its own path", "none", "music/usb", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := linkNestLayout(t, "dir", [2]string{"alias", "music"})
			cfgPath, data := linkNestConfig(t, base, false, "music", "music/usb")
			if code, stderr := runOver(false, cfgPath); code != 0 {
				t.Fatalf("the first scan exited %d: %s", code, stderr)
			}
			requireRowsAsIndexed(t, data, tracks, folders)
			linkNestConfig(t, base, false, "music", tc.child)
			usb := filepath.Join(base, "music", "usb")
			if err := os.Rename(usb, filepath.Join(base, "aside")); err != nil {
				t.Fatal(err)
			}
			if tc.usb == "bare" {
				mkdirsUnder(t, usb, ".")
			}
			if tc.usb == "file" {
				if err := os.WriteFile(usb, []byte("not a folder"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var codes []int
			var said []string
			for range 3 {
				code, stderr := runOver(false, cfgPath)
				codes, said = append(codes, code), append(said, stderr)
			}
			for i, code := range codes {
				if tc.refuse {
					requireNestRefusal(t, code, said[i], usb)
				} else if code != 0 {
					t.Errorf("scan %d of the child by its own path exited %d: %s", i+1, code, said[i])
				}
			}
			requireRowsAsIndexed(t, data, tracks, folders)
		})
	}
	t.Run("a data dir not made yet", func(t *testing.T) {
		base := linkNestLayout(t, "dir", [2]string{"alias", "music"})
		cfgPath, data := linkNestConfig(t, base, false, "music", "alias/usb")
		code, stderr := runOver(false, cfgPath)
		requireNestRefusal(t, code, stderr, filepath.Join(base, "music", "usb"))
		if _, err := os.Stat(data); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("bridge scan made its data dir %s before its refusal: %v", data, err)
		}
	})
}

// TestOfflineLibraryAddRefusesLinkNestingBeforeWipe: bridge library add, no
// bridge running, refuses a folder inside the library's one root through a
// link before its wipe: exit 1 naming the folder's path inside the root,
// bridge.yaml and the indexed rows as they were (before B796 it saved the
// second root and wiped them). The folder by its own path is added.
func TestOfflineLibraryAddRefusesLinkNestingBeforeWipe(t *testing.T) {
	for _, child := range []string{"alias/usb", "music/usb"} {
		t.Run(map[string]string{"alias/usb": "through the alias", "music/usb": "by its own path"}[child], func(t *testing.T) {
			base := linkNestLayout(t, "dir", [2]string{"alias", "music"})
			music := filepath.Join(base, "music")
			cfgPath, data := writeOfflineLibrary(t, music)
			if code, stderr := runOver(false, cfgPath); code != 0 {
				t.Fatalf("the scan of the one root exited %d: %s", code, stderr)
			}
			before, _ := os.ReadFile(cfgPath)
			var out, errOut bytes.Buffer
			code := libraryCmd(context.Background(), []string{"add", "--config", cfgPath, filepath.Join(base, filepath.FromSlash(child))}, &out, &errOut)
			if child == "music/usb" {
				if code != 0 {
					t.Errorf("library add of the folder by its own path exited %d: %s", code, errOut.String())
				}
				return
			}
			if code != 1 || !strings.Contains(errOut.String(), "configure it as "+filepath.Join(music, "usb")) {
				t.Errorf("library add exited %d, not refusing the folder by its path inside the root: %s%s", code, out.String(), errOut.String())
			}
			if after, _ := os.ReadFile(cfgPath); !bytes.Equal(after, before) {
				t.Errorf("library add wrote the config:\n%s", after)
			}
			requireRowsAsIndexed(t, data, []string{"keeper.flac", "usb/Band/old.flac"}, []string{"usb/Band"})
		})
	}
}

// TestTheRemedyFitsTheEditItNames (backlog B796): serve, bridge scan and both
// doctors name only an edit that can be made: the folder name kept; another
// folder name, said to change where the root's tracks are stored; and where
// the edit would give two roots one folder name (a third root, archive/USB),
// the conflict and distinct names, no edit. A managed deployment's doctors
// fail path-free and refer the reader to its operator.
func TestTheRemedyFitsTheEditItNames(t *testing.T) {
	for _, tc := range []struct {
		name      string
		link      [2]string
		roots     []string
		want, not []string
	}{
		{"the folder name kept", [2]string{"alias", "music"}, []string{"music", "alias/usb"},
			[]string{"configure it as {usb}", "keeping the number of roots and its folder name, usb"}, []string{"folder name changes"}},
		{"another folder name", [2]string{"incoming", "music/usb"}, []string{"music", "incoming"},
			[]string{"configure it as {usb}", "its folder name changes from incoming to usb, and with it every path its tracks are stored under"}, []string{"keeping the number of roots and its folder name"}},
		{"a folder name two roots would share", [2]string{"incoming", "music/usb"}, []string{"music", "incoming", "archive/USB"},
			[]string{"would give two library roots one folder name", "a folder name of its own"}, []string{"configure it as", "in place"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := linkNestLayout(t, "dir", tc.link)
			mkdirsUnder(t, base, "archive/USB")
			usb, music := filepath.Join(base, "music", "usb"), filepath.Join(base, "music")
			p := doctor.NewRootProbes()
			holdClock(p)
			standInCLIProbes(t, p)
			cfgPath, _ := linkNestConfig(t, base, false, tc.roots...)
			if orig := []string{music, filepath.Join(base, "incoming"), filepath.Join(base, "archive", "USB")}; len(tc.roots) == 3 &&
				(bridgefs.ValidateRoots(orig) != nil || bridgefs.ValidateRoots([]string{music, usb, orig[2]}) == nil) {
				t.Fatal("the three roots are not a list ValidateRoots takes whose edit it refuses")
			}
			check := func(where, said string) {
				for _, w := range tc.want {
					if w = strings.ReplaceAll(w, "{usb}", usb); !strings.Contains(said, w) {
						t.Errorf("%s does not say %q: %s", where, w, said)
					}
				}
				for _, n := range tc.not {
					if strings.Contains(said, n) {
						t.Errorf("%s says %q: %s", where, n, said)
					}
				}
			}
			_, stderr := runOver(true, cfgPath)
			check("serve", stderr)
			_, stderr = runOver(false, cfgPath)
			check("bridge scan", stderr)
			for _, managed := range []bool{false, true} {
				if managed {
					f, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
					if err == nil {
						_, err = f.WriteString("deployment:\n  managedControls:\n    - restart\n")
						f.Close()
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				status, said := runDoctorJSON(t, cfgPath, "nested-root-links")
				cp := doctor.NewRootProbes()
				holdClock(cp)
				lines, _ := consoleRun(t, context.Background(), adminDoctorRunnerWith(cfgPath, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), cp))
				c := lines["nested-root-links"]
				for where, got := range map[string][2]string{"bridge doctor": {status, said}, "the console's doctor": {c.Status, c.Summary + " | " + c.Hint}} {
					switch {
					case got[0] != "fail":
						t.Errorf("%s (managed: %v): %q, want a fail", where, managed, got)
					case !managed:
						check(where, got[1])
					case strings.Contains(got[1], base) || !strings.Contains(got[1], "operator"):
						t.Errorf("%s of a managed bridge: %q, want no path and its operator named", where, got[1])
					}
				}
			}
		})
	}
}
