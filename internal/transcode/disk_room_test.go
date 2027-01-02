package transcode

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/pooltest"
	"github.com/google/uuid"
)

// roomDisk stands in for the host's volumes: which volume a directory is on,
// and what is free there. A directory it was told nothing of is on volume 1.
type roomDisk struct {
	mu      sync.Mutex
	volumes map[string]uint64
	free    map[uint64]int64
	// fail, when set, is what every reading of free space answers, and
	// failVolume what every look at which volume a directory is on does, or
	// that of failDir alone where it names one.
	fail, failVolume error
	failDir          string
}

func newRoomDisk(free int64) *roomDisk {
	return &roomDisk{volumes: map[string]uint64{}, free: map[uint64]int64{1: free}}
}

func (d *roomDisk) volume(dir string) (uint64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.volumes[dir]
	if !ok {
		v = 1
	}
	if d.failDir != "" && d.failDir != dir {
		return v, nil
	}
	return v, d.failVolume
}

func (d *roomDisk) freeOn(dir string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.volumes[dir]
	if !ok {
		v = 1
	}
	return d.free[v], d.fail
}

// write leaves n bytes on volume v.
func (d *roomDisk) write(v uint64, n int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.free[v] -= n
}

// roomFloor is what the rooms of these tests leave free.
const roomFloor = int64(7_000_000)

// roomSpec is a 44.1/16 to 88.2/24 upscale of a source of size bytes. Its row
// carries no duration, so it writes to the variants volume alone.
func roomSpec(path, outputDir string, size int64) JobSpec {
	return JobSpec{
		SourceLibraryRel: path,
		SourceAbsPath:    "/dev/null/missing", // every runner here is a stub
		SourceSize:       size,
		SourceSampleRate: 44100,
		SourceBits:       16,
		TargetSampleRate: 88200,
		TargetBits:       24,
		Quality:          QualityVeryHigh,
		OutputDir:        outputDir,
	}
}

// grantOf is what spec is granted on the one volume it writes to.
func grantOf(t *testing.T, spec JobSpec) int64 {
	t.Helper()
	needs, err := spec.RoomNeeds(func(string, string) (bool, error) { return true, nil })
	if err != nil || len(needs) != 1 {
		t.Fatalf("RoomNeeds = %+v, %v; want one need", needs, err)
	}
	return RequiredFreeBytes(needs[0].Bytes, 0)
}

// noRoomWords is how spec is refused with free bytes on its one volume: the
// words the single conversion's refusal and the batch's use.
func noRoomWords(t *testing.T, spec JobSpec, free int64) string {
	t.Helper()
	needs, err := spec.RoomNeeds(func(string, string) (bool, error) { return true, nil })
	if err != nil || len(needs) != 1 {
		t.Fatalf("RoomNeeds = %+v, %v; want one need", needs, err)
	}
	refusal := CheckRoom(free, needs[0].Bytes, roomFloor, needs[0].Dir, needs[0].Role)
	if !errors.Is(refusal, ErrInsufficientDiskSpace) {
		t.Fatalf("CheckRoom(%d free) = %v, want a refusal", free, refusal)
	}
	return refusal.Error()
}

func requireNothingGranted(t *testing.T, r *DiskRoom) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.granted) != 0 || r.running != 0 {
		t.Errorf("%v still granted to %d jobs, want nothing", r.granted, r.running)
	}
}

// roomPool is a pool over a roomDisk whose jobs stand still in the runner,
// before they write a byte, until the test says how each of them ends.
type roomPool struct {
	*Pool
	t      *testing.T
	store  *manifest.Store
	disk   *roomDisk
	room   *DiskRoom
	outDir string
	// started, waits and ended carry the path of each job the runner took,
	// of each that begins to wait, and "done <path>" or
	// "failed <path>: <words>" once a job is over.
	started, waits, ended chan string

	mu   sync.Mutex
	ends map[string]chan func() error
}

func newRoomPool(t *testing.T, workers int, free int64) *roomPool {
	t.Helper()
	rp := &roomPool{
		Pool:    NewPool(openTempStoreForPool(t), workers, 16),
		t:       t,
		disk:    newRoomDisk(free),
		outDir:  t.TempDir(),
		started: make(chan string, 64),
		waits:   make(chan string, 64),
		ended:   make(chan string, 64),
		ends:    map[string]chan func() error{},
	}
	rp.store = rp.Pool.store
	t.Cleanup(rp.Stop)
	rp.fsyncFn = noopFsync
	rp.room = NewDiskRoom(DiskRoomConfig{
		MinFree:  func() int64 { return roomFloor },
		DiskFree: rp.disk.freeOn,
		Volume:   rp.disk.volume,
		OnWait:   func(spec JobSpec) { rp.waits <- spec.SourceLibraryRel },
	})
	rp.SetDiskRoom(rp.room)
	rp.runner = func(ctx context.Context, spec JobSpec) (RunResult, error) {
		rp.started <- spec.SourceLibraryRel
		select {
		case end := <-rp.endOf(spec.SourceLibraryRel):
			if err := end(); err != nil {
				return RunResult{}, err
			}
			return RunResult{SizeBytes: 10}, nil
		case <-ctx.Done():
			return RunResult{}, ctx.Err()
		}
	}
	rp.SetOnJobComplete(func(path, _ string, _, _ int, _ float64, _ uuid.UUID, _ time.Time) {
		rp.ended <- "done " + path
	})
	rp.SetOnJobFailed(func(path, _, msg string, _ float64, _ uuid.UUID, _ time.Time) {
		rp.ended <- "failed " + path + ": " + msg
	})
	return rp
}

