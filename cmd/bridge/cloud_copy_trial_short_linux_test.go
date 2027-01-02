package main

// The short form of the trial of the copy to 1-bit Cloud, which every run of
// this package's tests takes.

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
// and once with each kind of trouble.
func TestCloudCopyTrial(t *testing.T) {
	program := trialProgram(t, trialFolder(t))
	for _, c := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"no request escapes", trialNothingEscapes},
		{"three interruptions", trialInterrupted(1, 2, 3)},
		{"three more", trialInterrupted(4, 5, 6)},
	} {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			c.run(t, program)
		})
	}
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
