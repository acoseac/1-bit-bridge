package main

// What changes at home while the trial's bridge is at it: the line holds a
// request of a plan or of a copy, and meanwhile a file grows, is another one or
// is gone, or a whole folder is.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// trialMoment is when a change falls: while the line holds the next request of a
// class, or the answer to it. Of the pieces it is the first one of a file, so
// that the rest of that file is read after the change.
type trialMoment struct {
	name   string
	inPlan bool // in the making of a plan, and not in its copy
	class  string
	answer bool
}

var trialMoments = []trialMoment{
	{"before a plan has listed it", true, "capacity", false},
	{"once a plan has listed it", true, "check", false},
	{"before a copy has read it", false, "check", false},
	{"once a copy has read it", false, "create", false},
	{"while it is sent", false, "chunk", false},
	{"once the library has it", false, "commit", true},
}

// holds has the line hold that request.
func (at trialMoment) holds(r *trialRig, file string) *trialGate {
	gate := newTrialGate()
	f := trialFault{on: r.line.trialOn(at.class, 1), ask: gate.hold}
	if at.class == "chunk" {
		f.on = func(a *trialAsk) bool { return a.Class == "chunk" && a.Name == file && a.Offset == 0 }
	}
	if at.answer {
		f.ask, f.answer = nil, gate.hold
	}
	r.line.fault(f)
	return gate
}

// trialChanges is what becomes of a file. Every run has a song for each.
var trialChanges = []struct {
	name string
	// change does it to the file at p, and answers where that is then, "" for
	// nowhere.
	change func(t *testing.T, p string) string
	// What a copy says of the file: by a plan that was made after the change, where
	// that has the file to send; where it had not read the file yet; and where it
	// had.
	anew, early, late string
}{
	{"grows", func(t *testing.T, p string) string {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write(trialNoise(10_000, 1))
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
		return p
	}, "copied", "changed", "changed"},
	{"is cut short", func(t *testing.T, p string) string {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, info.Size()-10_000); err != nil {
			t.Fatal(err)
		}
		return p
	}, "copied", "changed", "changed"},
	{"is another one", func(t *testing.T, p string) string { return trialAnother(t, p, false) }, "copied", "changed", "changed"},
	// These two look as before to whoever goes by the size and the time. What is
	// read after the change is what is copied.
	{"is another one of that size and time", func(t *testing.T, p string) string { return trialAnother(t, p, true) }, "copied", "copied", "changed"},
	{"has another byte and its old time", func(t *testing.T, p string) string {
		trialSpoil(t, p, true)
		return p
	}, "copied", "copied", "changed"},
	{"has another name", func(t *testing.T, p string) string {
		to := filepath.Join(filepath.Dir(p), "named anew.wav")
		if err := os.Rename(p, to); err != nil {
			t.Fatal(err)
		}
		return to
	}, "copied", "unreadable", "unreadable"},
	{"is gone", func(t *testing.T, p string) string {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		return ""
	}, "", "unreadable", "unreadable"},
	{"is closed to everybody", func(t *testing.T, p string) string {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		return p
	}, "", "unreadable", "unreadable"},
}

// trialAnother puts a file with the size of the one at p and other bytes in its
// place, as a program does that writes beside a file and renames.
func trialAnother(t *testing.T, p string, keepTime bool) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(data) / 2; i < len(data); i++ {
		data[i] ^= 0x55
	}
	at := time.Now().Add(-time.Minute)
	if keepTime {
		at = info.ModTime()
	}
	beside := p + ".new"
	if err := os.WriteFile(beside, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chtimes(beside, at, at), os.Rename(beside, p)); err != nil {
		t.Fatal(err)
	}
	return p
}

