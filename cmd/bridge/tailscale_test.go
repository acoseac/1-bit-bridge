package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	servertailscale "github.com/acoseac/1-bit-bridge/internal/tailscale"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// TestWarnLECertExpiringSoon pins the 30-day threshold and the
// expired/expiring/fresh tri-state. Same test affordance shape as
// the other pure-helper tests in this repo — no autopilot
// construction, no I/O.
func TestWarnLECertExpiringSoon(t *testing.T) {
	now := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		notAfter    time.Time
		wantContain string // "" means: must return empty
	}{
		{
			name:        "zero_time_returns_empty",
			notAfter:    time.Time{},
			wantContain: "",
		},
		{
			name:        "90_days_out_returns_empty",
			notAfter:    now.Add(90 * 24 * time.Hour),
			wantContain: "",
		},
		{
			name:        "31_days_out_returns_empty",
			notAfter:    now.Add(31 * 24 * time.Hour),
			wantContain: "",
		},
		{
			name:        "30_days_exact_warns",
			notAfter:    now.Add(30 * 24 * time.Hour),
			wantContain: "expires in 30 days",
		},
		{
			name:        "15_days_warns",
			notAfter:    now.Add(15 * 24 * time.Hour),
			wantContain: "expires in 15 days",
		},
		{
			name:        "1_day_warns",
			notAfter:    now.Add(1 * 24 * time.Hour),
			wantContain: "expires in 1 days",
		},
		{
			name:        "expired_3_days_ago",
			notAfter:    now.Add(-3 * 24 * time.Hour),
			wantContain: "EXPIRED (3 days past)",
		},
		{
			name:        "expired_1_year_ago",
			notAfter:    now.Add(-365 * 24 * time.Hour),
			wantContain: "EXPIRED (365 days past)",
		},
		{
			// Sub-day expiry rounds UP: pre-fix integer truncation
			// printed "0 days past" for a cert expired < 24h ago.
			name:        "expired_12_hours_ago_rounds_up",
			notAfter:    now.Add(-12 * time.Hour),
			wantContain: "EXPIRED (1 days past)",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := warnLECertExpiringSoon("bridge.tailnet-12345.ts.net", c.notAfter, now)
			if c.wantContain == "" {
				if got != "" {
					t.Errorf("want empty, got %q", got)
				}
				return
			}
			if !strings.Contains(got, c.wantContain) {
				t.Errorf("missing %q substring; got %q", c.wantContain, got)
			}
			// magicDNS argument MUST appear so the operator can tell which
			// cert the warning refers to (relevant when running multiple
			// bridges on the same host).
			if !strings.Contains(got, "bridge.tailnet-12345.ts.net") {
				t.Errorf("warning missing magicDNS name; got %q", got)
			}
			// Warnings MUST point at the diagnostic command operators
			// can run for context — without it the warning is just noise.
			if !strings.Contains(got, "bridge tailscale status") {
				t.Errorf("warning missing diagnostic-command hint; got %q", got)
			}
		})
	}
}

// TestWarnLECertExpiringSoon_BoundaryExactly30Days documents the
// inclusive-equals semantics at the 30-day boundary. A cert at
// exactly 30 days is INSIDE the warning window (matches the
// `<= 30` style in `bridge cert info`).
func TestWarnLECertExpiringSoon_BoundaryExactly30Days(t *testing.T) {
	now := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	// Use a time exactly 30 days minus 1 hour to avoid the floor
	// boundary; documents the same intent as the table-driven case.
	cert30dExact := now.Add(30*24*time.Hour - time.Hour)
	msg := warnLECertExpiringSoon("foo.ts.net", cert30dExact, now)
	if msg == "" {
		t.Errorf("expected warning at the 30-day boundary, got empty string")
	}
	cert30d1s := now.Add(30*24*time.Hour + time.Second)
	if warnLECertExpiringSoon("foo.ts.net", cert30d1s, now) != "" {
		t.Errorf("expected NO warning at 30 days + 1 second")
	}
}

// fakeNodeInfo is what a healthy `tailscale status --json` reports for
// a node with MagicDNS on: everything detectAndMint needs to go on to
// the mint.
func fakeNodeInfo() servertailscale.NodeInfo {
	return servertailscale.NodeInfo{
		CLIAvailable:  true,
		BinaryPath:    "/fake/tailscale",
		NodeName:      "bridge",
		MagicDNSName:  "bridge.example.ts.net",
		TailnetSuffix: "example.ts.net",
	}
}

// scriptedCLI is a tailscaleCLI whose two calls are closures, so a test
// can make either one behave like the real CLI under a kill.
type scriptedCLI struct {
	detect func(ctx context.Context) (servertailscale.NodeInfo, error)
	mint   func(ctx context.Context, certPath, keyPath string) error
}

func (c scriptedCLI) Detect(ctx context.Context) (servertailscale.NodeInfo, error) {
	return c.detect(ctx)
}

func (c scriptedCLI) MintCert(ctx context.Context, _, _, certPath, keyPath string) error {
	return c.mint(ctx, certPath, keyPath)
}

