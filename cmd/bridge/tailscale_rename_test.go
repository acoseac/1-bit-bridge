package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	servertailscale "github.com/acoseac/1-bit-bridge/internal/tailscale"
)

// The cases below give the bridge another name in Tailscale, by renaming the
// machine or the tailnet, on the rig of tailscale_test.go. Each pair ends at an
// instant of its own, counted from the case's start like every other instant,
// and that end tells which pair is served and which one is reported.

const (
	nameBefore     = "bridge.example.ts.net" // the one fakeNodeInfo gives
	renamedMachine = "music.example.ts.net"
	renamedTailnet = "bridge.other.ts.net"

	// firstEnd and nextEnd are the ends of the pair on disk at the start and of
	// one minted later. Both stay fresh for as long as a case lasts.
	firstEnd = 60 * tailscaleDay
	nextEnd  = 90 * tailscaleDay
	// dueInADay is the end of a pair that is fresh at the start and due at the
	// first daily check: a renewal is asked for from 14 days before the end.
	dueInADay = 14*tailscaleDay + 12*time.Hour
	// noPair stands in place of an end where there is no pair.
	noPair = time.Duration(0)

	// mintRefusal is how the error of a refused mint begins.
	mintRefusal = "HTTPS Certificates not enabled in tailnet"
)

// caseStart is where the clock of every bubble starts, and each case with it.
var caseStart = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

// writePair writes a self-signed pair for these names, valid from one instant to
// the other. servertls.Generate has dates of its own and takes no wildcard.
func writePair(certPath, keyPath string, from, to time.Time, names ...string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: from, NotAfter: to, DNSNames: names}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
}

// pairUntil is a `tailscale cert` that writes a pair with this end, valid for
// the 90 days before it: for these names or, given none, for the one it is
// asked for.
func pairUntil(end time.Duration, names ...string) tailscaleMint {
	return func(_ context.Context, name, certPath, keyPath string) error {
		validFor := names
		if len(validFor) == 0 {
			validFor = []string{name}
		}
		to := caseStart.Add(end)
		return writePair(certPath, keyPath, to.Add(-90*tailscaleDay), to, validFor...)
	}
}

// pairOnDisk puts such a pair where the mint would, before the bridge starts.
func pairOnDisk(end time.Duration, names ...string) func(t *testing.T, dataDir string) {
	return func(t *testing.T, dataDir string) {
		t.Helper()
		certPath, keyPath := servertailscale.LECertPaths(dataDir)
		if err := pairUntil(end, names...)(t.Context(), "", certPath, keyPath); err != nil {
			t.Fatal(err)
		}
	}
}

// mintAfter is a `tailscale cert` that takes d and then does what mint does.
func mintAfter(d time.Duration, mint tailscaleMint) tailscaleMint {
	return func(ctx context.Context, name, certPath, keyPath string) error {
		time.Sleep(d)
		return mint(ctx, name, certPath, keyPath)
	}
}

// mintOverwritten is a `tailscale cert` whose pair another call has replaced by
// the time the bridge reads it: the files stay as that one left them.
func mintOverwritten(context.Context, string, string, string) error { return nil }

// tailscaleNames is a `tailscale status` that gives the bridge this name.
func tailscaleNames(name string) tailscaleAnswer {
	info := fakeNodeInfo()
	info.MagicDNSName = name
	info.NodeName, info.TailnetSuffix, _ = strings.Cut(name, ".")
	return tailscaleSays(info, nil)
}

// clickThenLeave is a click whose browser goes away after stay.
func clickThenLeave(a *tailscaleAutoPilot, stay time.Duration) tailscaleStatus {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(stay, cancel)
	return a.RefreshNow(ctx)
}

