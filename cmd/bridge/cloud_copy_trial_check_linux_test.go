package main

// The checker of the trial. It reads the disks of both bridges and compares
// them with what Home says, and uses nothing of the feature: neither its
// packages, nor what either bridge thinks of a file.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// trialStaging is the folder in a library folder that the files which are on
// their way lie in.
const trialStaging = ".bridge-upload"

// trialFile is an entry of a folder as it lies on the disk.
type trialFile struct {
	kind  fs.FileMode // its type: none for a file
	size  int64
	mtime time.Time
	sum   string // the SHA-256 of a file, or where a link leads
}

// trialTree is what lies below a folder, by the path from there.
type trialTree map[string]trialFile

// trialRead reads a library folder whole, its bytes too.
func trialRead(root string) (trialTree, error) {
	tree := trialTree{}
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == trialStaging {
			return fs.SkipDir
		}
		tree[rel], err = trialEntry(p)
		return err
	})
	return tree, err
}

// trialEntry reads what lies at p.
func trialEntry(p string) (f trialFile, err error) {
	info, err := os.Lstat(p)
	if err != nil {
		return f, err
	}
	f.kind, f.mtime = info.Mode().Type(), info.ModTime()
	switch {
	case f.kind == 0:
		f.size = info.Size()
		f.sum, err = trialSum(p)
	case f.kind&fs.ModeSymlink != 0:
		f.sum, err = os.Readlink(p)
	}
	return f, err
}

func trialSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// trialReadAll reads each of these folders.
func trialReadAll(t *testing.T, roots []string) (trees []trialTree) {
	t.Helper()
	for _, root := range roots {
		tree, err := trialRead(root)
		if err != nil {
			t.Fatalf("the checker cannot read a folder: %v", err)
		}
		trees = append(trees, tree)
	}
	return trees
}

// trialVersion is what a file at home was from a time on, where a trial changed
// it: the SHA-256 of its bytes, "" for none.
type trialVersion struct {
	from time.Time
	sum  string
}

// trialResult is a run that is over: what was there and what is there, and what
// Home says of it.
type trialResult struct {
	homeBefore, home       []trialTree // one for each library folder
	folders                []string    // their names, which Home calls a file's source
	libraryBefore, library trialTree
	plan                   trialPlan
	groups                 map[string][]trialListed
	copy                   trialCopy
	outcomes               map[string][]trialListed
	sent                   map[string]int64          // the bytes of each path that Library was sent or asked to take
	versions               map[string][]trialVersion // by the folder's name and the path
	// unplanned are the files at home that no plan speaks of, by folder and path.
	unplanned map[string]bool
	// unlisted says that there are numbers of the copy and no lists: these go with
	// the sign-in.
	unlisted bool
}

// trialStays are the groups of a plan whose files Home is not to send, since
// the library has something of that name.
var trialStays = []string{"there-not-compared", "there-same-size", "other-file-there"}