// loadTestCert mints a self-signed pair for host under dir and loads it
// the way the auto-pilot loads an LE cert, Leaf included.
func loadTestCert(t *testing.T, dir, name, host string) *tls.Certificate {
	t.Helper()
	certPath, keyPath := filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := servertls.Generate(certPath, keyPath, host); err != nil {
		t.Fatal(err)
	}
	c, err := servertls.LoadTailscaleCertFromDisk(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// servingAutoPilot is an auto-pilot in the state a successful mint
// leaves: the LE cert installed, the MagicDNS suffix routed to it, and
// a snapshot saying so. Returns the LE cert, so a test can ask whether a
// *.ts.net handshake still gets it.
func servingAutoPilot(t *testing.T, cli tailscaleCLI) (a *tailscaleAutoPilot, le *tls.Certificate, stdout, stderr *safeBuffer) {
	t.Helper()
	dir := t.TempDir()
	mgr := servertls.NewManager(loadTestCert(t, dir, "self", "localhost"))
	le = loadTestCert(t, dir, "le", "bridge.example.ts.net")
	mgr.SetTailscaleCert(le)
	mgr.SetMagicDNSSuffix("example.ts.net")
	stdout, stderr = &safeBuffer{}, &safeBuffer{}
	a = newTailscaleAutoPilot(filepath.Join(dir, "data"), "127.0.0.1:7788", mgr, cli, stdout, stderr)
	a.publish(tailscaleStatus{
		CLIAvailable:      true,
		MagicDNSName:      "bridge.example.ts.net",
		HTTPSCertsEnabled: true,
		CertPresent:       true,
	})
	return a, le, stdout, stderr
}

// servedFor reports the certificate a handshake for sni is given.
func servedFor(t *testing.T, a *tailscaleAutoPilot, sni string) *tls.Certificate {
	t.Helper()
	c, err := a.certManager.Get(&tls.ClientHelloInfo{ServerName: sni})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestACancelledTailscalePassChangesNothing pins what detectAndMint does
// when its context is CANCELLED while a CLI call runs: nothing. It logs
// no failure, publishes no snapshot, and leaves the LE cert serving.
//
// Three things cancel that context, and none is a failure: shutdown,
// Disable(), and the admin client that pressed "Re-mint now" going away
// (RefreshNow runs on the request's context). The pass used to treat
// all three as a failed CLI call. A cancelled `tailscale status` read
// as "detect failed", and that branch unloads the LE cert and the
// MagicDNS suffix, so closing the console tab mid-refresh left every
// *.ts.net client on the self-signed cert until the next successful
// pass, a day away on the renewer. Shutdown only made it noise ("mint
// failed: context canceled"), but serve now waits for this pass, so
// that noise would land in the journal on every shutdown that
// interrupted one.
//
// A DEADLINE is different: a CLI that ran out of time failed, and the
// last case pins that it is still reported as one.
func TestACancelledTailscalePassChangesNothing(t *testing.T) {
	killedStatus := errors.New("tailscale status: signal: killed")
	cases := []struct {
		name string
		cli  scriptedCLI
	}{
		{
			name: "cancelled during tailscale status",
			cli: scriptedCLI{
				detect: func(ctx context.Context) (servertailscale.NodeInfo, error) {
					<-ctx.Done()
					return servertailscale.NodeInfo{CLIAvailable: true, BinaryPath: "/fake/tailscale"}, killedStatus
				},
				mint: func(context.Context, string, string) error {
					t.Error("a pass cancelled during detect went on to mint")
					return nil
				},
			},
		},
		{
			name: "cancelled during tailscale cert",
			cli: scriptedCLI{
				detect: func(context.Context) (servertailscale.NodeInfo, error) { return fakeNodeInfo(), nil },
				mint: func(ctx context.Context, _, _ string) error {
					<-ctx.Done()
					return ctx.Err() // what MintCert returns for a cancel
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, le, _, stderr := servingAutoPilot(t, tc.cli)
			before := a.Snapshot()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			got := a.RefreshNow(ctx)

			assertPassChangedNothing(t, a, le, stderr, before, got)
		})
	}

	t.Run("a deadline is still a failure", func(t *testing.T) {
		a, _, _, stderr := servingAutoPilot(t, scriptedCLI{
			detect: func(ctx context.Context) (servertailscale.NodeInfo, error) {
				<-ctx.Done()
				return servertailscale.NodeInfo{CLIAvailable: true, BinaryPath: "/fake/tailscale"}, killedStatus
			},
			mint: func(context.Context, string, string) error { return nil },
		})
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()

		a.RefreshNow(ctx)

		if s := stderr.String(); !strings.Contains(s, "detect failed") {
			t.Errorf("a `tailscale status` that ran out of time was not reported: stderr=%q", s)
		}
		if a.Snapshot().CertPresent {
			t.Error("a failed detect left the snapshot claiming a cert is present")
		}
	})
}

// TestACompletedTailscaleCallIsAppliedAfterACancel pins the other edge
// of passCancelled: only an ERROR the cancel caused is quiet. A call
// that completed reports a fact about the host, and the pass applies it
// even when the context has been cancelled by the time the call returns.
// A detect that found MagicDNS off unloads the LE cert, as it always
// has. A mint that wrote a fresh pair gets it installed and reported.
// Checking the context again after a success, proposed in review on
// #997, would turn a completed "Re-mint now" into a silent no-op, with
// the fresh pair sitting on disk unused.
func TestACompletedTailscaleCallIsAppliedAfterACancel(t *testing.T) {
	t.Run("a detect that completed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a, le, _, _ := servingAutoPilot(t, scriptedCLI{
			detect: func(context.Context) (servertailscale.NodeInfo, error) {
				cancel() // the admin client leaves as the answer arrives
				return servertailscale.NodeInfo{
					CLIAvailable: true,
					BinaryPath:   "/fake/tailscale",
					NodeName:     "bridge",
					LastError:    "MagicDNS not enabled in tailnet",
				}, nil
			},
			mint: func(context.Context, string, string) error {
				t.Error("MagicDNS is off, so there was nothing to mint")
				return nil
			},
		})

		got := a.RefreshNow(ctx)

		if servedFor(t, a, "bridge.example.ts.net") == le {
			t.Error("the pass ignored a completed detect that found MagicDNS off")
		}
		if got.CertPresent || got.LastError == "" {
			t.Errorf("a completed detect that found MagicDNS off was answered with %+v", got)
		}
	})

	t.Run("a mint that completed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a, le, stdout, _ := servingAutoPilot(t, scriptedCLI{
			detect: func(context.Context) (servertailscale.NodeInfo, error) { return fakeNodeInfo(), nil },
			mint: func(_ context.Context, certPath, keyPath string) error {
				defer cancel() // the admin client leaves as the mint returns
				return servertls.Generate(certPath, keyPath, "bridge.example.ts.net")
			},
		})

		got := a.RefreshNow(ctx)

		if c := servedFor(t, a, "bridge.example.ts.net"); c == le || c == nil {
			t.Error("a mint that completed was not installed, because the context had been cancelled since")
		}
		if !got.CertPresent {
			t.Errorf("a mint that completed was answered with %+v", got)
		}
		if s := stdout.String(); !strings.Contains(s, "minted LE cert for bridge.example.ts.net") {
			t.Errorf("a mint that completed was not reported: %q", s)
		}
	})
}

