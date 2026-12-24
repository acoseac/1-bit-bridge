package integrity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// overlapSweep is a background sweep of a variants directory that holds one
// rendition with its row and one orphan with a rendition's name, beside a
// library folder with two originals, the second named as a rendition is
// (backlog B1658). Every file is past the grace.
type overlapSweep struct {
	*OrphanSidecarSweeper
	catalog *switchableLister
	layout  LibraryLayout // the sweep's answer, read anew at each question
	unread  error         // the error it comes with, read anew too
	kept    []string      // the rendition, then the two originals
	orphan  string
}

// newOverlapSweep plants the files, the originals in library, and returns the
// sweep of dir over a layout of roots, its data directory elsewhere.
func newOverlapSweep(t *testing.T, dir, library string, roots ...string) *overlapSweep {
	t.Helper()
	files := seedTree(t, dir, "Artist/gone.flac.upscaled-v2-176400-24.flac", "Artist/01.flac.upscaled-v2-176400-24.flac")
	files = append(files, seedTree(t, library, "01.flac", "02.flac.optimized-v2-44100-16.flac")...)
	for _, p := range files {
		ageFixtures(t, p)
	}
	o := &overlapSweep{
		catalog: &switchableLister{rows: rowsNaming(files[1:2])},
		layout:  LibraryLayout{Roots: roots, DataDir: filepath.Join(t.TempDir(), "data")},
		kept:    files[1:],
		orphan:  files[0],
	}
	o.OrphanSidecarSweeper = NewOrphanSidecarSweeper(o.catalog, staticDir(dir), time.Hour, sweepPercent)
	o.gracePeriodForTest = time.Nanosecond
	o.SetLibraryLayout(func() (LibraryLayout, error) { return o.layout, o.unread })
	return o
}

// requireKept fails the test for each of paths that is gone or holds other
// bytes than seedTree wrote.
func requireKept(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if b, err := os.ReadFile(p); err != nil || string(b) != "x" {
			t.Errorf("%s holds %q, %v; want it as it was", p, b, err)
		}
	}
}

// requireRefusal fails the test unless every file is there and the sweep
// refuses as kind.
func (o *overlapSweep) requireRefusal(t *testing.T, kind OrphanRefusalKind) {
	t.Helper()
	requireKept(t, append(o.kept, o.orphan)...)
	if got := o.Status(); got.Refusing != kind || got.Since.IsZero() {
		t.Errorf("the status is %+v, want refusing %q since the tick", got, kind)
	}
}

// requireSwept fails the test unless the orphan alone is gone and the sweep
// refuses nothing.
func (o *overlapSweep) requireSwept(t *testing.T) {
	t.Helper()
	requireKept(t, o.kept...)
	if _, err := os.Stat(o.orphan); !os.IsNotExist(err) || o.Status() != (OrphanSweepStatus{}) {
		t.Errorf("the orphan's stat says %v and the status is %+v, want it gone and no refusal", err, o.Status())
	}
}

