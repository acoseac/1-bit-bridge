package main

// The sizes of the trial: files at the edges of what goes over the line in one
// piece and of what a library takes, and one that is larger than 32 bits count.

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// trialEdges has files of no byte, of one, and of sizes around one piece and
// around the most that Library takes.
func trialEdges(t *testing.T, program string) {
	const piece, most = 4 << 20, 9 << 20 // the pieces are as long as a library has them without a setting
	r := newTrialRig(t, program, trialOptions{upload: fmt.Sprintf("  maxFileBytes: %d\n", most)})
	music := r.home.roots[0]
	songs, pieces := map[string]trialTags{}, map[string]int64{}
	for i, one := range []struct {
		name string
		size int
	}{
		{"a byte less than a piece", piece - 1}, {"one piece", piece}, {"a byte more than a piece", piece + 1},
		{"two pieces", 2 * piece}, {"as much as it takes", most}, {"a byte more than it takes", most + 1},
	} {
		rel, tags := "Ada/Sizes/"+one.name+".wav", trialTags{one.name, "Sizes"}
		r.put(music, rel, trialSized(tags, one.size, uint64(i)))
		if one.size <= most {
			songs[rel], pieces[rel] = tags, int64((one.size+piece-1)/piece)
		}
	}
	r.put(music, "Ada/Sizes/nothing.flac", nil)
	r.put(music, "Ada/Sizes/booklet.pdf", []byte{1})
	pieces["Ada/Sizes/booklet.pdf"] = 1
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	before := r.before()
	began := time.Now()
	p := r.makePlan()
	if got, want := trialCounts(p.Groups), map[string]int64{"to-send": 6, "empty": 1, "too-large": 1}; !maps.Equal(got, want) {
		t.Errorf("the plan has %v, want %v", got, want)
	}
	r.startCopy(p)
	c := r.ends(trialWait, "finished", "paused", "stopped")
	if got, want := trialCounts(c.Outcomes), map[string]int64{"copied": 6}; c.State != "finished" || !maps.Equal(got, want) {
		t.Errorf("the copy is %s %s with %v, want %v\n%s", c.State, c.Reason, got, want, r.story())
	}
	got, longest := map[string]int64{}, int64(0)
	for _, a := range r.line.asked("chunk") {
		got[a.Name]++
		longest = max(longest, a.Length)
	}
	if !maps.Equal(got, pieces) || longest != piece {
		t.Errorf("the files went in %v pieces of %d bytes at most, want %v of %d", got, longest, pieces, piece)
	}
	x := r.result(before)
	for _, g := range x.plan.Groups {
		if g.Group != "to-send" && g.Count > 0 {
			t.Logf("%s: %s", g.Group, g.Message)
		}
	}
	r.judged(x)
	t.Logf("%d files, in %v", len(pieces), time.Since(began).Round(time.Millisecond))
	r.lists(songs)
	r.words(usual)
	r.over()
}

// trialFiveGigabytes copies one file of 5 GB, and kills Home once 4 GiB of it are
// there. Neither bridge needs more memory for it than for small songs.
func trialFiveGigabytes(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{})
	var disk syscall.Statfs_t
	if err := syscall.Statfs(r.dir, &disk); err != nil {
		t.Fatal(err)
	}
	if free := int64(disk.Bavail) * int64(disk.Bsize); free < 30e9 {
		t.Skipf("the disk has %d MB free, and this trial wants 30 GB", free/1e6)
	}
	music := r.home.roots[0]
	songs := r.album(music, "Ada/Small", 20, 5<<20, 1)
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	r.startCopy(r.makePlan())
	if c := r.ends(trialWait, "finished", "paused", "stopped"); c.State != "finished" {
		t.Fatalf("the copy of small songs is %s %s\n%s", c.State, c.Reason, r.story())
	}
	home, library := r.home.peak(), r.library.peak()

	const name = "Ada/Large/01.dsf"
	songs[name] = trialTags{"A long one", "Large"}
	size := r.sparse(music, name, songs[name], 5e9)
	before := r.before()
	began := time.Now()
	p := r.makePlan()
	planned := time.Since(began)
	gate := newTrialGate()
	r.line.fault(trialFault{on: func(a *trialAsk) bool { return a.Class == "chunk" && a.Offset > 1<<32 }, ask: gate.hold})
	r.startCopy(p)
	r.untilWithin(time.Hour, "4 GiB of the file are there", gate.reached)
	there := time.Since(began)
	r.home.kill()
	gate.letGo()
	r.home.start()
	c := r.ends(time.Hour, "finished", "paused", "stopped")
	if got, want := trialCounts(c.Outcomes), map[string]int64{"copied": int64(len(songs))}; c.State != "finished" || !maps.Equal(got, want) {
		t.Errorf("the copy is %s %s with %v, want %v\n%s", c.State, c.Reason, got, want, r.story())
	}
	took := time.Since(began)
	x := r.result(before)
	r.judged(x)
	twice := x.sent[name] - size
	if twice < 0 || twice > 4<<20 {
		t.Errorf("%d of %d bytes were sent twice, want one piece at most", twice, size)
	}
	t.Logf("%d bytes: planned after %v, 4 GiB there after %v, and copied after %v with a kill; %d bytes were sent twice", size,
		planned.Round(time.Millisecond), there.Round(time.Second), took.Round(time.Second), twice)
	for _, one := range []struct {
		b   *trialBridge
		was int64
	}{{r.home, home}, {r.library, library}} {
		now := one.b.peak()
		t.Logf("%s had %d MB at most with small songs, and %d MB with this one", one.b.name, one.was>>20, now>>20)
		if now > one.was+trialMore {
			t.Errorf("%s needed %d MB more for a large file", one.b.name, (now-one.was)>>20)
		}
	}
	r.lists(songs)
	r.words(usual)
	r.over()
}

// trialMore is how much more memory a bridge may have had in the one run than in
// the other, which is the collector's doing and no matter of a file's size.
const trialMore = 128 << 20

// sparse writes a song of about size bytes, an hour old, which takes little room
// on the disk: there are bytes in it here and there, so that a piece in another's
// place shows, and nothing between them. It returns the size that it has.
func (r *trialRig) sparse(root, rel string, tags trialTags, size int64) int64 {
	r.t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	tag := trialID3(tags, nil)
	blocks := size / (2 * trialBlock)
	head := trialDSFHead(blocks, len(tag))
	end := int64(len(head)) + blocks*2*trialBlock
	_, err = f.WriteAt(head, 0)
	for at := int64(len(head)); err == nil && at < end-trialBlock; at += 1 << 28 {
		_, err = f.WriteAt(trialNoise(trialBlock, uint64(at)), at)
	}
	_, more := f.WriteAt(tag, end)
	was := time.Now().Add(-time.Hour)
	if err := errors.Join(err, more, os.Chtimes(p, was, was)); err != nil {
		r.t.Fatal(err)
	}
	return end + int64(len(tag))
}