// assertPassChangedNothing checks the state a cancelled pass must leave:
// the LE cert still serving *.ts.net, nothing logged, the snapshot as it
// was, and RefreshNow answering with that same snapshot. Split out of the
// test body to keep its nesting shallow (SonarCloud go:S3776).
func assertPassChangedNothing(t *testing.T, a *tailscaleAutoPilot, le *tls.Certificate, stderr *safeBuffer, before, got tailscaleStatus) {
	t.Helper()
	if servedFor(t, a, "bridge.example.ts.net") != le {
		t.Error("a cancelled pass unloaded the LE cert: a *.ts.net handshake now gets the " +
			"self-signed one, until a later pass succeeds")
	}
	if s := stderr.String(); s != "" {
		t.Errorf("a cancelled pass reported a failure: %q", s)
	}
	if after := a.Snapshot(); !reflect.DeepEqual(after, before) {
		t.Errorf("a cancelled pass published a snapshot:\n before %+v\n after  %+v", before, after)
	}
	if !reflect.DeepEqual(got, before) {
		t.Errorf("RefreshNow answered a cancelled pass with %+v, want the unchanged %+v", got, before)
	}
}

// TestAMintedTailscaleCertIsReportedOnServesStdout pins the happy path
// through the tailscaleCLI seam, and where its one line goes. The
// "minted LE cert" line went to os.Stdout while every other line the
// auto-pilot prints went to serve's own streams. In production the two
// are the same file, but a boot test's is a buffer, so on a host
// running tailscaled the line escaped into `go test`'s output, printed
// by whichever test happened to be running. The flake that
// TestServeWaitsForAnInFlightTailscaleMint pins was first read beside
// one such line, from a run that had passed.
func TestAMintedTailscaleCertIsReportedOnServesStdout(t *testing.T) {
	a, le, stdout, stderr := servingAutoPilot(t, scriptedCLI{
		detect: func(context.Context) (servertailscale.NodeInfo, error) { return fakeNodeInfo(), nil },
		mint: func(_ context.Context, certPath, keyPath string) error {
			return servertls.Generate(certPath, keyPath, "bridge.example.ts.net")
		},
	})

	got := a.RefreshNow(context.Background())

	if !got.CertPresent || got.LastError != "" {
		t.Fatalf("a mint that succeeded was reported as %+v; stderr=%q", got, stderr.String())
	}
	if c := servedFor(t, a, "bridge.example.ts.net"); c == le || c == nil {
		t.Error("the freshly minted cert was not installed")
	}
	if s := stdout.String(); !strings.Contains(s, "tailscale (admin): minted LE cert for bridge.example.ts.net") {
		t.Errorf("the mint was not reported on serve's stdout: %q", s)
	}
}

// The cases below run the auto-pilot through its real Start, RefreshNow and
// Disable over a scripted Tailscale, each in a synctest bubble: a day of
// waiting takes no time there, and a check comes at the instant its wait ends
// or not at all. The waits are written out, not read from the code.

// tailscaleDay is the wait after a settled answer.
const tailscaleDay = 24 * time.Hour

// tailscaleAnswer is what one `tailscale status` answers.
type tailscaleAnswer func(ctx context.Context) (servertailscale.NodeInfo, error)

// tailscaleMint is what one `tailscale cert` does when it is asked for name.
type tailscaleMint func(ctx context.Context, name, certPath, keyPath string) error

// tailscaleSays is a `tailscale status` that answers at once.
func tailscaleSays(info servertailscale.NodeInfo, err error) tailscaleAnswer {
	return func(context.Context) (servertailscale.NodeInfo, error) { return info, err }
}

// tailscaleFails is a `tailscale status` that ends with this error at once.
func tailscaleFails(text string) tailscaleAnswer {
	return tailscaleSays(servertailscale.NodeInfo{
		CLIAvailable: true, BinaryPath: "/fake/tailscale", LastError: text,
	}, errors.New(text))
}