// TestNoOrphanSweepRunsWhileALibraryRootAndTheVariantsDirectoryOverlap — an
// original in the variants directory has no row, so the sweep read it as an
// orphan and unlinked it. Paths are below the case's folder; the data
// directory is "data" but where the case names another. One in a root is no
// overlap where the scan passes over it, which it does by its name alone: a
// link that gives the folder another name there has its files indexed.
func TestNoOrphanSweepRunsWhileALibraryRootAndTheVariantsDirectoryOverlap(t *testing.T) {
	const in = "transcoded/Music"
	for _, tc := range []struct {
		name                     string
		dir, library, root, data string
		link, target             string // a link made first; onto itself where target is empty
		sweeps                   bool
	}{
		{name: "a root in it", dir: "transcoded", library: in, root: in},
		{name: "a root at it", dir: "transcoded", library: "transcoded", root: "transcoded"},
		{name: "a root in it through a link outside it", dir: "transcoded", library: in, root: "alias", link: "alias", target: in},
		{name: "a root that is a link onto itself", dir: "transcoded", library: in, root: "loop", link: "loop"},
		{name: "a default folder that links into a root", dir: "data/transcoded", library: "Music/made/Album", root: "Music",
			link: "data/transcoded", target: "Music/made"},
		{name: "a default folder that links into a root in the data directory", dir: "data/transcoded", library: "data/Music/made/Album",
			root: "data/Music", link: "data/transcoded", target: "data/Music/made"},
		{name: "a default folder that links out of a data directory in a root", dir: "Music/bridge/transcoded", library: "Music/made/Album",
			root: "Music", data: "Music/bridge", link: "Music/bridge/transcoded", target: "Music/made"},
		{name: "a data directory in a root that is a link", dir: "Music/bridge/transcoded", library: "Music/bridge/transcoded/Album",
			root: "alias", data: "Music/bridge", link: "alias", target: "Music"},
		{name: "a data directory in a root, named through a link", dir: "alias/bridge/transcoded", library: "Music/bridge/transcoded/Album",
			root: "Music", data: "alias/bridge", link: "alias", target: "Music"},
		{name: "a data directory that links to another folder of its root", dir: "Music/bridge/transcoded", library: "Music/Archive/transcoded/Album",
			root: "Music", data: "Music/bridge", link: "Music/bridge", target: "Music/Archive"},
		{name: "a data directory that is a link onto itself", dir: "transcoded", library: "Music", root: "Music", data: "loop", link: "loop"},
		{name: "a sibling whose name starts with its name", dir: "transcoded", library: "transcoded-music", root: "transcoded-music", sweeps: true},
		{name: "a data directory in a root", dir: "Music/bridge/transcoded", library: "Music", root: "Music", data: "Music/bridge", sweeps: true},
		{name: "a data directory in a root, both named through the link", dir: "alias/bridge/transcoded", library: "Music",
			root: "alias", data: "alias/bridge", link: "alias", target: "Music", sweeps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
			if tc.link != "" {
				target := at(tc.link)
				if tc.target != "" {
					target = mkdirAllUnder(t, base, tc.target)
				}
				mkdirAllUnder(t, base, path.Dir(tc.link))
				if err := os.Symlink(target, at(tc.link)); err != nil {
					t.Skipf("symlink: %v", err)
				}
			}
			o := newOverlapSweep(t, at(tc.dir), at(tc.library), at(tc.root))
			o.layout.DataDir = at(cmp.Or(tc.data, "data"))
			rec := loggingtest.Record(t)

			o.tick(context.Background())
			if tc.sweeps {
				o.requireSwept(t)
				return
			}
			o.requireRefusal(t, OrphanRefusalLibraryRoot)
			why := "library root " + strconv.Quote(at(tc.root))
			if tc.link != "" && tc.target == "" {
				why += " and the variants directory overlap, because " + strconv.Quote(at(tc.link)) + " does not resolve"
			}
			requireLinesSay(t, rec.Failures(), 1, "the refusal", "WARN orphan sidecar sweep: refusing to unlink", why, "nothing was unlinked")
			requireLinesSay(t, rec.Lines(msgOrphanTickComplete), 1, "the tick's summary", " refused=true", " unlinked=0")
		})
	}
}

