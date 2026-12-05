package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/mpd"
)

// Backlog B650 through bridge doctor and the console's doctor: a library root
// whose mount does not answer is named within the doctor's bound, by the CLI
// and by the console's runner, which asks it once however often it runs, and
// the config's load, whose validation resolves each root where
// upscale.variantsDir or upscale.tempDir is set, is bounded beside it. No
// filesystem a test can make stops answering, so the root is stood in for
// where each step touches it (rootStall): the probe's stat and listing, fields
// of the RootProbes the run uses (doctor.NewRootProbesForTest), and
// config.Load's resolution of the roots (config.SetRootContainmentForTest).

// doctorRootsBound is how long the tests' runners wait for a work on a root.
const doctorRootsBound = 300 * time.Millisecond

// doctorAnsweringBound is how long a case's runner waits for its roots where
// every root answers and the case reads what each one answered: no root that
// answers comes near it, however loaded the host, and the case's deadline is
// past it.
const doctorAnsweringBound = 10 * time.Second

// doctorRootsDeadline is how long a test waits for a run a root holds before
// it fails by its own deadline, never by hanging the suite: the run waited on
// the root with no end until B650.
const doctorRootsDeadline = 90 * time.Second

// doctorRunMargin is what a whole doctor run may take past the bound for its
// other checks: the host's service manager, ports and the like.
const doctorRunMargin = 20 * time.Second

// rootStall stands in for every touch of the roots it holds: the probe's stat
// and listing, and config.Load's resolution of the roots, none of which
// answers until letGo. It counts the probes begun of each root (its stats)
// and the loads that met it before it was let go, and, of every root, the
// stats and the listings that have returned.
type rootStall struct {
	held    map[string]bool
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	stats   map[string]int
	loads   map[string]int
	statted map[string]int
	listed  map[string]int
}

func newRootStall(held ...string) *rootStall {
	s := &rootStall{held: map[string]bool{}, release: make(chan struct{}), stats: map[string]int{}, loads: map[string]int{},
		statted: map[string]int{}, listed: map[string]int{}}
	for _, r := range held {
		s.held[r] = true
	}
	return s
}

func (s *rootStall) stat(p string) (fs.FileInfo, error) {
	s.mu.Lock()
	s.stats[p]++
	s.mu.Unlock()
	if s.held[p] {
		<-s.release
	}
	fi, err := os.Stat(p)
	s.mu.Lock()
	s.statted[p]++
	s.mu.Unlock()
	return fi, err
}

func (s *rootStall) readDir(p string) ([]fs.DirEntry, error) {
	if s.held[p] {
		<-s.release
	}
	entries, err := os.ReadDir(p)
	s.mu.Lock()
	s.listed[p]++
	s.mu.Unlock()
	return entries, err
}

// probed says a probe of root has made its stat and its listing.
func (s *rootStall) probed(root string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statted[root] > 0 && s.listed[root] > 0
}

// contain is Validate's containment check as a held root makes it: it waits,
// in the load that asks, until the root is let go.
func (s *rootStall) contain(candidate string, roots []string) string {
	for _, r := range roots {
		if !s.held[r] {
			continue
		}
		select {
		case <-s.release:
		default:
			s.mu.Lock()
			s.loads[r]++
			s.mu.Unlock()
			<-s.release
		}
		break
	}
	return fsutil.IsUnderAny(candidate, roots)
}

func (s *rootStall) letGo() { s.once.Do(func() { close(s.release) }) }

func (s *rootStall) statsOf(root string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats[root]
}

func (s *rootStall) loadsOf(root string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads[root]
}

// stallProbes is a runner's RootProbes over s, waiting bound, with Load's
// containment stood in for by s's for the rest of the test. Its cleanups let
// s's roots answer, wait for every work to end, and only then put the
// containment back, which a load still out reads.
func stallProbes(t *testing.T, s *rootStall, bound time.Duration) *doctor.RootProbes {
	t.Helper()
	p := doctor.NewRootProbesForTest(bound, s.stat, s.readDir)
	t.Cleanup(config.SetRootContainmentForTest(s.contain))
	t.Cleanup(func() {
		s.letGo()
		if !p.DrainForTest(30 * time.Second) {
			t.Error("a work on a root was still out 30s after its roots answered")
		}
	})
	return p
}

// standInCLIRoots is stallProbes made the CLI's works on the roots
// (cliRootProbes) for the rest of the test, put back once every work has
// ended. A test that calls it does not call t.Parallel.
func standInCLIRoots(t *testing.T, s *rootStall) *doctor.RootProbes {
	t.Helper()
	prev := cliRootProbes
	t.Cleanup(func() { cliRootProbes = prev })
	p := stallProbes(t, s, doctorRootsBound)
	cliRootProbes = p
	return p
}

// standInCLIProbes makes p the CLI's works on the roots (cliRootProbes) for
// the rest of the test, and puts the process's back once every work p holds
// has ended. A test that calls it does not call t.Parallel.
func standInCLIProbes(t *testing.T, p *doctor.RootProbes) {
	t.Helper()
	prev := cliRootProbes
	t.Cleanup(func() {
		if !p.DrainForTest(30 * time.Second) {
			t.Error("a work on a root was still out 30s after the test")
		}
		cliRootProbes = prev
	})
	cliRootProbes = p
}

// rootsInstall writes base/bridge.yaml over two roots, healthy and dead, each
// a directory holding one file, with MPD off and, where sidecars,
// upscale.variantsDir and upscale.tempDir set outside both: the settings whose
// validation resolves every root. It returns the config's path and the roots.
func rootsInstall(t *testing.T, sidecars bool) (path, healthy, dead string) {
	t.Helper()
	base := t.TempDir()
	healthy, dead = filepath.Join(base, "Music"), filepath.Join(base, "NAS")
	for _, r := range []string{healthy, dead} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r, "01.flac"), []byte{0}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf("libraryRoots:\n  - %s\n  - %s\nlistenAddress: \"127.0.0.1:0\"\nadminAddress: \"127.0.0.1:0\"\ndataDir: %s\noutput:\n  mpd: off\n",
		healthy, dead, filepath.Join(base, "data"))
	if sidecars {
		body += fmt.Sprintf("upscale:\n  variantsDir: %s\n  tempDir: %s\n", filepath.Join(base, "variants"), filepath.Join(base, "scratch"))
	}
	path = filepath.Join(base, "bridge.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, healthy, dead
}

// doctorWithin runs fn on a goroutine of its own and waits
// doctorRootsDeadline for it, answering what it returned and how long it
// took: a test of a root that does not answer fails by its own deadline.
func doctorWithin[T any](t *testing.T, what string, fn func() T) (T, time.Duration) {
	t.Helper()
	done := make(chan T, 1)
	start := time.Now()
	go func() { done <- fn() }()
	select {
	case v := <-done:
		return v, time.Since(start)
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("%s did not return within %s: a root that does not answer held it", what, doctorRootsDeadline)
		panic("unreachable")
	}
}

// doctorPrinted is what bridge doctor printed and its exit code.
type doctorPrinted struct {
	code int
	out  string
}

// bridgeDoctorOver runs bridge doctor over the config at path, bounded by the
// test's deadline.
func bridgeDoctorOver(t *testing.T, path string) (doctorPrinted, time.Duration) {
	t.Helper()
	return doctorWithin(t, "bridge doctor", func() doctorPrinted {
		var out, errOut strings.Builder
		code := doctorCmd([]string{"--config", path}, &out, &errOut)
		return doctorPrinted{code, stripANSI(out.String() + errOut.String())}
	})
}

// reportRow is the index in a printed doctor report's lines of check's own
// row, or -1 when there is none: the line printReport writes for the check,
// its first field a status's badge (its colour stripped) and its second, the
// name column, check itself. A lookup of check's name anywhere in a line took
// another line for the row: on Linux the player-dac line's hint, "… or with
// bridge output dac bind", holds " dac " above the checklist's dac row
// (B1022FU).
func reportRow(lines []string, check string) int {
	for i, l := range lines {
		if f := strings.Fields(stripANSI(l)); len(f) >= 2 && f[1] == check && isStatusBadge(f[0]) {
			return i
		}
	}
	return -1
}

// isStatusBadge reports whether field is the badge printReport writes for one
// of the doctor's statuses (badgeForStatus), its colour stripped.
func isStatusBadge(field string) bool {
	for _, s := range []doctor.Status{doctor.OK, doctor.Warn, doctor.Fail} {
		if field == strings.TrimSpace(stripANSI(badgeForStatus(s))) {
			return true
		}
	}
	return false
}

// reportHint is the hint printed under check's line in a doctor report, or ""
// when there is none: only the line right after check's own row (reportRow).
func reportHint(report, check string) string {
	lines := strings.Split(report, "\n")
	if i := reportRow(lines, check); i >= 0 && i+1 < len(lines) {
		if h := strings.TrimSpace(lines[i+1]); strings.HasPrefix(h, "↳ ") {
			return strings.TrimPrefix(h, "↳ ")
		}
	}
	return ""
}

// printedLine is a check's line as printReport prints it without colour,
// trimmed as reportLine trims it.
func printedLine(status doctor.Status, name, summary string) string {
	return strings.TrimSpace(stripANSI(fmt.Sprintf("%s %-18s  %s", badgeForStatus(status), name, summary)))
}

// reportNames is the name of every line of a printed doctor report, in order.
func reportNames(report string) []string {
	var names []string
	for _, l := range strings.Split(report, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && strings.HasPrefix(f[0], "[") && strings.HasSuffix(f[0], "]") {
			names = append(names, f[1])
		}
	}
	return names
}

// TestTheReportsHelpersReadACheckByItsOwnRow: reportHint, reportLine and
// hintUnder find a check by its own row in a printed doctor report, a status's
// badge and the name column (reportRow), never by its name inside another
// line, and read a hint only on the line right under that row. The report is
// printReport's own, in the shape bridge doctor prints on Linux, so the case
// runs on every platform: the player-dac line, its hint naming `bridge output
// dac bind`, above the checklist's dac row and a fix of its own, which a
// lookup of " dac " anywhere read as no fix (B1022FU).
func TestTheReportsHelpersReadACheckByItsOwnRow(t *testing.T) {
	const dacFix = "Check the player's DAC binding before changing MPD's output."
	var b strings.Builder
	printReport(&b, doctor.Report{Checks: []doctor.Check{
		{Name: playerDACCheckName, Status: doctor.Warn, Summary: "not checked: no DAC is bound to the player",
			Hint: "bind one on the console's Player page, or with bridge output dac bind"},
		{Name: "player", Status: doctor.Fail, Summary: "Volumio is installed, but MPD is not answering on port 6600",
			Hint: "Start MPD on this box."},
		{Name: "dac", Status: doctor.Warn, Summary: "The bridge's own player is on", Hint: dacFix},
		{Name: "music", Status: doctor.OK, Summary: "Ready"},
		{Name: "phone", Status: doctor.Warn, Summary: "No phone is paired", Hint: "Pair a phone."},
	}})
	report := stripANSI(b.String())
	if got := reportHint(report, "dac"); got != dacFix {
		t.Errorf("reportHint read the dac row's fix as %q, want %q; the report:\n%s", got, dacFix, report)
	}
	if got, want := hintUnder(report, "dac"), "↳ "+dacFix; got != want {
		t.Errorf("hintUnder read the dac row's fix as %q, want %q", got, want)
	}
	if got, want := reportLine(report, "dac"), printedLine(doctor.Warn, "dac", "The bridge's own player is on"); got != want {
		t.Errorf("reportLine read the dac row as %q, want %q", got, want)
	}
	// An ok row prints no hint, and the next row's is not its; a check the
	// report does not grade has neither a line nor a hint.
	if got := reportHint(report, "music"); got != "" {
		t.Errorf("reportHint read %q under the music row, which prints none", got)
	}
	if line, hint := reportLine(report, "player-storage"), reportHint(report, "player-storage"); line != "" || hint != "" {
		t.Errorf("a check the report does not grade read as the line %q and the hint %q", line, hint)
	}
	// The first field is a status's badge, its colour stripped: a hint whose
	// second word is the name is no row.
	lines := []string{"    ↳ dac first: a hint whose second word is a check's name",
		"  " + ansiYellow + "[warn]" + cReset + " dac                 the row"}
	if got := reportRow(lines, "dac"); got != 1 {
		t.Errorf("reportRow found the dac row at line %d, want 1", got)
	}
}

