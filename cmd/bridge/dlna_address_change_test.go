package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/dlna/ssdptest"
)

// The addresses a host of these tests starts on (movingFrom) and moves to
// (movingTo), a player on their network, and an address on another one.
const (
	movingFrom   = "192.168.1.20"
	movingTo     = "192.168.1.21"
	movingPlayer = "192.168.1.50"
	otherSubnet  = "10.0.0.5"
)

// lanLink is a wired adapter known by index and name, holding cidrs in that
// order.
func lanLink(index int, name string, cidrs ...string) hostLink {
	return hostLink{index, hostIface{name, mediaServerLANFlags, cidrs}}
}

// startMovingMediaServer is a MediaServer on every address of a host whose
// eth0, index 2, holds movingFrom, and which has announced it.
func startMovingMediaServer(t *testing.T) *mediaServerRig {
	t.Helper()
	rig := startMediaServerOn(t, ":7790", []string{movingFrom, movingTo, otherSubnet},
		hostIface{"eth0", mediaServerLANFlags, []string{movingFrom + "/24"}})
	if !rig.enabled {
		t.Fatalf("the MediaServer did not start:\n%s", strings.Join(rig.log.Failures(), "\n"))
	}
	rig.requireBursts(t, 0, "eth0 alive "+movingFrom)
	return rig
}

// askPass asks the server for one reading of its host, and returns once the
// server has begun it; the channel closes when that pass is done.
func (r *mediaServerRig) askPass(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	select {
	case r.passes <- func() { close(done) }:
	case <-serveGiveUp(t):
		t.Fatal("the server took no pass")
	}
	return done
}

// pass has the server read its host once and waits until that pass is done.
func (r *mediaServerRig) pass(t *testing.T) {
	t.Helper()
	select {
	case <-r.askPass(t):
	case <-serveGiveUp(t):
		t.Fatal("the pass did not end")
	}
}

// writes is how many datagrams the server has sent so far, which requireBursts
// takes for where to begin.
func (r *mediaServerRig) writes() int { return len(r.ssdp.Snapshot()) }

// move gives the host links in place of the interfaces it had, has the server
// read them in one pass, and returns how many datagrams it had sent before.
func (r *mediaServerRig) move(t *testing.T, links ...hostLink) int {
	t.Helper()
	from := r.writes()
	r.host.set(t, links...)
	r.pass(t)
	return from
}

// requireBursts requires the NOTIFYs sent since the from-th datagram to be
// want, whole bursts one after another, each written as its interface, alive
// or byebye, and the address its LOCATION names. A burst is one NOTIFY for
// each target the start announced, all under the start's UDN.
func (r *mediaServerRig) requireBursts(t *testing.T, from int, want ...string) {
	t.Helper()
	size := len(dlna.NotifyTargetsFor("uuid:any"))
	usnsOf := func(ws []ssdptest.Write) []string {
		var usns []string
		for _, w := range ws {
			usns = append(usns, ssdpHeader(w.Pkt, "USN"))
		}
		slices.Sort(usns)
		return usns
	}
	sent := r.ssdp.Snapshot()
	announced := usnsOf(sent[:min(size, len(sent))])
	sent = slices.DeleteFunc(sent[from:], func(w ssdptest.Write) bool { return w.Kind != "notify" })
	var got []string
	for burst := range slices.Chunk(sent, size) {
		var says []string
		for _, w := range burst {
			at, err := url.Parse(ssdpHeader(w.Pkt, "LOCATION"))
			if err != nil {
				t.Fatalf("a NOTIFY whose LOCATION does not parse: %v\n%s", err, w.Pkt)
			}
			says = append(says, w.Iface+" "+strings.TrimPrefix(ssdpHeader(w.Pkt, "NTS"), "ssdp:")+" "+at.Hostname())
		}
		if len(slices.Compact(slices.Clone(says))) != 1 || !slices.Equal(usnsOf(burst), announced) {
			t.Fatalf("NOTIFYs that are no whole burst of the device the start announced: %q, USNs %q", says, usnsOf(burst))
		}
		got = append(got, says[0])
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the server sent the bursts %q, want %q", got, want)
	}
}

// awaitBursts is requireBursts once as many NOTIFYs as want holds have been
// sent: an endpoint that stays through a removal repeats its alive burst on a
// goroutine of its own, which a pass does not wait for.
func (r *mediaServerRig) awaitBursts(t *testing.T, from int, want ...string) {
	t.Helper()
	give := serveGiveUp(t)
	for {
		changed := r.ssdp.Changed()
		if r.writes()-from >= len(want)*len(dlna.NotifyTargetsFor("uuid:any")) {
			r.requireBursts(t, from, want...)
			return
		}
		select {
		case <-changed:
		case <-give:
			r.requireBursts(t, from, want...)
			t.Fatal("no burst more came")
		}
	}
}