// TestOverlapTakesOneFolderInTwoSpellingsForOne — a disk can take two
// spellings of a name for one folder (macOS: an accent composed and
// decomposed), and no text comparison joins them. The case's stat stands in
// for such a disk; where this one is, Overlap itself is asked as well.
func TestOverlapTakesOneFolderInTwoSpellingsForOne(t *testing.T) {
	const a, b = "Caf\u00e9", "Cafe\u0301"
	stat := func(p string) (fs.FileInfo, error) { return os.Stat(strings.ReplaceAll(p, b, a)) }
	for _, tc := range []struct {
		name, root, tree, data string // below the case's folder; the data directory "data" where none is named
		apart                  bool
	}{
		{name: "a root in the tree", root: b + "/Music", tree: a},
		{name: "a root in the tree that is not there", root: b + "/gone/Music", tree: a},
		{name: "the tree in a root", root: a, tree: b + "/transcoded"},
		{name: "a root at the tree", root: a, tree: b},
		{name: "two folders of one parent", root: a + "/Music", tree: b + "/transcoded", apart: true},
		{name: "a root that holds the data directory by its other spelling", root: b, tree: a + "/bridge/transcoded", data: a + "/bridge"},
		// No identity joins two folders that are not there, and none needs to:
		// a tree that is missing holds nothing a sweep could unlink, and `--gc`
		// refuses it while a row exists (VariantsDirSweepBlock).
		{name: "a root in the tree, neither of the two there", root: "gone/" + b + "/Music", tree: "gone/" + a, apart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
			for _, rel := range []string{"Music", "transcoded", "bridge/transcoded"} {
				mkdirAllUnder(t, base, a+"/"+rel)
			}
			l := LibraryLayout{Roots: []string{at(tc.root)}, DataDir: at(cmp.Or(tc.data, "data"))}
			check := func(form, got string) {
				t.Helper()
				want := "library root " + strconv.Quote(at(tc.root)) + " and the variants directory overlap"
				if tc.apart && got != "" || !tc.apart && !strings.Contains(got, want) {
					t.Errorf("%s says %q; two folders apart: %v", form, got, tc.apart)
				}
			}
			check("overlap", l.overlap([]string{at(tc.tree)}, stat))
			if _, err := os.Stat(at(b)); err == nil {
				check("Overlap, on a disk that takes both", l.Overlap(at(tc.tree)))
			}
		})
	}
}

// TestADataDirectoryInARootIsPassedOverOnlyByItsSpellingOnDisk — the scan
// meets the data directory by the name the disk lists, and passes over it by
// its configured one. Where a disk opens both spellings of a name (macOS: an
// accent composed and decomposed), the two can differ: the scan then indexes
// that folder, and an original in the variants directory there is no orphan.
// A spelling that differs in case alone is the scan's to fold, and it does,
// but for Linux.
func TestADataDirectoryInARootIsPassedOverOnlyByItsSpellingOnDisk(t *testing.T) {
	const composed, decomposed = "Caf\u00e9", "Cafe\u0301"
	for _, tc := range []struct {
		name, onDisk, data string // both below the root
		overlaps           bool
	}{
		{name: "a folder above it, decomposed on disk", onDisk: decomposed + "/bridge", data: composed + "/bridge", overlaps: true},
		{name: "a folder above it, composed on disk", onDisk: composed + "/bridge", data: decomposed + "/bridge", overlaps: true},
		{name: "its own name", onDisk: decomposed, data: composed, overlaps: true},
		{name: "decomposed in both", onDisk: decomposed + "/bridge", data: decomposed + "/bridge"},
		// Linux compares names exactly, on a disk that folds case too.
		{name: "another case", onDisk: "Bridge", data: "bridge", overlaps: runtime.GOOS == "linux"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "Music")
			mkdirAllUnder(t, root, tc.onDisk+"/transcoded")
			data := filepath.Join(root, filepath.FromSlash(tc.data))
			if _, err := os.Stat(data); err != nil {
				t.Skipf("this disk takes the two spellings for two folders: %v", err)
			}
			dataDir, _ := fsutil.IdentifyDataDir(data)
			if passed := dataDir.Names(root, filepath.Join(root, filepath.FromSlash(tc.onDisk))); passed == tc.overlaps {
				t.Fatalf("the scan passes over that folder: %v; the case is about the other answer", passed)
			}
			got := LibraryLayout{Roots: []string{root}, DataDir: data}.Overlap(filepath.Join(data, "transcoded"))
			want := "library root " + strconv.Quote(root) + " and the variants directory overlap: "
			if tc.overlaps != strings.HasPrefix(got, want) || !tc.overlaps && got != "" {
				t.Errorf("Overlap says %q; the scan indexes that folder: %v", got, tc.overlaps)
			}
		})
	}
}

