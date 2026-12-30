package admin

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// holdCatalogBuilds holds every build at its fold's end until letGo, says so
// once the first one is held, and counts them.
func holdCatalogBuilds(t *testing.T, srv *Server) (builds *atomic.Int64, held <-chan struct{}, letGo func()) {
	t.Helper()
	builds = countCatalogBuilds(t, srv)
	count := catalogBuiltHookForTests
	in, out := make(chan struct{}), make(chan struct{})
	first := sync.OnceFunc(func() { close(in) })
	letGo = sync.OnceFunc(func() { close(out) })
	catalogBuiltHookForTests = func() {
		count()
		first()
		<-out
	}
	t.Cleanup(letGo) // before countCatalogBuilds' own, which waits for the builds
	return builds, in, letGo
}

// startWarming runs KeepCatalogWarm as serve does, until stop or the test's
// end. letGo frees a build the test holds, which the loop's end waits for.
func startWarming(t *testing.T, srv *Server, letGo func()) (stop func(), ended <-chan struct{}) {
	t.Helper()
	return runUntilStopped(t, srv.KeepCatalogWarm, letGo)
}

// runUntilStopped runs a loop that ends with its context, until stop or the
// test's end. letGo frees what the test holds and the loop's end waits for.
func runUntilStopped(t *testing.T, run func(context.Context), letGo func()) (stop func(), ended <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		letGo()
		waitClosed(t, done, "the end of the loop")
	})
	return cancel, done
}

// waitAll waits for a group as waitClosed does for a channel.
func waitAll(t *testing.T, group *sync.WaitGroup, what string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		group.Wait()
	}()
	waitClosed(t, done, what)
}

// scanEnded is a full scan's end as serve's loop takes it. It has to return at
// once, whatever the warm is doing.
func scanEnded(t *testing.T, srv *Server) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		srv.LibraryScanned()
	}()
	waitClosed(t, returned, "the return of the scan's end")
}

// waitForStoredCatalog waits until the catalog that is stored lists exactly
// want. It looks past libraryCatalog, so that waiting asks for no build.
func waitForStoredCatalog(t *testing.T, srv *Server, when string, want ...string) {
	t.Helper()
	var got []string
	for deadline := time.Now().Add(bgScansWaitBound); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if c := srv.catalog.Load(); c != nil {
			if got = catalogTracks(c.cat); slices.Equal(got, want) {
				return
			}
		}
	}
	t.Fatalf("with nobody asking, the catalog %s lists %q after %v, want %q", when, got, bgScansWaitBound, want)
}

// TestAFullScanWarmsTheCatalogWithNobodyAsking: the scan's end alone has the
// new album in the catalog, in one build, and the first reader after it is
// given that catalog.
func TestAFullScanWarmsTheCatalogWithNobodyAsking(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	builds := countCatalogBuilds(t, srv)
	stop, ended := startWarming(t, srv, func() {})
	waitForStoredCatalog(t, srv, "after the start", albumA)

	seedAndScan(t, srv, root, albumB)
	scanEnded(t, srv)
	waitForStoredCatalog(t, srv, "after the scan", albumA, albumB)
	if stored := srv.catalog.Load(); readCatalog(t, srv) != stored.cat {
		t.Error("the first reader after the scan got another catalog than the one that was ready")
	}
	stop()
	waitClosed(t, ended, "the end of the warming")
	if n := builds.Load(); n != 2 {
		t.Errorf("a start and a scan cost %d builds, want 2", n)
	}
}