// tailscaleAfter is an answer that takes d to come, whatever its context does.
func tailscaleAfter(d time.Duration, answer tailscaleAnswer) tailscaleAnswer {
	return func(ctx context.Context) (servertailscale.NodeInfo, error) {
		time.Sleep(d)
		return answer(ctx)
	}
}

// tailscaleHangs is a `tailscale status` that ends only when its context does.
func tailscaleHangs(ctx context.Context) (servertailscale.NodeInfo, error) {
	<-ctx.Done()
	return tailscaleFails("tailscale status: signal: killed")(ctx)
}

var (
	tailscaleUp   = tailscaleSays(fakeNodeInfo(), nil)
	tailscaleDown = tailscaleFails("tailscale status: exit status 1")

	// The two answers without an error that hold no usable name, as a daemon
	// gives them that is still starting.
	tailscaleNoSuffix = tailscaleSays(servertailscale.NodeInfo{
		CLIAvailable: true, BinaryPath: "/fake/tailscale", NodeName: "bridge",
		LastError: "MagicDNS not enabled in tailnet",
	}, nil)
	tailscaleNoName = tailscaleSays(servertailscale.NodeInfo{
		CLIAvailable: true, BinaryPath: "/fake/tailscale", TailnetSuffix: "example.ts.net",
	}, nil)

	tailscaleNotInstalled = tailscaleSays(servertailscale.NodeInfo{}, nil)
)

// mintsAPair is a `tailscale cert` that writes a fresh pair.
func mintsAPair(_ context.Context, name, certPath, keyPath string) error {
	return servertls.Generate(certPath, keyPath, name)
}

// mintRefused is the `tailscale cert` of a tailnet without HTTPS certificates.
func mintRefused(context.Context, string, string, string) error {
	return servertailscale.ErrHTTPSCertsDisabled
}

// mintHangs is a `tailscale cert` that ends only when its context does.
func mintHangs(ctx context.Context, _, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// tailscaleScript is what Tailscale does in one case: its answers one after
// another, the last one for every later check, and its mints the same way.
type tailscaleScript struct {
	answers []tailscaleAnswer
	mints   []tailscaleMint                    // nil: each writes a fresh pair
	disk    func(t *testing.T, dataDir string) // nil: freshPairOnDisk
	slowLog bool                               // stderr takes a minute for each line
}

// freshPairOnDisk puts a pair where the mint would, fresh enough to end a pass
// before it mints.
func freshPairOnDisk(t *testing.T, dataDir string) {
	t.Helper()
	certPath, keyPath := servertailscale.LECertPaths(dataDir)
	if err := mintsAPair(t.Context(), fakeNodeInfo().MagicDNSName, certPath, keyPath); err != nil {
		t.Fatal(err)
	}
}

// emptyDisk leaves no pair, so a complete answer goes on to its mint.
func emptyDisk(*testing.T, string) { /* nothing to put there */ }

// nth is a list's nth item, and its last one past the end.
func nth[T any](items []T, n int) T { return items[min(n, len(items))-1] }

// tailscaleChecks is an auto-pilot started over a script, the tailscaleCLI that
// plays the script to it, and the instants at which it asked Tailscale and
// minted, counted from its start.
type tailscaleChecks struct {
	a              *tailscaleAutoPilot
	script         tailscaleScript
	own            *tls.Certificate // the bridge's own certificate
	dataDir        string
	stdout, stderr *safeBuffer
	began          time.Time
	cancel         context.CancelFunc // ends the context Start was given
	ended          chan struct{}      // closed once what Start joins on its WaitGroup has ended

	mu            sync.Mutex
	asked, minted []time.Duration
	mintedFor     []string // the name each mint was asked for
}

func (c *tailscaleChecks) Detect(ctx context.Context) (servertailscale.NodeInfo, error) {
	return nth(c.script.answers, c.note(&c.asked))(ctx)
}

func (c *tailscaleChecks) MintCert(ctx context.Context, _, name, certPath, keyPath string) error {
	c.mu.Lock()
	c.mintedFor = append(c.mintedFor, name)
	c.mu.Unlock()
	return nth(c.script.mints, c.note(&c.minted))(ctx, name, certPath, keyPath)
}

// slowLog is a stream that takes a minute for each line, as a full pipe whose
// reader is behind.
type slowLog struct{ io.Writer }

func (s slowLog) Write(p []byte) (int, error) {
	time.Sleep(time.Minute)
	return s.Writer.Write(p)
}

// startTailscaleChecks starts an auto-pilot over the script and lets its first
// pass run as far as it goes. The case's end stops the auto-pilot and joins it.
func startTailscaleChecks(t *testing.T, s tailscaleScript) *tailscaleChecks {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	c := &tailscaleChecks{
		own:     loadTestCert(t, dir, "self", "localhost"),
		dataDir: filepath.Join(dir, "data"),
		stdout:  &safeBuffer{},
		stderr:  &safeBuffer{},
		began:   time.Now(),
		cancel:  cancel,
		ended:   make(chan struct{}),
	}
	var stderr io.Writer = c.stderr
	if s.slowLog {
		stderr = slowLog{c.stderr}
	}
	if s.mints == nil {
		s.mints = []tailscaleMint{mintsAPair}
	}
	if s.disk == nil {
		s.disk = freshPairOnDisk
	}
	s.disk(t, c.dataDir)
	c.script = s
	c.a = newTailscaleAutoPilot(c.dataDir, "127.0.0.1:7788", servertls.NewManager(c.own), c, c.stdout, stderr)
	var wg sync.WaitGroup
	c.a.Start(ctx, &wg)
	go func() {
		wg.Wait()
		close(c.ended)
	}()
	t.Cleanup(func() {
		cancel()
		<-c.ended
	})
	synctest.Wait()
	return c
}

// tailscaleCase plays one case in a bubble of its own.
func tailscaleCase(t *testing.T, name string, s tailscaleScript, play func(t *testing.T, c *tailscaleChecks)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { play(t, startTailscaleChecks(t, s)) })
	})
}

