package main

// The short form of the trial of the copy to 1-bit Cloud, which every run of
// this package's tests takes.

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestTheTrialsWatchGoesRed shows that a look at a process's sockets sees one
// that leads off the loopback, one that asks for a name and any UDP socket, and
// says nothing of those that a run has.
func TestTheTrialsWatchGoesRed(t *testing.T) {
	proc := t.TempDir()
	for _, dir := range []string{"fd", "net"} {
		if err := os.Mkdir(filepath.Join(proc, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("socket:[42]", filepath.Join(proc, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	const head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	for _, c := range []struct {
		name, kind, local, remote, inode, want string
	}{
		{"a listener", "tcp", "0100007F:1F90", "00000000:0000", "42", ""},
		{"the loopback", "tcp", "0100007F:1F90", "0100007F:9C40", "42", ""},
		{"another process's", "tcp", "0100007F:1F90", "08080808:01BB", "43", ""},
		{"the internet", "tcp", "0200000A:1F90", "08080808:01BB", "42", "8.8.8.8:443"},
		{"a name asked of this machine", "tcp", "0100007F:1F90", "3500007F:0035", "42", "127.0.0.53:53"},
		{"the loopback of IPv6", "tcp6", "00000000000000000000000001000000:1F90", "00000000000000000000000001000000:9C40", "42", ""},
		{"the internet of IPv6", "tcp6", "00000000000000000000000001000000:1F90", "B80D0120000000000000000001000000:01BB", "42", "[2001:db8::1]:443"},
		{"a UDP socket", "udp", "00000000:1F90", "00000000:0000", "42", "udp"},
	} {
		for _, kind := range []string{"tcp", "tcp6", "udp", "udp6"} {
			line := ""
			if kind == c.kind {
				line = "   0: " + c.local + " " + c.remote + " 01 00000000:00000000 00:00000000 00000000  1000        0 " + c.inode + " 1\n"
			}
			if err := os.WriteFile(filepath.Join(proc, "net", kind), []byte(head+line), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		said := strings.Join(trialSockets(proc), "; ")
		if c.want == "" && said != "" || !strings.Contains(said, c.want) {
			t.Errorf("%s: the watch says %q, want %q", c.name, said, c.want)
		}
	}
}

// TestCloudCopyTrial is the short form: the two bridges once over the whole way,
// and once with each kind of trouble. It has four lanes of about the same length
// side by side. Were each trial parallel for itself, a long one could come last,
// since the order in which they begin is not the one they are written in.
func TestCloudCopyTrial(t *testing.T) {
	program := trialProgram(t, trialFolder(t))
	for i, lane := range [][]struct {
		name string
		run  func(*testing.T, string)
	}{
		{{"three interruptions", trialInterrupted(1, 2, 3)}},
		{{"three more", trialInterrupted(4, 5, 6)}},
		{{"a full library", trialFullLibrary}, {"names", trialNames}},
		{{"no request escapes", trialNothingEscapes}, {"the whole way", trialWholeWay}},
	} {
		t.Run(fmt.Sprintf("lane_%d", i+1), func(t *testing.T) {
			t.Parallel()
			for _, c := range lane {
				t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) { c.run(t, program) })
			}
		})
	}
}

// trialWholeWay takes both bridges over the whole way: a first copy, a plan that
// finds nothing left to send, and a copy of what has changed since. Library has
// music of its own all the while, some of it under names of Home's.
func trialWholeWay(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{homeFolders: 2, upload: "  chunkBytes: 65536\n"})
	music, attic, library := r.home.roots[0], r.home.roots[1], r.library.roots[0]
	songs := r.album(music, "Ada/First", 5, 100<<10, 1)
	maps.Copy(songs, r.album(music, "Ada/Second", 5, 100<<10, 2))
	maps.Copy(songs, r.album(attic, "Grace/Third", 5, 100<<10, 3))
	maps.Copy(songs, r.album(library, "Hers/Own", 3, 10<<10, 4))
	// Two names are taken there: by a song of the very same length, and by one
	// of another.
	const asLong, another = "Ada/First/01.flac", "Ada/Second/02.mp3"
	r.put(library, asLong, trialSong("flac", songs[asLong], 100<<10, 5))
	songs[another] = trialTags{"Another", "Second"}
	r.put(library, another, trialSong("mp3", songs[another], 50<<10, 6))
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	groups := func(p trialPlan, want map[string]int64) {
		t.Helper()
		if got := trialCounts(p.Groups); !maps.Equal(got, want) {
			t.Fatalf("the plan has %v, want %v", got, want)
		}
	}
	outcomes := func(want map[string]int64) {
		t.Helper()
		if got := trialCounts(r.ends(trialWait, "finished").Outcomes); !maps.Equal(got, want) {
			t.Fatalf("the copy came to %v, want %v\n%s", got, want, r.story())
		}
	}
	// held starts the copy of a plan and holds the answer to its commit. Library
	// has finished by then, and lists the songs, which takes it a while. Home
	// has to call none of them copied before it hears of them.
	held := func(p trialPlan, sent map[string]trialTags) {
		t.Helper()
		gate := newTrialGate()
		r.line.fault(trialFault{on: r.line.trialOn("commit", 1), answer: gate.hold})
		r.startCopy(p)
		r.until("Library has finished a commit", gate.reached)
		r.lists(sent)
		if c := r.copy(); c.State != "running" {
			t.Errorf("the copy is %s while the answer to its commit is on its way", c.State)
		}
		for _, f := range r.listed("copy", p.ID, "outcome", "copied") {
			if _, now := sent[f.Path]; now {
				t.Errorf("%q is called copied before Library has said so", f.Path)
			}
		}
		gate.letGo()
	}

	before := r.before()
	p := r.makePlan()
	groups(p, map[string]int64{"to-send": 13, "there-same-size": 1, "other-file-there": 1})
	sent := maps.Clone(songs)
	delete(sent, asLong)
	delete(sent, another)
	held(p, sent)
	outcomes(map[string]int64{"copied": 13})
	r.judged(r.result(before))
	r.lists(songs)

	// Once more, and nothing is left to send. What is there can be compared.
	before = r.before()
	p = r.makePlan()
	groups(p, map[string]int64{"there-not-compared": 13, "there-same-size": 1, "other-file-there": 1})
	r.startCopy(p)
	outcomes(map[string]int64{"copied": 13})
	r.judged(r.result(before))

	// Three songs are new. Two have another title now, one of them as long as the
	// old one, so that its file is as long too. And one that Home had sent has
	// another byte in Library by now.
	fresh := r.album(music, "Ada/Fourth", 3, 100<<10, 7)
	const title, longer, changed, refused = "Ada/First/02.mp3", "Ada/First/03.m4a", "Grace/Third/05.wav", "Ada/Fourth/02.mp3"
	r.retag(filepath.Join(music, title), trialSong("mp3", trialTags{"gnoS 2 of First", "First"}, 100<<10, 1<<16|1))
	r.retag(filepath.Join(music, longer), trialSong("m4a", trialTags{"Song 3 of First, and more", "First"}, 100<<10, 1<<16|2))
	trialSpoil(t, filepath.Join(library, changed), false)
	before = r.before()
	p = r.makePlan()
	groups(p, map[string]int64{"to-send": 3, "there-not-compared": 11, "there-same-size": 2, "other-file-there": 2})
	r.line.fault(trialFault{on: r.line.trialOn("create", 1), ask: func(a *trialAsk) { a.spoilsDigest(refused) }})
	// And one byte of another song goes wrong on its way, once.
	const garbled = "Ada/Fourth/03.m4a"
	r.line.fault(trialFault{
		on:  func(a *trialAsk) bool { return a.Class == "chunk" && a.Name == garbled },
		ask: func(a *trialAsk) { raw := a.whole(); raw[len(raw)/2] ^= 1 },
	})
	arrived := maps.Clone(fresh)
	delete(arrived, refused)
	held(p, arrived)
	outcomes(map[string]int64{"copied": 12, "other": 1, "damaged": 1})
	var pieces []int
	for _, a := range r.line.asked("chunk") {
		if a.Name == garbled {
			pieces = append(pieces, a.status)
		}
	}
	if len(pieces) != 3 || pieces[0] != http.StatusBadRequest {
		t.Errorf("the two pieces of %q were answered %v, want the first refused and sent once more", garbled, pieces)
	}
	x := r.result(before)
	r.judged(x)
	for where, want := range map[string][]trialListed{title: x.outcomes["other"], longer: x.groups["other-file-there"],
		changed: x.groups["there-same-size"], refused: x.outcomes["damaged"]} {
		if !slices.ContainsFunc(want, func(f trialListed) bool { return f.Path == where }) {
			t.Errorf("%q is not named for what it is: %+v", where, want)
		}
	}
	maps.Copy(songs, arrived)
	r.lists(songs)
	r.words(usual)
	r.over()
}

// trialFullLibrary has the library take no more in the middle of a copy. Home
// says so and waits for a press, and goes on once there is room.
func trialFullLibrary(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{upload: "  libraryLimitFile: '{dir}/limit'\n"})
	const plenty = 1 << 40
	holds := func() (bytes int64) {
		for _, f := range trialReadAll(t, r.library.roots)[0] {
			bytes += f.size
		}
		return bytes
	}
	limit := func(bytes int64) {
		to := filepath.Join(r.library.dir, "limit")
		if err := errors.Join(os.WriteFile(to+".new", []byte(strconv.FormatInt(bytes, 10)), 0o644), os.Rename(to+".new", to)); err != nil {
			r.finds("the limit: %v", err)
		}
	}
	limit(plenty)
	music := r.home.roots[0]
	songs := r.album(music, "Ada/Many", 130, 2<<10, 1)
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	before := r.before()
	// A hundred songs go in one piece. With these in place, the library is full.
	r.line.fault(trialFault{on: r.line.trialOn("commit", 1), answer: func(*trialAsk) { limit(holds() + 5000) }})
	r.startCopy(r.makePlan())
	full := func(when string) {
		t.Helper()
		c := r.ends(trialWait, "paused", "finished")
		if got := trialCounts(c.Outcomes); c.State != "paused" || c.Reason != "library-full" || c.ShortBytes <= 0 || c.Message == "" || c.Next == "" || got["copied"] != 100 || c.Left.Count != 30 {
			t.Errorf("%s, the copy is %s (%s, short of %d bytes, %q, %q) with %v and %+v left", when, c.State, c.Reason, c.ShortBytes, c.Message, c.Next, got, c.Left)
		}
		t.Logf("%s: %s %s", when, c.Message, c.Next)
	}
	full("with the library full")
	r.judged(r.result(before))
	r.onCopy("resume", http.StatusAccepted)
	full("after a press that found no room")
	limit(plenty)
	r.onCopy("resume", http.StatusAccepted)
	if got := trialCounts(r.ends(trialWait, "finished").Outcomes); got["copied"] != 130 || len(got) != 1 {
		t.Errorf("with room again, the copy came to %v", got)
	}
	r.judged(r.result(before))
	r.lists(songs)

	// What does not fit from the start is not begun.
	r.album(music, "Ada/More", 5, 2<<10, 2)
	limit(holds() + 5000)
	p := r.makePlan()
	if p.Room == nil || p.Room.AvailableBytes >= p.Room.NeededBytes || p.Room.Message == "" {
		t.Errorf("the plan says of the room: %+v", p.Room)
	}
	if said := r.press("copy", map[string]string{"plan": p.ID}, http.StatusConflict); !strings.Contains(string(said), `"cloud_copy_no_room"`) {
		t.Errorf("a copy that does not fit is answered %s", said)
	}
	if c := r.copy(); c.PlanID == p.ID {
		t.Errorf("a copy that does not fit is %s all the same", c.State)
	}
	r.words(usual)
	r.over()
}

// trialNames has a song under each name that is trouble somewhere. Each arrives
// under its own name, or is left out for a reason that the console gives.
func trialNames(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{homeFolders: 2})
	music, attic := r.home.roots[0], r.home.roots[1]
	long := strings.Repeat("n", 195) // with its ending the longest name that a library takes
	deep := strings.Repeat(strings.Repeat("d", 199)+"/", 5)
	names := []struct{ name, group string }{
		{"Bjo\u0308rk/Jo\u0301ga.flac", "to-send"},          // accents apart, as a Mac writes them
		{"Sigur R\u00f3s/\u00c1g\u00e6tis.flac", "to-send"}, // and composed
		{"Both/caf\u00e9.flac", "two-files-one-name"},
		{"Both/cafe\u0301.flac", "two-files-one-name"},
		{"Case/Song.flac", "to-send"},
		{"Case/song.flac", "to-send"},
		{"R.E.M./Dots.flac", "name"},
		{"Space /At the end of a folder.flac", "name"},
		{" Before/A folder.flac", "name"},
		{"Space/Before the ending .flac", "to-send"},
		{"Long/" + long + ".flac", "to-send"},
		{"Long/" + long + "n.flac", "name"},
		{"Long/" + strings.Repeat("o", 250) + ".flac", "name"},
		{deep + strings.Repeat("e", 1019-len(deep)) + ".flac", "to-send"},
		{deep + strings.Repeat("e", 1020-len(deep)) + ".flac", "name"},
		{"Emoji \U0001F3B5/\U0001F469\u200D\U0001F3A4.flac", "to-send"},
		{"Line\nbreak/A\nB.flac", "name"},
		{"Control/\x01\x7f.flac", "name"},
		{"Latin/\xe9t\xe9.flac", "name"},
		{"Devices/CON.flac", "name"},
		{"Devices/Con amore.flac", "to-send"},
		{"Asks/Why?.flac", "name"},
		{"Hidden/.Song.flac", "name"},
		{".38 Special/Dot.flac", "to-send"},
		{"...And Justice for All/Dots.flac", "to-send"},
	}
	want, sent := map[string]string{}, map[string]trialTags{}
	for i, one := range names {
		tags := trialTags{fmt.Sprint("Name ", i), "Names"}
		r.put(music, one.name, trialSong("flac", tags, 1<<10, uint64(100+i)))
		want["Music/"+trialNamed(one.name)] = one.group
		if one.group == "to-send" {
			sent[trialNamed(one.name)] = tags
		}
	}
	// One album is in both folders: a song that is the same, and one that is not.
	for i, song := range []struct {
		root, name string
		seed       uint64
	}{{music, "Same/Album/01.flac", 1}, {attic, "Same/Album/01.flac", 1}, {music, "Same/Album/02.flac", 2}, {attic, "Same/Album/02.flac", 3}} {
		r.put(song.root, song.name, trialSong("flac", trialTags{fmt.Sprint("Song ", i), "Album"}, 1<<10, song.seed))
		want[filepath.Base(song.root)+"/"+song.name] = "two-files-one-name"
	}
	// A hidden folder is no part of a library at home, and the plan says that it
	// passed one over.
	const hidden = ".hidden/01.flac"
	r.put(music, hidden, trialSong("flac", trialTags{"Hidden", "Hidden"}, 1<<10, 4))
	usual := r.usual("libraryName: Home\n")
	r.start()
	r.signIn()
	before := r.before()
	p := r.makePlan()
	got := map[string]string{}
	for _, g := range p.Groups {
		if g.Count > 0 && g.Message == "" {
			t.Errorf("the plan has files as %s, and says no more", g.Group)
		}
		for _, f := range r.listed("plan", p.ID, "group", g.Group) {
			got[f.Source+"/"+f.Path] = g.Group
		}
	}
	for name, group := range want {
		if got[name] != group {
			t.Errorf("the plan has %q as %q, want %q", name, got[name], group)
		}
	}
	if n := p.MayNotBothFit; n == nil || n.Count != 2 || n.Message == "" {
		t.Errorf("of two names that differ in case alone, the plan says %+v", n)
	}
	if said := strings.Join(p.Notes, " "); !strings.Contains(said, "hidden folders") || !strings.Contains(said, "Their number: 1.") {
		t.Errorf("of a hidden folder, the plan says %q", said)
	}
	r.startCopy(p)
	if got := trialCounts(r.ends(trialWait, "finished").Outcomes); got["copied"] != int64(len(sent)) || len(got) != 1 {
		t.Errorf("the copy came to %v, want %d copied", got, len(sent))
	}
	x := r.result(before)
	x.unplanned["Music/"+hidden] = true
	r.judged(x)
	r.lists(sent)
	r.words(usual)
	r.over()
}

// trialNothingEscapes has Home ask all that this feature ever asks: for a
// sign-in, and every route of a library, by a cut line, a lost answer and a
// cancel. All of it comes to the proxy, and to its two names. Then Home trusts
// another authority, and neither the service nor the library hears a word.
func trialNothingEscapes(t *testing.T, program string) {
	r := newTrialRig(t, program, trialOptions{upload: "  chunkBytes: 65536\n"})
	r.album(r.home.roots[0], "Ada/First", 5, 150<<10, 1)
	usual := r.usual("libraryName: Home\n")
	r.start()

	// The first request goes nowhere: a proxy that refuses it is all that Home
	// finds, and it looks for no other way.
	r.line.breaks()
	r.press("sign-in", struct{}{}, http.StatusAccepted)
	r.until("Home asks for its sign-in", func() bool { return r.line.tried(trialService) > 0 && r.status().Reason != "" })
	r.line.mend()
	var code string
	r.until("a code to approve", func() bool { code = r.status().Code; return code != "" })
	r.account.approve(code)
	r.until("the sign-in", func() bool { return r.status().State == "signed-in" })

	before := r.before()
	r.line.fault(trialFault{on: r.line.trialOn("create", 1), answer: func(a *trialAsk) { a.cutAt = 0 }})
	r.line.fault(trialFault{on: r.line.trialOn("chunk", 2), passes: func(a *trialAsk, n int64) { a.cut() }})
	r.startCopy(r.makePlan())
	r.ends(trialWait, "finished")
	r.judged(r.result(before))

	// A copy that is cancelled while a song is on its way gives its session up.
	r.album(r.home.roots[0], "Ada/Second", 5, 150<<10, 2)
	gate := newTrialGate()
	r.line.fault(trialFault{on: r.line.trialOn("chunk", 1), ask: gate.hold})
	r.startCopy(r.makePlan())
	r.until("a song is on its way", gate.reached)
	r.onCopy("cancel", http.StatusOK, http.StatusAccepted)
	gate.letGo()
	r.ends(trialWait, "cancelled")
	r.until("the session is given up", func() bool { return len(r.open()) == 0 })
	r.press("stands", struct{}{}, http.StatusOK)
	r.press("sign-out", struct{}{}, http.StatusOK, http.StatusAccepted)
	r.until("the sign-out", func() bool { return r.status().State == "signed-out" })

	for _, route := range []string{"", "/redeem", "/ack", "/revoke"} {
		if r.account.asked(route) == 0 {
			t.Errorf("Home never asked the account service for %q, so this trial shows nothing of it", route)
		}
	}
	for _, one := range trialRoutes {
		if len(r.line.asked(one.class)) == 0 {
			t.Errorf("Home never asked the library for its %s, so this trial shows nothing of it", one.class)
		}
	}

	// A bridge that trusts somebody else hears no answer, and sends nothing.
	r.signIn()
	r.home.stop()
	trusted := slices.Clone(r.home.env)
	another := filepath.Join(r.dir, "another.pem")
	trialIdentity(r, another)
	for i, one := range r.home.env {
		if strings.HasPrefix(one, "SSL_CERT_FILE=") {
			r.home.env[i] = "SSL_CERT_FILE=" + another
		}
	}
	r.home.start()
	r.home.scanned()
	asked, tried := map[string]int{trialLibrary: len(r.line.asked("")), trialService: r.account.asked("/ack")}, map[string]int{}
	for name := range asked {
		tried[name] = r.line.tried(name)
	}
	p := trialPlan{}
	r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
	r.until("the plan looks for the library", func() bool { p = r.plan(); return r.line.tried(trialLibrary) > tried[trialLibrary] })
	r.press("plan/cancel", map[string]string{"plan": p.ID}, http.StatusOK)
	r.press("stands", struct{}{}, http.StatusOK)
	t.Logf("the status: %+v, the plan: %+v", r.status(), r.plan())
	if r.line.tried(trialService) == tried[trialService] {
		t.Errorf("Home never looked for the account service, so this trial shows nothing of its certificate")
	}
	if n := len(r.line.asked("")); n != asked[trialLibrary] {
		t.Errorf("the library was asked %d times by a bridge that does not trust it", n-asked[trialLibrary])
	}
	if n := r.account.asked("/ack"); n != asked[trialService] {
		t.Errorf("the account service was asked %d times by a bridge that does not trust it", n-asked[trialService])
	}
	r.home.stop()
	r.home.env = trusted
	r.home.start()
	r.words(usual)
	r.over()
}