// consoleRun runs the console's doctor runner on ctx, bounded by the test's
// deadline, and returns its lines by name.
func consoleRun(t *testing.T, ctx context.Context, runner func(context.Context) *admin.DoctorReport) (map[string]admin.DoctorCheck, time.Duration) {
	t.Helper()
	rep, took := doctorWithin(t, "the console's doctor", func() *admin.DoctorReport { return runner(ctx) })
	lines := map[string]admin.DoctorCheck{}
	for _, c := range rep.Checks {
		lines[c.Name] = c
	}
	return lines, took
}

// TestBridgeDoctorNamesARootThatDoesNotAnswerAndGoesOn is B650's first case
// through the CLI's entry point: bridge doctor over a config whose second
// root's mount does not answer returns within the bound and a margin, fails
// library-roots naming that root as configured and not the other, exits 1,
// and prints every line it prints once the root answers. Red on main, whose
// library-roots stat'ed the root on the doctor's goroutine: bridge doctor
// printed nothing and never returned.
func TestBridgeDoctorNamesARootThatDoesNotAnswerAndGoesOn(t *testing.T) {
	path, healthy, dead := rootsInstall(t, false)
	s := newRootStall(dead)
	p := standInCLIRoots(t, s)
	got, took := bridgeDoctorOver(t, path)
	if limit := doctorRootsBound + doctorRunMargin; took > limit {
		t.Errorf("bridge doctor took %s, past the bound and a margin for its other checks (%s)", took, limit)
	}
	if got.code != 1 {
		t.Errorf("bridge doctor exited %d, want 1 for the fail", got.code)
	}
	want := fmt.Sprintf("library root %s did not answer within %s: its mount may be stalled", dead, doctorRootsBound)
	if line, hint := reportLine(got.out, "library-roots"), reportHint(got.out, "library-roots"); !strings.HasPrefix(line, "[FAIL]") || !strings.Contains(hint, want) {
		t.Errorf("library-roots = %q, %q; want a fail saying %q\n%s", line, hint, want, got.out)
	}
	if strings.Contains(got.out, healthy) {
		t.Errorf("the report names the root that answers:\n%s", got.out)
	}
	s.letGo()
	if !p.DrainForTest(30 * time.Second) {
		t.Fatal("the probe was still out once its root answered")
	}
	again, _ := bridgeDoctorOver(t, path)
	if names, healthyNames := reportNames(got.out), reportNames(again.out); strings.Join(names, " ") != strings.Join(healthyNames, " ") {
		t.Errorf("the report over a root that does not answer has the lines %v, and once it answers %v; want the same", names, healthyNames)
	}
	if line := reportLine(again.out, "library-roots"); !strings.HasPrefix(line, "[ok]") {
		t.Errorf("once the root answers, library-roots = %q, want ok", line)
	}
}

// TestBridgeDoctorBoundsTheLoadOfAConfigThatSetsItsSidecarDirectories is
// Codex's first note on the brief: with upscale.variantsDir and
// upscale.tempDir set, config.Load's validation resolves every root, so a dead
// mount held bridge doctor before any check ran. The load is bounded too, the
// roots probed beside it: config-file fails in the words of a load that did
// not finish, its hint naming root validation, or the load's slow read of the
// file, as what holds it, library-roots names the root, the lines that grade
// what the config sets say they were not checked, and the run takes the one
// bound. A config that sets neither loads without asking the root.
func TestBridgeDoctorBoundsTheLoadOfAConfigThatSetsItsSidecarDirectories(t *testing.T) {
	path, _, dead := rootsInstall(t, true)
	s := newRootStall(dead)
	standInCLIRoots(t, s)
	got, took := bridgeDoctorOver(t, path)
	if limit := doctorRootsBound + doctorRunMargin; took > limit {
		t.Errorf("bridge doctor took %s, past the bound and a margin (%s)", took, limit)
	}
	if got.code != 1 {
		t.Errorf("bridge doctor exited %d, want 1", got.code)
	}
	if line, want := reportLine(got.out, "config-file"), printedLine(doctor.Fail, "config-file", fmt.Sprintf("%s: its load did not finish within %s", path, doctorRootsBound)); line != want {
		t.Errorf("config-file = %q, want %q", line, want)
	}
	if hint := reportHint(got.out, "config-file"); !strings.Contains(hint, "upscale.variantsDir and upscale.tempDir") ||
		!strings.Contains(hint, "root validation, or the load's slow read of the file, holds it") {
		t.Errorf("config-file's hint does not say what holds the load: %q", hint)
	}
	if hint := reportHint(got.out, "library-roots"); !strings.Contains(hint, fmt.Sprintf("library root %s did not answer within %s", dead, doctorRootsBound)) {
		t.Errorf("library-roots' hint = %q, want the root named\n%s", hint, got.out)
	}
	if line := reportLine(got.out, "port-api"); !strings.Contains(line, "not checked: the config that sets this port did not finish loading") {
		t.Errorf("port-api = %q", line)
	}
	if n := s.loadsOf(dead); n != 1 {
		t.Errorf("%d loads met the root, want one", n)
	}
}

// TestTheDoctorProbesTheRootsBesideItsLoadOfTheConfig: the roots a config
// names, read without touching them, are probed from the moment its load
// begins (loadDoctorConfig), so a load a root holds and the root's own probe
// cost a run one bound between them, and a load that does not finish hands
// the run those roots to name.
func TestTheDoctorProbesTheRootsBesideItsLoadOfTheConfig(t *testing.T) {
	path, healthy, dead := rootsInstall(t, true)
	s := newRootStall(dead)
	run := stallProbes(t, s, doctorRootsBound).BeginRun()
	type loaded struct {
		roots []string
		err   error
	}
	got, _ := doctorWithin(t, "the doctor's load of the config", func() loaded {
		_, roots, err := loadDoctorConfig(context.Background(), run, path)
		return loaded{roots, err}
	})
	var unfinished *doctor.UnfinishedLoadError
	if !errors.As(got.err, &unfinished) || strings.Join(got.roots, " ") != healthy+" "+dead {
		t.Fatalf("the load = %v with roots %q; want it unfinished, with the roots %q and %q", got.err, got.roots, healthy, dead)
	}
	for deadline := time.Now().Add(10 * time.Second); s.statsOf(healthy) != 1 || s.statsOf(dead) != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after the load, the roots were probed %d and %d times; want each once, beside the load",
				s.statsOf(healthy), s.statsOf(dead))
		}
	}
}

// TestBridgeDoctorLoadsAConfigThatSetsNeitherDirectoryWithoutTheRoots: the
// other side of the bound on the load, its control: a config that sets
// neither upscale.variantsDir nor upscale.tempDir loads without touching a
// root, so a root that does not answer leaves every line that grades the
// config graded, and library-roots names it.
func TestBridgeDoctorLoadsAConfigThatSetsNeitherDirectoryWithoutTheRoots(t *testing.T) {
	path, _, dead := rootsInstall(t, false)
	s := newRootStall(dead)
	standInCLIRoots(t, s)
	got, _ := bridgeDoctorOver(t, path)
	if line, want := reportLine(got.out, "config-file"), printedLine(doctor.OK, "config-file", path); line != want {
		t.Errorf("config-file = %q, want %q", line, want)
	}
	if n := s.loadsOf(dead); n != 0 {
		t.Errorf("the load of a config that sets neither directory met the root %d times, want none", n)
	}
	if hint := reportHint(got.out, "library-roots"); !strings.Contains(hint, "library root "+dead+" did not answer") {
		t.Errorf("library-roots' hint = %q, want the root named", hint)
	}
}

// TestTheConsolesDoctorAsksARootThatDoesNotAnswerOnce is B650's third case
// through the console's runner (adminDoctorRunnerWith), whose Deps every run
// rebuilds: a second run while the first one's probe and load are still out
// says the root and the load still have not answered, and begins neither
// again. Red on main, whose first run never returned.
func TestTheConsolesDoctorAsksARootThatDoesNotAnswerOnce(t *testing.T) {
	path, _, dead := rootsInstall(t, true)
	s := newRootStall(dead)
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), stallProbes(t, s, doctorRootsBound))
	first, _ := consoleRun(t, context.Background(), runner)
	if c := first["config-file"]; c.Status != "fail" || c.Summary != fmt.Sprintf("%s: its load did not finish within %s", path, doctorRootsBound) {
		t.Errorf("the first run's config-file = %+v", c)
	}
	if c := first["library-roots"]; c.Status != "fail" || !strings.Contains(c.Hint, fmt.Sprintf("library root %s did not answer within %s", dead, doctorRootsBound)) {
		t.Errorf("the first run's library-roots = %+v", c)
	}
	second, _ := consoleRun(t, context.Background(), runner)
	if c := second["config-file"]; c.Status != "fail" || !strings.Contains(c.Summary, "its load still has not finished") {
		t.Errorf("the second run's config-file = %+v, want the load still out", c)
	}
	if c := second["library-roots"]; c.Status != "fail" || !strings.Contains(c.Hint, fmt.Sprintf("library root %s still has not answered", dead)) {
		t.Errorf("the second run's library-roots = %+v, want the root still not answering", c)
	}
	if n := s.statsOf(dead); n != 1 {
		t.Errorf("two runs began %d probes of the root, want one", n)
	}
	if n := s.loadsOf(dead); n != 1 {
		t.Errorf("two runs began %d loads that met the root, want one", n)
	}
}

// TestOverlappingConsoleDoctorRunsShareOneProbeAndOneLoad: /api/doctor is not
// serialised, so the console's runs overlap; while a root does not answer
// they share its probe and the config's load, and each names the root.
func TestOverlappingConsoleDoctorRunsShareOneProbeAndOneLoad(t *testing.T) {
	path, _, dead := rootsInstall(t, true)
	s := newRootStall(dead)
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), stallProbes(t, s, doctorRootsBound))
	const runs = 6
	reports := make(chan *admin.DoctorReport, runs)
	var wg sync.WaitGroup
	for range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reports <- runner(context.Background())
		}()
	}
	doctorWithin(t, "the overlapping runs", func() struct{} { wg.Wait(); return struct{}{} })
	close(reports)
	for rep := range reports {
		for _, c := range rep.Checks {
			if c.Name == "library-roots" && (c.Status != "fail" || !strings.Contains(c.Hint, "library root "+dead)) {
				t.Errorf("an overlapping run's library-roots = %+v", c)
			}
		}
	}
	if n, l := s.statsOf(dead), s.loadsOf(dead); n != 1 || l != 1 {
		t.Errorf("%d overlapping runs began %d probes and %d loads that met the root, want one of each", runs, n, l)
	}
}