// TestANeighbourOfTheDataDirectoryIsNotTakenForItByCase — on a disk that tells
// "data" from "Data", a link "DATA" to the first makes the disk look as if it
// folded case. A variants directory that leads into the second is then in the
// data directory by name alone: the scan indexes it, so it is not excepted.
func TestANeighbourOfTheDataDirectoryIsNotTakenForItByCase(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Music")
	data := mkdirAllUnder(t, root, "data")
	neighbour := mkdirAllUnder(t, root, "Data/transcoded")
	if _, err := os.Stat(filepath.Join(data, "transcoded")); err == nil {
		t.Skip("this disk takes the two names for one folder")
	}
	own := mkdirAllUnder(t, data, "own")
	for link, to := range map[string]string{filepath.Join(root, "DATA"): data, filepath.Join(data, "transcoded"): neighbour} {
		if err := os.Symlink(to, link); err != nil {
			t.Skipf("no link can be made here: %v", err)
		}
	}
	l := LibraryLayout{Roots: []string{root}, DataDir: data}
	want := "library root " + strconv.Quote(root) + " and the variants directory overlap: "
	if got := l.Overlap(filepath.Join(data, "transcoded")); !strings.HasPrefix(got, want) {
		t.Errorf("a neighbour's folder: Overlap says %q, want %q", got, want)
	}
	if got := l.Overlap(own); got != "" {
		t.Errorf("a folder of the data directory itself: Overlap says %q", got)
	}
}

// TestATreeThatIsThereIsInNoDataDirectoryThatIsMissing — with the data
// directory gone, a link that spells the library root in another case makes the
// disk look as if it folded case. A neighbour "Data" that is there is then in
// the missing "data" by name alone, and the scan indexes it.
func TestATreeThatIsThereIsInNoDataDirectoryThatIsMissing(t *testing.T) {
	top := t.TempDir()
	root := mkdirAllUnder(t, top, "Music")
	tree, data := mkdirAllUnder(t, root, "Data/transcoded"), filepath.Join(root, "data")
	if _, err := os.Stat(data); err == nil {
		t.Skip("this disk takes the two names for one folder")
	}
	if err := os.Symlink(root, filepath.Join(top, "MUSIC")); err != nil {
		t.Skipf("no link can be made here: %v", err)
	}
	if fsutil.IsUnderAny(tree, []string{data}) == "" {
		t.Fatal("the link no longer makes the disk look as if it folded case: this case asks nothing")
	}
	l := LibraryLayout{Roots: []string{root}, DataDir: data}
	if over, err := l.scanPassesOver(root, os.Stat); !over || err != nil {
		t.Fatalf("the scan passes over the missing data directory: %v, %v: this case asks nothing", over, err)
	}
	want := "library root " + strconv.Quote(root) + " and the variants directory overlap: "
	if got := l.Overlap(tree); !strings.HasPrefix(got, want) {
		t.Errorf("Overlap says %q, want %q", got, want)
	}
}

// TestOverlapCannotTellWhatADirectoryItCannotListCallsTheDataDirectory — a
// folder can let a known name through and refuse to list its names. Which
// name a scan would meet the data directory by has no answer then.
func TestOverlapCannotTellWhatADirectoryItCannotListCallsTheDataDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("no folder here refuses to list its names")
	}
	root := filepath.Join(t.TempDir(), "Music")
	tree := mkdirAllUnder(t, root, "shelf/bridge/transcoded")
	shelf := filepath.Join(root, "shelf")
	if err := os.Chmod(shelf, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shelf, 0o700) })
	data := filepath.Dir(tree)
	got := LibraryLayout{Roots: []string{root}, DataDir: data}.Overlap(tree)
	want := "cannot tell whether library root " + strconv.Quote(root) + " and the variants directory overlap, because the name the disk lists " + strconv.Quote(data) + " by cannot be read"
	advice := ": let the bridge list every folder from that library root down to the data directory"
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, advice) {
		t.Errorf("Overlap says %q, want %q and %q", got, want, advice)
	}
}