// note adds this instant to a list and returns the list's length.
func (c *tailscaleChecks) note(list *[]time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	*list = append(*list, time.Since(c.began))
	return len(*list)
}

// at moves the clock to when and lets what is due by then finish.
func (c *tailscaleChecks) at(when time.Duration) {
	time.Sleep(time.Until(c.began.Add(when)))
	synctest.Wait()
}

// wantAsked requires that Tailscale was asked at these instants and no others.
func (c *tailscaleChecks) wantAsked(t *testing.T, want ...time.Duration) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.asked, want) {
		t.Errorf("by %v Tailscale was asked at %v, want %v", time.Since(c.began), c.asked, want)
	}
}

// wantMinted requires that a certificate was asked for at these instants and
// no others.
func (c *tailscaleChecks) wantMinted(t *testing.T, want ...time.Duration) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.minted, want) {
		t.Errorf("by %v a certificate was minted at %v, want %v", time.Since(c.began), c.minted, want)
	}
}

// wantRoute requires that a handshake for the name Tailscale gave the bridge
// gets the pair on disk or, with there false, the bridge's own certificate. A
// handshake on the home network gets the bridge's own either way.
func (c *tailscaleChecks) wantRoute(t *testing.T, there bool) {
	t.Helper()
	if servedFor(t, c.a, "bridge.local") != c.own {
		t.Errorf("at %v a handshake on the home network does not get the bridge's own certificate", time.Since(c.began))
	}
	got := servedFor(t, c.a, "bridge.example.ts.net")
	if !there {
		if got != c.own {
			t.Errorf("at %v a handshake for the Tailscale name does not get the bridge's own certificate", time.Since(c.began))
		}
		return
	}
	pair, err := servertls.LoadTailscaleCertFromDisk(servertailscale.LECertPaths(c.dataDir))
	if err != nil {
		t.Errorf("at %v there is no pair on disk to serve: %v", time.Since(c.began), err)
		return
	}
	if !got.Leaf.Equal(pair.Leaf) {
		t.Errorf("at %v a handshake for the Tailscale name does not get the pair on disk", time.Since(c.began))
	}
}

// wantEnded requires that what Start joins on its WaitGroup has ended.
func (c *tailscaleChecks) wantEnded(t *testing.T) {
	t.Helper()
	select {
	case <-c.ended:
	default:
		t.Errorf("at %v the auto-pilot still runs", time.Since(c.began))
	}
}

// wantLines requires that a stream holds these lines and nothing else.
func wantLines(t *testing.T, stream string, got *safeBuffer, want ...string) {
	t.Helper()
	if lines := strings.Join(append(want, ""), "\n"); got.String() != lines {
		t.Errorf("%s holds %q, want %q", stream, got.String(), lines)
	}
}

// TestTheBridgeAsksTailscaleAgainAfterAMissedStart pins what a reboot needs:
// the bridge is up before Tailscale is, its first check misses, and 30 seconds
// later it asks again and serves the certificate that was on disk all along.
// The daemon's answer while it starts may be an error, or no error and no name
// yet.
func TestTheBridgeAsksTailscaleAgainAfterAMissedStart(t *testing.T) {
	for _, first := range []struct {
		name   string
		answer tailscaleAnswer
	}{
		{"an error", tailscaleDown},
		{"no suffix yet", tailscaleNoSuffix},
		{"a suffix and no name yet", tailscaleNoName},
	} {
		tailscaleCase(t, first.name, tailscaleScript{answers: []tailscaleAnswer{first.answer, tailscaleUp}},
			func(t *testing.T, c *tailscaleChecks) {
				c.wantRoute(t, false)
				c.at(29 * time.Second)
				c.wantAsked(t, 0)
				c.wantRoute(t, false)

				c.at(30 * time.Second)
				c.wantAsked(t, 0, 30*time.Second)
				c.wantMinted(t)
				c.wantRoute(t, true)
				snap := c.a.Snapshot()
				if snap.MagicDNSName != "bridge.example.ts.net" || !snap.CertPresent || snap.LastError != "" {
					t.Errorf("once Tailscale has answered the snapshot is %+v", snap)
				}
			})
	}
}

// TestAMissedDailyTailscaleCheckIsAskedAgain pins the same for a Tailscale that
// restarts while the daily check runs.
func TestAMissedDailyTailscaleCheckIsAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startTailscaleChecks(t, tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleUp},
		})
		c.wantRoute(t, true)

		c.at(tailscaleDay)
		c.wantAsked(t, 0, tailscaleDay)
		c.wantRoute(t, false)

		c.at(tailscaleDay + 30*time.Second)
		c.wantAsked(t, 0, tailscaleDay, tailscaleDay+30*time.Second)
		c.wantMinted(t)
		c.wantRoute(t, true)
	})
}