// TestACancelledConsoleDoctorRunSaysItWasStopped: a run whose request goes
// away before a root's bound says the root was not checked because the run
// was stopped, never that it did not answer, and comes back once stopped. The
// request goes away once the run waits on the root that does not answer
// (RootProbes.SetOnRootWaitForTest), the other root's probe having made its
// stat and its listing (rootStall.probed), so that root is checked however
// loaded the host; the root's bound, ten minutes, is past the test's own
// deadline. Just before the request goes away the case fails on a report the
// run has published already, and on that alone: the runner publishes on a
// goroutine of its own and the hook says only that the run is about to wait,
// so a run that came back on its own just after that look would pass it. That
// the run came back by its stop is what its library-roots line says: a wait on
// a root answers that the run was stopped only once the run's context has
// ended (doctor's waitFor).
func TestACancelledConsoleDoctorRunSaysItWasStopped(t *testing.T) {
	const bound = 10 * time.Minute
	path, healthy, dead := rootsInstall(t, false)
	s := newRootStall(dead)
	probes := stallProbes(t, s, bound)
	waiting := make(chan string, 16)
	probes.SetOnRootWaitForTest(func(root string) {
		select {
		case waiting <- root:
		default:
		}
	})
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), probes)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reports := make(chan *admin.DoctorReport, 1)
	go func() { reports <- runner(ctx) }()
	for root := ""; root != dead; {
		select {
		case root = <-waiting:
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("the run did not wait on %s within %s", dead, doctorRootsDeadline)
		}
	}
	if !s.probed(healthy) {
		t.Fatalf("the run waits on %s before the probe of %s has made its stat and its listing", dead, healthy)
	}
	select {
	case <-reports:
		t.Fatal("the run came back before its request went away")
	default:
	}
	cancel()
	var rep *admin.DoctorReport
	select {
	case rep = <-reports:
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("the stopped run did not come back within %s", doctorRootsDeadline)
	}
	lines := map[string]admin.DoctorCheck{}
	for _, c := range rep.Checks {
		lines[c.Name] = c
	}
	want := fmt.Sprintf("library root %s was not checked: the doctor's run was stopped before it answered", dead)
	if c := lines["library-roots"]; c.Status != "warn" || c.Summary != "1 root(s) not checked" || c.Hint != want {
		t.Errorf("the stopped run's library-roots = %+v, want a warn saying %q", c, want)
	}
	for _, c := range lines {
		if strings.Contains(c.Summary+c.Hint, "did not answer") || strings.Contains(c.Summary+c.Hint, "still has not") {
			t.Errorf("the stopped run's %s says the root is stuck: %+v", c.Name, c)
		}
	}
}

// TestTheConsolesDoctorReadsARecoveredRootAsHealthy: once a root that did not
// answer answers, its probe ends with nothing waiting for it, and the next run
// probes it afresh and reads it healthy, and loads the config afresh.
func TestTheConsolesDoctorReadsARecoveredRootAsHealthy(t *testing.T) {
	path, _, dead := rootsInstall(t, true)
	s := newRootStall(dead)
	p := stallProbes(t, s, doctorRootsBound)
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), p)
	if lines, _ := consoleRun(t, context.Background(), runner); lines["library-roots"].Status != "fail" {
		t.Fatalf("library-roots = %+v, want the root not answering", lines["library-roots"])
	}
	s.letGo()
	if !p.DrainForTest(30 * time.Second) {
		t.Fatal("the probe and the load were still out once the root answered")
	}
	lines, _ := consoleRun(t, context.Background(), runner)
	if c := lines["library-roots"]; c.Status != "ok" || c.Summary != "2 root(s) reachable" {
		t.Errorf("once the root answers, library-roots = %+v, want both reachable", c)
	}
	if c := lines["config-file"]; c.Status != "ok" || c.Summary != path {
		t.Errorf("once the root answers, config-file = %+v, want it loaded", c)
	}
	if n := s.statsOf(dead); n != 2 {
		t.Errorf("the root was probed %d times, want twice", n)
	}
}

// rootWaitClock is a runner's clock (doctor.RootProbes.SetClockForTest) whose
// time moves only at a run's wait on a root: the timer a run sets once it has
// told the runner's hook the root it is about to wait on
// (SetOnRootWaitForTest) fires at once, the clock moving on by that wait's
// bound, and every other timer never fires, so a wait on the config's load
// ends only by the load's answer. A run waits on a root only once its Deps
// are built, its load answered, so the clock never moves while a load is
// waited for.
type rootWaitClock struct {
	mu   sync.Mutex
	at   time.Time
	root atomic.Bool
}

// onRootWaitClock makes a rootWaitClock the clock of p's runs, before any run
// of p begins.
func onRootWaitClock(p *doctor.RootProbes) *rootWaitClock {
	c := &rootWaitClock{at: time.Unix(1_800_000_000, 0)}
	p.SetClockForTest(c.now, c.timer)
	p.SetOnRootWaitForTest(func(string) { c.root.Store(true) })
	return c
}

func (c *rootWaitClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *rootWaitClock) timer(d time.Duration) (<-chan time.Time, func() bool) {
	fired := make(chan time.Time, 1)
	if !c.root.CompareAndSwap(true, false) {
		return fired, func() bool { return true }
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	fired <- c.at
	return fired, func() bool { return false }
}

// TestTheConsolesDoctorHoldsItsProbesToALimitAcrossConfigChurn is Codex's
// fourth note on the brief through the console's runner, which loads the
// config afresh at every run: a dead root replaced by another, sixteen times,
// leaves sixteen probes out, and the next run begins none for the next root,
// which it says it did not check and why, while the config's load, which
// touches no root here, is never held back; a root removed and added again
// finds its probe still out. The runner's time is the case's
// (rootWaitClock), so a wait on a root passes its bound as the run makes it,
// and the wait on each load ends by the load's answer, however long the host
// takes to load the file: under a real bound, config-file's ok past the
// probes' limit needed the load within 100 ms (backlog B650FIX). The probes
// begun are counted once the roots have answered and every work has ended:
// on this clock a run can return before a probe's goroutine has reached the
// stat that counts it (B650FIX's round 2).
func TestTheConsolesDoctorHoldsItsProbesToALimitAcrossConfigChurn(t *testing.T) {
	const bound = 100 * time.Millisecond
	const limit = 16
	base := t.TempDir()
	roots := make([]string, limit+1)
	for i := range roots {
		roots[i] = filepath.Join(base, fmt.Sprintf("NAS-%02d", i))
		if err := os.MkdirAll(roots[i], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(base, "bridge.yaml")
	setRoot := func(root string) {
		body := fmt.Sprintf("libraryRoots:\n  - %s\nlistenAddress: \"127.0.0.1:0\"\nadminAddress: \"127.0.0.1:0\"\ndataDir: %s\noutput:\n  mpd: off\n",
			root, filepath.Join(base, "data"))
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := newRootStall(roots...)
	probes := stallProbes(t, s, bound)
	onRootWaitClock(probes)
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), probes)
	for _, r := range roots[:limit] {
		setRoot(r)
		lines, _ := consoleRun(t, context.Background(), runner)
		if c := lines["library-roots"]; c.Status != "fail" || !strings.Contains(c.Hint, "library root "+r+" did not answer within") {
			t.Fatalf("library-roots over %s = %+v, want the root not answering", r, c)
		}
	}
	last := roots[limit]
	setRoot(last)
	lines, _ := consoleRun(t, context.Background(), runner)
	want := fmt.Sprintf("library root %s was not checked: %d earlier probes of the library roots have not answered yet, and the doctor begins no more until one does", last, limit)
	if c := lines["library-roots"]; c.Status != "warn" || c.Hint != want {
		t.Errorf("past the limit, library-roots = %+v, want a warn saying %q", c, want)
	}
	if c := lines["config-file"]; c.Status != "ok" {
		t.Errorf("past the probes' limit, config-file = %+v, want the load, which touches no root, made", c)
	}
	setRoot(roots[0])
	lines, _ = consoleRun(t, context.Background(), runner)
	if c := lines["library-roots"]; c.Status != "fail" || !strings.Contains(c.Hint, "still has not answered") {
		t.Errorf("a root added again: library-roots = %+v, want its probe still out", c)
	}
	// A probe begins on a goroutine of its own and is counted as it enters
	// its stat, which a run on this clock does not wait for: the probes are
	// counted once the roots have answered and every work has ended.
	s.letGo()
	if !probes.DrainForTest(30 * time.Second) {
		t.Fatal("a work on a root was still out 30s after its roots answered")
	}
	if n := s.statsOf(last); n != 0 {
		t.Errorf("past the limit, %d probes of a new root began, want none", n)
	}
	if n := s.statsOf(roots[0]); n != 1 {
		t.Errorf("a root removed and added again was probed %d times, want once", n)
	}
}

// TestTheChecklistSaysABoxThatDoesNotAnswerWasNotRead: on a player box the
// checklist's outputs body proves each root's path rule, whose stat of a root
// that does not answer held bridge doctor and the console's doctor with no
// end. Its read is bounded (outputsReadBound), and a body not read in time is
// a box that could not be read, the Player line saying so.
func TestTheChecklistSaysABoxThatDoesNotAnswerWasNotRead(t *testing.T) {
	prev := outputsReadBound
	outputsReadBound = doctorRootsBound
	t.Cleanup(func() { outputsReadBound = prev })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	src := outputChecklistSource{
		Active: func(context.Context) bool { return true },
		Outputs: func(context.Context) (api.OutputsResponse, error) {
			<-release
			return api.OutputsResponse{}, nil
		},
		Roots: func() []string { return []string{"/srv/music"} },
	}
	checks, took := doctorWithin(t, "the checklist", func() []doctor.Check { return checklistDoctorChecks(src)(context.Background()) })
	if took > doctorRootsBound+doctorRunMargin {
		t.Errorf("the checklist took %s", took)
	}
	if len(checks) != 4 || checks[0].Name != "player" || checks[0].Status != doctor.Fail ||
		!strings.Contains(checks[0].Summary, fmt.Sprintf("it did not answer within %s", doctorRootsBound)) {
		t.Errorf("the checklist = %+v, want the Player line saying the box did not answer", checks)
	}
}

// setOutputsReadBound makes the checklist's wait for the outputs body d for
// the rest of the test. A test that calls it does not call t.Parallel.
func setOutputsReadBound(t *testing.T, d time.Duration) {
	t.Helper()
	prev := outputsReadBound
	outputsReadBound = d
	t.Cleanup(func() { outputsReadBound = prev })
}

// standInCLIOutputs makes a table of its own the one this process's bridge
// doctor gathers read the box through (cliOutputsReads) for the rest of the
// test, and puts the process's back once every read it holds has answered.
// joined hears each gather that waits on a read another gather began. A box
// stall the test makes after it (newBoxStall) lets its reads go first. A test
// that calls it does not call t.Parallel.
func standInCLIOutputs(t *testing.T) (reads *outputsReads, joined <-chan struct{}) {
	t.Helper()
	prev := cliOutputsReads
	heard := make(chan struct{}, 64)
	reads = &outputsReads{joined: func() {
		select {
		case heard <- struct{}{}:
		default:
		}
	}}
	cliOutputsReads = reads
	t.Cleanup(func() {
		for deadline := time.Now().Add(30 * time.Second); reads.inFlight() > 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("a read of the box was still out 30s after the box answered")
				break
			}
		}
		cliOutputsReads = prev
	})
	return reads, heard
}