// wantPair requires that a handshake for name gets the pair with this end, valid
// for that name, or with noPair the bridge's own certificate. A handshake on the
// home network gets the bridge's own either way.
func (c *tailscaleChecks) wantPair(t *testing.T, name string, end time.Duration) {
	t.Helper()
	if servedFor(t, c.a, "bridge.local") != c.own {
		t.Errorf("at %v a handshake on the home network does not get the bridge's own certificate", time.Since(c.began))
	}
	got := servedFor(t, c.a, name)
	if end == noPair {
		if got != c.own {
			t.Errorf("at %v a handshake for %s gets a certificate for %v, want the bridge's own",
				time.Since(c.began), name, got.Leaf.DNSNames)
		}
		return
	}
	if !got.Leaf.NotAfter.Equal(c.began.Add(end)) || got.Leaf.VerifyHostname(name) != nil {
		t.Errorf("at %v a handshake for %s gets the certificate for %v that ends at %v, want one for that name that ends at %v",
			time.Since(c.began), name, got.Leaf.DNSNames, got.Leaf.NotAfter.Sub(c.began), end)
	}
}

// wantReport requires what the tile shows and the bridge's addresses follow:
// this name, a certificate with this end or, with noPair, none, and an error
// that begins with this text or, with "", none.
func (c *tailscaleChecks) wantReport(t *testing.T, name string, end time.Duration, lastError string) {
	t.Helper()
	type report struct {
		Name           string
		Present, HTTPS bool
		End            time.Duration
		LastError      string
	}
	snap := c.a.Snapshot()
	got := report{snap.MagicDNSName, snap.CertPresent, snap.HTTPSCertsEnabled, noPair, snap.LastError}
	if snap.CertNotAfter != nil {
		got.End = snap.CertNotAfter.Sub(c.began)
	}
	if lastError != "" && strings.HasPrefix(got.LastError, lastError) {
		got.LastError = lastError
	}
	if want := (report{name, end != noPair, end != noPair, end, lastError}); got != want {
		t.Errorf("at %v the bridge reports %+v, want %+v", time.Since(c.began), got, want)
	}
}

// wantMintedFor requires that certificates were asked for these names, one after
// another, and for no others.
func (c *tailscaleChecks) wantMintedFor(t *testing.T, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.mintedFor, want) {
		t.Errorf("by %v certificates were asked for %q, want %q", time.Since(c.began), c.mintedFor, want)
	}
}

// wantUnchanged requires that play leaves the certificate for name, the snapshot
// and the log as they are.
func (c *tailscaleChecks) wantUnchanged(t *testing.T, name string, end time.Duration, play func()) {
	t.Helper()
	snap, said := c.a.Snapshot(), c.stdout.String()+c.stderr.String()
	c.wantPair(t, name, end)
	play()
	c.wantPair(t, name, end)
	if got := c.a.Snapshot(); !reflect.DeepEqual(got, snap) {
		t.Errorf("at %v the snapshot is %+v, want it left at %+v", time.Since(c.began), got, snap)
	}
	if got := c.stdout.String() + c.stderr.String(); got != said {
		t.Errorf("at %v the log holds %q, want it left at %q", time.Since(c.began), got, said)
	}
}

// TestAStartAfterARenameGetsACertificateForTheNewName pins a rename that the
// bridge finds as it starts. The pair it kept is fresh, but for the old name.
func TestAStartAfterARenameGetsACertificateForTheNewName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startTailscaleChecks(t, tailscaleScript{
			answers: []tailscaleAnswer{tailscaleNames(renamedMachine)},
			mints:   []tailscaleMint{pairUntil(nextEnd)},
			disk:    pairOnDisk(firstEnd, nameBefore),
		})
		c.wantPair(t, renamedMachine, nextEnd)
		c.wantReport(t, renamedMachine, nextEnd, "")

		c.at(tailscaleDay)
		c.wantAsked(t, 0, tailscaleDay)
		c.wantMinted(t, 0)
		c.wantMintedFor(t, renamedMachine)
	})
}