// TestARemintClickAndTheTailscaleScheduleShareTheOutcome pins what the
// console's button does to the waits. A click that finds Tailscale gone, or
// back, sets the next check as the schedule's own answer would, and no other
// click moves it.
func TestARemintClickAndTheTailscaleScheduleShareTheOutcome(t *testing.T) {
	tailscaleCase(t, "a miss in the daily wait",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(12 * time.Hour)
			c.a.RefreshNow(t.Context())
			c.wantRoute(t, false)

			c.at(12*time.Hour + 30*time.Second)
			c.wantAsked(t, 0, 12*time.Hour, 12*time.Hour+30*time.Second)
			c.wantRoute(t, true)
		})

	tailscaleCase(t, "an answer in a short wait",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleDown, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			c.a.RefreshNow(t.Context())
			c.wantRoute(t, true)
			wantLines(t, "stdout", c.stdout, "tailscale (admin): bridge.example.ts.net is back")

			c.at(10*time.Second + tailscaleDay)
			c.wantAsked(t, 0, 10*time.Second, 10*time.Second+tailscaleDay)
		})

	tailscaleCase(t, "three misses in a short wait",
		tailscaleScript{answers: append(slices.Repeat([]tailscaleAnswer{tailscaleDown}, 5), tailscaleUp)},
		func(t *testing.T, c *tailscaleChecks) {
			for _, when := range []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second} {
				c.at(when)
				c.a.RefreshNow(t.Context())
			}
			c.at(90 * time.Second)
			c.wantAsked(t, 0, 5*time.Second, 10*time.Second, 15*time.Second, 30*time.Second, 90*time.Second)
			c.wantRoute(t, true)
		})

	// clickAndLeave is a click whose client goes away 5 seconds later.
	clickAndLeave := func(t *testing.T, c *tailscaleChecks) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(5*time.Second, cancel)
		c.a.RefreshNow(ctx)
	}
	tailscaleCase(t, "a client that leaves in the daily wait",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleUp, tailscaleHangs, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(12 * time.Hour)
			clickAndLeave(t, c)
			c.wantRoute(t, true)

			c.at(tailscaleDay)
			c.wantAsked(t, 0, 12*time.Hour, tailscaleDay)
			c.wantRoute(t, true)
		})
	tailscaleCase(t, "a client that leaves in a short wait",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleDown, tailscaleHangs, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			clickAndLeave(t, c)
			c.wantRoute(t, false)

			c.at(30 * time.Second)
			c.wantAsked(t, 0, 10*time.Second, 30*time.Second)
			c.wantRoute(t, true)
		})

	// The click has found Tailscale again and only its mint is cut off. The loop
	// makes the next one within the first wait, not a day later.
	tailscaleCase(t, "a client that leaves in the mint",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleDown, tailscaleUp},
			mints:   []tailscaleMint{mintHangs, mintsAPair},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			clickAndLeave(t, c)
			c.wantRoute(t, false)

			c.at(45 * time.Second)
			c.wantAsked(t, 0, 10*time.Second, 45*time.Second)
			c.wantMinted(t, 10*time.Second, 45*time.Second)
			c.wantRoute(t, true)
			if snap := c.a.Snapshot(); !snap.CertPresent || snap.LastError != "" {
				t.Errorf("after the loop's mint the snapshot is %+v", snap)
			}

			c.at(45*time.Second + tailscaleDay)
			c.wantAsked(t, 0, 10*time.Second, 45*time.Second, 45*time.Second+tailscaleDay)
		})

	tailscaleCase(t, "an answer the mint limit holds back",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleUp},
			mints:   []tailscaleMint{mintRefused, mintsAPair},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			missed := c.a.RefreshNow(t.Context())
			c.at(20 * time.Second)
			if got := c.a.RefreshNow(t.Context()); !reflect.DeepEqual(got, missed) {
				t.Errorf("a click inside the mint limit was answered with %+v, want the last snapshot, %+v", got, missed)
			}

			c.at(40 * time.Second)
			c.wantAsked(t, 0, 10*time.Second, 20*time.Second, 40*time.Second)
			c.wantMinted(t, 0, 40*time.Second)
			c.wantRoute(t, true)
		})

	tailscaleCase(t, "a miss while a scheduled mint runs",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleUp},
			mints: []tailscaleMint{func(ctx context.Context, name, certPath, keyPath string) error {
				time.Sleep(20 * time.Second)
				return mintsAPair(ctx, name, certPath, keyPath)
			}},
			disk: emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			c.a.RefreshNow(t.Context())
			c.at(20 * time.Second)
			c.wantRoute(t, false)

			c.at(50 * time.Second)
			c.wantAsked(t, 0, 10*time.Second, 50*time.Second)
			c.wantMinted(t, 0)
			c.wantRoute(t, true)
		})

	// A miss has taken the name away and shown itself on the tile before it
	// moves the schedule, so nothing of it is still to come when a later answer
	// brings the name back for a day.
	tailscaleCase(t, "a miss whose log line is held up",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleUp, tailscaleDown, tailscaleUp}, slowLog: true},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(12 * time.Hour)
			c.a.RefreshNow(t.Context()) // returns a minute later, with the next check done
			c.wantAsked(t, 0, 12*time.Hour, 12*time.Hour+30*time.Second)
			c.wantRoute(t, true)
			if snap := c.a.Snapshot(); !snap.CertPresent || snap.LastError != "" {
				t.Errorf("after the later answer the snapshot is %+v", snap)
			}
		})

	tailscaleCase(t, "a miss while a scheduled check runs and misses too",
		tailscaleScript{answers: []tailscaleAnswer{
			tailscaleUp, tailscaleAfter(10*time.Second, tailscaleDown), tailscaleDown, tailscaleUp,
		}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(tailscaleDay + 5*time.Second)
			c.a.RefreshNow(t.Context())

			c.at(tailscaleDay + 70*time.Second)
			c.wantAsked(t, 0, tailscaleDay, tailscaleDay+5*time.Second, tailscaleDay+70*time.Second)
			c.wantRoute(t, true)
		})
}