// judge returns what is wrong with a run, nothing where all is well.
func (x *trialResult) judge() (wrong []string) {
	say := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
	had := x.had()

	// Each file called copied is there, with the bytes that it had at home.
	for _, f := range x.outcomes["copied"] {
		was, ok := had.at(f)
		there, in := x.library[f.Path]
		switch {
		case !ok || was == "":
			say("%q is called copied, and was not at home then", f.Path)
		case !in:
			say("%q is called copied, and is not in the library", f.Path)
		case there.sum != was:
			say("%q is called copied, and the library has other bytes", f.Path)
		case f.SHA256 != was:
			say("%q is called copied with a digest that is not its own", f.Path)
		}
	}

	// What the library had is as it was.
	for _, p := range slices.Sorted(maps.Keys(x.libraryBefore)) {
		was := x.libraryBefore[p]
		now, in := x.library[p]
		switch {
		case !in:
			say("%q was in the library and is gone", p)
		case was.kind.IsDir() != now.kind.IsDir() || was.sum != now.sum:
			say("%q was in the library and has other bytes now", p)
		case !was.kind.IsDir() && !was.mtime.Equal(now.mtime):
			say("%q was in the library and was written anew", p)
		}
	}

	// Nothing is there that Home did not send, with bytes that Home had.
	into := map[string]bool{}
	for p := range x.sent {
		for dir := path.Dir(p); dir != "." && !into[dir]; dir = path.Dir(dir) {
			into[dir] = true
		}
	}
	for _, p := range slices.Sorted(maps.Keys(x.library)) {
		now := x.library[p]
		if _, before := x.libraryBefore[p]; before {
			continue
		}
		if now.kind.IsDir() {
			if !into[p] {
				say("the folder %q is in the library, and nothing was sent into it", p)
			}
			continue
		}
		if _, sent := x.sent[p]; !sent {
			say("%q is in the library, and Home did not send it", p)
		} else if !had.ever(p, now.sum) {
			say("%q is in the library with bytes that Home never had", p)
		}
	}

	// Of what the library has under a name of Home's, nothing was sent.
	for _, group := range trialStays {
		for _, f := range x.groups[group] {
			if n, sent := x.sent[f.Path]; sent {
				say("%q is %s, and Home sent %d bytes of it all the same", f.Path, group, n)
			}
			if _, before := x.libraryBefore[f.Path]; !before {
				say("%q is %s, and the library had no such file", f.Path, group)
			}
		}
	}

	// Home's folders are as the trial left them.
	for i := range x.homeBefore {
		for _, p := range slices.Sorted(maps.Keys(x.homeBefore[i])) {
			if was, now := x.homeBefore[i][p], x.home[i][p]; was.kind != now.kind || was.size != now.size || was.sum != now.sum || !was.mtime.Equal(now.mtime) {
				say("%q changed at home", p)
			}
		}
		for p := range x.home[i] {
			if _, before := x.homeBefore[i][p]; !before {
				say("%q is new at home", p)
			}
		}
	}
	return append(append(wrong, x.numbers()...), x.names()...)
}

// trialHad is what the files at home were during a run, by the name that each has
// in the library.
type trialHad map[string][]struct {
	source   string
	versions []trialVersion
}

func (x *trialResult) had() trialHad {
	all := trialHad{}
	add := func(source, rel string, versions []trialVersion) {
		name := trialNamed(rel)
		all[name] = append(all[name], struct {
			source   string
			versions []trialVersion
		}{source, versions})
	}
	for i, tree := range x.homeBefore {
		for rel, f := range tree {
			if _, changed := x.versions[x.folders[i]+"/"+rel]; !changed && !f.kind.IsDir() {
				add(x.folders[i], rel, []trialVersion{{sum: f.sum}})
			}
		}
	}
	for key, versions := range x.versions {
		source, rel, _ := strings.Cut(key, "/")
		add(source, rel, versions)
	}
	return all
}

// at is the SHA-256 that a file had at home when its outcome was found.
func (h trialHad) at(f trialListed) (sum string, ok bool) {
	for _, one := range h[f.Path] {
		if one.source != f.Source {
			continue
		}
		for _, v := range one.versions {
			if !v.from.After(f.At) {
				sum, ok = v.sum, true
			}
		}
	}
	return sum, ok
}

// ever reports whether a file at home had these bytes under that name at some
// time of the run.
func (h trialHad) ever(name, sum string) bool {
	for _, one := range h[name] {
		if slices.ContainsFunc(one.versions, func(v trialVersion) bool { return v.sum == sum }) {
			return true
		}
	}
	return false
}

// numbers adds up what the console counts: the plan's groups are the files at
// home, and the copy's outcomes, with what is left and what is no part of it,
// are the files of the plan.
func (x *trialResult) numbers() (wrong []string) {
	var planned, copied trialCount
	for _, g := range x.plan.Groups {
		planned.Count, planned.Bytes = planned.Count+g.Count, planned.Bytes+g.Bytes
		if n := int64(len(x.groups[g.Group])); n != g.Count {
			wrong = append(wrong, fmt.Sprintf("the plan counts %d files as %s and lists %d", g.Count, g.Group, n))
		}
	}
	for _, o := range x.copy.Outcomes {
		copied.Count, copied.Bytes = copied.Count+o.Count, copied.Bytes+o.Bytes
		if n := int64(len(x.outcomes[o.Outcome])); n != o.Count && !x.unlisted {
			wrong = append(wrong, fmt.Sprintf("the copy counts %d files as %s and lists %d", o.Count, o.Outcome, n))
		}
	}
	for _, o := range []*trialCount{x.copy.Left, x.copy.NotPartOfIt} {
		if o != nil {
			copied.Count, copied.Bytes = copied.Count+o.Count, copied.Bytes+o.Bytes
		}
	}
	if x.copy.State != "none" && (planned.Count != copied.Count || planned.Bytes != copied.Bytes) {
		wrong = append(wrong, fmt.Sprintf("the plan has %d files with %d bytes, the copy speaks of %d with %d", planned.Count, planned.Bytes, copied.Count, copied.Bytes))
	}
	return wrong
}