// TestAnIdleScansWarmBuildsOnlyForAnOldCatalog: a scan that found nothing
// costs no build while the catalog is fresh. An old one is built again behind
// it, and nobody waits for that: a reader meanwhile has the one that stood.
func TestAnIdleScansWarmBuildsOnlyForAnOldCatalog(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  bool
		want int64
	}{
		{"a fresh catalog", false, 0},
		{"an old catalog", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, root := newSpellingServer(t)
			seedAndScan(t, srv, root, albumA)
			first := readCatalog(t, srv)
			if tc.old {
				ageCatalog(t, srv)
			}
			builds, held, letGo := holdCatalogBuilds(t, srv)

			seedAndScan(t, srv, root)
			scanEnded(t, srv)
			warmed := make(chan struct{})
			go func() {
				defer close(warmed)
				srv.WarmLibraryCatalog(context.Background())
			}()
			if tc.old {
				waitClosed(t, held, "the build behind the old catalog")
				if readBesideABuild(t, srv) != first {
					t.Error("a reader during that build did not get the catalog that stood")
				}
				select {
				case <-warmed:
					t.Error("the warm ended before its build: nothing would hold the store open for it")
				case <-time.After(100 * time.Millisecond): // one that does not wait has ended by now
				}
				letGo()
			}
			waitClosed(t, warmed, "the end of the warm")
			srv.WaitForCatalogRefresh()
			if n := builds.Load(); n != tc.want {
				t.Errorf("the idle scan cost %d builds, want %d", n, tc.want)
			}
			if stands := readCatalog(t, srv) == first; stands == tc.old {
				t.Errorf("the catalog that stood before the scan stands after it: %v, want %v", stands, !tc.old)
			}
		})
	}
}

// TestTwoQuickScansCostAtMostTwoBuilds: the second scan ends while the first
// one's build still runs. It moves the epoch then and there, so that build is
// not kept as current, and the one after it holds what both scans found.
func TestTwoQuickScansCostAtMostTwoBuilds(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	readCatalog(t, srv)
	builds, held, letGo := holdCatalogBuilds(t, srv)
	stop, ended := startWarming(t, srv, letGo)

	seedAndScan(t, srv, root, albumB)
	scanEnded(t, srv)
	waitClosed(t, held, "the first scan's build")
	seedAndScan(t, srv, root, albumC)
	epoch := srv.catalogEpoch.Load()
	scanEnded(t, srv)
	if got := srv.catalogEpoch.Load(); got != epoch+1 {
		t.Errorf("the second scan's end left the epoch at %d while a build ran, want %d", got, epoch+1)
	}
	letGo()
	waitForStoredCatalog(t, srv, "after both scans", albumA, albumB, albumC)
	stop()
	waitClosed(t, ended, "the end of the warming")
	if n := builds.Load(); n != 2 {
		t.Errorf("two quick scans cost %d builds, want 2", n)
	}
}

// TestAScanThatEndsDuringTheStartsBuildIsWarmedToo: the bridge scans at its
// start, and on a large library the start's build may still run when that scan
// ends. The build is then of the library before the scan, and is not kept; what
// the scan found is in the catalog all the same, with nobody asking.
func TestAScanThatEndsDuringTheStartsBuildIsWarmedToo(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	builds, held, letGo := holdCatalogBuilds(t, srv)
	stop, ended := startWarming(t, srv, letGo)

	waitClosed(t, held, "the start's build")
	seedAndScan(t, srv, root, albumB)
	scanEnded(t, srv)
	letGo()
	waitForStoredCatalog(t, srv, "after the scan", albumA, albumB)
	stop()
	waitClosed(t, ended, "the end of the warming")
	if n := builds.Load(); n != 2 {
		t.Errorf("the start and the scan cost %d builds, want 2", n)
	}
}

// TestAReaderDuringTheWarmJoinsItsBuild: whoever opens the player while the
// catalog is being built waits for that build and starts none.
func TestAReaderDuringTheWarmJoinsItsBuild(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	readCatalog(t, srv)
	builds, held, letGo := holdCatalogBuilds(t, srv)
	stop, ended := startWarming(t, srv, letGo)
	seedAndScan(t, srv, root, albumB)
	scanEnded(t, srv)
	waitClosed(t, held, "the scan's build")

	const readers = 8
	var looked, answered sync.WaitGroup
	looked.Add(readers)
	got := make([][]string, readers)
	errs := make([]error, readers)
	for i := range readers {
		// A reader asks its context once it has read the watermark, right
		// before it finds that it needs a build.
		ctx := tellsWhenAsked{context.Background(), sync.OnceFunc(looked.Done)}
		answered.Go(func() {
			cat, err := srv.libraryCatalog(ctx)
			if errs[i] = err; err == nil {
				got[i] = catalogTracks(cat)
			}
		})
	}
	waitAll(t, &looked, "the readers' look at the watermark")
	letGo()
	waitAll(t, &answered, "the readers' answers")
	for i := range readers {
		if want := []string{albumA, albumB}; errs[i] != nil || !slices.Equal(got[i], want) {
			t.Errorf("reader %d got %q (%v), want %q", i, got[i], errs[i], want)
		}
	}
	stop()
	waitClosed(t, ended, "the end of the warming")
	if n := builds.Load(); n != 1 {
		t.Errorf("the scan and its %d readers cost %d builds, want 1", readers, n)
	}
}