// boxStall stands in for a player box (linuxBoxSeam) where the one-shot
// builder's build first touches the library: its read of the indexed tracks
// (api's pathRules), which it makes before it proves each root's path rule,
// and which it holds until letGo for a config naming a root in held, as a
// root whose mount does not answer holds the proof. It counts the reads of
// the box that reached it, by the roots their config names: each one held
// is a goroutine stranded until the root answers. Its cleanup lets the roots
// answer.
type boxStall struct {
	held    map[string]bool
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	reads   map[string]int
	began   chan struct{}
}

func newBoxStall(t *testing.T, held ...string) *boxStall {
	t.Helper()
	b := &boxStall{held: map[string]bool{}, release: make(chan struct{}), reads: map[string]int{}, began: make(chan struct{}, 64)}
	for _, r := range held {
		b.held[r] = true
	}
	t.Cleanup(b.letGo)
	return b
}

// seam is the builder's config on that box, MPD's music folder music.
func (b *boxStall) seam(music string) func(*api.LocalOutputsConfig) {
	box := linuxBoxSeam(music)
	return func(c *api.LocalOutputsConfig) {
		box(c)
		roots := c.Roots()
		c.Tracks = func(context.Context) ([]string, error) {
			b.mu.Lock()
			b.reads[strings.Join(roots, " ")]++
			b.mu.Unlock()
			select {
			case b.began <- struct{}{}:
			default:
			}
			for _, r := range roots {
				if b.held[r] {
					<-b.release
					break
				}
			}
			return nil, nil
		}
	}
}

func (b *boxStall) letGo() { b.once.Do(func() { close(b.release) }) }

// readsOver is the number of reads of the box that reached it over a config
// naming roots.
func (b *boxStall) readsOver(roots ...string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reads[strings.Join(roots, " ")]
}

// launcherDoctorDeps is what one use of the launcher's doctor row in this
// process builds (actDoctor): Deps built anew over the config at path, loaded
// anew, whose checklist is the one bridge doctor gathers
// (doctorOutputChecklist) on the box seam stands in for.
func launcherDoctorDeps(t *testing.T, path string, seam func(*api.LocalOutputsConfig)) doctor.Deps {
	t.Helper()
	d := buildDoctorDepsFor(path, true)
	if d.OutputChecklist == nil {
		t.Fatalf("the doctor run over %s gathers no player checklist", path)
	}
	d.OutputChecklist = doctorOutputChecklist(d.ConfigFile.Path, mustLoadConfig(t, path), seam)
	return d
}

// launcherReport runs and prints the report over d, as the launcher's row
// does (runDoctorReport).
func launcherReport(d doctor.Deps) doctorPrinted {
	var out, errOut strings.Builder
	code := runDoctorReport(d, false, false, &out, &errOut)
	return doctorPrinted{code, stripANSI(out.String() + errOut.String())}
}

// drained empties ch of what it has heard so far.
func drained(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// boxNotRead and boxRead are the Player line's words for a checklist whose
// outputs body was not read within its wait's bound, outputsReadBound as the
// case leaves it (a case that gives a wait up through its timer, readTimers,
// leaves bridge doctor's), and for one read from this box, whose MPD does not
// answer.
func boxNotRead() string { return fmt.Sprintf("it did not answer within %s", outputsReadBound) }

const boxRead = "Volumio is installed, but MPD is not answering on port 6600"

// TestDoctorRunsInOneProcessShareOneReadOfTheBox is B650's second round
// through what the launcher's doctor row does at each use, in a process that
// runs for as long as its menu does: Deps built anew over the config loaded
// anew, and the report. On a player box whose library root does not answer,
// every run says the box did not answer within the bound, and the runs begin
// one read of the box between them, the later ones waiting on the read the
// first one began; once the root answers, a run still waiting on that read,
// which the first run's builder began and closed as that run ended, is
// answered by it. Red at 336a61aa, where every run began a read of its own
// and stranded its goroutine.
func TestDoctorRunsInOneProcessShareOneReadOfTheBox(t *testing.T) {
	path, music := writePlayerConfig(t)
	_, joined := standInCLIOutputs(t)
	box := newBoxStall(t, music)
	setOutputsReadBound(t, doctorRootsBound)
	const runs = 3
	for i := range runs {
		d := launcherDoctorDeps(t, path, box.seam(music))
		got, _ := doctorWithin(t, "the launcher's doctor run", func() doctorPrinted { return launcherReport(d) })
		if line := reportLine(got.out, "player"); !strings.HasPrefix(line, "[FAIL]") || !strings.Contains(line, boxNotRead()) {
			t.Fatalf("run %d's player line = %q, want the box not read\n%s", i+1, line, got.out)
		}
	}
	if n := box.readsOver(music); n != 1 {
		t.Fatalf("%d doctor runs in one process began %d reads of the box, want one", runs, n)
	}
	setOutputsReadBound(t, doctorRootsDeadline)
	drained(joined)
	drained(box.began)
	d := launcherDoctorDeps(t, path, box.seam(music))
	last, ran := make(chan doctorPrinted, 1), make(chan struct{})
	go func() {
		defer close(ran)
		last <- launcherReport(d)
	}()
	// After the bound's cleanup, so before it: the box answers and the run
	// ends before the bound it read is put back.
	drainLoopOnCleanup(t, box.letGo, ran, "the last doctor run")
	select {
	case <-joined:
	case <-box.began:
		t.Fatal("a run began a read of its own while the first run's read was out")
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("the last run did not wait on the first run's read within %s", doctorRootsDeadline)
	}
	box.letGo()
	var got doctorPrinted
	select {
	case got = <-last:
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("the last run did not return within %s of the root answering", doctorRootsDeadline)
	}
	if line := reportLine(got.out, "player"); !strings.Contains(line, boxRead) {
		t.Errorf("once the root answers, the waiting run's player line = %q, want the box read (%q)\n%s", line, boxRead, got.out)
	}
	if n := box.readsOver(music); n != 1 {
		t.Errorf("%d doctor runs began %d reads of the box, want one", runs+1, n)
	}
}

// readTimers stands in for the timers bridge doctor's waits on a read set for
// their bound (outputsReads.timer). The next wait set once capture is armed
// takes a timer whose bound passes only when the test fires it, so a case
// gives that wait up at the instant it chooses; armed hears each such timer
// as the wait sets it. Every other wait takes a timer of the time package's
// for its bound, bridge doctor's own.
type readTimers struct {
	armed   chan chan time.Time
	capture atomic.Bool
}

func newReadTimers() *readTimers { return &readTimers{armed: make(chan chan time.Time, 64)} }

func (r *readTimers) timer(d time.Duration) (<-chan time.Time, func() bool) {
	if !r.capture.CompareAndSwap(true, false) {
		t := time.NewTimer(d)
		return t.C, t.Stop
	}
	c := make(chan time.Time, 1)
	r.armed <- c
	return c, func() bool { return true }
}

// drain forgets the timers set so far.
func (r *readTimers) drain() {
	for {
		select {
		case <-r.armed:
		default:
			return
		}
	}
}

// TestADoctorRunTakesOnlyTheReadOfItsOwnConfig: a run in that process over a
// config edited since the read out began, a root another, reads the box
// itself and is answered by its own read, never the one out; a run over the
// first config again, while its read is out, waits on it; and a run after
// that read has answered reads the box afresh. The waits on the read the
// held root keeps are given up through their timers (readTimers), which the
// case captures for those runs alone; every other wait keeps bridge doctor's
// bound on a timer of the time package's, which no healthy read comes near,
// its build ending within the builder's own limit, under the test's deadline.
func TestADoctorRunTakesOnlyTheReadOfItsOwnConfig(t *testing.T) {
	path, held := writePlayerConfig(t)
	other := filepath.Join(filepath.Dir(held), "Songs")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	setRoot := func(root string) {
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), held, root, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads, joined := standInCLIOutputs(t)
	timers := newReadTimers()
	reads.timer = timers.timer
	box := newBoxStall(t, held)
	gather := func() []doctor.Check {
		checks, _ := doctorWithin(t, "the checklist", func() []doctor.Check {
			return doctorOutputChecklist(path, mustLoadConfig(t, path), box.seam(held))(context.Background())
		})
		return checks
	}
	// givenUp is a run over the config as it stands whose wait on the read
	// the held root keeps the test gives up: its timer, captured as the run
	// sets it (capture, armed just before the run begins, while no other run
	// waits on a read), fired once holding says the read it waits on is held
	// at the box (the box's began, for the run that begins it) or that it
	// waits on one another run began (joined), so the read has reached the
	// box whatever the host's load.
	givenUp := func(what string, holding <-chan struct{}) []doctor.Check {
		t.Helper()
		timers.drain()
		drained(box.began)
		drained(joined)
		check := doctorOutputChecklist(path, mustLoadConfig(t, path), box.seam(held))
		out := make(chan []doctor.Check, 1)
		timers.capture.Store(true)
		go func() { out <- check(context.Background()) }()
		var fire chan time.Time
		select {
		case fire = <-timers.armed:
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("%s set no wait within %s", what, doctorRootsDeadline)
		}
		select {
		case <-holding:
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("%s's read was not held at the box within %s", what, doctorRootsDeadline)
		}
		fire <- time.Now()
		select {
		case checks := <-out:
			return checks
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("%s did not return within %s of its wait being given up", what, doctorRootsDeadline)
		}
		panic("unreachable")
	}
	line := func(checks []doctor.Check, name string) string {
		for _, c := range checks {
			if c.Name == name {
				return c.Summary
			}
		}
		return ""
	}
	if got := line(givenUp("the run over the held root", box.began), "player"); !strings.Contains(got, boxNotRead()) {
		t.Fatalf("the player line over the held root = %q, want the box not read", got)
	}
	setRoot(other)
	edited := gather()
	if got := line(edited, "player"); !strings.Contains(got, boxRead) {
		t.Errorf("over the edited config, the player line = %q, want its own read (%q)", got, boxRead)
	}
	if got, want := line(edited, "music"), "Songs is not in MPD's music directory"; !strings.HasPrefix(got, want) {
		t.Errorf("over the edited config, the music line = %q, want its read's rule for the edited config's root (%q)", got, want)
	}
	if n := box.readsOver(other); n != 1 {
		t.Errorf("the edited config's run began %d reads, want its own one", n)
	}
	setRoot(held)
	if got := line(givenUp("the run over the first config again", joined), "player"); !strings.Contains(got, boxNotRead()) {
		t.Errorf("over the first config again, the player line = %q, want its read still out", got)
	}
	if n := box.readsOver(held); n != 1 {
		t.Errorf("the first config's runs began %d reads, want one while it is out", n)
	}
	box.letGo()
	for deadline := time.Now().Add(doctorRootsDeadline); reads.inFlight() > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the read was still out once its root answered")
		}
	}
	if got := line(gather(), "player"); !strings.Contains(got, boxRead) {
		t.Errorf("after the read answered, the player line = %q, want a read of its own (%q)", got, boxRead)
	}
	if n := box.readsOver(held); n != 2 {
		t.Errorf("after the read answered, the first config's runs began %d reads, want a second", n)
	}
}

