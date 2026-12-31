package upload

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// declared is a name a file is sent under, and why it is refused, empty where it is
// taken: with upload.receiverProofFile set, and without.
type declared struct{ path, with, without string }

// The words for a name that the storage can never confirm.
const (
	neverSign = "the library's storage can never confirm a name with the sign U+%04X"
	neverDots = "the library's storage can never confirm a folder named with one or two full-width dots alone"
	neverLong = "the library's storage can never confirm a path of more than 896 bytes"
)

// namesToDeclare is every sign that such storage writes another one with, in a folder's
// name and in a file's, a folder of one and of two full-width dots, and a path of one byte
// too many; the names that lie next to each of these; and two that no library takes.
func namesToDeclare() (out []declared) {
	both := func(r rune, with, without string) {
		out = append(out, declared{"Al" + string(r) + "bum/01.flac", with, without}, declared{"Album/0" + string(r) + "1.flac", with, without})
	}
	for r := rune(0x2400); r <= 0x241F; r++ {
		both(r, fmt.Sprintf(neverSign, r), "")
	}
	for _, r := range []rune{0x2421, 0x201B, 0xFFFD} {
		both(r, fmt.Sprintf(neverSign, r), "")
	}
	// The full-width dot and slash, an umlaut that is one character, and signs beside those.
	for _, r := range []rune{0xFF0E, 0xFF0F, 0xF6, 0x23FF, 0x2420, 0x2422, 0x201A, 0x201C, 0xFFFC} {
		both(r, "", "")
	}
	both(0x85, "control character in segment", "control character in segment")

	dot := string(rune(0xFF0E))
	folders := strings.Repeat(strings.Repeat("d", 200)+"/", 4)
	umlauts := strings.Repeat(strings.Repeat(string(rune(0xF6)), 100)+"/", 4) // as many bytes
	return append(out,
		declared{dot + "/01.flac", neverDots, ""},
		declared{dot + dot + "/01.flac", neverDots, ""},
		declared{"Album/" + dot + "/CD 2/01.flac", neverDots, ""},
		declared{dot + dot + dot + "/01.flac", "", ""},
		declared{"Album/" + dot + ".flac", "", ""},
		declared{folders + strings.Repeat("n", 87) + ".flac", "", ""}, // 896 bytes
		declared{umlauts + strings.Repeat("n", 87) + ".flac", "", ""},
		declared{folders + strings.Repeat("n", 88) + ".flac", neverLong, ""},
		declared{umlauts + strings.Repeat("n", 88) + ".flac", neverLong, ""},
		declared{"Zoe" + string(rune(0x308)) + "/01.flac", reasonNotNFC, reasonNotNFC},
	)
}

// takesLongPaths gives b a storage with room for a path of any length. A Mac takes none of
// more than 1,024 bytes, and the temporary folder of a test counts in it.
func takesLongPaths(b *receivingBridge) {
	b.recv.lstat = func(name string) (fs.FileInfo, error) {
		info, err := os.Lstat(name)
		if errors.Is(err, syscall.ENAMETOOLONG) {
			err = &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
		}
		return info, err
	}
}

// TestNamesTheStorageCanNeverConfirm: with the setting a name is refused that the storage
// keeps under another one, or has no room for, since its file would wait for ever. A
// question about it says so in the same words, and the other file of its session is taken.
// The names beside those are taken, and without the setting all of them are. What no
// library takes is refused either way.
func TestNamesTheStorageCanNeverConfirm(t *testing.T) {
	for _, set := range []bool{true, false} {
		t.Run(fmt.Sprintf("the setting is there: %v", set), func(t *testing.T) {
			b := newReceivingBridge(t, true)
			if set {
				b = mounted(t, b).receivingBridge
			}
			takesLongPaths(b)
			for _, n := range namesToDeclare() {
				why := n.without
				if set {
					why = n.with
				}
				s, err := b.Receiver(sender).Create([]FileDecl{{Path: "Good/01.flac", Size: 10}, {Path: n.path, Size: 10}})
				must(t, err)
				taken, left, said := []string{"Good/01.flac 0/10"}, []RejectedFile{}, "absent "+n.path
				if why == "" {
					taken = append(taken, n.path+" 0/10")
				} else {
					left, said = append(left, RejectedFile{n.path, why}), "refused "+n.path+": "+why
				}
				if got := sentOf(s); !slices.Equal(got, taken) || !slices.Equal(s.Rejected, left) {
					t.Errorf("a session with %+q takes %+q and leaves out %+q, want %+q and %+q", n.path, got, s.Rejected, taken, left)
				}
				must(t, b.Receiver(sender).Abandon(s.ID))
				got, err := b.Receiver(stranger).Check(t.Context(), []FileQuery{{n.path, 10}, {"Good/01.flac", 10}})
				must(t, err)
				wantLines(t, "a question about it", lines(got), []string{said, "absent Good/01.flac"})
			}
		})
	}
}

// TestANameTheStorageCanNeverConfirmIsNotPlaced: a session from before the setting can
// hold such names. Each of their files fails, at every commit and in the words of a
// question about it, nothing of them comes into the library or counts as waiting, and the
// other file of the session goes on. Without the setting such a name is taken as ever.
func TestANameTheStorageCanNeverConfirmIsNotPlaced(t *testing.T) {
	on, sign := newReceivingBridge(t, true), string(rune(0x2400))
	takesLongPaths(on)
	good, before := upFile{"02.flac", pattern(2, 2000)}, upFile{"0" + sign + ".flac", pattern(3, 1000)}
	bad := []upFile{
		{"0" + sign + "1.flac", pattern(1, 3000)},
		{string(rune(0xFF0E)) + "/01.flac", pattern(4, 3000)},
		{strings.Repeat(strings.Repeat("d", 200)+"/", 4) + strings.Repeat("n", 88) + ".flac", pattern(5, 3000)},
	}
	why := []string{fmt.Sprintf(neverSign, 0x2400), neverDots, neverLong}
	s := on.send(t, sender, append(slices.Clone(bad), good)...)
	wantLines(t, "a commit without the setting", on.commit(t, on.send(t, sender, before).ID), []string{stored(before)})

	b := mounted(t, on)
	var fails, refused []string
	for i, f := range bad {
		fails, refused = append(fails, "failed "+f.path+": "+why[i]), append(refused, "refused "+f.path+": "+why[i])
	}
	for _, when := range []string{"the commit", "the next one"} {
		wantLines(t, when, b.commit(t, s.ID), append(slices.Clone(fails), waits(good)))
	}
	b.wantMusic(t, "after them", good, before)
	b.wantBacklog(t, "after them", 2000)
	wantLines(t, "a question", b.check(t, append(slices.Clone(bad), good)...), append(refused, waits(good)))
	b.confirm(t, good)
	wantLines(t, "the commit once the storage has shown the rest", b.commit(t, s.ID), append(fails, stored(good)))
}