// TestAStopDuringAWarmWaitsForItsBuildAndStartsNone: the store closes once the
// warming has ended, so it does not end while a build still reads the store.
// The build here is overtaken as well, and would be made again but for the
// stop.
func TestAStopDuringAWarmWaitsForItsBuildAndStartsNone(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	builds, held, letGo := holdCatalogBuilds(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var free atomic.Bool // set before the build is let go
	var endedUnderTheBuild bool
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		srv.KeepCatalogWarm(ctx)
		endedUnderTheBuild = !free.Load()
	}()
	t.Cleanup(func() {
		letGo()
		waitClosed(t, ended, "the end of the warming")
	})

	waitClosed(t, held, "the start's build")
	scanEnded(t, srv)
	cancel()
	select {
	case <-ended:
	case <-time.After(100 * time.Millisecond): // a loop that does not wait has ended by now
	}
	free.Store(true)
	letGo()
	waitClosed(t, ended, "the end of the warming")
	if endedUnderTheBuild {
		t.Error("the warming ended while its build still read the store")
	}
	if n := builds.Load(); n != 1 {
		t.Errorf("%d builds, want the one that was under way at the stop and no other", n)
	}
}

// endsOnceAsked is a context that ends right after somebody asked it whether it
// had. A warm asks before each build, so the end comes during that build.
type endsOnceAsked struct {
	context.Context
	end context.CancelFunc
}

func (c endsOnceAsked) Err() error {
	defer c.end()
	return c.Context.Err()
}

// TestABuildThatFailsAfterTheStopIsNotLogged: serve waits only so long for a
// build at its stop, and then closes the store under it. What such a build ends
// with is the stop's doing. One that fails while the bridge runs is logged.
func TestABuildThatFailsAfterTheStopIsNotLogged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
		want    int
	}{
		{"after the stop", true, 0},
		{"while the bridge runs", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			if err := srv.deps.Manifest.Close(); err != nil {
				t.Fatal(err)
			}
			running, stop := context.WithCancel(context.Background())
			defer stop()
			ctx := running
			if tc.stopped {
				ctx = endsOnceAsked{running, stop}
			}
			logs := loggingtest.Record(t)
			srv.WarmLibraryCatalog(ctx)
			if got := logs.Failures(); len(got) != tc.want {
				t.Errorf("the build that failed was logged as %q, want %d lines", got, tc.want)
			}
		})
	}
}

// TestAWarmThatIsAlwaysOvertakenGivesUp: a library that changes during every
// build is left to the next scan's warm after three of them.
func TestAWarmThatIsAlwaysOvertakenGivesUp(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	builds := countCatalogBuilds(t, srv)
	count := catalogBuiltHookForTests
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	catalogBuiltHookForTests = func() {
		count()
		srv.InvalidateLibraryCatalog()
		if builds.Load() == 10 {
			cancel() // the end of a warm that never gives up
		}
	}
	srv.WarmLibraryCatalog(ctx)
	if n := builds.Load(); n != 3 {
		t.Errorf("%d builds, want 3", n)
	}
	if srv.catalog.Load() != nil {
		t.Error("a build that was overtaken was stored")
	}
}

// TestOnlyAFullScanAsksForAWarm: an upload into eight folders moves the epoch
// eight times, and stays as lazy as it was. A full scan asks, and a second one
// that ends before the first is answered asks for nothing more.
func TestOnlyAFullScanAsksForAWarm(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.InvalidateLibraryCatalog()
	if n := len(srv.warmAsk); n != 0 {
		t.Errorf("a folder scan's end left %d warms asked for, want none", n)
	}
	srv.LibraryScanned()
	srv.LibraryScanned()
	if n := len(srv.warmAsk); n != 1 {
		t.Errorf("two full scans' ends left %d warms asked for, want 1", n)
	}
	if got := srv.catalogEpoch.Load(); got != 3 {
		t.Errorf("the epoch moved %d times, want 3", got)
	}
}