// TestAWaitOnASharedReadEndsAloneWithItsContext: two gathers wait on one read
// of the box; the first one's context ends, and that gather answers its
// context's end at once, while the read goes on, its context not ended, and
// answers the second gather, which waited for it. Red at 336a61aa, where the
// second gather began a read of its own.
func TestAWaitOnASharedReadEndsAloneWithItsContext(t *testing.T) {
	setOutputsReadBound(t, doctorRootsDeadline)
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	ctx, cancel := context.WithCancel(context.Background())
	var readers sync.WaitGroup
	// After the bound's cleanup, so before it: the gathers, and the reads
	// they began, end before the bound they read is put back.
	t.Cleanup(func() {
		letGo()
		cancel()
		ended := make(chan struct{})
		go func() { readers.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			t.Error("a gather was still waiting 30s after its read was let go")
		}
	})
	began := make(chan context.Context, 4)
	joined := make(chan struct{}, 4)
	src := outputChecklistSource{
		Outputs: func(ctx context.Context) (api.OutputsResponse, error) {
			began <- ctx
			select {
			case <-release:
				return api.OutputsResponse{Outputs: []api.OutputInfo{{Kind: "mpd"}}}, nil
			case <-ctx.Done():
				return api.OutputsResponse{}, ctx.Err()
			}
		},
		Reads:   &outputsReads{joined: func() { joined <- struct{}{} }},
		ReadKey: "one config",
	}
	type answer struct {
		resp api.OutputsResponse
		err  error
	}
	read := func(ctx context.Context) <-chan answer {
		out := make(chan answer, 1)
		readers.Add(1)
		go func() {
			defer readers.Done()
			resp, err := readOutputs(ctx, src)
			out <- answer{resp, err}
		}()
		return out
	}
	wait := func(what string, ch <-chan answer) answer {
		select {
		case a := <-ch:
			return a
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("%s did not answer within %s", what, doctorRootsDeadline)
			panic("unreachable")
		}
	}
	first := read(ctx)
	var readCtx context.Context
	select {
	case readCtx = <-began:
	case <-time.After(doctorRootsDeadline):
		t.Fatal("the first gather's read did not begin")
	}
	second := read(context.Background())
	select {
	case <-joined:
	case <-began:
		t.Fatal("the second gather began a read of its own while the first one's was out")
	case <-time.After(doctorRootsDeadline):
		t.Fatal("the second gather did not wait on the first one's read")
	}
	cancel()
	if a := wait("the first gather", first); !errors.Is(a.err, context.Canceled) {
		t.Errorf("the first gather, its context ended, answered %v, want its context's end", a.err)
	}
	if err := readCtx.Err(); err != nil {
		t.Errorf("the read's context ended with the first gather's: %v", err)
	}
	letGo()
	if a := wait("the second gather", second); a.err != nil || len(a.resp.Outputs) != 1 {
		t.Errorf("the second gather answered %+v, %v; want the read's body", a.resp, a.err)
	}
}

// TestTheLoopbackProbeOutlivesTheGatherThatBeganTheRead: the body of the read
// every bridge doctor gather over a config waits on carries the loopback
// route's base URL, which its build asks of the route through the probe of
// the gather that began the read (loopbackAnswer), so no gather's end may end
// that probe either. A gather on a context of its own begins the read, which
// the library root holds before its build has asked the route (boxStall: its
// read of the indexed tracks); the gather's context ends, and it asks the
// route as its wait gives up (unreadInput); a gather over the same config on
// Background waits on that read, and once the root answers it is answered by
// the read's body, which names the route that serves, so its Music line, over
// a root MPD's music directory does not hold, says the root's tracks play
// through the route. Red at 9acee209, whose probe took the first gather's
// context, ended by then: the body named no route, and the waiting gather's
// Music line failed.
func TestTheLoopbackProbeOutlivesTheGatherThatBeganTheRead(t *testing.T) {
	route := startProbedRoute(t, true)
	path, held := writePlayerConfig(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	probed := strings.Replace(string(data), "  loopbackPort: 0\n", fmt.Sprintf("  loopbackPort: %d\n", portOf(t, route.BaseURL())), 1)
	if probed == string(data) {
		t.Fatal("the player's config sets no loopback port to point at the route")
	}
	if err := os.WriteFile(path, []byte(probed), 0o600); err != nil {
		t.Fatal(err)
	}
	// MPD's music directory holds no library root, so the Music line rests on
	// the route.
	music := t.TempDir()
	_, joined := standInCLIOutputs(t)
	box := newBoxStall(t, held)
	setOutputsReadBound(t, doctorRootsDeadline)
	ctx, cancel := context.WithCancel(context.Background())
	var gathers sync.WaitGroup
	// After the bound's cleanup, so before it: the gathers end before the
	// bound they read is put back.
	t.Cleanup(func() {
		cancel()
		box.letGo()
		ended := make(chan struct{})
		go func() { gathers.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			t.Error("a gather was still running 30s after the box answered")
		}
	})
	gather := func(ctx context.Context) <-chan []doctor.Check {
		check := doctorOutputChecklist(path, mustLoadConfig(t, path), box.seam(music))
		out := make(chan []doctor.Check, 1)
		gathers.Add(1)
		go func() {
			defer gathers.Done()
			out <- check(ctx)
		}()
		return out
	}
	answer := func(what string, ch <-chan []doctor.Check) map[string]doctor.Check {
		t.Helper()
		select {
		case checks := <-ch:
			lines := map[string]doctor.Check{}
			for _, c := range checks {
				lines[c.Name] = c
			}
			return lines
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("%s did not return within %s", what, doctorRootsDeadline)
			panic("unreachable")
		}
	}
	first := gather(ctx)
	select {
	case <-box.began:
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("the first gather's read was not held at the box within %s", doctorRootsDeadline)
	}
	cancel()
	answer("the first gather, its context ended", first)
	second := gather(context.Background())
	select {
	case <-joined:
	case <-box.began:
		t.Fatal("the second gather began a read of its own while the first one's was out")
	case <-time.After(doctorRootsDeadline):
		t.Fatalf("the second gather did not wait on the first one's read within %s", doctorRootsDeadline)
	}
	box.letGo()
	lines := answer("the second gather", second)
	if c := lines["player"]; !strings.Contains(c.Summary, boxRead) {
		t.Errorf("the waiting gather's player line = %q, want the read's body (%q)", c.Summary, boxRead)
	}
	const unproven, plays = "Music is not in MPD's music directory", "; it plays through the bridge's loopback HTTP route"
	if c := lines["music"]; c.Status != doctor.Warn || !strings.HasPrefix(c.Summary, unproven) || !strings.HasSuffix(c.Summary, plays) {
		t.Errorf("the waiting gather's music line = %+v, want a warn on the read's rule for its root (%q) that ends %q", c, unproven, plays)
	}
	if n := box.readsOver(held); n != 1 {
		t.Errorf("the two gathers began %d reads of the box, want one", n)
	}
}

// standInCLIInspections makes a table of its own the one this process's
// bridge doctor gathers inspect MPD through (cliMPDInspections) for the rest
// of the test, and puts the process's back once every inspection it holds has
// returned: a held inspection the test makes after it lets its inspections go
// first. A test that calls it does not call t.Parallel.
func standInCLIInspections(t *testing.T) *api.MPDInspections {
	t.Helper()
	prev := cliMPDInspections
	table := &api.MPDInspections{}
	cliMPDInspections = table
	t.Cleanup(func() {
		for deadline := time.Now().Add(30 * time.Second); table.InFlightForTest() > 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("an MPD inspection was still in flight 30s after it was let go")
				break
			}
		}
		cliMPDInspections = prev
	})
	return table
}

// mpdConfHeld stands in for mpd.Inspect on a player box whose mpd.conf is on a
// mount that does not answer: each inspection begun is counted and does not
// return until letGo, its cleanup's; once let go, every inspection answers at
// once with the box linuxBoxSeam stands in for.
type mpdConfHeld struct {
	music   string
	begun   atomic.Int32
	release chan struct{}
	once    sync.Once
}

func newMPDConfHeld(t *testing.T, music string) *mpdConfHeld {
	t.Helper()
	h := &mpdConfHeld{music: music, release: make(chan struct{})}
	t.Cleanup(h.letGo)
	return h
}

func (h *mpdConfHeld) inspect(context.Context, mpd.Options) mpd.Report {
	h.begun.Add(1)
	<-h.release
	return mpd.Report{Software: mpd.Software{Name: "Volumio", Version: "4.119"}, MusicDirectory: h.music}
}

func (h *mpdConfHeld) letGo() { h.once.Do(func() { close(h.release) }) }

// seam is linuxBoxSeam with its inspection through h.
func (h *mpdConfHeld) seam(c *api.LocalOutputsConfig) {
	linuxBoxSeam(h.music)(c)
	c.Inspect = h.inspect
}

// TestDoctorRunsInOneProcessShareOneMPDInspection is B650's third round
// through the launcher's doctor row, run three times in one process over a
// player box whose mpd.conf does not answer: with output.mpd auto the gate's
// probe, and with on each build's, inspects MPD, and the runs begin one
// inspection between them, each run coming back while it is held; once it
// returns, the next run begins a fresh one and reads the box. Red at
// 0b1a26f0, where each run's builder began an inspection of its own.
func TestDoctorRunsInOneProcessShareOneMPDInspection(t *testing.T) {
	for _, mode := range []string{"auto", "on"} {
		t.Run(mode, func(t *testing.T) {
			path, music := writePlayerConfig(t)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), "mpd: on\n", "mpd: "+mode+"\n", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			table := standInCLIInspections(t)
			standInCLIOutputs(t)
			held := newMPDConfHeld(t, music)
			const runs = 3
			for range runs {
				d := launcherDoctorDeps(t, path, held.seam)
				doctorWithin(t, "the launcher's doctor run", func() doctorPrinted { return launcherReport(d) })
			}
			if n := held.begun.Load(); n != 1 {
				t.Fatalf("%d doctor runs in one process began %d MPD inspections while one was held, want one", runs, n)
			}
			held.letGo()
			for deadline := time.Now().Add(doctorRootsDeadline); table.InFlightForTest() > 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the inspection was still in flight once it was let go")
				}
			}
			d := launcherDoctorDeps(t, path, held.seam)
			got, _ := doctorWithin(t, "the run after the inspection returned", func() doctorPrinted { return launcherReport(d) })
			if n := held.begun.Load(); n != 2 {
				t.Errorf("after the inspection returned, %d inspections were begun, want a second", n)
			}
			if line := reportLine(got.out, "player"); !strings.Contains(line, boxRead) {
				t.Errorf("the run after the inspection returned: player line = %q, want the box read (%q)\n%s", line, boxRead, got.out)
			}
		})
	}
}

// TestBridgeDoctorPrintsHealthyRootsAsBefore is B650's guard through the CLI:
// over roots that all answer, with the library watcher on, the lines that
// touch them print what main printed for this fixture, word for word (the
// same test is green on main's tree).
func TestBridgeDoctorPrintsHealthyRootsAsBefore(t *testing.T) {
	path, _, _ := rootsInstall(t, true)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, "libraryWatch:\n  enabled: true\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	out := runDoctor(t, "--config", path)
	for _, want := range []string{
		printedLine(doctor.OK, "config-file", path),
		printedLine(doctor.OK, "library-roots", "2 root(s) reachable"),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report has no line %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not checked: the folders") || strings.Contains(out, "did not answer") {
		t.Errorf("a healthy library reads as one that did not answer:\n%s", out)
	}
}