// requireOpen requires that many SSDP listeners and NOTIFY senders open.
func (r *mediaServerRig) requireOpen(t *testing.T, listeners, senders int) {
	t.Helper()
	if l, s, _ := r.ssdp.OpenSockets(); l != listeners || s != senders {
		t.Fatalf("%d SSDP listeners and %d senders are open, want %d and %d", l, s, listeners, senders)
	}
}

// requireWarnings requires that many lines at Warn or above so far.
func (r *mediaServerRig) requireWarnings(t *testing.T, want int) {
	t.Helper()
	if got := r.log.Failures(); len(got) != want {
		t.Fatalf("%d warnings, want %d:\n%s", len(got), want, strings.Join(got, "\n"))
	}
}

// requireLibraryOn requires the server's one listener, still open, to answer
// a player on a with the library's description and its one track's bytes, and
// returns the description. The listener's own view of the host may be a
// second old, so an address the host has only just got may be refused at
// first.
func (r *mediaServerRig) requireLibraryOn(t *testing.T, player, a string) string {
	t.Helper()
	give := serveGiveUp(t)
	for !r.lc.server.AcceptsOn(netip.MustParseAddr(a)) {
		select {
		case <-time.After(20 * time.Millisecond):
		case <-give:
			t.Fatalf("the listener still refuses a connection on %s", a)
		}
	}
	select {
	case <-r.listener.done:
		t.Fatal("the HTTP listener was closed")
	default:
	}
	status, description := r.request(t, player, a, a+":7790", http.MethodGet, "/dlna/description.xml", "", "")
	if status != http.StatusOK {
		t.Fatalf("the description on %s answered %d", a, status)
	}
	if status, got := r.request(t, player, a, a+":7790", http.MethodGet, "/dlna/file/"+r.id, "", ""); status != http.StatusOK || got != string(r.body) {
		t.Fatalf("the track on %s answered %d %q, want its own bytes", a, status, got)
	}
	return description
}

// requireFoundAt requires a search from player, sent to the address a and
// arriving on the interface named iface (index), to be answered with a's
// LOCATION.
func (r *mediaServerRig) requireFoundAt(t *testing.T, player, iface string, index int, a string) {
	t.Helper()
	r.search(t, iface, index, player, a)
	want := "http://" + a + ":7790/dlna/description.xml"
	if got := ssdpHeader(r.awaitReplyTo(t, player).Pkt, "LOCATION"); got != want {
		t.Fatalf("a search on %s is answered with LOCATION %q, want %q", a, got, want)
	}
}

// TestTheMediaServerAnnouncesTheAddressItsHostMovesTo is B1820. The router
// gives the machine another address, on the interface it had. The next
// reading withdraws the old address, then announces the new one, and a player
// that searches there finds a library it can open.
func TestTheMediaServerAnnouncesTheAddressItsHostMovesTo(t *testing.T) {
	rig := startMovingMediaServer(t)
	description := rig.requireLibraryOn(t, movingPlayer, movingFrom)

	from := rig.move(t, lanLink(2, "eth0", movingTo+"/24"))
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom, "eth0 alive "+movingTo)

	if got := rig.requireLibraryOn(t, movingPlayer, movingTo); got != description {
		t.Errorf("the description on the new address is\n%s\nwant the old one's bytes\n%s", got, description)
	}
	rig.requireFoundAt(t, movingPlayer+":1901", "eth0", 2, movingTo)
	rig.requireWarnings(t, 0)
}