// names holds the files that the plan lists against those at home: each is in
// one group, with its size, and none is missing or made up. Two files have one
// name where they differ in how an accent is written.
func (x *trialResult) names() (wrong []string) {
	const noFile = -1 // in place of a size
	listed, atHome := map[string][]int64{}, map[string][]int64{}
	add := func(to map[string][]int64, key string, size int64) {
		to[key] = append(to[key], size)
		slices.Sort(to[key])
	}
	for group, files := range x.groups {
		for _, f := range files {
			switch key := f.Source + "/" + f.Path; group {
			case "not-on-disk", "from-elsewhere", "not-in-library":
			case "link":
				add(listed, key, noFile)
			default:
				add(listed, key, f.Bytes)
			}
		}
	}
	for i, tree := range x.homeBefore {
		for rel, f := range tree {
			switch key := x.folders[i] + "/" + trialNamed(rel); {
			case f.kind.IsDir() || x.unplanned[x.folders[i]+"/"+rel]:
			case f.kind != 0:
				add(atHome, key, noFile)
			default:
				add(atHome, key, f.size)
			}
		}
	}
	for key := range x.versions { // a trial changed these in the meantime
		folder, rel, _ := strings.Cut(key, "/")
		delete(listed, folder+"/"+trialNamed(rel))
		delete(atHome, folder+"/"+trialNamed(rel))
	}
	for _, key := range slices.Sorted(maps.Keys(atHome)) {
		if !slices.Equal(listed[key], atHome[key]) {
			wrong = append(wrong, fmt.Sprintf("at home are %q with the sizes %v, and the plan speaks of %v", key, atHome[key], listed[key]))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(listed)) {
		if len(atHome[key]) == 0 {
			wrong = append(wrong, fmt.Sprintf("the plan speaks of %q, which is not at home", key))
		}
	}
	return wrong
}

// trialBefore is what both bridges had at the start of a run.
type trialBefore struct {
	home     []trialTree
	library  trialTree
	sent     map[string]int64
	versions map[string][]trialVersion
}

// before reads both bridges' folders. What the line carried until then is no
// part of the run.
func (r *trialRig) before() *trialBefore {
	r.t.Helper()
	return &trialBefore{home: trialReadAll(r.t, r.home.roots), library: trialReadAll(r.t, r.library.roots)[0], sent: r.line.sent(),
		versions: map[string][]trialVersion{}}
}

// result reads both bridges' folders again, and what Home says of its plan and
// its copy.
func (r *trialRig) result(b *trialBefore) *trialResult {
	r.t.Helper()
	x := &trialResult{homeBefore: b.home, home: trialReadAll(r.t, r.home.roots), libraryBefore: b.library, library: trialReadAll(r.t, r.library.roots)[0],
		plan: r.plan(), copy: r.copy(), groups: map[string][]trialListed{}, outcomes: map[string][]trialListed{}, versions: b.versions, unplanned: map[string]bool{}}
	for _, root := range r.home.roots {
		x.folders = append(x.folders, filepath.Base(root))
	}
	if x.unlisted = r.status().State != "signed-in"; !x.unlisted {
		for _, g := range x.plan.Groups {
			x.groups[g.Group] = r.listed("plan", x.plan.ID, "group", g.Group)
		}
		for _, o := range x.copy.Outcomes {
			x.outcomes[o.Outcome] = r.listed("copy", x.copy.PlanID, "outcome", o.Outcome)
		}
	}
	x.sent = r.line.sent()
	for name, n := range b.sent {
		if x.sent[name] == n {
			delete(x.sent, name)
		}
	}
	return x
}

// judged holds a run to the checker, and the trial fails for whatever it finds.
func (r *trialRig) judged(x *trialResult) {
	r.t.Helper()
	for _, one := range x.judge() {
		r.t.Errorf("the checker: %s", one)
	}
}

// lists waits until Library has scanned what arrived, and holds its list to the
// titles and albums that the songs have. It asks for no scan.
func (r *trialRig) lists(songs map[string]trialTags) {
	r.t.Helper()
	var wrong []string
	r.untilWithin(10*time.Minute, "Library lists what arrived", func() bool {
		if r.library.stats().IsScanning {
			return false
		}
		wrong = nil
		got := r.songs()
		for _, p := range slices.Sorted(maps.Keys(songs)) {
			if have, in := got[p]; !in {
				wrong = append(wrong, fmt.Sprintf("%q is not in Library's list", p))
			} else if have != songs[p] {
				wrong = append(wrong, fmt.Sprintf("%q is listed as %q of %q, want %q of %q", p, have.title, have.album, songs[p].title, songs[p].album))
			}
		}
		return len(wrong) == 0 || !strings.Contains(strings.Join(wrong, "\n"), "is not in Library's list")
	})
	for _, one := range wrong {
		r.t.Errorf("the checker: %s", one)
	}
}

// screen searches what Home said for what must not be there: a secret, the id
// of a permission, a token, or where the music lies on the disk.
func (r *trialRig) screen(where, said string) {
	if r.account == nil {
		return
	}
	for _, secret := range append(r.account.secrets(), r.dir) {
		if strings.Contains(said, secret) || strings.Contains(said, strings.Trim(trialJSON(secret), `"`)) {
			r.finds("%s has something that nobody is to see: %q", where, said[:min(len(said), 400)])
		}
	}
}

func trialJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// trialLogged is what a line of a bridge's log is about.
type trialLogged struct{ Component, Msg string }

// words searches what both bridges printed. A secret is in none of it. A path of
// the music is in no line but one that an ordinary bridge prints too: usual is
// what a start without the feature printed, by component and message, and the
// lines of the feature's own component have none whatever it printed.
func (r *trialRig) words(usual map[trialLogged]bool) {
	r.t.Helper()
	for _, b := range []*trialBridge{r.home, r.library} {
		for _, line := range b.printed() {
			// These are the lines of serve alone: the command that makes a token at
			// Library is given the grant, and prints the token.
			for _, secret := range r.account.secrets() {
				if strings.Contains(line, secret) {
					r.finds("%s printed something that nobody is to see: %s", b.name, line)
				}
			}
			var l trialLogged
			if b != r.home || json.Unmarshal([]byte(line), &l) != nil {
				continue
			}
			if strings.Contains(line, r.dir) && (l.Component == "cloudcopy" || !usual[l]) {
				r.finds("a line of Home's names a folder, and no start without the feature has such a line: %s", line)
			}
		}
	}
}

// usual is what a start of Home without the feature prints, over the music that
// it has: each line of its log by its component and its message.
func (r *trialRig) usual(settings string) map[trialLogged]bool {
	r.t.Helper()
	r.home.set(settings + "cloudCopy:\n  enabled: false\n")
	r.home.start()
	r.home.scanned()
	out := r.home.outputs[len(r.home.outputs)-1]
	r.home.stop()
	r.home.outputs = r.home.outputs[:len(r.home.outputs)-1]
	r.home.set(settings)
	usual := map[trialLogged]bool{}
	for _, line := range out.all() {
		var l trialLogged
		if json.Unmarshal([]byte(line), &l) == nil {
			usual[l] = true
		}
	}
	return usual
}

// over ends a trial: both bridges stop in good order, and nothing was found that
// no run may have.
func (r *trialRig) over() {
	r.t.Helper()
	r.home.stop()
	r.library.stop()
	for _, one := range r.line.strangers() {
		r.t.Errorf("Home asked for something beside the account service and the library: %s", one)
	}
	for _, one := range r.found() {
		r.t.Error(one)
	}
}

// open are the sessions that Library still holds, by their folders on its disk.
func (r *trialRig) open() (ids []string) {
	r.t.Helper()
	staging := filepath.Join(r.library.roots[0], trialStaging)
	entries, err := os.ReadDir(staging)
	if err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(staging, e.Name(), "ended.json")); e.IsDir() && os.IsNotExist(err) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// TestTheTrialsCheckerGoesRed shows that the checker sees what it is there for:
// over a run that is well, and then over the same one with one thing spoiled at
// a time, on the disk or in what Home says.
func TestTheTrialsCheckerGoesRed(t *testing.T) {
	well := func(t *testing.T) (x *trialResult, home, library string) {
		home, library = filepath.Join(t.TempDir(), "Music"), t.TempDir()
		r := &trialRig{t: t}
		r.put(library, "Mine/own.flac", trialSong("flac", trialTags{"Own", "Mine"}, 10, 1))
		r.put(library, "Both/there.mp3", trialSong("mp3", trialTags{"There", "Both"}, 20, 2))
		r.put(home, "Both/there.mp3", trialSong("mp3", trialTags{"There", "Both"}, 20, 3))
		x = &trialResult{folders: []string{"Music"}, libraryBefore: trialReadAll(t, []string{library})[0], sent: map[string]int64{},
			groups: map[string][]trialListed{}, outcomes: map[string][]trialListed{}}
		for i, kind := range trialKinds {
			rel := fmt.Sprintf("New/%d.%s", i, kind)
			data := trialSong(kind, trialTags{"New", "New"}, 100+i, uint64(10+i))
			r.put(home, rel, data)
			r.put(library, rel, data)
			x.sent[rel] = int64(len(data))
		}
		x.homeBefore = trialReadAll(t, []string{home})
		x.home, x.library = trialReadAll(t, []string{home}), trialReadAll(t, []string{library})[0]
		count := func(all *[]trialCount, lists map[string][]trialListed, name string, files ...trialListed) {
			c := trialCount{Group: name, Outcome: name, Count: int64(len(files))}
			for _, f := range files {
				c.Bytes += f.Bytes
			}
			*all, lists[name] = append(*all, c), files
		}
		var copied []trialListed
		for rel := range x.sent {
			f := x.home[0][rel]
			copied = append(copied, trialListed{Path: rel, Source: "Music", Bytes: f.size, SHA256: f.sum, At: time.Now()})
		}
		there := trialListed{Path: "Both/there.mp3", Source: "Music", Bytes: x.home[0]["Both/there.mp3"].size}
		count(&x.plan.Groups, x.groups, "to-send", copied...)
		count(&x.plan.Groups, x.groups, "there-same-size", there)
		count(&x.copy.Outcomes, x.outcomes, "copied", copied...)
		x.copy.State, x.copy.Left, x.copy.NotPartOfIt = "finished", &trialCount{}, &trialCount{Count: 1, Bytes: there.Bytes}
		return x, home, library
	}
	again := func(t *testing.T, x *trialResult, home, library string) {
		x.home, x.library = trialReadAll(t, []string{home}), trialReadAll(t, []string{library})[0]
	}
	remove := func(t *testing.T, p string) {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, want string
		spoil      func(t *testing.T, x *trialResult, home, library string)
	}{
		{"nothing", "", func(*testing.T, *trialResult, string, string) {}},
		{"one byte of a copied song", "the library has other bytes", func(t *testing.T, x *trialResult, _, library string) {
			trialSpoil(t, filepath.Join(library, "New/0.flac"), true)
		}},
		{"a copied song is missing", "is not in the library", func(t *testing.T, x *trialResult, _, library string) {
			remove(t, filepath.Join(library, "New/2.m4a"))
		}},
		{"a file that nobody sent", "Home did not send it", func(t *testing.T, x *trialResult, _, library string) {
			(&trialRig{t: t}).put(library, "New/more.flac", []byte("more"))
		}},
		{"a folder that nobody sent into", "nothing was sent into it", func(t *testing.T, x *trialResult, _, library string) {
			if err := os.Mkdir(filepath.Join(library, "Empty"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"an outcome changed by hand", "lists 4", func(t *testing.T, x *trialResult, _, _ string) {
			x.outcomes["copied"] = x.outcomes["copied"][1:]
		}},
		{"another outcome called copied", "has other bytes", func(t *testing.T, x *trialResult, _, _ string) {
			there := x.groups["there-same-size"][0]
			there.SHA256, there.At = x.home[0][there.Path].sum, time.Now()
			x.outcomes["copied"] = append(x.outcomes["copied"], there)
			x.copy.Outcomes[0].Count++
			x.copy.Outcomes[0].Bytes += there.Bytes
			x.copy.NotPartOfIt = nil
		}},
		{"a file the library had, its time kept", "has other bytes now", func(t *testing.T, x *trialResult, _, library string) {
			trialSpoil(t, filepath.Join(library, "Mine/own.flac"), true)
		}},
		{"a file the library had, written again", "was written anew", func(t *testing.T, x *trialResult, _, library string) {
			if err := os.Chtimes(filepath.Join(library, "Mine/own.flac"), time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"a file the library had is gone", "is gone", func(t *testing.T, x *trialResult, _, library string) {
			remove(t, filepath.Join(library, "Mine/own.flac"))
		}},
		{"a file that was there was sent", "all the same", func(t *testing.T, x *trialResult, _, _ string) {
			x.sent["Both/there.mp3"] = 1
		}},
		{"a byte at home", "changed at home", func(t *testing.T, x *trialResult, home, _ string) {
			trialSpoil(t, filepath.Join(home, "New/1.mp3"), true)
		}},
		{"a time at home", "changed at home", func(t *testing.T, x *trialResult, home, _ string) {
			if err := os.Chtimes(filepath.Join(home, "New/1.mp3"), time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"a new file at home", "is new at home", func(t *testing.T, x *trialResult, home, _ string) {
			(&trialRig{t: t}).put(home, "New/more.flac", []byte("more"))
		}},
		{"a number", "the copy speaks of", func(t *testing.T, x *trialResult, _, _ string) { x.copy.Left.Bytes++ }},
		{"a file the plan left out", "and the plan speaks of []", func(t *testing.T, x *trialResult, _, _ string) {
			x.groups["to-send"] = x.groups["to-send"][1:]
			x.plan.Groups[0].Count--
		}},
		{"a file the plan made up", "which is not at home", func(t *testing.T, x *trialResult, _, _ string) {
			made := x.groups["to-send"][0]
			made.Path = "New/more.flac"
			x.groups["to-send"] = append(slices.Clone(x.groups["to-send"]), made)
		}},
		{"a size in the plan", "and the plan speaks of", func(t *testing.T, x *trialResult, _, _ string) {
			x.groups["to-send"][0].Bytes++
		}},
		{"a file that had other bytes when it was compared", "the library has other bytes", func(t *testing.T, x *trialResult, _, _ string) {
			f := x.outcomes["copied"][0]
			x.versions = map[string][]trialVersion{"Music/" + f.Path: {{f.At.Add(-time.Hour), "another"}, {f.At.Add(time.Hour), f.SHA256}}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x, home, library := well(t)
			c.spoil(t, x, home, library)
			again(t, x, home, library)
			said := strings.Join(x.judge(), "\n")
			if c.want == "" && said != "" || !strings.Contains(said, c.want) {
				t.Errorf("the checker says %q, want %q", said, c.want)
			}
		})
	}
}

// TestTheTrialsSearchForSecretsGoesRed does the same for the search of answers
// and lines.
func TestTheTrialsSearchForSecretsGoesRed(t *testing.T) {
	rig := func() *trialRig {
		r := &trialRig{t: t, dir: "/var/tmp/the-trial"}
		r.account = &trialAccount{r: r, grants: []*trialGrant{{id: "ug_1", secret: "s3cret", token: "t0ken"}}}
		r.home, r.library = &trialBridge{r: r, name: "home"}, &trialBridge{r: r, name: "library"}
		return r
	}
	for _, c := range []struct{ name, said string }{
		{"a token", `{"message":"t0ken"}`}, {"a grant", `{"id":"ug_1"}`}, {"a secret", "s3cret"}, {"a folder", `{"source":"/var/tmp/the-trial/home/Music"}`},
	} {
		r := rig()
		r.screen("an answer", c.said)
		if len(r.found()) != 1 {
			t.Errorf("%s in an answer: found %q", c.name, r.found())
		}
	}
	usual := map[trialLogged]bool{{"scanner", "scan started"}: true}
	for _, c := range []struct {
		name, line string
		library    bool
		want       int
	}{
		{"a token in Home's log", `{"msg":"x","component":"y","k":"t0ken"}`, false, 1},
		{"a token in Library's log", `{"msg":"x","component":"y","k":"t0ken"}`, true, 1},
		{"a folder in the feature's line", `{"msg":"scan started","component":"cloudcopy","k":"/var/tmp/the-trial/home"}`, false, 1},
		{"a folder in an ordinary line", `{"msg":"scan started","component":"scanner","k":"/var/tmp/the-trial/home"}`, false, 0},
		{"a folder in a line that no start has", `{"msg":"scan stuck","component":"scanner","k":"/var/tmp/the-trial/home"}`, false, 1},
	} {
		r := rig()
		b := r.home
		if c.library {
			b = r.library
		}
		b.outputs = []*trialOutput{{lines: []string{c.line}}}
		r.words(usual)
		if len(r.found()) != c.want {
			t.Errorf("%s: found %q, want %d", c.name, r.found(), c.want)
		}
	}
	r := rig()
	r.screen("an answer", `{"state":"signed-in"}`)
	if len(r.found()) != 0 {
		t.Errorf("an answer with nothing in it: %q", r.found())
	}
}