// TestARenameWhileTheBridgeRunsGetsACertificateForTheNewName pins the two ways a
// running bridge finds a rename, the daily check and the button, for a machine
// that was renamed and for a tailnet.
func TestARenameWhileTheBridgeRunsGetsACertificateForTheNewName(t *testing.T) {
	for _, name := range []string{renamedMachine, renamedTailnet} {
		script := tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleNames(name)},
			mints:   []tailscaleMint{pairUntil(nextEnd)},
			disk:    pairOnDisk(firstEnd, nameBefore),
		}
		tailscaleCase(t, name+" at the daily check", script, func(t *testing.T, c *tailscaleChecks) {
			c.wantPair(t, nameBefore, firstEnd)

			c.at(tailscaleDay)
			c.wantPair(t, name, nextEnd)
			c.wantReport(t, name, nextEnd, "")
			c.wantMinted(t, tailscaleDay)
			c.wantMintedFor(t, name)
		})
		tailscaleCase(t, name+" with the button", script, func(t *testing.T, c *tailscaleChecks) {
			c.wantPair(t, nameBefore, firstEnd)

			c.at(time.Hour)
			if got := c.a.RefreshNow(t.Context()); !reflect.DeepEqual(got, c.a.Snapshot()) {
				t.Errorf("the click was answered with %+v, want the snapshot it left, %+v", got, c.a.Snapshot())
			}
			c.wantPair(t, name, nextEnd)
			c.wantReport(t, name, nextEnd, "")

			c.at(tailscaleDay)
			c.wantAsked(t, 0, time.Hour, tailscaleDay)
			c.wantMinted(t, time.Hour)
			c.wantMintedFor(t, name)
		})
	}
}

// TestARenameLeavesNoCertificateForTheOldName pins what a handshake gets and the
// bridge reports from the rename it finds to the new name's certificate, which
// takes minutes or, where the mint is refused, a day: the bridge's own
// certificate, and the new name with none.
func TestARenameLeavesNoCertificateForTheOldName(t *testing.T) {
	answers := []tailscaleAnswer{tailscaleUp, tailscaleNames(renamedMachine)}
	folder := func(c *tailscaleChecks) string { return filepath.Join(c.dataDir, "tls") }

	for _, files := range []struct {
		name string
		gone bool
	}{
		{"with the pair on disk", false},
		{"with the files gone", true},
	} {
		tailscaleCase(t, "a mint that is refused "+files.name,
			tailscaleScript{
				answers: answers,
				mints:   []tailscaleMint{mintAfter(time.Minute, mintRefused), pairUntil(nextEnd)},
				disk:    pairOnDisk(firstEnd, nameBefore),
			},
			func(t *testing.T, c *tailscaleChecks) {
				c.wantPair(t, nameBefore, firstEnd)
				if files.gone {
					if err := os.RemoveAll(folder(c)); err != nil {
						t.Fatal(err)
					}
				}

				c.at(tailscaleDay + 30*time.Second)
				c.wantPair(t, renamedMachine, noPair)
				c.wantReport(t, renamedMachine, noPair, "")

				c.at(tailscaleDay + time.Minute)
				c.wantPair(t, renamedMachine, noPair)
				c.wantReport(t, renamedMachine, noPair, mintRefusal)

				c.at(2*tailscaleDay + time.Minute)
				c.wantMinted(t, tailscaleDay, 2*tailscaleDay+time.Minute)
				c.wantMintedFor(t, renamedMachine, renamedMachine)
				c.wantPair(t, renamedMachine, nextEnd)
				c.wantReport(t, renamedMachine, nextEnd, "")
			})
	}

	// The loop makes the mint that this click began, within the first wait.
	tailscaleCase(t, "a click whose browser goes away in the mint",
		tailscaleScript{
			answers: answers,
			mints:   []tailscaleMint{mintHangs, pairUntil(nextEnd)},
			disk:    pairOnDisk(firstEnd, nameBefore),
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.wantPair(t, nameBefore, firstEnd)

			c.at(time.Hour)
			clickThenLeave(c.a, 5*time.Second)
			c.wantPair(t, renamedMachine, noPair)
			c.wantReport(t, renamedMachine, noPair, "")

			c.at(time.Hour + 35*time.Second)
			c.wantAsked(t, 0, time.Hour, time.Hour+35*time.Second)
			c.wantPair(t, renamedMachine, nextEnd)
			c.wantReport(t, renamedMachine, nextEnd, "")
		})

	tailscaleCase(t, "no folder for the certificate",
		tailscaleScript{
			answers: answers,
			mints:   []tailscaleMint{pairUntil(nextEnd)},
			disk:    pairOnDisk(firstEnd, nameBefore),
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.wantPair(t, nameBefore, firstEnd)
			if err := os.RemoveAll(folder(c)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(folder(c), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			c.at(tailscaleDay)
			c.wantMinted(t)
			c.wantPair(t, renamedMachine, noPair)
			c.wantReport(t, renamedMachine, noPair, "create ")
		})
}

// TestACertificateThatHasEndedIsNotReported pins a pair for the right name whose
// renewal is refused: once it has ended, a handshake gets the bridge's own
// certificate, and the bridge no longer says that it has another.
func TestACertificateThatHasEndedIsNotReported(t *testing.T) {
	refusedWith := func(end time.Duration) tailscaleScript {
		return tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp},
			mints:   []tailscaleMint{mintRefused},
			disk:    pairOnDisk(end, nameBefore),
		}
	}
	tailscaleCase(t, "before the start", refusedWith(-time.Hour), func(t *testing.T, c *tailscaleChecks) {
		c.wantMinted(t, 0)
		c.wantPair(t, nameBefore, noPair)
		c.wantReport(t, nameBefore, noPair, mintRefusal)
	})
	tailscaleCase(t, "while the bridge runs", refusedWith(36*time.Hour), func(t *testing.T, c *tailscaleChecks) {
		c.at(tailscaleDay)
		c.wantPair(t, nameBefore, 36*time.Hour)
		c.wantReport(t, nameBefore, 36*time.Hour, mintRefusal)

		c.at(2 * tailscaleDay)
		c.wantPair(t, nameBefore, noPair)
		c.wantReport(t, nameBefore, noPair, mintRefusal)
	})
}