// TestADataDirectoryThatIsThereAfterAllIsNotPassedOverAsMissing — a folder
// that went missing while its name was looked up can be back for the walk, so
// a missing name is no answer unless the data directory is missing too.
func TestADataDirectoryThatIsThereAfterAllIsNotPassedOverAsMissing(t *testing.T) {
	root := mkdirAllUnder(t, t.TempDir(), "Music")
	data := filepath.Join(root, "shelf", "bridge")
	tree := filepath.Join(data, "transcoded")
	l := LibraryLayout{Roots: []string{root}, DataDir: data}
	if got := l.Overlap(tree); got != "" {
		t.Errorf("Overlap says %q of a data directory that is not there", got)
	}
	back := func(p string) (fs.FileInfo, error) {
		if p == data {
			return os.Stat(root) // any folder that is there
		}
		return os.Stat(p)
	}
	want := "because the name the disk lists " + strconv.Quote(data) + " by cannot be read"
	if got := l.overlap([]string{tree}, back); !strings.Contains(got, want) {
		t.Errorf("overlap says %q of one that is back, want %q", got, want)
	}
}

// TestOverlapCannotTellByAnIdentityItCannotRead — a folder that cannot be
// looked at may be the other one, and so may one whose identity is not the
// same as itself, which is how Windows answers for one it cannot read once it
// is compared. Where the tree is the folder, the root is not there: the search
// for the root above the tree has nothing to look for then, and cannot answer
// in the place of the one under test.
func TestOverlapCannotTellByAnIdentityItCannotRead(t *testing.T) {
	denied := func(fs.FileInfo) (fs.FileInfo, error) { return nil, fs.ErrPermission }
	unlikeItself := func(info fs.FileInfo) (fs.FileInfo, error) { return struct{ fs.FileInfo }{info}, nil }
	for _, tc := range []struct {
		name, root, unread string // below the case's folder; the tree is "transcoded"
		answer             func(fs.FileInfo) (fs.FileInfo, error)
	}{
		{"the tree is denied", "gone", "transcoded", denied},
		{"a folder above the root is denied", "shelf/Music", "shelf", denied},
		{"the tree is unlike itself", "gone", "transcoded", unlikeItself},
		{"a folder above the root is unlike itself", "shelf/Music", "shelf", unlikeItself},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := fsutil.EvalSymlinksOrClean(t.TempDir()) // the search goes up a resolved path
			tree := mkdirAllUnder(t, base, "transcoded")
			mkdirAllUnder(t, base, "shelf/Music")
			root, unread := filepath.Join(base, filepath.FromSlash(tc.root)), filepath.Join(base, tc.unread)
			stat := func(p string) (fs.FileInfo, error) {
				info, err := os.Stat(p)
				if p == unread && err == nil {
					return tc.answer(info)
				}
				return info, err
			}
			got := LibraryLayout{Roots: []string{root}, DataDir: filepath.Join(base, "data")}.overlap([]string{tree}, stat)
			want := "cannot tell whether library root " + strconv.Quote(root) + " and the variants directory overlap, because " + strconv.Quote(unread)
			if !strings.Contains(got, want) {
				t.Errorf("overlap says %q, want %q", got, want)
			}
		})
	}
}

// TestALateOverlapRefusalKeepsItsStreak — the settings can change during a
// long walk, so the sweep asks again right before its unlinks, and a refusal
// there goes on with the streak an earlier tick began: what the tick's walk
// proved does not end it first.
func TestALateOverlapRefusalKeepsItsStreak(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcoded")
	o := newOverlapSweep(t, dir, filepath.Join(dir, "Music"))
	o.beforeUnlinksForTest = func() { o.layout.Roots = []string{filepath.Join(dir, "Music")} }
	rec := loggingtest.Record(t)

	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalLibraryRoot)
	first := o.Status()
	o.layout.Roots = nil
	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalLibraryRoot)

	if got := o.Status(); got != first {
		t.Errorf("the second tick's status is %+v, want the first's, %+v", got, first)
	}
	requireLinesSay(t, rec.Failures(), 1, "one refusal line for both ticks", "WARN orphan sidecar sweep: refusing to unlink")
	requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 0, "no line that the streak ended")
	requireLinesSay(t, rec.Lines(msgOrphanTickComplete), 2, "a summary for each tick", " refused=true")
}