// trialFilesChange has every change fall at one moment, each on a song of its
// own. Then it has Home look at everything anew and copy what there is to copy.
func trialFilesChange(at trialMoment) func(*testing.T, string) {
	return func(t *testing.T, program string) {
		trialNotRoot(t)
		r := newTrialRig(t, program, trialOptions{upload: "  chunkBytes: 65536\n"})
		music := r.home.roots[0]
		tags := map[string]trialTags{}
		song := func(i int, name string) string {
			rel := fmt.Sprintf("Ada/Changes/%02d %s.wav", i, name)
			tags[rel] = trialTags{title: name, album: "Changes"}
			r.put(music, rel, trialSong("wav", tags[rel], 200<<10, uint64(i)))
			return rel
		}
		want := map[string]string{song(0, "stays"): "copied"}
		rels := make([]string, len(trialChanges))
		for i, c := range trialChanges {
			rels[i] = song(i+1, c.name)
		}
		usual := r.usual("libraryName: Home\n")
		r.start()
		r.signIn()

		b := r.before()
		change := func(i int) {
			c, rel, was := trialChanges[i], rels[i], b.home[0][rels[i]]
			from := time.Now()
			now := c.change(t, filepath.Join(music, rel))
			delete(b.home[0], rel)
			b.versions["Music/"+rel] = []trialVersion{{sum: was.sum}, {from: from}}
			if now != "" {
				to, err := filepath.Rel(music, now)
				if err != nil {
					t.Fatal(err)
				}
				f, err := trialEntry(now)
				if errors.Is(err, fs.ErrPermission) {
					f, err = was, nil // it is closed, and has the bytes that it had
				}
				if err != nil {
					t.Fatal(err)
				}
				key := "Music/" + to
				if to != rel {
					b.versions[key] = []trialVersion{{}}
				}
				b.home[0][to], b.versions[key] = f, append(b.versions[key], trialVersion{from, f.sum})
				tags[to] = tags[rel]
				rel = to
			}
			dir, err := trialEntry(filepath.Join(music, path.Dir(rels[i])))
			if err != nil {
				t.Fatal(err)
			}
			b.home[0][path.Dir(rels[i])] = dir
			switch {
			case at.class == "capacity":
				want[rel] = c.anew
			case at.class == "check":
				want[rels[i]] = c.early
			default:
				want[rels[i]] = c.late
			}
		}

		began := time.Now()
		var p trialPlan
		if !at.inPlan {
			p = r.makePlan()
		}
		gates := []*trialGate{}
		for _, rel := range rels {
			if at.class == "chunk" || len(gates) == 0 {
				gates = append(gates, at.holds(r, rel))
			}
		}
		if at.inPlan {
			r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
		} else {
			r.startCopy(p)
		}
		for i := range rels {
			gate := gates[min(i, len(gates)-1)]
			r.until(at.name, gate.reached)
			change(i)
			if len(gates) > 1 || i == len(rels)-1 {
				gate.letGo()
			}
		}
		if at.inPlan {
			r.startCopy(r.planned())
		}
		c := r.ends(trialWait, "finished", "paused", "stopped")
		if err := os.Chmod(filepath.Join(music, rels[len(rels)-1]), 0o644); err != nil {
			t.Fatal(err)
		}
		x := r.result(b)
		maps.DeleteFunc(want, func(_, outcome string) bool { return outcome == "" })
		if got := x.became(); c.State != "finished" || !maps.Equal(got, want) {
			t.Errorf("a change %s: the copy is %s %s with %v, want %v\n%s", at.name, c.State, c.Reason, got, want, r.story())
		}
		r.judged(x)
		t.Logf("a change %s: %v %v, and %d of the songs are in Library, after %v", at.name, trialCounts(x.plan.Groups), trialCounts(c.Outcomes),
			len(trialFiles(x.library)), time.Since(began).Round(time.Millisecond))

		// What was left behind is copied the next time. Where Library took a file as it
		// was before, it keeps that one.
		b, want = r.before(), map[string]string{}
		for rel, f := range trialFiles(b.home[0]) {
			if there, in := b.library[rel]; !in || there.sum == f.sum {
				want[rel] = "copied"
			}
		}
		r.startCopy(r.makePlan())
		c = r.ends(trialWait, "finished", "paused", "stopped")
		x = r.result(b)
		got := x.became()
		maps.DeleteFunc(got, func(_, outcome string) bool { return outcome == "other" })
		if c.State != "finished" || !maps.Equal(got, want) {
			t.Errorf("after a change %s, the next copy is %s %s with %v, want %v\n%s", at.name, c.State, c.Reason, got, want, r.story())
		}
		r.judged(x)
		t.Logf("after a change %s, the next copy: %v %v", at.name, trialCounts(x.plan.Groups), trialCounts(c.Outcomes))
		for rel := range tags {
			if _, in := x.library[rel]; !in {
				delete(tags, rel)
			}
		}
		r.lists(tags)
		r.words(usual)
		r.over()
	}
}