// TestTailscaleIsAskedLessOftenTheLongerItIsDown pins the waits: 30 seconds
// after a first miss, twice as long after each further one, 15 minutes at most
// for as long as it takes, a day after an answer, and 30 seconds again at the
// next miss.
func TestTailscaleIsAskedLessOftenTheLongerItIsDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := startTailscaleChecks(t, tailscaleScript{answers: append(
			slices.Repeat([]tailscaleAnswer{tailscaleDown}, 8), tailscaleUp, tailscaleDown, tailscaleUp)})
		asked := []time.Duration{0}
		for _, wait := range []time.Duration{
			30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
			15 * time.Minute, 15 * time.Minute, 15 * time.Minute, tailscaleDay, 30 * time.Second,
		} {
			asked = append(asked, asked[len(asked)-1]+wait)
		}
		c.at(asked[len(asked)-1])
		c.wantAsked(t, asked...)
		c.wantRoute(t, true)
	})
}

// TestASettledTailscaleAnswerWaitsForTheDailyCheck pins the answers after which
// asking sooner would gain nothing: a host without Tailscale, and a complete
// answer whatever became of the certificate after it, since mints have a quota.
// Each ends a row of misses too.
func TestASettledTailscaleAnswerWaitsForTheDailyCheck(t *testing.T) {
	for _, tc := range []struct {
		name          string
		script        tailscaleScript
		asked, minted []time.Duration
	}{
		{
			name:   "no Tailscale on the host",
			script: tailscaleScript{answers: []tailscaleAnswer{tailscaleNotInstalled}},
			asked:  []time.Duration{0, tailscaleDay},
		},
		{
			name: "a mint that is refused",
			script: tailscaleScript{
				answers: []tailscaleAnswer{tailscaleUp},
				mints:   []tailscaleMint{mintRefused},
				disk:    emptyDisk,
			},
			asked:  []time.Duration{0, tailscaleDay},
			minted: []time.Duration{0, tailscaleDay},
		},
		{
			name:   "no Tailscale on the host after a miss",
			script: tailscaleScript{answers: []tailscaleAnswer{tailscaleDown, tailscaleNotInstalled}},
			asked:  []time.Duration{0, 30 * time.Second, 30*time.Second + tailscaleDay},
		},
		{
			name: "no folder for the certificate after a miss",
			script: tailscaleScript{
				answers: []tailscaleAnswer{tailscaleDown, tailscaleUp},
				disk: func(t *testing.T, dataDir string) {
					t.Helper()
					if err := os.MkdirAll(dataDir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dataDir, "tls"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				},
			},
			asked: []time.Duration{0, 30 * time.Second, 30*time.Second + tailscaleDay},
		},
	} {
		tailscaleCase(t, tc.name, tc.script, func(t *testing.T, c *tailscaleChecks) {
			c.at(tc.asked[len(tc.asked)-1])
			c.wantAsked(t, tc.asked...)
			c.wantMinted(t, tc.minted...)
		})
	}
}

// TestATailscaleCallThatHangsEndsWithItsLimit pins the two limits that keep one
// call from ending every later check: 30 seconds for the check, which is then a
// miss, and 10 minutes for the mint, which is then a failed mint.
func TestATailscaleCallThatHangsEndsWithItsLimit(t *testing.T) {
	tailscaleCase(t, "the check",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleHangs, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(29 * time.Second)
			wantLines(t, "stderr", c.stderr)
			c.at(30 * time.Second)
			wantLines(t, "stderr", c.stderr, "tailscale (startup): detect failed: tailscale status: signal: killed")

			c.at(60 * time.Second)
			c.wantAsked(t, 0, 60*time.Second)
			c.wantRoute(t, true)
		})

	tailscaleCase(t, "the first mint",
		tailscaleScript{
			answers: []tailscaleAnswer{tailscaleUp},
			mints:   []tailscaleMint{mintHangs, mintsAPair},
			disk:    emptyDisk,
		},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10*time.Minute - time.Second)
			wantLines(t, "stderr", c.stderr)
			c.at(10 * time.Minute)
			wantLines(t, "stderr", c.stderr, "tailscale (startup): mint failed: context deadline exceeded")

			c.at(10*time.Minute + tailscaleDay)
			c.wantAsked(t, 0, 10*time.Minute+tailscaleDay)
			c.wantMinted(t, 0, 10*time.Minute+tailscaleDay)
			c.wantRoute(t, true)
		})
}