// TestAMintedCertificateForAnotherNameIsNotServed pins a mint that ends well and
// leaves a pair no client of the bridge would take. It is an error, and an older
// pair that is still valid goes on serving.
func TestAMintedCertificateForAnotherNameIsNotServed(t *testing.T) {
	const refusal = "load freshly-minted cert: not valid for bridge.example.ts.net now"
	forAnother := pairUntil(80*tailscaleDay, "another.example.ts.net")

	tailscaleCase(t, "with no other pair",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp},
			mints:   []tailscaleMint{forAnother},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.wantMinted(t, 0)
			c.wantPair(t, nameBefore, noPair)
			c.wantReport(t, nameBefore, noPair, refusal)
			wantLines(t, "stdout", c.stdout)
			wantLines(t, "stderr", c.stderr, "tailscale (startup): "+refusal)
		})

	tailscaleCase(t, "beside a valid pair near its end",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp},
			mints:   []tailscaleMint{forAnother, pairUntil(nextEnd)},
			disk:    pairOnDisk(dueInADay, nameBefore),
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(tailscaleDay)
			c.wantMinted(t, tailscaleDay)
			c.wantPair(t, nameBefore, dueInADay)
			c.wantReport(t, nameBefore, dueInADay, refusal)
			wantLines(t, "stdout", c.stdout)

			c.at(2 * tailscaleDay)
			c.wantPair(t, nameBefore, nextEnd)
			c.wantReport(t, nameBefore, nextEnd, "")
		})
}