// TestTheMediaServerFollowsAnAdapterThatComesAndGoes pins a host with two
// networks (B1820). Each adapter announces its own address, the one that stays
// is never withdrawn, and an adapter that comes back under another index is
// another one: its sockets joined the group on the index it had.
func TestTheMediaServerFollowsAnAdapterThatComesAndGoes(t *testing.T) {
	rig := startMovingMediaServer(t)
	eth0, eth1 := lanLink(2, "eth0", movingFrom+"/24"), lanLink(3, "eth1", otherSubnet+"/24")

	from := rig.move(t, eth0, eth1)
	rig.requireBursts(t, from, "eth1 alive "+otherSubnet)
	rig.requireOpen(t, 2, 2)

	// The byebye names the device, not one address, so eth1 repeats itself.
	from = rig.move(t, eth1)
	rig.awaitBursts(t, from, "eth0 byebye "+movingFrom, "eth1 alive "+otherSubnet)
	rig.requireOpen(t, 1, 1)
	rig.requireLibraryOn(t, "10.0.0.50", otherSubnet)
	rig.requireFoundAt(t, "10.0.0.50:1901", "eth1", 3, otherSubnet)

	from = rig.move(t, lanLink(7, "eth1", otherSubnet+"/24"))
	rig.requireBursts(t, from, "eth1 byebye "+otherSubnet, "eth1 alive "+otherSubnet)
	rig.requireOpen(t, 1, 1)
	rig.requireFoundAt(t, "10.0.0.50:1902", "eth1", 7, otherSubnet)
	rig.requireWarnings(t, 0)
}

// TestTheMediaServerAnnouncesNothingUntilAnAddressComesBack pins a host that
// loses its only address (B1820): the address is withdrawn and no SSDP socket
// stays open, while the library is served by the listener it had, and the
// next address is announced.
func TestTheMediaServerAnnouncesNothingUntilAnAddressComesBack(t *testing.T) {
	rig := startMovingMediaServer(t)

	from := rig.move(t, lanLink(2, "eth0"))
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom)
	rig.requireOpen(t, 0, 0)

	from = rig.move(t)
	rig.requireBursts(t, from)

	from = rig.move(t, lanLink(2, "eth0", movingTo+"/24"))
	rig.requireBursts(t, from, "eth0 alive "+movingTo)
	rig.requireOpen(t, 1, 1)
	rig.requireLibraryOn(t, movingPlayer, movingTo)
	rig.requireWarnings(t, 0)
}

// TestTheMediaServerKeepsItsAddressWhereItsHostCannotBeRead pins that a
// reading that failed is no reading of an empty host (B1820). The host has
// moved already; the listing fails, then the address read of an adapter
// beside the one that matters. What was announced stays, one warning says so
// for both, and the next good reading moves. A failure after that is a new
// one and is said.
func TestTheMediaServerKeepsItsAddressWhereItsHostCannotBeRead(t *testing.T) {
	rig := startMovingMediaServer(t)
	rig.host.set(t, lanLink(2, "eth0", movingTo+"/24"), lanLink(3, "wlan0"))
	broken := errors.New("the reading a test broke")

	from := rig.writes()
	rig.host.fail(broken, nil)
	rig.pass(t)
	rig.host.fail(nil, map[int]error{3: broken})
	rig.pass(t)
	rig.requireBursts(t, from)
	rig.requireOpen(t, 1, 1)
	rig.requireWarnings(t, 1)

	rig.host.fail(nil, nil)
	rig.pass(t)
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom, "eth0 alive "+movingTo)
	rig.requireWarnings(t, 1)

	rig.host.fail(broken, nil)
	rig.pass(t)
	rig.requireWarnings(t, 2)
}

// TestTheMediaServerTriesAnAddressItCouldNotAnnounceAgain pins a new address
// whose sender does not open for two readings (B1820). The old address is
// withdrawn all the same, one warning says what is missing, and the reading
// after the sender opens announces it, though the host has not changed since.
// The next address that fails is another warning.
func TestTheMediaServerTriesAnAddressItCouldNotAnnounceAgain(t *testing.T) {
	rig := startMovingMediaServer(t)
	openers := func(err error) {
		rig.ssdp.Configure(func(n *ssdptest.Network) { n.SenderErr["eth0"] = err })
	}
	openers(errors.New("the sender a test broke"))

	from := rig.move(t, lanLink(2, "eth0", movingTo+"/24"))
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom)
	rig.requireOpen(t, 0, 0)
	rig.requireWarnings(t, 1)
	from = rig.writes()
	rig.pass(t)
	rig.requireBursts(t, from)
	rig.requireWarnings(t, 1)

	openers(nil)
	rig.pass(t)
	rig.requireBursts(t, from, "eth0 alive "+movingTo)
	rig.requireOpen(t, 1, 1)
	rig.requireWarnings(t, 1)

	openers(errors.New("the sender a test broke again"))
	from = rig.move(t, lanLink(2, "eth0", "192.168.1.22/24"))
	rig.requireBursts(t, from, "eth0 byebye "+movingTo)
	rig.requireWarnings(t, 2)
}