// doctorFixed is what bridge doctor --json --fix printed: its exit code, the
// lines of its report by name, the report its second run of the checks gave,
// and what its remediations said, which it writes to stderr so that stdout
// stays JSON.
type doctorFixed struct {
	code  int
	lines map[string]jsonDoctorCheck
	fixes string
}

// bridgeDoctorFixOver runs bridge doctor --json --fix over the config at path,
// bounded by the test's deadline, and reads the report it printed.
func bridgeDoctorFixOver(t *testing.T, path string) doctorFixed {
	t.Helper()
	type printed struct {
		code        int
		out, errOut string
	}
	got, _ := doctorWithin(t, "bridge doctor --fix", func() printed {
		var out, errOut strings.Builder
		code := doctorCmd([]string{"--json", "--fix", "--config", path}, &out, &errOut)
		return printed{code, out.String(), errOut.String()}
	})
	var report jsonDoctorReport
	if err := json.Unmarshal([]byte(got.out), &report); err != nil {
		t.Fatalf("bridge doctor --json --fix printed no report (%v):\n%s\nstderr:\n%s", err, got.out, got.errOut)
	}
	fixed := doctorFixed{code: got.code, lines: map[string]jsonDoctorCheck{}, fixes: got.errOut}
	for _, c := range report.Checks {
		fixed.lines[c.Name] = c
	}
	return fixed
}

// TestBridgeDoctorFixReadsTheRootsAgainForItsSecondReport: bridge doctor --fix
// prints the report its second run of the checks gives, after its
// remediations, and that run asks again every root whose probe has ended
// (backlog B650FIX), as every run did before B650. A root whose first listing
// is refused, and which lists when it is asked again, is reachable in what
// --fix prints. Red at 0ddfda75, whose second run of the checks took the first
// one's doctor.ProbeRun, which keeps every work it has met: the root was
// listed once, and the report said its listing was refused. That it is asked
// again is all this case shows, no remediation acting here (config-dir is
// ok); TestBridgeDoctorFixReportsTheRootItsRemediationLetItList shows a
// remediation's effect read.
func TestBridgeDoctorFixReadsTheRootsAgainForItsSecondReport(t *testing.T) {
	path, _, refused := rootsInstall(t, false)
	var listings atomic.Int32
	standInCLIProbes(t, doctor.NewRootProbesForTest(doctorAnsweringBound, nil, func(root string) ([]fs.DirEntry, error) {
		if root == refused && listings.Add(1) == 1 {
			return nil, &fs.PathError{Op: "open", Path: root, Err: fs.ErrPermission}
		}
		return os.ReadDir(root)
	}))
	got := bridgeDoctorFixOver(t, path)
	if c := got.lines["library-roots"]; c.Status != "ok" || c.Summary != "2 root(s) reachable" {
		t.Errorf("bridge doctor --fix printed library-roots %+v, want both roots reachable: its second run lists %s again", c, refused)
	}
	if n := listings.Load(); n != 2 {
		t.Errorf("%s was listed %d times, want twice, once by each run of the checks", refused, n)
	}
}

// TestBridgeDoctorFixReportsTheRootItsRemediationLetItList: --fix's one
// remediation, config-dir's (runFixes: the directory made and set to 0700),
// changes what a library root at that directory answers, and the report --fix
// prints is of the directory as the remediation left it (backlog B650FIX). The
// config directory is enter-only (0100) and is the library's root: the first
// run fails config-dir, since this user cannot write there, and library-roots,
// whose listing is refused; --fix sets the directory to 0700; and the report
// it prints has both ok, the root listed again. Red at 0ddfda75, whose second
// run kept the first one's listing: library-roots still failed with the error
// --fix had cleared, and the command exited 1.
func TestBridgeDoctorFixReportsTheRootItsRemediationLetItList(t *testing.T) {
	skipUnlessModeBitsDeny(t, "root lists and writes an enter-only directory, so neither config-dir nor "+
		"library-roots fails before --fix, and it remediates nothing; this test needs a user the mode bits deny")
	base := t.TempDir()
	dir := filepath.Join(base, "cfg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "01.flac"), []byte{0}, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.yaml")
	body := fmt.Sprintf("libraryRoots:\n  - %s\nlistenAddress: \"127.0.0.1:0\"\nadminAddress: \"127.0.0.1:0\"\ndataDir: %s\noutput:\n  mpd: off\n",
		dir, filepath.Join(base, "data"))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	denyDirForTest(t, dir, 0o100)
	var mu sync.Mutex
	var listed []error
	standInCLIProbes(t, doctor.NewRootProbesForTest(doctorAnsweringBound, nil, func(root string) ([]fs.DirEntry, error) {
		entries, err := os.ReadDir(root)
		if root == dir {
			mu.Lock()
			listed = append(listed, err)
			mu.Unlock()
		}
		return entries, err
	}))
	got := bridgeDoctorFixOver(t, path)
	if !strings.Contains(got.fixes, "✓ config-dir: ") {
		t.Errorf("--fix did not say it remediated config-dir:\n%s", got.fixes)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("after --fix the config directory is %v, want 0700", perm)
	}
	if c := got.lines["config-dir"]; c.Status != "ok" {
		t.Errorf("bridge doctor --fix printed config-dir %+v, want ok once it set the directory to 0700", c)
	}
	if c := got.lines["library-roots"]; c.Status != "ok" || c.Summary != "1 root(s) reachable" {
		t.Errorf("bridge doctor --fix printed library-roots %+v, want the root reachable once --fix set it to 0700", c)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(listed) != 2 || !errors.Is(listed[0], fs.ErrPermission) || listed[1] != nil {
		t.Errorf("the root's listings answered %v, want this user refused, then, once --fix set it to 0700, its entries", listed)
	}
}

// TestBridgeDoctorFixJoinsTheProbeOfARootStillOut: --fix's second run of the
// checks is a run of its own of the CLI's works on the roots (cliRootProbes),
// so it joins a probe the first run left out past its bound, never beginning
// a second one, and says the root still has not answered, while it reads the
// root that answers again. Both reports come back while the root is held; the
// probes begun are counted once it has answered and every work has ended,
// since each begins on a goroutine of its own and is counted as it enters its
// stat. Red at 0ddfda75, whose second run kept the first one's works: it read
// the root that answers once, and named the held one in the first run's
// words.
func TestBridgeDoctorFixJoinsTheProbeOfARootStillOut(t *testing.T) {
	path, healthy, dead := rootsInstall(t, false)
	s := newRootStall(dead)
	p := standInCLIRoots(t, s)
	got := bridgeDoctorFixOver(t, path)
	want := fmt.Sprintf("library root %s still has not answered", dead)
	if c := got.lines["library-roots"]; c.Status != "fail" || !strings.Contains(c.Hint, want) {
		t.Errorf("bridge doctor --fix printed library-roots %+v, want a fail saying %q", c, want)
	}
	s.letGo()
	if !p.DrainForTest(30 * time.Second) {
		t.Fatal("a probe was still out once its root answered")
	}
	if n := s.statsOf(dead); n != 1 {
		t.Errorf("bridge doctor --fix began %d probes of the root that did not answer, want one: its second run joins the first one's", n)
	}
	if n := s.statsOf(healthy); n != 2 {
		t.Errorf("bridge doctor --fix began %d probes of the root that answers, want two: its second run reads it again", n)
	}
}

// heldClock is a runner's clock (doctor.RootProbes.SetClockForTest) whose time
// stands still and whose timers fire only as a case fires them: a work that
// answers ends its wait by its answer, however loaded the host (B796).
type heldClock struct {
	mu     sync.Mutex
	timers []*heldTimer
}

// heldTimer is one timer a wait armed, and whether it was stopped or fired.
type heldTimer struct {
	c    chan time.Time
	done bool
}

// holdClock makes a heldClock the clock of p's runs, before any run begins.
func holdClock(p *doctor.RootProbes) *heldClock {
	c := &heldClock{}
	at := time.Unix(1_800_000_000, 0)
	p.SetClockForTest(func() time.Time { return at }, c.timer)
	return c
}

func (c *heldClock) timer(time.Duration) (<-chan time.Time, func() bool) {
	ht := &heldTimer{c: make(chan time.Time, 1)}
	c.mu.Lock()
	c.timers = append(c.timers, ht)
	c.mu.Unlock()
	return ht.c, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !ht.done
		ht.done = true
		return was
	}
}

// fireArmed fires the one timer a wait has armed and not stopped, once there
// is one: the wait a case knows is the run's only one out.
func (c *heldClock) fireArmed(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(doctorRootsDeadline); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		c.mu.Lock()
		for _, ht := range c.timers {
			if !ht.done {
				ht.done = true
				ht.c <- time.Time{}
				c.mu.Unlock()
				return
			}
		}
		c.mu.Unlock()
	}
	t.Fatalf("no wait armed its timer within %s", doctorRootsDeadline)
}

// topologyStandIn stands in for the topology check of p's runs alone
// (doctor.RootProbes.SetTopologyForTest), set before any run of p: each check
// is counted, says its roots on entered, waits where held until the case ends,
// and answers answer's, or the real check's for a nil answer. Its cleanup,
// registered before any check, lets them go and waits for p's works.
type topologyStandIn struct {
	calls   atomic.Int32
	entered chan []string
}

func standInTopology(t *testing.T, p *doctor.RootProbes, held bool, answer func(call int32, roots []string) error) *topologyStandIn {
	t.Helper()
	s := &topologyStandIn{entered: make(chan []string, 64)}
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		if !p.DrainForTest(30 * time.Second) {
			t.Error("a topology check was still out 30s after the case")
		}
	})
	p.SetTopologyForTest(func(roots []string) error {
		n := s.calls.Add(1)
		select {
		case s.entered <- append([]string(nil), roots...):
		default:
		}
		if held {
			<-release
		}
		if answer != nil {
			return answer(n, roots)
		}
		return manifest.CheckNestedRootLinks(roots)
	})
	return s
}

// enteredWith waits until a check of roots has begun.
func (s *topologyStandIn) enteredWith(t *testing.T, roots ...string) {
	t.Helper()
	for {
		select {
		case got := <-s.entered:
			if slices.Equal(got, roots) {
				return
			}
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("no topology check of %q began within %s", roots, doctorRootsDeadline)
		}
	}
}