// TestACertificateValidForTheNameStays pins the pairs a client of the bridge
// takes. A fresh one saves the mint, and one near its end serves until its
// renewal has come.
func TestACertificateValidForTheNameStays(t *testing.T) {
	for _, pair := range []struct {
		what, name string
		end        time.Duration
	}{
		{"for the name itself", nameBefore, firstEnd},
		{"in other letter case", "Bridge.Example.TS.net", firstEnd},
		{"with a wildcard for the tailnet", "*.example.ts.net", firstEnd},
		// Valid from the 30th day: a small computer without a clock starts in the
		// past, and its pair is no worse for that.
		{"from a day the clock has not reached", nameBefore, 120 * tailscaleDay},
	} {
		tailscaleCase(t, "a fresh one "+pair.what,
			tailscaleScript{
				answers: []tailscaleAnswer{tailscaleUp},
				mints:   []tailscaleMint{mintRefused},
				disk:    pairOnDisk(pair.end, pair.name),
			},
			func(t *testing.T, c *tailscaleChecks) {
				c.wantPair(t, nameBefore, pair.end)

				c.at(tailscaleDay)
				c.wantAsked(t, 0, tailscaleDay)
				c.wantMinted(t)
				c.wantPair(t, nameBefore, pair.end)
				c.wantReport(t, nameBefore, pair.end, "")
			})
	}

	tailscaleCase(t, "one near its end while its renewal is refused",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp},
			mints:   []tailscaleMint{mintAfter(time.Minute, mintRefused)},
			disk:    pairOnDisk(dueInADay, nameBefore),
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(tailscaleDay + 30*time.Second)
			c.wantMinted(t, tailscaleDay)
			c.wantPair(t, nameBefore, dueInADay)
			c.wantReport(t, nameBefore, dueInADay, "")

			c.at(tailscaleDay + time.Minute)
			c.wantPair(t, nameBefore, dueInADay)
			c.wantReport(t, nameBefore, dueInADay, mintRefusal)
		})
}

// TestALateMintForTheOldNameChangesNothing pins a rename that falls into a mint.
// One check asks for a certificate for the old name and waits. A click then
// finds the new name and gets one for it. Whatever becomes of the first mint,
// what is served, reported and logged stays as the click left it, and so does
// the time of the next check.
func TestALateMintForTheOldNameChangesNothing(t *testing.T) {
	answers := []tailscaleAnswer{tailscaleUp, tailscaleUp, tailscaleNames(renamedMachine)}

	for _, late := range []struct {
		how   string
		mint  tailscaleMint
		takes time.Duration
		then  time.Duration // the end of the pair that serves after the next check
	}{
		// This one leaves its pair on disk, so the next check asks for another.
		{"succeeds", mintAfter(5*time.Minute, pairUntil(80*tailscaleDay)), 5 * time.Minute, 91 * tailscaleDay},
		{"finds the click's pair in its files", mintAfter(5*time.Minute, mintOverwritten), 5 * time.Minute, nextEnd},
		{"is refused", mintAfter(5*time.Minute, mintRefused), 5 * time.Minute, nextEnd},
		{"runs to its limit", mintHangs, 10 * time.Minute, nextEnd},
	} {
		tailscaleCase(t, "a daily check whose mint "+late.how,
			tailscaleScript{
				answers: answers,
				mints:   []tailscaleMint{late.mint, pairUntil(nextEnd), pairUntil(91 * tailscaleDay)},
				disk:    pairOnDisk(dueInADay, nameBefore),
			},
			func(t *testing.T, c *tailscaleChecks) {
				c.at(tailscaleDay + time.Minute)
				c.a.RefreshNow(t.Context())
				c.wantMintedFor(t, nameBefore, renamedMachine)
				c.wantReport(t, renamedMachine, nextEnd, "")
				c.wantUnchanged(t, renamedMachine, nextEnd, func() { c.at(tailscaleDay + late.takes) })

				c.at(2*tailscaleDay + late.takes)
				c.wantAsked(t, 0, tailscaleDay, tailscaleDay+time.Minute, 2*tailscaleDay+late.takes)
				c.wantPair(t, renamedMachine, late.then)
				c.wantReport(t, renamedMachine, late.then, "")
			})
	}

	tailscaleCase(t, "a click whose browser goes away in the mint",
		tailscaleScript{
			answers: answers,
			mints:   []tailscaleMint{mintHangs, pairUntil(nextEnd)},
			disk:    pairOnDisk(dueInADay, nameBefore),
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(13 * time.Hour)
			answered := make(chan tailscaleStatus, 1)
			go func() { answered <- clickThenLeave(c.a, 2*time.Minute) }()

			c.at(13*time.Hour + time.Minute)
			c.a.RefreshNow(t.Context())
			c.wantMintedFor(t, nameBefore, renamedMachine)
			c.wantReport(t, renamedMachine, nextEnd, "")
			c.wantUnchanged(t, renamedMachine, nextEnd, func() {
				if got := <-answered; !reflect.DeepEqual(got, c.a.Snapshot()) {
					t.Errorf("the late click was answered with %+v, want the newer one's snapshot, %+v", got, c.a.Snapshot())
				}
			})

			c.at(tailscaleDay)
			c.wantAsked(t, 0, 13*time.Hour, 13*time.Hour+time.Minute, tailscaleDay)
		})
}