// TestNoOrphanSweepUnlinksWhileTheSettingsFileCannotBeRead — a library folder
// that only the settings file names goes unseen while that file cannot be read
// (backlog B1669), so the sweep refuses, as a kind of its own and in the words
// of the error it is given: at its first question, before it lists the catalog,
// and at the one before its unlinks, where the refusal goes on with the streak.
// The layout that comes with the error overlaps nothing, so it is the error
// that refuses. The first tick the file can be read in sweeps as before.
func TestNoOrphanSweepUnlinksWhileTheSettingsFileCannotBeRead(t *testing.T) {
	base, unread := t.TempDir(), errors.New("a made-up cause")
	o := newOverlapSweep(t, filepath.Join(base, "transcoded"), filepath.Join(base, "Music"))
	rec := loggingtest.Record(t)

	o.unread, o.lister = unread, unaskedLister{t}
	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalSettingsFile)
	first := o.Status()
	requireLinesSay(t, rec.Failures(), 1, "the refusal", "WARN orphan sidecar sweep: refusing to unlink", "the settings file could not be read",
		"a library folder that only it names could go unseen", "a made-up cause", "nothing was unlinked")

	o.unread, o.lister = nil, o.catalog
	o.beforeUnlinksForTest = func() { o.unread = unread }
	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalSettingsFile)
	if got := o.Status(); got != first {
		t.Errorf("the second tick's status is %+v, want the first's, %+v", got, first)
	}
	requireLinesSay(t, rec.Failures(), 1, "one refusal line for both ticks")
	requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 0, "no line that the streak ended")
	requireLinesSay(t, rec.Lines(msgOrphanTickComplete), 2, "a summary for each tick", " refused=true", " unlinked=0")

	o.unread, o.beforeUnlinksForTest = nil, nil
	o.tick(context.Background())
	o.requireSwept(t)
	requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 1, "the streak's end", " ended=settingsFile")
}

// TestAnOverlapIsNamedWhileTheSettingsFileCannotBeRead — where both refuse, the
// folder is the kind and the reason, and the file a clause after it: whoever
// mends the file alone would leave the recordings where the sweep looks. The
// file mended and the folder no longer there, the streak ends.
func TestAnOverlapIsNamedWhileTheSettingsFileCannotBeRead(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "transcoded")
	inside := filepath.Join(dir, "Music")
	o := newOverlapSweep(t, dir, filepath.Join(base, "Music"), inside)
	o.unread = errors.New("the settings file could not be read (a made-up cause)")
	rec := loggingtest.Record(t)

	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalLibraryRoot)
	requireLinesSay(t, rec.Failures(), 1, "the refusal", "WARN orphan sidecar sweep: refusing to unlink", "library root "+strconv.Quote(inside),
		"; and the settings file could not be read (a made-up cause)", "nothing was unlinked")

	o.layout.Roots, o.unread = nil, nil
	o.tick(context.Background())
	o.requireSwept(t)
	requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 1, "the streak's end", " ended=libraryRoot")
}

// TestARefusalOfTheOtherKindIsSaidAtOnce — a settings file that cannot be read
// and a folder to move are different work, so a sweep that goes from one to the
// other, either way, says so in its next tick and not a day later, and its
// status is the new streak's, which starts at that tick. The second tick of a
// kind, an hour after the first, keeps the first one's start and says nothing
// more.
func TestARefusalOfTheOtherKindIsSaidAtOnce(t *testing.T) {
	for _, order := range [][]OrphanRefusalKind{
		{OrphanRefusalSettingsFile, OrphanRefusalLibraryRoot},
		{OrphanRefusalLibraryRoot, OrphanRefusalSettingsFile},
	} {
		t.Run(string(order[0])+" first", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // its clock moves in the case's sleeps alone
				base := t.TempDir()
				dir := filepath.Join(base, "transcoded")
				inside := filepath.Join(dir, "Music")
				o := newOverlapSweep(t, dir, filepath.Join(base, "Music"))
				reasons := map[OrphanRefusalKind]string{
					OrphanRefusalSettingsFile: "a made-up cause",
					OrphanRefusalLibraryRoot:  "library root " + strconv.Quote(inside),
				}
				rec := loggingtest.Record(t)

				said := 0
				for _, kind := range order {
					o.layout.Roots, o.unread = nil, nil
					if kind == OrphanRefusalLibraryRoot {
						o.layout.Roots = []string{inside}
					} else {
						o.unread = errors.New(reasons[kind])
					}
					start := time.Now()
					for range 2 {
						o.tick(context.Background())
						o.requireRefusal(t, kind)
						if since := o.Status().Since; !since.Equal(start) {
							t.Errorf("it refuses as %q since %v, want since the first such tick, %v", kind, since, start)
						}
						time.Sleep(time.Hour)
					}
					warned := rec.Failures()
					requireLinesSay(t, warned[said:], 1, "the refusal as "+string(kind), "WARN orphan sidecar sweep: refusing to unlink", reasons[kind])
					said = len(warned)
				}
				requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 0, "no line that the refusals ended")
			})
		})
	}
}