// writeRootsConfig writes path naming roots, dataDir and MPD off, with its
// listeners on ports the kernel picks, and tail after it.
func writeRootsConfig(t *testing.T, path, dataDir, tail string, roots ...string) {
	t.Helper()
	body := "libraryRoots:\n"
	for _, r := range roots {
		body += "  - " + yamlQuoted(r) + "\n"
	}
	body += "listenAddress: \"127.0.0.1:0\"\nadminAddress: \"127.0.0.1:0\"\ndataDir: " + yamlQuoted(dataDir) + "\noutput:\n  mpd: off\n" + tail
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// yamlQuoted is p as a YAML double-quoted scalar, a backslash, a quote and NUL
// (as \0) escaped, so a Windows path or a root holding NUL loads as written.
func yamlQuoted(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\x00", `\0`).Replace(p) + `"`
}

// unsetBridgeEnv unsets each variable for the rest of the test, so a config
// loads as its file says. A test that calls it does not call t.Parallel.
func unsetBridgeEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

// mkRoots makes each name a folder below base and returns their paths.
func mkRoots(t *testing.T, base string, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		out = append(out, filepath.Join(base, n))
		if err := os.MkdirAll(out[len(out)-1], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestTheConsolesDoctorLoadsItsConfigBesideFourHeldTopologyChecks (backlog
// B796): four requests of the console's doctor over four pairs of roots, each
// stopped once its topology check has begun, leave four checks out, held; the
// next request loads a corrected config, its own data directory read: the
// checks are works on the roots, apart from the config's four loads, which
// they held back until then.
func TestTheConsolesDoctorLoadsItsConfigBesideFourHeldTopologyChecks(t *testing.T) {
	base := t.TempDir()
	roots := mkRoots(t, base, "Root0", "Root1", "Root2", "Root3", "Root4")
	path := filepath.Join(base, "bridge.yaml")
	p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
	holdClock(p)
	checks := standInTopology(t, p, true, nil)
	runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), p)
	for _, r := range roots[1:] {
		writeRootsConfig(t, path, filepath.Join(base, "data"), "", roots[0], r)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); runner(ctx) }()
		drainLoopOnCleanup(t, cancel, done, "the console's doctor request over "+r)
		checks.enteredWith(t, roots[0], r)
		cancel()
		select {
		case <-done:
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("the stopped request over %s did not come back", r)
		}
	}
	data := filepath.Join(base, "corrected")
	writeRootsConfig(t, path, data, "", roots[0])
	lines, _ := consoleRun(t, context.Background(), runner)
	if c := lines["config-file"]; c.Status != "ok" || c.Summary != path {
		t.Errorf("beside four held topology checks, config-file = %+v, want %s loaded", c, path)
	}
	if c := lines[dataDirCheckName]; !strings.Contains(c.Summary, data) {
		t.Errorf("beside four held topology checks, %s = %+v, want the corrected load's %s", dataDirCheckName, c, data)
	}
}

// TestTheTopologyCheckSaysWhyItGaveNoAnswer (backlog B796): the console's
// doctor submits no topology check of fewer than two roots; with the root class
// full it says the check could not start; a check its request stopped says so,
// and one past its bound, on the runner's clock, that it did not answer.
func TestTheTopologyCheckSaysWhyItGaveNoAnswer(t *testing.T) {
	base := t.TempDir()
	roots := mkRoots(t, base, "Music", "Jazz", "Folk")
	path, data := filepath.Join(base, "bridge.yaml"), filepath.Join(base, "data")
	line := func(t *testing.T, rep *admin.DoctorReport) admin.DoctorCheck {
		for _, c := range rep.Checks {
			if c.Name == "nested-root-links" {
				return c
			}
		}
		return admin.DoctorCheck{}
	}
	request := func(t *testing.T, p *doctor.RootProbes, ctx context.Context) chan *admin.DoctorReport {
		out := make(chan *admin.DoctorReport, 1)
		runner := adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), p)
		go func() { out <- runner(ctx) }()
		return out
	}
	answered := func(t *testing.T, reports chan *admin.DoctorReport) *admin.DoctorReport {
		select {
		case rep := <-reports:
			return rep
		case <-time.After(doctorRootsDeadline):
			t.Fatalf("the request did not come back within %s", doctorRootsDeadline)
			return nil
		}
	}
	byName := func(rep *admin.DoctorReport) map[string]admin.DoctorCheck {
		out := map[string]admin.DoctorCheck{}
		for _, c := range rep.Checks {
			out[c.Name] = c
		}
		return out
	}
	// Each report loads its file, so the library-roots line counts the roots it
	// names, and asks no topology check of fewer than two.
	t.Run("one root or none", func(t *testing.T) {
		unsetBridgeEnv(t, "BRIDGE_LIBRARY_ROOTS", "BRIDGE_DEPLOYMENT_MODE")
		p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
		holdClock(p)
		checks := standInTopology(t, p, false, nil)
		for _, tc := range []struct {
			tail                  string
			roots                 []string
			status, summary, hint string
		}{
			{"", roots[:1], "warn", "1 empty root(s)", roots[0]},
			{"deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\nautocert:\n  domain: bridge.example.com\n", nil,
				"ok", "none configured (init will prompt)", ""},
		} {
			writeRootsConfig(t, path, data, tc.tail, tc.roots...)
			lines := byName(answered(t, request(t, p, context.Background())))
			if c := lines["config-file"]; c.Status != "ok" || c.Summary != path {
				t.Errorf("%d root(s): config-file = %+v, want %s loaded", len(tc.roots), c, path)
			}
			if c := lines["library-roots"]; c.Status != tc.status || c.Summary != tc.summary || !strings.Contains(c.Hint, tc.hint) {
				t.Errorf("%d root(s): library-roots = %+v, want %s %q naming %q", len(tc.roots), c, tc.status, tc.summary, tc.hint)
			}
			if c, ok := lines["nested-root-links"]; ok || checks.calls.Load() != 0 {
				t.Errorf("%d root(s) have a nested-root-links line %+v, and %d checks began, want neither", len(tc.roots), c, checks.calls.Load())
			}
		}
	})
	t.Run("the root class full", func(t *testing.T) {
		unsetBridgeEnv(t, "BRIDGE_LIBRARY_ROOTS")
		var held []string
		for i := range 16 {
			held = append(held, filepath.Join(base, fmt.Sprintf("held-%02d", i)))
		}
		s := newRootStall(held...)
		defer s.letGo()
		p := stallProbes(t, s, doctorAnsweringBound)
		holdClock(p)
		checks := standInTopology(t, p, false, nil)
		// BeginRoots admits each probe before it returns, and its slot is held
		// until the stall lets go, whether or not its worker has reached it.
		p.BeginRun().BeginRoots(held)
		writeRootsConfig(t, path, data, "", roots[0], roots[1])
		c := line(t, answered(t, request(t, p, context.Background())))
		if c.Status != "warn" || !strings.Contains(c.Summary, "could not start") ||
			!strings.Contains(c.Summary, "16 earlier probes of the library roots") || checks.calls.Load() != 0 {
			t.Errorf("with the root class full: %+v and %d checks begun, want a warn that it could not start behind 16 probes", c, checks.calls.Load())
		}
		// One root beside the full class, on the same runner: loaded, its probe
		// held back, and no topology line.
		writeRootsConfig(t, path, data, "", roots[2])
		lines := byName(answered(t, request(t, p, context.Background())))
		if c := lines["config-file"]; c.Status != "ok" || c.Summary != path {
			t.Errorf("one root beside the full class: config-file = %+v, want %s loaded", c, path)
		}
		if c := lines["library-roots"]; c.Status != "warn" || c.Summary != "1 root(s) not checked" || !strings.Contains(c.Hint, roots[2]) {
			t.Errorf("one root beside the full class: library-roots = %+v, want 1 root not checked naming %s", c, roots[2])
		}
		if c, ok := lines["nested-root-links"]; ok || checks.calls.Load() != 0 {
			t.Errorf("one root beside the full class has a nested-root-links line %+v, and %d checks began, want neither", c, checks.calls.Load())
		}
	})
	t.Run("a stopped check", func(t *testing.T) {
		p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
		holdClock(p)
		checks := standInTopology(t, p, true, nil)
		writeRootsConfig(t, path, data, "", roots[0], roots[1])
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reports := request(t, p, ctx)
		checks.enteredWith(t, roots[0], roots[1])
		cancel()
		if c := line(t, answered(t, reports)); c.Status != "warn" || !strings.Contains(c.Summary, "was stopped") {
			t.Errorf("a stopped check: %+v, want a warn that it was stopped", c)
		}
	})
	t.Run("a check past its bound", func(t *testing.T) {
		p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
		clock := holdClock(p)
		checks := standInTopology(t, p, true, nil)
		writeRootsConfig(t, path, data, "", roots[0], roots[2])
		reports := request(t, p, context.Background())
		checks.enteredWith(t, roots[0], roots[2])
		clock.fireArmed(t)
		if c := line(t, answered(t, reports)); c.Status != "warn" || !strings.Contains(c.Summary, "did not answer") {
			t.Errorf("a check past its bound: %+v, want a warn that it did not answer in time", c)
		}
	})
}

// TestBridgeDoctorFixChecksTheRootsTopologyAgain (backlog B796): bridge doctor
// --fix's second report is a run of its own, so the topology check of the same
// roots, clear in the first, is asked again and its conflict printed. Before,
// the check was bound to the first run, whose answer the second reused.
func TestBridgeDoctorFixChecksTheRootsTopologyAgain(t *testing.T) {
	base := linkNestLayout(t, "dir", [2]string{"alias", "music"})
	path, _ := linkNestConfig(t, base, false, "music", "alias/usb")
	p := doctor.NewRootProbes()
	holdClock(p)
	standInCLIProbes(t, p)
	checks := standInTopology(t, p, false, func(n int32, roots []string) error {
		if n == 1 {
			return nil
		}
		return manifest.CheckNestedRootLinks(roots)
	})
	var out, errOut strings.Builder
	run(context.Background(), []string{"doctor", "--fix", "--config", path}, &out, &errOut)
	printed := out.String()
	if n := checks.calls.Load(); n != 2 || !strings.Contains(printed, "nested-root-links") ||
		!strings.Contains(printed, "configure it as "+filepath.Join(base, "music", "usb")) {
		t.Errorf("bridge doctor --fix asked %d topology checks, want two, and printed:\n%s", n, printed)
	}
}

// TestEachListOfRootsIsATopologyWorkOfItsOwn (backlog B1165): three configs
// whose roots split one run of bytes differently at NUL load as written, and
// one run asks the topology check of each list once, in order, answering each
// its own, and joins the work of a list it asked already. Before, the work's
// key joined the roots on NUL, so the three were one work, the first list's.
// Since backlog B1173 its folder is absolute, as config.Load makes each root,
// and its waits share one bound, a wait no answer ends failing at once.
func TestEachListOfRootsIsATopologyWorkOfItsOwn(t *testing.T) {
	unsetBridgeEnv(t, "BRIDGE_LIBRARY_ROOTS")
	base, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := filepath.Join(base, "A"), filepath.Join(base, "B"), filepath.Join(base, "C")
	want := [][]string{{a, b, c}, {a, b + "\x00" + c}, {a + "\x00" + b, c}}
	path := filepath.Join(base, "bridge.yaml")
	var lists [][]string
	for _, roots := range want {
		writeRootsConfig(t, path, filepath.Join(base, "data"), "", roots...)
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("the roots %q do not load: %v", roots, err)
		}
		if !slices.Equal(cfg.LibraryRoots, roots) {
			t.Fatalf("the roots %q loaded as %q", roots, cfg.LibraryRoots)
		}
		lists = append(lists, cfg.LibraryRoots)
	}
	var mu sync.Mutex
	var asked [][]string
	check := func(roots []string) error {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, slices.Clone(roots))
		return fmt.Errorf("%q", roots)
	}
	p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
	holdClock(p)
	run := p.BeginRun()
	// The probe's clock stands still, so only a work's answer or this bound
	// ends a wait.
	ctx, cancel := context.WithTimeout(context.Background(), doctorRootsDeadline)
	defer cancel()
	for _, roots := range append(lists, slices.Clone(lists[0])) {
		wait, err := run.Topology(ctx, roots, check)
		if !wait.Answered() {
			t.Fatalf("the check of %q gave no answer: %s", roots, wait.Unanswered("the topology check"))
		}
		if err == nil || err.Error() != fmt.Sprintf("%q", roots) {
			t.Errorf("the check of %q answered %v", roots, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.EqualFunc(asked, want, slices.Equal) {
		t.Errorf("the run asked the check of %q, want each list once, in order: %q", asked, want)
	}
}

// TestEachRunnersTopologyCheckIsItsOwn (backlog B1165): a stand-in for one
// runner's topology check answers that runner's runs alone. The console's
// doctor over another runner refuses a link-nested pair by the real check,
// naming its replacement, and the stand-in is asked once, of its own runner's
// roots. Before, the stand-in replaced the process's check, and answered both.
func TestEachRunnersTopologyCheckIsItsOwn(t *testing.T) {
	unsetBridgeEnv(t, "BRIDGE_LIBRARY_ROOTS")
	base := linkNestLayout(t, "dir", [2]string{"alias", "music"})
	pathB, _ := linkNestConfig(t, base, false, "music", "alias/usb")
	other := t.TempDir()
	pathA, rootsA := filepath.Join(other, "bridge.yaml"), mkRoots(t, other, "Jazz", "Folk")
	writeRootsConfig(t, pathA, filepath.Join(other, "data"), "", rootsA...)
	pA, pB := doctor.NewRootProbes(), doctor.NewRootProbes()
	holdClock(pA)
	holdClock(pB)
	refusal := errors.New("the stand-in refuses its own runner's roots")
	checks := standInTopology(t, pA, false, func(int32, []string) error { return refusal })
	over := func(path string, p *doctor.RootProbes) admin.DoctorCheck {
		lines, _ := consoleRun(t, context.Background(), adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), p))
		return lines["nested-root-links"]
	}
	usb := filepath.Join(base, "music", "usb")
	if c := over(pathB, pB); c.Status != "fail" || !strings.Contains(c.Summary+" | "+c.Hint, "configure it as "+usb) {
		t.Errorf("the runner with no stand-in: %+v, want the real check's fail naming %s", c, usb)
	}
	if c := over(pathA, pA); c.Status != "fail" || c.Summary != refusal.Error() {
		t.Errorf("the stand-in's runner: %+v, want its fail %q", c, refusal)
	}
	if n := checks.calls.Load(); n != 1 {
		t.Errorf("the stand-in was asked %d times, want once", n)
	}
	select {
	case got := <-checks.entered:
		if !slices.Equal(got, rootsA) {
			t.Errorf("the stand-in was first asked of %q, want its own runner's %q", got, rootsA)
		}
	default:
		t.Error("the stand-in was never asked")
	}
}

// TestConsoleDoctorLoadsRestoredConfigBytes (backlog B1172): the doctor's load
// of its config validates the bytes its work is keyed by. A load reads
// revision A, begins the probes of A's two roots and keys its work by A's
// bytes; at the clock read that admits that work, before its worker starts,
// the file becomes B, whose one root holds every validation that sees it. The
// first load answers A, its roots in their order, and only the load keyed by
// B's bytes meets B's root. With A restored byte for byte, past the first
// work's bound and while B's load is still held, the console's doctor loads
// the path, and its topology check, a stand-in refusing A's ordered roots
// alone, fails with its marker. Before, the worker read the file again and
// validated B under A's key, and the console's run joined it: config-file
// failed as a load that had not finished, and no topology was checked.
func TestConsoleDoctorLoadsRestoredConfigBytes(t *testing.T) {
	var inherited []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(name), "BRIDGE_") {
			inherited = append(inherited, name)
		}
	}
	unsetBridgeEnv(t, inherited...)
	base, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roots := mkRoots(t, base, "Music", "Jazz", "Held")
	path, data := filepath.Join(base, "bridge.yaml"), filepath.Join(base, "data")
	writeRootsConfig(t, path, data, "", roots[0], roots[1])
	bytesA, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	aRoots, err := config.LibraryRootsOf(path, bytesA)
	if err != nil || !slices.Equal(aRoots, roots[:2]) {
		t.Fatalf("revision A names the roots %q (%v), want %q in that order", aRoots, err, roots[:2])
	}
	// late is a wait's real failure deadline, short of the test binary's.
	late := func() <-chan time.Time {
		if at := serveGiveUpTime(t); !at.IsZero() && time.Until(at) < doctorRootsDeadline {
			return firesAt(at)
		}
		return time.After(doctorRootsDeadline)
	}
	await := func(what string, c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-late():
			t.Fatalf("%s did not come before its deadline", what)
		}
	}
	// A hold lets go at its deadline too, and says so to the test's goroutine.
	holdErrs := make(chan string, 8)
	t.Cleanup(func() {
		for len(holdErrs) > 0 {
			t.Error(<-holdErrs)
		}
	})
	hold := func(what string, open <-chan struct{}) {
		select {
		case <-open:
		case <-late():
			select {
			case holdErrs <- what + " was never let go":
			default:
			}
		}
	}
	clockIn, clockOpen, bOpen := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var clockOnce, bOnce sync.Once
	openClock := func() { clockOnce.Do(func() { close(clockOpen) }) }
	openGates := func() { openClock(); bOnce.Do(func() { close(bOpen) }) }
	var now atomic.Int64
	now.Store(time.Unix(1_800_000_000, 0).UnixNano())
	var gate atomic.Pointer[func()]
	p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
	p.SetClockForTest(func() time.Time {
		if g := gate.Swap(nil); g != nil {
			(*g)()
		}
		return time.Unix(0, now.Load())
	}, (&heldClock{}).timer)
	const marker = "the stand-in refuses the restored roots"
	p.SetTopologyForTest(func(rs []string) error {
		if slices.Equal(rs, aRoots) {
			return errors.New(marker)
		}
		return nil
	})
	var bEntries, bHeld atomic.Int32
	bEntered := make(chan struct{}, 8)
	t.Cleanup(config.SetRootContainmentForTest(func(candidate string, rs []string) string {
		if slices.Contains(rs, roots[2]) {
			bEntries.Add(1)
			bHeld.Add(1)
			bEntered <- struct{}{}
			hold("a validation of B's root", bOpen)
			bHeld.Add(-1)
		}
		return fsutil.IsUnderAny(candidate, rs)
	}))
	t.Cleanup(func() {
		openGates()
		if !p.DrainForTest(30 * time.Second) {
			t.Error("a work was still out 30s after every gate opened")
		}
	})
	type loaded struct {
		cfg        *config.Config
		unfinished []string
		err        error
	}
	first := make(chan loaded, 1)
	run := p.BeginRun()
	run.BeginRoots(aRoots)
	arm := func() { close(clockIn); hold("the clock read that admits the first load's work", clockOpen) }
	gate.Store(&arm)
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan struct{})
	drainLoopOnCleanup(t, cancel1, done1, "the first load")
	t.Cleanup(openGates)
	go func() {
		defer close(done1)
		cfg, unfinished, err := loadDoctorConfig(ctx1, run, path)
		first <- loaded{cfg, unfinished, err}
	}()
	await("the clock read that admits the first load's work", clockIn)
	writeRootsConfig(t, path, data, "upscale:\n  variantsDir: "+yamlQuoted(filepath.Join(base, "variants"))+"\n", roots[2])
	openClock()
	var got loaded
	enteredB := false
	select {
	case got = <-first:
	case <-bEntered:
		enteredB = true
		cancel1()
		await("the first load, stopped", done1)
		got = <-first
	case <-late():
		t.Fatal("the first load neither answered nor met B's root before its deadline")
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	drainLoopOnCleanup(t, cancel2, done2, "the load of B")
	t.Cleanup(openGates)
	run2 := p.BeginRun()
	go func() {
		defer close(done2)
		loadDoctorConfig(ctx2, run2, path)
	}()
	await("a validation of B's root by the load of B", bEntered)
	cancel2()
	await("the load of B, stopped", done2)
	if err := os.WriteFile(path, bytesA, 0o600); err != nil {
		t.Fatal(err)
	}
	now.Add(int64(doctorAnsweringBound + time.Second))
	lines, _ := consoleRun(t, context.Background(), adminDoctorRunnerWith(path, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), p))
	cf := lines["config-file"]
	nested, hasNested := lines["nested-root-links"]
	var firstRoots []string
	if got.cfg != nil {
		firstRoots = got.cfg.LibraryRoots
	}
	t.Logf("the first load: met B's root first %v, roots %q, unfinished %q, error %v", enteredB, firstRoots, got.unfinished, got.err)
	t.Logf("validations of B's root: %d begun, %d held at the console's run", bEntries.Load(), bHeld.Load())
	t.Logf("config-file: %+v", cf)
	if hasNested {
		t.Logf("nested-root-links: %+v", nested)
	} else {
		t.Log("nested-root-links: absent")
	}
	if bHeld.Load() == 0 {
		t.Error("no load of B was held at the console's run")
	}
	if enteredB || got.err != nil || !slices.Equal(firstRoots, aRoots) || bEntries.Load() != 1 ||
		cf.Status != "ok" || cf.Summary != path || nested.Status != "fail" || nested.Summary != marker {
		t.Error("restored A must load and report its topology")
	}
}

// TestDoctorConfigReadErrors (backlog B1172): the doctor reads its config once,
// through the reader config.Load reads with, before it begins any work. A link
// to no file is refused naming the link and what to do, with both of its
// causes, and the runner's clock is not read again, so no work was admitted;
// an empty file is read, and refused by the decoder as one that holds nothing.
func TestDoctorConfigReadErrors(t *testing.T) {
	runOf := func() (*doctor.ProbeRun, *atomic.Int32) {
		p := doctor.NewRootProbesForTest(doctorAnsweringBound, nil, nil)
		reads := new(atomic.Int32)
		p.SetClockForTest(func() time.Time { reads.Add(1); return time.Unix(1_800_000_000, 0) }, (&heldClock{}).timer)
		run := p.BeginRun()
		reads.Store(0)
		return run, reads
	}
	t.Run("a link to no file", func(t *testing.T) {
		base := t.TempDir()
		link := filepath.Join(base, "bridge.yaml")
		if err := os.Symlink(filepath.Join(base, "gone.yaml"), link); err != nil {
			t.Skipf("not verified on this platform: no symbolic link could be made (%v)", err)
		}
		run, reads := runOf()
		cfg, unfinished, err := loadDoctorConfig(context.Background(), run, link)
		if cfg != nil || unfinished != nil || err == nil || !strings.Contains(err.Error(), link) ||
			!strings.Contains(err.Error(), "point the link at the config file") ||
			!errors.Is(err, fs.ErrNotExist) || !errors.Is(err, fsutil.ErrDanglingLink) {
			t.Errorf("a link to no file loaded as %v, %q, %v; want its refusal naming %s, what to do and both causes", cfg, unfinished, err, link)
		}
		if n := reads.Load(); n != 0 {
			t.Errorf("a config that could not be read admitted a work: the runner's clock was read %d times after the run began", n)
		}
	})
	t.Run("an empty file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bridge.yaml")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		run, _ := runOf()
		cfg, unfinished, err := loadDoctorConfig(context.Background(), run, path)
		var refused *config.RefusedError
		if cfg != nil || unfinished != nil || !errors.As(err, &refused) || !errors.Is(err, io.EOF) {
			t.Errorf("an empty file loaded as %v, %q, %v; want the decoder's refusal of a file that holds nothing", cfg, unfinished, err)
		}
	})
}