// TestTheMediaServerMovesThoughItsByebyeFails pins the byebye of an address
// that is gone, which often cannot be sent (B1820): the new address is
// announced, and the failure is a Debug line and no warning.
func TestTheMediaServerMovesThoughItsByebyeFails(t *testing.T) {
	rig := startMovingMediaServer(t)
	rig.ssdp.Configure(func(n *ssdptest.Network) { n.WriteErr["eth0"] = errors.New("the network is unreachable") })

	from := rig.move(t, lanLink(3, "eth1", otherSubnet+"/24"))
	rig.requireBursts(t, from, "eth1 alive "+otherSubnet)
	rig.requireOpen(t, 1, 1)
	if got := rig.log.Lines("DLNA SSDP byebye failed"); len(got) != 1 {
		t.Errorf("%d lines say that the byebye failed, want 1", len(got))
	}
	rig.requireWarnings(t, 0)
}

// TestTheMediaServerIsQuietOverAnUnchangedHost pins that a reading that finds
// what the last one found sends nothing and writes no line at any level
// (B1820). The host has an adapter the start skips, which it says at Debug,
// and an address the start leaves out, which it says once.
func TestTheMediaServerIsQuietOverAnUnchangedHost(t *testing.T) {
	rig := startMediaServerOn(t, ":7790", []string{movingFrom},
		hostIface{"eth0", mediaServerLANFlags, []string{movingFrom + "/24"}},
		hostIface{"eth1", mediaServerLANFlags, []string{"203.0.113.5/24", "fd12:3456::5/64"}})
	const skipped = "DLNA SSDP: skipping interface with no private or link-local IPv4"
	if len(rig.log.Lines(skipped)) != 1 || rig.leftOutNotes() != 1 {
		t.Fatalf("the start did not say what it skips and what it leaves out:\n%s", strings.Join(rig.log.All(), "\n"))
	}

	from, lines := rig.writes(), len(rig.log.All())
	for range 3 {
		rig.pass(t)
	}
	rig.requireBursts(t, from)
	if got := rig.log.All()[lines:]; len(got) != 0 {
		t.Errorf("three readings of an unchanged host wrote\n%s", strings.Join(got, "\n"))
	}
}

// leftOutNotes is how often the wiring said it leaves a public address out.
func (r *mediaServerRig) leftOutNotes() int {
	notes := 0
	for _, rec := range r.log.Records() {
		if strings.HasPrefix(rec.Message, "DLNA leaves out an address of a LAN interface") {
			notes++
		}
	}
	return notes
}

// TestTheMediaServerMovesByTheRulesItStartsBy pins what a reading may
// announce (B1820): the first private address of an interface, never the
// public one listed before it nor its alias, with the one note that the
// public one is left out; a self-assigned address while the host has no
// other, and the real one that replaces it; and nothing on an interface left
// with a public address.
func TestTheMediaServerMovesByTheRulesItStartsBy(t *testing.T) {
	const public, selfAssigned = "203.0.113.5", "169.254.7.7"
	rig := startMovingMediaServer(t)

	from := rig.move(t, lanLink(2, "eth0", public+"/24", movingTo+"/24", "192.168.1.22/24"))
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom, "eth0 alive "+movingTo)
	from = rig.move(t, lanLink(2, "eth0", selfAssigned+"/16"))
	rig.requireBursts(t, from, "eth0 byebye "+movingTo, "eth0 alive "+selfAssigned)
	from = rig.move(t, lanLink(2, "eth0", movingFrom+"/24", public+"/24"))
	rig.requireBursts(t, from, "eth0 byebye "+selfAssigned, "eth0 alive "+movingFrom)
	from = rig.move(t, lanLink(2, "eth0", public+"/24", "fd12:3456::5/64"))
	rig.requireBursts(t, from, "eth0 byebye "+movingFrom)
	if got := rig.leftOutNotes(); got != 1 {
		t.Errorf("the public address is said to be left out %d times, want once a start", got)
	}
	rig.requireWarnings(t, 0)
}

// TestAPinnedMediaServerFollowsNoOtherAddress pins a dlna.listenAddress that
// names one address (B1820): the listener is bound there alone, so the server
// never reads its host again, and goes on announcing what it was given.
func TestAPinnedMediaServerFollowsNoOtherAddress(t *testing.T) {
	rig := startMediaServerOn(t, movingFrom+":7790", []string{movingFrom},
		hostIface{"eth0", mediaServerLANFlags, []string{movingFrom + "/24"}})
	from := rig.writes()
	rig.host.set(t, lanLink(2, "eth0", movingTo+"/24"))
	rig.requireNoPoll(t)
	rig.requireBursts(t, from)
	rig.requireOpen(t, 1, 1)
}