// TestAnOverlapRefusalEndsOnceTheFoldersAreApart — moving the library folder
// out is the refusal's own advice, and the next tick then sweeps and says the
// refusals ended, over a variants directory that holds nothing any more and a
// catalog with no row too.
func TestAnOverlapRefusalEndsOnceTheFoldersAreApart(t *testing.T) {
	for name, empty := range map[string]bool{"a rendition and an orphan stay": false, "nothing stays and no row": true} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dir, moved := filepath.Join(base, "transcoded"), filepath.Join(base, "Music")
			library := filepath.Join(dir, "Music")
			o := newOverlapSweep(t, dir, library, library)
			if empty { // the library's files alone; the first stands in for the orphan
				if err := os.RemoveAll(filepath.Dir(o.orphan)); err != nil {
					t.Fatal(err)
				}
				o.catalog.rows, o.kept, o.orphan = nil, o.kept[1:], o.kept[1]
			}
			rec := loggingtest.Record(t)

			o.tick(context.Background())
			o.requireRefusal(t, OrphanRefusalLibraryRoot)
			if err := os.Rename(library, moved); err != nil {
				t.Fatal(err)
			}
			o.layout.Roots = []string{moved}
			for i, p := range o.kept {
				o.kept[i] = strings.Replace(p, library, moved, 1)
			}
			o.tick(context.Background())
			o.requireSwept(t)
			requireLinesSay(t, rec.Lines(msgOrphanRefusalLifted), 1, "the streak's end", " ended=libraryRoot")
		})
	}
}

// TestTheLateOverlapQuestionIsAskedOfTheTreeTheSweepWalked — the unlinks go
// to the tree the walk visited, wherever the variants link leads by then, so
// a root in that tree refuses them once the link leads elsewhere.
func TestTheLateOverlapQuestionIsAskedOfTheTreeTheSweepWalked(t *testing.T) {
	base := t.TempDir()
	walked, elsewhere := mkdirAllUnder(t, base, "a"), mkdirAllUnder(t, base, "b")
	link := filepath.Join(base, "transcoded")
	if err := os.Symlink(walked, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	o := newOverlapSweep(t, walked, filepath.Join(walked, "Music"))
	o.outputDir = staticDir(link)
	o.catalog.rows = rowsNaming([]string{link + strings.TrimPrefix(o.kept[0], walked)})
	o.beforeUnlinksForTest = func() {
		o.layout.Roots = []string{filepath.Join(walked, "Music")}
		if err := errors.Join(os.Remove(link), os.Symlink(elsewhere, link)); err != nil {
			t.Fatalf("repoint the variants link: %v", err)
		}
	}

	o.tick(context.Background())
	o.requireRefusal(t, OrphanRefusalLibraryRoot)
}

// unaskedLister fails its test when the sweep lists the catalog.
type unaskedLister struct{ t *testing.T }

func (l unaskedLister) AllVariants(context.Context) ([]VariantSnapshot, error) {
	l.t.Error("the sweep listed the catalog before it asked about the overlap")
	return nil, nil
}

// TestTheOverlapIsAskedBeforeTheCatalogIsListed — the question costs a few
// lookups a root, the listing and the walk minutes.
func TestTheOverlapIsAskedBeforeTheCatalogIsListed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcoded")
	o := newOverlapSweep(t, dir, filepath.Join(dir, "Music"), filepath.Join(dir, "Music"))
	o.lister = unaskedLister{t}
	o.tick(context.Background())
}