// became is what a copy says of each file, by its path.
func (x *trialResult) became() map[string]string {
	all := map[string]string{}
	for outcome, files := range x.outcomes {
		for _, f := range files {
			all[f.Path] = outcome
		}
	}
	return all
}

// trialFiles is a tree without its folders.
func trialFiles(tree trialTree) trialTree {
	files := maps.Clone(tree)
	maps.DeleteFunc(files, func(_ string, f trialFile) bool { return f.kind.IsDir() })
	return files
}

// trialNotRoot fails a trial that closes a file to everybody, and is run by the
// one user for whom no file is.
func trialNotRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("run this trial as another user than root, who may read every file")
	}
}

// trialFolderChange is what becomes of a folder, and comes back.
type trialFolderChange struct {
	name        string
	goes, comes func(t *testing.T, music, album string)
	// Why a plan stops that has not listed the folder, and why a copy pauses whose
	// files are in it: at first, and then when it is resumed and the folder is as
	// before. "" where the copy goes on.
	plan, copy, again string
}

var trialFolderChanges = []trialFolderChange{
	{"an album that nobody may read", func(t *testing.T, music, album string) {
		if err := os.Chmod(filepath.Join(music, album), 0); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T, music, album string) {
		if err := os.Chmod(filepath.Join(music, album), 0o755); err != nil {
			t.Fatal(err)
		}
	}, "folder-unreadable", "", ""},
	{"a library folder that goes away", trialGoesAway, trialComesBack, "source-away", "source-away", "source-away"},
	{"a library folder that is empty for a while", func(t *testing.T, music, album string) {
		trialGoesAway(t, music, album)
		if err := os.Mkdir(music, 0o755); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T, music, album string) {
		if err := os.Remove(music); err != nil {
			t.Fatal(err)
		}
		trialComesBack(t, music, album)
	}, "source-empty", "source-changed", "source-empty"},
	// A disk that was copied onto another one: each file has its time, and is
	// another file for the system.
	{"a library folder that comes back from another disk", trialGoesAway, func(t *testing.T, music, _ string) {
		from := music + ".away"
		if err := os.CopyFS(music, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
		if err := filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			return os.Chtimes(music+strings.TrimPrefix(p, from), info.ModTime(), info.ModTime())
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(from); err != nil {
			t.Fatal(err)
		}
	}, "source-away", "source-away", "source-away"},
}

func trialGoesAway(t *testing.T, music, _ string) {
	t.Helper()
	if err := os.Rename(music, music+".away"); err != nil {
		t.Fatal(err)
	}
}

func trialComesBack(t *testing.T, music, _ string) {
	t.Helper()
	if err := os.Rename(music+".away", music); err != nil {
		t.Fatal(err)
	}
}

// trialFolderChanged has a folder change at each moment, one after the other on
// one pair of bridges, and has everything copied once the folder is back.
func trialFolderChanged(k trialFolderChange) func(*testing.T, string) {
	return func(t *testing.T, program string) {
		trialNotRoot(t)
		r := newTrialRig(t, program, trialOptions{homeFolders: 2, upload: "  chunkBytes: 65536\n"})
		music := r.home.roots[0]
		songs := r.album(music, "Ada/Album 0", 5, 100<<10, 0)
		maps.Copy(songs, r.album(r.home.roots[1], "Bea/Another folder", 5, 100<<10, 1))
		usual := r.usual("libraryName: Home\n")
		r.start()
		r.signIn()
		for i, at := range trialMoments {
			began := time.Now()
			album := fmt.Sprintf("Ada/Album %d", i+1)
			maps.Copy(songs, r.album(music, album, 4, 200<<10, uint64(i+2)))
			b := r.before()
			var p trialPlan
			if !at.inPlan {
				p = r.makePlan()
			}
			gate := at.holds(r, album+"/02.mp3")
			if at.inPlan {
				r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
			} else {
				r.startCopy(p)
			}
			r.until(at.name, gate.reached)
			k.goes(t, music, album)
			gate.letGo()

			why, folder, said := k.copy, "Music", []string{}
			switch at.class {
			case "capacity":
				r.untilWithin(trialWait, "the plan is over", func() bool { p = r.plan(); return p.State != "making" })
				if k.copy == "" {
					folder += "/" + album
				}
				if p.State != "stopped" || p.Reason != k.plan || p.Folder != folder || p.Message == "" || p.Next == "" {
					t.Errorf("%s, %s: the plan is %s %s for %q, want it stopped for %s in %q", k.name, at.name, p.State, p.Reason, p.Folder, k.plan, folder)
				}
				said = append(said, p.Message)
				k.comes(t, music, album)
				r.startCopy(r.makePlan())
				why = ""
			case "check":
				if at.inPlan {
					r.startCopy(r.planned())
					why = k.again
				}
			}
			c := r.ends(trialWait, "finished", "paused", "stopped")
			paused := func(why string) {
				t.Helper()
				if c.State != "paused" || c.Reason != why || c.Folder != folder || c.Message == "" || c.Next == "" {
					t.Fatalf("%s, %s: the copy is %s %s for %q, want it paused for %s in %q\n%s", k.name, at.name, c.State, c.Reason, c.Folder, why, folder, r.story())
				}
				said = append(said, c.Message)
			}
			if why != "" {
				paused(why)
				r.onCopy("resume", http.StatusAccepted)
				c = r.ends(trialWait, "finished", "paused", "stopped")
				paused(k.again)
				k.comes(t, music, album)
				r.onCopy("resume", http.StatusAccepted)
				c = r.ends(trialWait, "finished", "paused", "stopped")
			} else if at.class != "capacity" { // the copy went on without the album
				k.comes(t, music, album)
				if got := trialCounts(c.Outcomes); c.State != "finished" || got["unreadable"] != 4 || got["copied"] != int64(len(songs)-4) {
					t.Errorf("%s, %s: the copy is %s %s with %v, want four files that could not be read", k.name, at.name, c.State, c.Reason, got)
				}
				r.judged(r.result(b))
				b = r.before()
				r.startCopy(r.makePlan())
				c = r.ends(trialWait, "finished", "paused", "stopped")
			}
			if got := trialCounts(c.Outcomes); c.State != "finished" || got["copied"] != int64(len(songs)) || len(got) != 1 {
				t.Errorf("%s, %s, and then the copy is %s %s with %v, want %d songs copied\n%s", k.name, at.name, c.State, c.Reason, got, len(songs), r.story())
			}
			x := r.result(b)
			r.judged(x)
			twice := int64(0)
			for name, n := range x.sent {
				twice += n - x.library[name].size
			}
			t.Logf("%s, %s: %q, and then everything was copied, with %d bytes sent twice, after %v", k.name, at.name, said, twice, time.Since(began).Round(time.Millisecond))
		}
		r.lists(songs)
		r.words(usual)
		r.over()
	}
}