func (rp *roomPool) endOf(path string) chan func() error {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.ends[path] == nil {
		rp.ends[path] = make(chan func() error, 1)
	}
	return rp.ends[path]
}

// enqueue queues a conversion of a source of size bytes that has its row.
func (rp *roomPool) enqueue(path string, size int64) JobSpec {
	rp.t.Helper()
	seedTrackForPool(rp.t, rp.store, path)
	spec := roomSpec(path, rp.outDir, size)
	if err := rp.Enqueue(spec); err != nil {
		rp.t.Fatalf("Enqueue(%s): %v", path, err)
	}
	return spec
}

// finish has path's job succeed and leave n bytes on volume 1.
func (rp *roomPool) finish(path string, n int64) {
	rp.endOf(path) <- func() error {
		rp.disk.write(1, n)
		return nil
	}
}

// next takes the next n entries of ch, sorted.
func (rp *roomPool) next(ch <-chan string, n int) []string {
	rp.t.Helper()
	var got []string
	for len(got) < n {
		select {
		case s := <-ch:
			got = append(got, s)
		case <-time.After(30 * time.Second):
			rp.t.Fatalf("got %q within 30s, want %d entries (stats %+v)", got, n, rp.Stats())
		}
	}
	slices.Sort(got)
	return got
}