// TestDisableDuringAMintLeavesNothingOfIt pins the other thing that overtakes a
// mint. Disable ends the scheduled checks and not a click, whose mint then comes
// to its end with Tailscale turned off.
func TestDisableDuringAMintLeavesNothingOfIt(t *testing.T) {
	for _, late := range []struct {
		how  string
		mint tailscaleMint
	}{
		{"succeeds", pairUntil(nextEnd)},
		{"is refused", mintRefused},
	} {
		tailscaleCase(t, "a click whose mint then "+late.how,
			tailscaleScript{
				answers: []tailscaleAnswer{tailscaleUp},
				mints:   []tailscaleMint{mintRefused, mintAfter(20*time.Second, late.mint)},
				disk:    emptyDisk,
			},
			func(t *testing.T, c *tailscaleChecks) {
				c.at(time.Hour)
				go c.a.RefreshNow(t.Context())
				c.at(time.Hour + 10*time.Second)
				c.wantMinted(t, 0, time.Hour)
				c.a.Disable()
				c.wantUnchanged(t, nameBefore, noPair, func() { c.at(time.Hour + 20*time.Second) })
			})
	}
}

// TestAClickAfterARenameIsNotHeldBackByTheLastMint pins the button's 30 seconds
// between two mints, which hold for one name: a click 10 seconds after a refused
// mint for the old name asks for the new one's certificate, and a second click
// for that name does not. A missed check between them says nothing of the name,
// so the old one is still the one to compare with.
func TestAClickAfterARenameIsNotHeldBackByTheLastMint(t *testing.T) {
	click := func(t *testing.T, c *tailscaleChecks, when time.Duration) {
		c.at(when)
		c.a.RefreshNow(t.Context())
	}
	tailscaleCase(t, "right after it",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleNames(renamedMachine)},
			mints:   []tailscaleMint{mintRefused},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.wantReport(t, nameBefore, noPair, mintRefusal)

			click(t, c, 10*time.Second)
			c.wantMinted(t, 0, 10*time.Second)
			c.wantMintedFor(t, nameBefore, renamedMachine)
			c.wantReport(t, renamedMachine, noPair, mintRefusal)

			click(t, c, 25*time.Second)
			c.wantAsked(t, 0, 10*time.Second, 25*time.Second)
			c.wantMinted(t, 0, 10*time.Second)
			c.wantReport(t, renamedMachine, noPair, mintRefusal)
		})

	tailscaleCase(t, "after a missed check",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleNames(renamedMachine)},
			mints:   []tailscaleMint{mintRefused},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			click(t, c, 5*time.Second)
			click(t, c, 10*time.Second)
			c.wantAsked(t, 0, 5*time.Second, 10*time.Second)
			c.wantMinted(t, 0, 10*time.Second)
			c.wantMintedFor(t, nameBefore, renamedMachine)
			c.wantReport(t, renamedMachine, noPair, mintRefusal)
		})
}