// TestMissedTailscaleChecksKeepTheLogShort pins what a Tailscale that is down
// for hours writes: its first miss, a later one only where its text is another,
// every miss of the button, and one line once the name is back. An answer with
// no name in it writes nothing, before or after.
func TestMissedTailscaleChecksKeepTheLogShort(t *testing.T) {
	const (
		down   = "tailscale (startup): detect failed: tailscale status: exit status 1"
		isBack = "tailscale (retry): bridge.example.ts.net is back"
	)
	tailscaleCase(t, "ten equal misses then another one",
		tailscaleScript{answers: append(slices.Repeat([]tailscaleAnswer{tailscaleDown}, 10),
			tailscaleFails("tailscale status: exit status 2"), tailscaleUp)},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(75*time.Minute + 30*time.Second) // the tenth
			wantLines(t, "stderr", c.stderr, down)
			c.at(90*time.Minute + 30*time.Second)
			wantLines(t, "stderr", c.stderr, down, "tailscale (retry): detect failed: tailscale status: exit status 2")
			wantLines(t, "stdout", c.stdout)
			c.at(105*time.Minute + 30*time.Second)
			wantLines(t, "stdout", c.stdout, isBack)
		})

	tailscaleCase(t, "ten answers with no name",
		tailscaleScript{answers: append(slices.Repeat([]tailscaleAnswer{tailscaleNoSuffix}, 10), tailscaleUp)},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(90*time.Minute + 30*time.Second)
			c.wantRoute(t, true)
			wantLines(t, "stderr", c.stderr)
			wantLines(t, "stdout", c.stdout)
		})

	tailscaleCase(t, "an answer with no name between two equal misses",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleDown, tailscaleNoSuffix, tailscaleDown, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(3*time.Minute + 30*time.Second)
			wantLines(t, "stderr", c.stderr, down)
			wantLines(t, "stdout", c.stdout, isBack)
		})

	tailscaleCase(t, "an equal miss of the button",
		tailscaleScript{answers: append(slices.Repeat([]tailscaleAnswer{tailscaleDown}, 3), tailscaleUp)},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(10 * time.Second)
			c.a.RefreshNow(t.Context())
			c.at(90 * time.Second)
			wantLines(t, "stderr", c.stderr, down, "tailscale (admin): detect failed: tailscale status: exit status 1")
			wantLines(t, "stdout", c.stdout, isBack)
		})

	tailscaleCase(t, "the same miss a day later",
		tailscaleScript{answers: []tailscaleAnswer{tailscaleDown, tailscaleUp, tailscaleDown, tailscaleUp}},
		func(t *testing.T, c *tailscaleChecks) {
			c.at(60*time.Second + tailscaleDay)
			wantLines(t, "stderr", c.stderr, down, "tailscale (renew): detect failed: tailscale status: exit status 1")
			wantLines(t, "stdout", c.stdout, isBack, isBack)
		})
}

// TestAStoppedTailscaleCheckAsksNothingMore pins the stop, in a short wait and
// while a check runs: serve's own, which leaves the snapshot as it was, and
// Disable, whose snapshot stays. Neither is followed by a check, a certificate
// or a line, and a click that Disable overtakes changes nothing either.
func TestAStoppedTailscaleCheckAsksNothingMore(t *testing.T) {
	switchedOff := tailscaleStatus{
		LastError: "Tailscale integration disabled by operator (Settings → Networking → tailscale.mode)",
	}
	for _, during := range []struct {
		name   string
		answer tailscaleAnswer
	}{
		{"a short wait", tailscaleDown},
		{"a check", tailscaleHangs},
	} {
		for _, stop := range []struct {
			name string
			do   func(c *tailscaleChecks)
			want func(before tailscaleStatus) tailscaleStatus
		}{
			{
				"a cancelled context", func(c *tailscaleChecks) { c.cancel() },
				func(before tailscaleStatus) tailscaleStatus { return before },
			},
			{
				"Disable", func(c *tailscaleChecks) { c.a.Disable() },
				func(tailscaleStatus) tailscaleStatus { return switchedOff },
			},
		} {
			tailscaleCase(t, stop.name+" in "+during.name,
				tailscaleScript{answers: []tailscaleAnswer{during.answer, tailscaleUp}},
				func(t *testing.T, c *tailscaleChecks) {
					c.at(10 * time.Second)
					want, said := stop.want(c.a.Snapshot()), c.stderr.String()
					stop.do(c)
					synctest.Wait()
					c.wantEnded(t)

					c.at(48 * time.Hour)
					c.wantAsked(t, 0)
					c.wantRoute(t, false)
					if got := c.a.Snapshot(); !reflect.DeepEqual(got, want) {
						t.Errorf("after the stop the snapshot is %+v, want %+v", got, want)
					}
					if got := c.stdout.String() + c.stderr.String(); got != said {
						t.Errorf("the stop left the log at %q, and it now holds %q", said, got)
					}
				})
		}
	}

	for _, late := range []struct {
		name   string
		answer tailscaleAnswer
	}{
		{"misses", tailscaleDown},
		{"is answered", tailscaleUp},
	} {
		tailscaleCase(t, "Disable during a click that then "+late.name,
			tailscaleScript{answers: []tailscaleAnswer{tailscaleUp, tailscaleAfter(20*time.Second, late.answer)}},
			func(t *testing.T, c *tailscaleChecks) {
				time.AfterFunc(10*time.Second, c.a.Disable)
				c.a.RefreshNow(t.Context())
				c.wantEnded(t)
				c.wantRoute(t, false)
				if got := c.a.Snapshot(); !reflect.DeepEqual(got, switchedOff) {
					t.Errorf("after Disable the snapshot is %+v, want %+v", got, switchedOff)
				}
				wantLines(t, "stderr", c.stderr)
				wantLines(t, "stdout", c.stdout)
			})
	}
}