func (rp *roomPool) want(what string, ch <-chan string, want ...string) {
	rp.t.Helper()
	slices.Sort(want)
	if got := rp.next(ch, len(want)); !slices.Equal(got, want) {
		rp.t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

// none requires that ch holds nothing. The caller calls it where whatever
// could have been sent already has been.
func (rp *roomPool) none(what string, ch <-chan string) {
	rp.t.Helper()
	select {
	case s := <-ch:
		rp.t.Fatalf("%s: %q, want nothing", what, s)
	default:
	}
}

// strikes is how many strike records the store holds under folder.
func (rp *roomPool) strikes(folder string) int64 {
	rp.t.Helper()
	n, err := rp.store.ClearVariantFailuresUnderPrefix(context.Background(), folder)
	if err != nil {
		rp.t.Fatalf("ClearVariantFailuresUnderPrefix: %v", err)
	}
	return n
}

const roomSize = int64(1_000_000)

// holdTwo starts two conversions of roomSize on three workers over a volume
// with room for two beside the floor, and queues a third, which waits.
func holdTwo(t *testing.T) (rp *roomPool, third JobSpec) {
	t.Helper()
	grant := grantOf(t, roomSpec("x", "x", roomSize))
	rp = newRoomPool(t, 3, 2*grant+roomFloor)
	rp.enqueue("Album/1.flac", roomSize)
	rp.enqueue("Album/2.flac", roomSize)
	rp.want("started", rp.started, "Album/1.flac", "Album/2.flac")
	third = rp.enqueue("Album/3.flac", roomSize)
	rp.want("waits", rp.waits, "Album/3.flac")
	rp.none("started while it waits", rp.started)
	return rp, third
}

// TestAConversionWaitsWhileTheOnesBesideItHoldItsRoom: three workers, and
// room for two conversions beside what stays free. Neither of the two has
// written a byte, so the free space alone would let the third in. It starts
// as soon as one of them has ended and left room.
func TestAConversionWaitsWhileTheOnesBesideItHoldItsRoom(t *testing.T) {
	rp, _ := holdTwo(t)
	rp.finish("Album/1.flac", 0)
	rp.want("started once one had ended", rp.started, "Album/3.flac")
	rp.finish("Album/2.flac", 0)
	rp.finish("Album/3.flac", 0)
	rp.want("ended", rp.ended, "done Album/1.flac", "done Album/2.flac", "done Album/3.flac")
	requireNothingGranted(t, rp.room)
}

// TestAWaitIsNoPartOfAConversionsTime: the third is waiting already when the
// first one is let go. The time told of it begins after that.
func TestAWaitIsNoPartOfAConversionsTime(t *testing.T) {
	rp, _ := holdTwo(t)
	began := make(chan time.Time, 1)
	rp.SetOnJobComplete(func(path, _ string, _, _ int, seconds float64, _ uuid.UUID, completedAt time.Time) {
		if path == "Album/3.flac" {
			began <- completedAt.Add(-time.Duration(seconds * float64(time.Second)))
		}
		rp.ended <- "done " + path
	})
	letGo := time.Now()
	rp.finish("Album/1.flac", 0)
	rp.finish("Album/3.flac", 0)
	rp.want("ended", rp.ended, "done Album/1.flac", "done Album/3.flac")
	if at := <-began; at.Before(letGo) {
		t.Errorf("its time began %v before there was room for it", letGo.Sub(at))
	}
}

// TestAWaitingConversionFailsOnceTheOthersHaveTakenItsRoom: the two that run
// each leave a file as large as its grant. The third asks again as each one
// ends: with one still running it waits on, and with none it fails, in the
// words of the refusal, never having run and with no strike on its source.
func TestAWaitingConversionFailsOnceTheOthersHaveTakenItsRoom(t *testing.T) {
	rp, third := holdTwo(t)
	grant := grantOf(t, third)
	rp.finish("Album/1.flac", grant)
	rp.want("ended", rp.ended, "done Album/1.flac")
	rp.want("waits on beside the one still running", rp.waits, "Album/3.flac")
	rp.finish("Album/2.flac", grant)
	rp.want("ended", rp.ended, "done Album/2.flac",
		"failed Album/3.flac: "+noRoomWords(t, third, roomFloor))
	rp.none("started", rp.started)
	requireNothingGranted(t, rp.room)
	if st := rp.Stats(); st.Done != 2 || st.Failed != 1 || st.Inflight != 0 {
		t.Errorf("stats = %+v, want two done and one failed", st)
	}
	if n := rp.strikes("Album"); n != 0 {
		t.Errorf("%d strikes recorded: a full disk says nothing of the source", n)
	}
}

// TestAConversionTooLargeForTheDiskFailsAndTheNextOneRuns: one worker, the
// larger conversion first. Nothing runs beside it, so there is nothing to
// wait for.
func TestAConversionTooLargeForTheDiskFailsAndTheNextOneRuns(t *testing.T) {
	free := grantOf(t, roomSpec("x", "x", roomSize)) + roomFloor
	rp := newRoomPool(t, 1, free)
	large := rp.enqueue("Album/large.flac", 50*roomSize)
	rp.enqueue("Album/small.flac", roomSize)
	rp.want("ended", rp.ended, "failed Album/large.flac: "+noRoomWords(t, large, free))
	rp.want("started", rp.started, "Album/small.flac")
	rp.finish("Album/small.flac", 0)
	rp.want("ended", rp.ended, "done Album/small.flac")
	rp.none("waits", rp.waits)
	requireNothingGranted(t, rp.room)
	if n := rp.strikes("Album"); n != 0 {
		t.Errorf("%d strikes recorded: a full disk says nothing of the source", n)
	}
}

// TestAConversionStartsAtExactlyTheRoomItNeeds: the sum is the conversion
// with its margin, what the others were granted and what stays free. At it
// the conversion starts, one byte under it does not.
func TestAConversionStartsAtExactlyTheRoomItNeeds(t *testing.T) {
	ctx := context.Background()
	spec := roomSpec("Album/1.flac", "out", roomSize)
	beside := roomSpec("Album/2.flac", "out", 3*roomSize)
	alone := grantOf(t, spec) + roomFloor
	both := alone + grantOf(t, beside)

	newRoom := func(free int64, onWait func(JobSpec)) *DiskRoom {
		disk := newRoomDisk(free)
		return NewDiskRoom(DiskRoomConfig{
			MinFree: func() int64 { return roomFloor }, DiskFree: disk.freeOn, Volume: disk.volume, OnWait: onWait,
		})
	}
	room := newRoom(alone, nil)
	release, err := room.Take(ctx, spec, nil)
	if err != nil {
		t.Fatalf("Take with exactly the room = %v", err)
	}
	release()
	release() // a second call gives nothing back twice
	requireNothingGranted(t, room)

	_, err = newRoom(alone-1, nil).Take(ctx, spec, nil)
	var short *InsufficientDiskSpaceError
	if !errors.As(err, &short) {
		t.Fatalf("Take with one byte less = %v, want an *InsufficientDiskSpaceError", err)
	}
	if short.RequiredBytes != alone || short.AvailableBytes != alone-1 || short.Dir != "out" || short.Role != ProbeRoleVariants {
		t.Errorf("refusal = %+v, want %d required and %d available on the variants dir's volume", short, alone, alone-1)
	}

	// Beside another.
	room = newRoom(both, func(JobSpec) { t.Error("it waits with exactly the room for both") })
	if _, err := room.Take(ctx, beside, nil); err != nil {
		t.Fatalf("Take for the other = %v", err)
	}
	if _, err := room.Take(ctx, spec, nil); err != nil {
		t.Fatalf("Take beside the other with exactly the room for both = %v", err)
	}

	waiting, stop := context.WithCancel(ctx)
	defer stop()
	waited := 0
	room = newRoom(both-1, func(JobSpec) { waited++; stop() })
	if _, err := room.Take(ctx, beside, nil); err != nil {
		t.Fatalf("Take for the other = %v", err)
	}
	if _, err := room.Take(waiting, spec, nil); !errors.Is(err, context.Canceled) || waited != 1 {
		t.Errorf("Take with one byte less beside the other = %v after %d waits, want one wait that its context ends", err, waited)
	}
}

// TestWhatStaysFreeIsReadAtEveryLook: a new value holds for the next
// conversion, and the largest number refuses every one.
func TestWhatStaysFreeIsReadAtEveryLook(t *testing.T) {
	ctx := context.Background()
	spec := roomSpec("Album/1.flac", "out", roomSize)
	disk := newRoomDisk(math.MaxInt64)
	var keep int64
	room := NewDiskRoom(DiskRoomConfig{MinFree: func() int64 { return keep }, DiskFree: disk.freeOn, Volume: disk.volume})
	for _, tc := range []struct {
		keep int64
		fits bool
	}{{0, true}, {math.MaxInt64, false}, {1 << 40, true}} {
		keep = tc.keep
		release, err := room.Take(ctx, spec, nil)
		if (err == nil) != tc.fits {
			t.Errorf("Take with %d to stay free = %v, want it granted: %v", tc.keep, err, tc.fits)
		}
		if err == nil {
			release()
		} else if !errors.Is(err, ErrInsufficientDiskSpace) {
			t.Errorf("Take with %d to stay free = %v, want %v", tc.keep, err, ErrInsufficientDiskSpace)
		}
	}
	requireNothingGranted(t, room)
}

// TestAReadingFromBeforeAnotherEndedIsTakenAgain: the third conversion reads
// the volume, and before it is decided the first one's file lands and its
// room is given back. Judged by what it read, it would fit: the file is not
// in the reading, and its grant is gone.
func TestAReadingFromBeforeAnotherEndedIsTakenAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	spec := roomSpec("Album/3.flac", "out", roomSize)
	grant := grantOf(t, spec)
	disk := newRoomDisk(2*grant + roomFloor)
	var meanwhile func()
	waits := 0
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	room := NewDiskRoom(DiskRoomConfig{
		MinFree: func() int64 { return roomFloor },
		DiskFree: func(dir string) (int64, error) {
			free, err := disk.freeOn(dir)
			if f := meanwhile; f != nil {
				meanwhile = nil
				f()
			}
			return free, err
		},
		Volume: disk.volume,
		OnWait: func(JobSpec) { waits++; stop() },
	})
	first, err := room.Take(ctx, roomSpec("Album/1.flac", "out", roomSize), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.Take(ctx, roomSpec("Album/2.flac", "out", roomSize), nil); err != nil {
		t.Fatal(err)
	}
	meanwhile = func() {
		disk.write(1, grant)
		first()
	}
	if _, err := room.Take(waiting, spec, nil); !errors.Is(err, context.Canceled) || waits != 1 {
		t.Errorf("Take on a reading from before the first one's file = %v after %d waits, want it to read again and wait", err, waits)
	}
}

// TestAConversionNobodyWantsAnyMoreDoesNotStart: whether it is still wanted is
// asked before a wait, which then does not begin, and after one, whatever room
// there is by then. One whose context ends as it is about to wait ends with it,
// with nobody set to hear of its wait.
func TestAConversionNobodyWantsAnyMoreDoesNotStart(t *testing.T) {
	spec := roomSpec("Album/2.flac", "out", roomSize)
	// heldByAnother is a room for one conversion, and release ends the one
	// that has it.
	heldByAnother := func(t *testing.T, onWait func(JobSpec)) (room *DiskRoom, release func()) {
		t.Helper()
		disk := newRoomDisk(grantOf(t, spec))
		room = NewDiskRoom(DiskRoomConfig{DiskFree: disk.freeOn, Volume: disk.volume, OnWait: onWait})
		release, err := room.Take(t.Context(), roomSpec("Album/1.flac", "out", roomSize), nil)
		if err != nil {
			t.Fatal(err)
		}
		return room, release
	}

	t.Run("before its wait", func(t *testing.T) {
		room, _ := heldByAnother(t, func(JobSpec) { t.Error("it began to wait") })
		if _, err := room.Take(t.Context(), spec, func() bool { return false }); !errors.Is(err, errNoLongerWanted) {
			t.Errorf("Take = %v, want %v", err, errNoLongerWanted)
		}
	})
	t.Run("after its wait, with room for it", func(t *testing.T) {
		wanted := true
		var room *DiskRoom
		var release func()
		room, release = heldByAnother(t, func(JobSpec) {
			wanted = false
			release()
		})
		if _, err := room.Take(t.Context(), spec, func() bool { return wanted }); !errors.Is(err, errNoLongerWanted) {
			t.Errorf("Take = %v, want %v", err, errNoLongerWanted)
		}
		requireNothingGranted(t, room)
	})
	t.Run("its context ends", func(t *testing.T) {
		room, _ := heldByAnother(t, nil)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		wanted := func() bool {
			stop()
			return true
		}
		if _, err := room.Take(ctx, spec, wanted); !errors.Is(err, context.Canceled) {
			t.Errorf("Take = %v, want %v", err, context.Canceled)
		}
	})
}

// TestADiskRoomAsksTheSystemWhereNothingStandsIn: of the nearest directory that
// exists, since a variants directory is made by its first conversion. With
// nothing set, nothing has to stay free.
func TestADiskRoomAsksTheSystemWhereNothingStandsIn(t *testing.T) {
	room := NewDiskRoom(DiskRoomConfig{})
	out := filepath.Join(t.TempDir(), "not", "made", "yet")
	release, err := room.Take(t.Context(), roomSpec("Album/1.flac", out, 1000), nil)
	if err != nil {
		t.Fatalf("Take = %v, want it granted", err)
	}
	release()
	requireNothingGranted(t, room)

	_, err = room.Take(t.Context(), roomSpec("Album/1.flac", out, math.MaxInt64), nil)
	var short *InsufficientDiskSpaceError
	if !errors.As(err, &short) || short.AvailableBytes <= 0 {
		t.Errorf("Take of the largest conversion = %v, want it refused beside what is free here", err)
	}

	// The same of which volume a directory is on: both of these are on one.
	spec := roomSpec("Album/1.flac", out, 1000)
	spec.SourceDurationSec, spec.SourceChannels, spec.TempDir = 2, 2, t.TempDir()
	if needs, err := spec.RoomNeeds(nil); err != nil || len(needs) != 1 {
		t.Errorf("RoomNeeds = %+v, %v; want one need on one volume", needs, err)
	}
}

// TestACancelledBatchsConversionEndsWhileItWaits: two files of a batch run
// and its third waits; a conversion of nobody's batch waits too. The cancel
// ends the third at once, uncounted and with nothing said of it, and leaves
// the other waiting, which starts when one of the two ends.
func TestACancelledBatchsConversionEndsWhileItWaits(t *testing.T) {
	grant := grantOf(t, roomSpec("x", "x", roomSize))
	rp := newRoomPool(t, 4, 2*grant+roomFloor)
	c, err := NewCoordinator(rp.Pool, rp.store, t.TempDir(), nil, scannedResolver(rp.store))
	if err != nil {
		t.Fatal(err)
	}
	c.SetPublish(func(BatchProgressEvent) {})
	rate, bits := 44100.0, 16
	for i := 1; i <= 3; i++ {
		if err := rp.store.UpsertTrack(context.Background(), &manifest.Track{
			Path: fmt.Sprintf("Batch/%d.flac", i), Size: roomSize, Codec: "FLAC", SampleRate: &rate, BitsPerSample: &bits,
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := c.Submit(context.Background(), "Batch", 88200, 24, rp.outDir)
	if err != nil || res.EnqueuedCount != 3 {
		t.Fatalf("Submit = %+v, %v; want three files queued", res, err)
	}
	running := rp.next(rp.started, 2)
	waiting := rp.next(rp.waits, 1)[0]
	rp.enqueue("Single/1.flac", roomSize)
	rp.want("waits", rp.waits, "Single/1.flac")

	if err := c.Cancel(res.BatchID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	// Its path is free once it has ended.
	deadline := time.Now().Add(30 * time.Second)
	for slices.ContainsFunc(inflightKeys(rp.Pool), func(key string) bool { return strings.HasPrefix(key, waiting+"|") }) {
		if time.Now().After(deadline) {
			t.Fatalf("%s still holds its path 30s after its batch was cancelled", waiting)
		}
		time.Sleep(time.Millisecond)
	}
	rp.want("waits on", rp.waits, "Single/1.flac")
	rp.none("ended", rp.ended)
	rp.none("started", rp.started)
	if st := rp.Stats(); st.Done != 0 || st.Failed != 0 || st.Dropped != 0 {
		t.Errorf("stats = %+v, want the cancelled one counted nowhere", st)
	}

	rp.finish(running[0], 0)
	rp.want("started once one had ended", rp.started, "Single/1.flac")
	rp.finish(running[1], 0)
	rp.finish("Single/1.flac", 0)
	rp.want("ended", rp.ended, "done "+running[0], "done "+running[1], "done Single/1.flac")
	requireNothingGranted(t, rp.room)
	rows := batchRows(t, rp.store)
	if len(rows) != 1 || rows[0].Status != "cancelled" || rows[0].FailedFiles != 0 {
		t.Errorf("batch rows = %+v, want one that is cancelled and names no failed file", rows)
	}
	// The next request for it is taken.
	if err := rp.Enqueue(roomSpec(waiting, rp.outDir, roomSize)); err != nil {
		t.Errorf("Enqueue of the cancelled one = %v", err)
	}
	rp.want("started", rp.started, waiting)
}

// TestAConversionSomebodyElseAskedForOutlivesItsBatch: a phone asks for the
// one that waits and is told that it is on its way. The batch is cancelled,
// and it still waits, runs once there is room, and is announced. Its mark goes
// with it, and so does that of one that was asked for again as it ran.
func TestAConversionSomebodyElseAskedForOutlivesItsBatch(t *testing.T) {
	grant := grantOf(t, roomSpec("x", "x", roomSize))
	rp := newRoomPool(t, 3, 2*grant+roomFloor)
	batch := uuid.New()
	var cancelled atomic.Bool
	rp.setBatchLive(func(id uuid.UUID) bool { return id != batch || !cancelled.Load() })
	rp.enqueue("Single/1.flac", roomSize)
	rp.enqueue("Single/2.flac", roomSize)
	rp.want("started", rp.started, "Single/1.flac", "Single/2.flac")
	seedTrackForPool(t, rp.store, "Batch/1.flac")
	spec := roomSpec("Batch/1.flac", rp.outDir, roomSize)
	spec.BatchID = batch
	if err := rp.Enqueue(spec); err != nil {
		t.Fatal(err)
	}
	rp.want("waits", rp.waits, "Batch/1.flac")

	for _, again := range []JobSpec{roomSpec("Batch/1.flac", rp.outDir, roomSize), roomSpec("Single/1.flac", rp.outDir, roomSize)} {
		if err := rp.Enqueue(again); !errors.Is(err, ErrDuplicateInflight) {
			t.Fatalf("Enqueue(%s) again = %v, want %v", again.SourceLibraryRel, err, ErrDuplicateInflight)
		}
	}
	cancelled.Store(true)
	rp.recheckRoom()
	rp.want("waits on", rp.waits, "Batch/1.flac")

	rp.finish("Single/1.flac", 0)
	rp.want("started once one had ended", rp.started, "Batch/1.flac")
	rp.finish("Batch/1.flac", 0)
	rp.finish("Single/2.flac", 0)
	rp.want("ended", rp.ended, "done Batch/1.flac", "done Single/1.flac", "done Single/2.flac")
	requireNothingGranted(t, rp.room)
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if len(rp.askedAgain) != 0 {
		t.Errorf("%d marks left, want none", len(rp.askedAgain))
	}
}

// TestARequestAfterTheLastLookIsAJobOfItsOwn: once a conversion was found to
// be wanted by nobody, its path is free, so that a request that comes before
// its worker is through with it is taken.
func TestARequestAfterTheLastLookIsAJobOfItsOwn(t *testing.T) {
	p := NewPool(openTempStoreForPool(t), 1, 1)
	t.Cleanup(p.Stop)
	job := poolJob{dedup: "Batch/1.flac|x", claim: 7}
	p.mu.Lock()
	p.inflight[job.dedup] = job.claim
	p.mu.Unlock()
	if p.stillWanted(job) {
		t.Error("one that nobody asked for again is still wanted")
	}
	if keys := inflightKeys(p); len(keys) != 0 {
		t.Errorf("%q still in flight, want its path free", keys)
	}
}

// TestASwitchTurnedOffDuringTheWaitDropsTheConversion: the gate is asked again
// once there is room. What it refuses then never starts, gives its room back
// and counts as dropped. It is in one run of drops with the one that was
// queued behind it, whichever of the two is dropped first.
func TestASwitchTurnedOffDuringTheWaitDropsTheConversion(t *testing.T) {
	rec := loggingtest.Record(t)
	rp, third := holdTwo(t)
	var off atomic.Bool
	rp.SetLiveGate(func(JobSpec) bool { return !off.Load() })
	rp.SetOnJobDropped(func(path, _ string, _ uuid.UUID, _ time.Time) { rp.ended <- "dropped " + path })
	rp.enqueue("Album/4.flac", roomSize)
	off.Store(true)
	rp.finish("Album/1.flac", 0)
	rp.want("ended", rp.ended, "done Album/1.flac", "dropped Album/3.flac", "dropped Album/4.flac")
	rp.none("started", rp.started)
	rp.finish("Album/2.flac", 0)
	rp.want("ended", rp.ended, "done Album/2.flac")
	requireNothingGranted(t, rp.room)
	if st := rp.Stats(); st.Done != 2 || st.Failed != 0 || st.Dropped != 2 || st.Inflight != 0 {
		t.Errorf("stats = %+v, want two done and two dropped", st)
	}
	pooltest.RequireOneRunLine(t, rec, dropBurstMsg, 2, nil)

	off.Store(false)
	if err := rp.Enqueue(third); err != nil {
		t.Fatalf("Enqueue once it is on again = %v", err)
	}
	rp.want("started", rp.started, "Album/3.flac")
	rp.finish("Album/3.flac", 0)
	rp.want("ended", rp.ended, "done Album/3.flac")
}

// TestThePoolsStopEndsAConversionThatWaits: nothing is announced of it, nor
// of the two that were running, and nothing stays granted.
func TestThePoolsStopEndsAConversionThatWaits(t *testing.T) {
	rp, _ := holdTwo(t)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rp.Stop()
	}()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("Stop did not return within 30s with a conversion waiting for room")
	}
	rp.none("started", rp.started)
	rp.none("ended", rp.ended)
	requireNothingGranted(t, rp.room)
	if st := rp.Stats(); st.Done != 0 || st.Failed != 0 {
		t.Errorf("stats = %+v, want nothing counted", st)
	}
}

// TestEveryEndOfAConversionGivesItsRoomBack: after each, the volume takes the
// next conversion, which needs all of it.
func TestEveryEndOfAConversionGivesItsRoomBack(t *testing.T) {
	const path, next = "Album/1.flac", "Album/2.flac"
	for _, tc := range []struct {
		name string
		// arrange readies the pool, and end is how the runner ends; nil
		// leaves the job to its deadline.
		arrange func(*roomPool)
		end     func() error
		words   string
	}{
		{name: "the tool fails", end: func() error { return errors.New("sox FAIL formats: bad header") }, words: "bad header"},
		{name: "the runner panics", end: func() error { panic("boom") }, words: "panic recovered"},
		{name: "its time runs out", arrange: func(rp *roomPool) { rp.jobTimeout = time.Millisecond }, words: "timed out"},
		{name: "the file cannot be synced", arrange: func(rp *roomPool) {
			rp.fsyncFn = func(p string) error {
				if strings.Contains(p, "1.") {
					return errors.New("sync refused")
				}
				return nil
			}
		}, end: func() error { return nil }, words: "fsync sidecar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := newRoomPool(t, 1, grantOf(t, roomSpec("x", "x", roomSize))+roomFloor)
			if tc.arrange != nil {
				tc.arrange(rp)
			}
			if tc.end != nil {
				rp.endOf(path) <- tc.end
			}
			rp.enqueue(path, roomSize)
			rp.want("started", rp.started, path)
			if got := rp.next(rp.ended, 1)[0]; !strings.HasPrefix(got, "failed "+path) || !strings.Contains(got, tc.words) {
				t.Fatalf("ended: %q, want a failure that says %q", got, tc.words)
			}
			requireNothingGranted(t, rp.room)
			rp.enqueue(next, roomSize)
			rp.want("started", rp.started, next)
			rp.none("waits", rp.waits)
		})
	}
}

// TestAVolumeThatCannotBeReadRefusesTheConversion: its free space, or which
// volume it is. The job fails in the words of the single conversion's
// pre-flight, which name the directory by its role, its source gets no strike,
// and the log says which of the two places cannot be written, and why.
func TestAVolumeThatCannotBeReadRefusesTheConversion(t *testing.T) {
	cause := readOnlyVolumeErrno()
	unread := "check free space for the rendition: the " + ProbeRoleVariants + ": "
	uncompared := "check free space for the rendition: compare the " + ProbeRoleVariants + "'s volume with the " + ProbeRoleScratch + "'s: "
	for _, tc := range []struct {
		name string
		fail func(d *roomDisk, scratch string)
		// guard gives the job a temporary file, in scratch.
		guard bool
		words string
		// place and reason are what the log names.
		place, reason string
	}{
		{"its free space", func(d *roomDisk, _ string) { d.fail = cause }, false,
			unread + cause.Error(), outputVariants, cause.Error()},
		{"its free space, for a cause of no known kind", func(d *roomDisk, _ string) { d.fail = errNoDevice }, false,
			unread + errNoDevice.Error(), outputVariants, "its free space could not be read"},
		{"which volume it is", func(d *roomDisk, _ string) { d.failVolume = cause }, false,
			unread + cause.Error(), outputVariants, cause.Error()},
		{"which volume it is, beside a temporary file", func(d *roomDisk, _ string) { d.failVolume = cause }, true,
			uncompared + cause.Error(), outputVariants, cause.Error()},
		{"which volume the temporary file is on", func(d *roomDisk, scratch string) { d.failVolume, d.failDir = cause, scratch }, true,
			uncompared + cause.Error(), outputScratch, cause.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := (&announcingPool{log: loggingtest.Record(t)}).lines
			rp := newRoomPool(t, 1, math.MaxInt64)
			seedTrackForPool(t, rp.store, "Album/1.flac")
			spec := roomSpec("Album/1.flac", rp.outDir, roomSize)
			if tc.guard {
				spec.SourceDurationSec, spec.TempDir = 10, t.TempDir()
			}
			tc.fail(rp.disk, RenderScratchDir(spec.TempDir))
			if err := rp.Enqueue(spec); err != nil {
				t.Fatal(err)
			}
			rp.want("ended", rp.ended, "failed Album/1.flac: "+tc.words)
			rp.none("started", rp.started)
			requireNothingGranted(t, rp.room)
			if n := rp.strikes("Album"); n != 0 {
				t.Errorf("%d strikes recorded: a volume that cannot be read says nothing of the source", n)
			}
			warns := lines("WARN", logOutputUnavailable)
			if len(warns) != 1 || !strings.Contains(warns[0], "output="+tc.place+" reason="+tc.reason+" ") {
				t.Errorf("warnings:\n%s\nwant one, that the %s cannot be written: %s", strings.Join(warns, "\n"), tc.place, tc.reason)
			}
		})
	}
}

// TestARefusalIsItsVolumesOutage: two conversions that find no room make one
// warning, which names the place that is short, and the next one written ends
// it, as with an output that could not be written.
func TestARefusalIsItsVolumesOutage(t *testing.T) {
	for _, tc := range []struct {
		place  string
		volume uint64
	}{{outputVariants, 1}, {outputScratch, 2}} {
		t.Run(tc.place, func(t *testing.T) {
			lines := (&announcingPool{log: loggingtest.Record(t)}).lines
			const path = "Album/1.flac"
			rp := newRoomPool(t, 1, math.MaxInt64)
			seedTrackForPool(t, rp.store, path)
			spec := roomSpec(path, rp.outDir, roomSize)
			spec.SourceDurationSec, spec.SourceChannels, spec.TempDir = 2, 2, t.TempDir()
			rp.disk.volumes[RenderScratchDir(spec.TempDir)], rp.disk.free[2] = 2, math.MaxInt64
			run := func(taken int64, want string) {
				t.Helper()
				rp.disk.write(tc.volume, taken)
				if err := rp.Enqueue(spec); err != nil {
					t.Fatal(err)
				}
				if got := rp.next(rp.ended, 1)[0]; !strings.HasPrefix(got, want+" "+path) {
					t.Fatalf("ended: %q, want it %s", got, want)
				}
			}
			run(math.MaxInt64, "failed")
			run(0, "failed")
			rp.finish(path, 0)
			run(-math.MaxInt64, "done")

			warns, back := lines("WARN", logOutputUnavailable), lines("INFO", logOutputBack)
			if len(warns) != 1 || !strings.Contains(warns[0], "output="+tc.place+" reason="+ErrInsufficientDiskSpace.Error()+" ") {
				t.Errorf("warnings:\n%s\nwant one, that the %s have no room", strings.Join(warns, "\n"), tc.place)
			}
			if len(back) != 1 || !strings.Contains(back[0], "output="+tc.place+" ") || !strings.Contains(back[0], "failedJobs=2") {
				t.Errorf("recovery lines:\n%s\nwant one, after two conversions", strings.Join(back, "\n"))
			}
		})
	}
}

// TestEachVolumeIsAskedAndGrantedOnce: a conversion with a temporary file,
// where the two directories are two volumes and where they are one. Each
// volume keeps the floor once, and on one the two needs are one sum.
func TestEachVolumeIsAskedAndGrantedOnce(t *testing.T) {
	ctx := context.Background()
	spec := roomSpec("Album/1.flac", "out", roomSize)
	spec.SourceDurationSec, spec.SourceChannels, spec.TempDir = 2, 2, "tmp"
	scratch := RenderScratchDir("tmp")
	projected, guard := roomNeed(t, roomSpec("x", "out", roomSize)), spec.GuardTempBytes()
	if guard <= 0 {
		t.Fatal("the fixture has no temporary file")
	}
	onVariants, onScratch := RequiredFreeBytes(projected, roomFloor), RequiredFreeBytes(guard, roomFloor)
	onOne := RequiredFreeBytes(projected+guard, roomFloor)

	for _, tc := range []struct {
		name              string
		oneVolume         bool
		variants, scratch int64
		refused           string // the directory of the volume with no room
	}{
		{name: "two volumes, each with exactly its room", variants: onVariants, scratch: onScratch},
		{name: "two volumes, the variants one byte short", variants: onVariants - 1, scratch: onScratch, refused: "out"},
		{name: "two volumes, the scratch one byte short", variants: onVariants, scratch: onScratch - 1, refused: scratch},
		{name: "one volume with exactly the sum", oneVolume: true, variants: onOne},
		{name: "one volume one byte short of the sum", oneVolume: true, variants: onOne - 1, refused: "out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := newRoomDisk(tc.variants)
			if !tc.oneVolume {
				disk.volumes[scratch], disk.free[2] = 2, tc.scratch
			}
			room := NewDiskRoom(DiskRoomConfig{MinFree: func() int64 { return roomFloor }, DiskFree: disk.freeOn, Volume: disk.volume})
			release, err := room.Take(ctx, spec, nil)
			if tc.refused != "" {
				var short *InsufficientDiskSpaceError
				if !errors.As(err, &short) || short.Dir != tc.refused {
					t.Fatalf("Take = %v, want no room where %q is", err, tc.refused)
				}
				requireNothingGranted(t, room)
				return
			}
			if err != nil {
				t.Fatalf("Take = %v", err)
			}
			want := map[uint64]int64{1: RequiredFreeBytes(projected+guard, 0)}
			if !tc.oneVolume {
				want = map[uint64]int64{1: RequiredFreeBytes(projected, 0), 2: RequiredFreeBytes(guard, 0)}
			}
			if fmt.Sprint(room.granted) != fmt.Sprint(want) {
				t.Errorf("granted %v, want %v", room.granted, want)
			}
			release()
			requireNothingGranted(t, room)
		})
	}
}

// roomNeed is the one need of spec before its margin.
func roomNeed(t *testing.T, spec JobSpec) int64 {
	t.Helper()
	needs, err := spec.RoomNeeds(nil)
	if err != nil || len(needs) != 1 {
		t.Fatalf("RoomNeeds = %+v, %v; want one need", needs, err)
	}
	return needs[0].Bytes
}

// TestAConversionWhoseSizeIsUnknownNeedsNothing: a row with no usable facts
// projects to 0, which every pre-flight lets through.
func TestAConversionWhoseSizeIsUnknownNeedsNothing(t *testing.T) {
	disk := newRoomDisk(0)
	room := NewDiskRoom(DiskRoomConfig{MinFree: func() int64 { return roomFloor }, DiskFree: disk.freeOn, Volume: disk.volume})
	release, err := room.Take(context.Background(), roomSpec("Album/1.flac", "out", 0), nil)
	if err != nil {
		t.Fatalf("Take on a full volume = %v, want it granted", err)
	}
	release()
	requireNothingGranted(t, room)
}

// TestAPoolWithNoDiskRoomAsksNothing: a harness that wires none.
func TestAPoolWithNoDiskRoomAsksNothing(t *testing.T) {
	var room *DiskRoom
	release, err := room.Take(context.Background(), JobSpec{}, nil)
	if err != nil {
		t.Fatalf("Take = %v", err)
	}
	release()
	room.Recheck()
}

// TestRoomNeedsAreTheHoldsOfOneConversion: what each shape of job holds at
// once, on two volumes and on one.
func TestRoomNeedsAreTheHoldsOfOneConversion(t *testing.T) {
	pcm := roomSpec("Album/1.flac", "out", roomSize)
	projected := roomNeed(t, pcm)
	guarded := pcm
	guarded.SourceDurationSec, guarded.SourceChannels, guarded.TempDir = 2, 2, "tmp"
	dsd := JobSpec{
		SourceLibraryRel: "Album/1.dsf", SourceIsDSD: true, SourceSize: roomSize, SourceSampleRate: 2822400, SourceBits: 1,
		SourceChannels: 2, SourceDurationSec: 1, TargetSampleRate: 176400, TargetBits: 24, OutputDir: "out", TempDir: "tmp",
	}
	one := dsd.RenderScratchBytes()
	dsdProjected := ProjectedSize(roomSize, 2822400, 1, 176400, 24, DefaultCompressionFactor(24))
	scratch := RenderScratchDir("tmp")
	for _, tc := range []struct {
		name   string
		spec   JobSpec
		shared bool
		want   []RoomNeed
	}{
		{"no temporary file", pcm, false, []RoomNeed{{"out", ProbeRoleVariants, projected}}},
		{"a guard file, two volumes", guarded, false, []RoomNeed{{"out", ProbeRoleVariants, projected}, {scratch, ProbeRoleScratch, guarded.GuardTempBytes()}}},
		{"a guard file, one volume", guarded, true, []RoomNeed{{"out", ProbeRoleVariants, projected + guarded.GuardTempBytes()}}},
		{"a DSD render, two volumes", dsd, false, []RoomNeed{{"out", ProbeRoleVariants, dsdProjected}, {scratch, ProbeRoleScratch, 2 * one}}},
		{"a DSD render, one volume", dsd, true, []RoomNeed{{"out", ProbeRoleVariants, max(2*one, one+dsdProjected)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.spec.RoomNeeds(func(a, b string) (bool, error) {
				if a != "out" || b != scratch {
					t.Errorf("compared %q with %q, want the output directory with the render scratch", a, b)
				}
				return tc.shared, nil
			})
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("RoomNeeds = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