// requireNoPoll requires that nothing takes a pass: a poll waits for one
// whenever it is not in one, and takes it at once.
func (r *mediaServerRig) requireNoPoll(t *testing.T) {
	t.Helper()
	select {
	case r.passes <- func() {}:
		t.Error("the server still reads its host")
	case <-time.After(300 * time.Millisecond):
	}
}

// TestAStopEndsTheMediaServersPassUnderWay pins a stop that comes while a
// pass withdraws the old address, whose byebye waits at its sender until its
// deadline (B1820). Serve's context is alive still. The new address is never
// announced, the stop leaves no poll, no socket and no datagram behind it,
// and it ends well inside serve's five seconds; by serve's own way, and by
// Stop alone, which leaves the subsystem it was given to its owner.
func TestAStopEndsTheMediaServersPassUnderWay(t *testing.T) {
	device := func() dlna.SSDPRegistration {
		const udn = "uuid:7b1f6f0c-3a52-4d5b-9b57-2f6a2f1f7d11"
		return dlna.SSDPRegistration{
			Name: "another device", UDN: udn, ServerToken: "test/1", ResponderSlots: 1,
			Targets: []dlna.NotifyTarget{{NT: "upnp:rootdevice", USN: udn + "::upnp:rootdevice"}},
			Endpoints: []dlna.SSDPEndpoint{{Interface: &net.Interface{Index: 3, Name: "eth1", Flags: mediaServerLANFlags},
				Local: netip.MustParsePrefix(otherSubnet + "/24"), Location: "http://" + otherSubnet + ":7792/description.xml"}},
			Admission: dlna.SSDPStrictAdmission{Source: func(dlna.SSDPSearch) bool { return true }},
		}
	}
	for _, tc := range []struct {
		name string
		stop func(context.Context, *mediaServerRig) error
		// after is what Register then answers: the subsystem's owner has
		// closed it, or has it still.
		after error
	}{
		{"serves_teardown", func(ctx context.Context, rig *mediaServerRig) error {
			rig.lc.server.WithdrawSSDP(ctx)
			return rig.subsystem.Close(ctx)
		}, dlna.ErrSSDPClosed},
		{"stop_alone", func(ctx context.Context, rig *mediaServerRig) error { return rig.lc.server.Stop(ctx) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := startMovingMediaServer(t)
			withdrawing, once := make(chan struct{}), sync.Once{}
			rig.ssdp.Configure(func(n *ssdptest.Network) {
				n.BlockSends["eth0"] = true
				n.OnSenderWrite = func(_ *ssdptest.Sender, pkt string) {
					if ssdpHeader(pkt, "NTS") == "ssdp:byebye" {
						once.Do(func() { close(withdrawing) })
					}
				}
			})
			from := rig.writes()
			rig.host.set(t, lanLink(3, "eth1", otherSubnet+"/24"))
			select {
			case <-withdrawing:
			case <-rig.askPass(t):
				t.Fatal("the pass ended and withdrew nothing")
			case <-serveGiveUp(t):
				t.Fatal("the pass came to no byebye")
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// A stop that waits for a poll nothing has ended returns with
			// serve's context, too late, rather than never.
			defer time.AfterFunc(10*time.Second, rig.endServe).Stop()
			began := time.Now()
			if err := tc.stop(ctx, rig); err != nil {
				t.Errorf("the stop answered %v", err)
			}
			took := time.Since(began)
			sent := rig.ssdp.Snapshot()
			rig.requireOpen(t, 0, 0)
			if took >= 4*time.Second {
				t.Errorf("the stop took %v, want under four seconds", took)
			}
			for _, w := range sent[from:] {
				if ssdpHeader(w.Pkt, "NTS") == "ssdp:alive" {
					t.Errorf("the stop let an announcement out on %s:\n%s", w.Iface, w.Pkt)
				}
			}
			rig.requireNoPoll(t)
			if late := rig.ssdp.Snapshot()[len(sent):]; len(late) != 0 {
				t.Errorf("%d datagrams left after the stop had returned", len(late))
			}
			if _, res, err := rig.subsystem.Register(ctx, device()); !errors.Is(err, tc.after) || (err == nil && len(res.Active) != 1) {
				t.Errorf("after the stop the subsystem answers a new device %v, want %v", err, tc.after)
			}
			rig.requireWarnings(t, 0)
		})
	}
}
