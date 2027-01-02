package analyze

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// From the third refusal on, the strike also drops the song's analysis row
// where that row is neither of the track's version nor of the file refused
// (backlog B2050). Where a library was copied with other dates, every row is
// like that and every row is right, and one that goes never comes back while the
// decoders refuse the file. So these tests hold which refusals may drop a row:
// the ones that can be about the file, and none that the host may have caused.

const replacedRel = "A/B/01.m4a"

// Two of the song's three versions: the one its analysis row is of, and the one
// on disk. The track's row has a third, putTrack's.
var (
	measuredVersion = manifest.SourceVersion{SizeBytes: 90, MTimeNS: time.Unix(2, 0).UnixNano()}
	onDiskVersion   = manifest.SourceVersion{SizeBytes: 80, MTimeNS: time.Unix(3, 0).UnixNano()}
)

// writeVersion puts a file of version v at path. It returns what went wrong,
// since a hook on the pool's worker calls it too.
func writeVersion(path string, v manifest.SourceVersion) error {
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), int(v.SizeBytes)), 0o644); err != nil {
		return err
	}
	at := time.Unix(0, v.MTimeNS)
	return os.Chtimes(path, at, at)
}

// replacedSource is a song whose analysis row is not of the file on disk.
type replacedSource struct {
	store *manifest.Store
	path  string               // the file on disk
	row   manifest.AnalysisRow // of measuredVersion, as the store gives it back
	// faults keeps the failure of a step taken on the pool's worker, for the
	// test's goroutine.
	faults hookFaults
}

// newReplacedSource is a song of three versions.
func newReplacedSource(t *testing.T) *replacedSource {
	t.Helper()
	f := &replacedSource{store: newStore(t), path: filepath.Join(t.TempDir(), "01.m4a")}
	putTrack(t, f.store, replacedRel)
	f.measure(t)
	f.put(t, onDiskVersion)
	return f
}

// measure gives the song its analysis row, of measuredVersion.
func (f *replacedSource) measure(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	loudness, tempo, key := -3.25, 171, 9
	if err := f.store.UpsertAnalysis(ctx, manifest.AnalysisRow{
		SourcePath: replacedRel, SourceSize: measuredVersion.SizeBytes, SourceMTimeNS: measuredVersion.MTimeNS,
		WaveformPath: "/w/01.waveform.bin", WaveformTag: "deadbeef", WaveformSize: 42,
		SchemaVersion: WaveformSchemaVersion, CreatedAt: 1,
		ReplayGainTrackDB: &loudness, BPM: &tempo, KeyRoot: &key, KeyMode: "minor",
	}); err != nil {
		t.Fatal(err)
	}
	row, err := f.store.GetAnalysis(ctx, replacedRel)
	if err != nil || row == nil {
		t.Fatalf("the seeded row is (%v, %v)", row, err)
	}
	f.row = *row
}

// put has the file on disk be of version v.
func (f *replacedSource) put(t *testing.T, v manifest.SourceVersion) {
	t.Helper()
	if err := writeVersion(f.path, v); err != nil {
		t.Fatal(err)
	}
}

// pool starts a pool over the song, and stops it before anything the test put
// in place for it goes.
func (f *replacedSource) pool(t *testing.T, opts ...PoolOption) *Pool {
	t.Helper()
	p := NewPool(f.store, 1, 4, append([]PoolOption{WithFsync(noFsync)}, opts...)...)
	t.Cleanup(func() { stopPool(t, p) })
	return p
}

// refuse gives the pool the file as it is on disk, directly, requires that to
// be its nth refusal in a row, and returns the analysis row after it. The pool
// counts a failure once the strike has landed, and the drop with it.
func (f *replacedSource) refuse(t *testing.T, p *Pool, n int) *manifest.AnalysisRow {
	t.Helper()
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Enqueue(AnalyzeSpec{
		SourceAbsPath: f.path, SourceLibraryRel: replacedRel,
		SourceSize: info.Size(), SourceMTimeNS: info.ModTime().UnixNano(), OutputDir: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}
	waitForPoolSettled(t, p, fmt.Sprintf("refusal %d", n))
	if err := f.faults.first(); err != nil {
		t.Fatalf("a step on the pool's worker failed: %v", err)
	}
	if got := f.strike(t); got.Strikes != n || got.Suppressed != (n >= manifest.AnalysisFailureThreshold()) {
		t.Fatalf("refusal %d is recorded as %+v", n, got)
	}
	row, err := f.store.GetAnalysis(context.Background(), replacedRel)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// strike is what the console lists of the song's refusals.
func (f *replacedSource) strike(t *testing.T) manifest.AdminUnreadableTrack {
	t.Helper()
	rows, err := f.store.ListUnreadableTracksForAdmin(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("the unreadable list is (%+v, %v), want the one song", rows, err)
	}
	return rows[0]
}

// keeps requires the song's analysis row as it was after the nth refusal.
func (f *replacedSource) keeps(t *testing.T, p *Pool, n int) {
	t.Helper()
	switch row := f.refuse(t, p, n); {
	case row == nil:
		t.Errorf("refusal %d (%q) dropped the analysis row", n, f.strike(t).Reason)
	case !reflect.DeepEqual(*row, f.row):
		t.Errorf("refusal %d changed the analysis row\n got: %+v\nwant: %+v", n, *row, f.row)
	}
}

// loses requires the song's analysis row to be gone after the nth refusal.
func (f *replacedSource) loses(t *testing.T, p *Pool, n int) {
	t.Helper()
	if f.refuse(t, p, n) != nil {
		t.Errorf("refusal %d (%q) left the analysis row of another recording", n, f.strike(t).Reason)
	}
}

// aDecoderRefuses is a runner whose decoder is there, is given the file and
// refuses it, on every host that has an sh, Windows' CI included.
func aDecoderRefuses(ctx context.Context, spec AnalyzeSpec) (Result, error) {
	_, err := decodeFramesWith(ctx, decoderSox, "sh", []string{"-c", "echo 'FAIL formats: bad header' >&2; exit 2"},
		spec.SourceAbsPath, 1, 0, 0, func([]float64) {})
	return Result{}, err
}

// ffmpegTools says whether ffmpeg and ffprobe are installed, and counts how
// often either is looked for. Both refuse every file.
type ffmpegTools struct {
	there atomic.Bool
	asked atomic.Int32
}

// ffmpegToInstall has neither of the two installed until the test says so.
func ffmpegToInstall(t *testing.T) *ffmpegTools {
	t.Helper()
	ffmpeg, _ := standInTool(t, "exit 1\n")
	ffprobe, _ := standInTool(t, "exit 1\n")
	forceFFmpeg(t, false) // puts the host's own back at the end
	tools := &ffmpegTools{}
	lookFor := func(bin string) func() (string, error) {
		return func() (string, error) {
			tools.asked.Add(1)
			if !tools.there.Load() {
				return "", exec.ErrNotFound
			}
			return bin, nil
		}
	}
	ffmpegLookPath, ffprobeLookPath = lookFor(ffmpeg), lookFor(ffprobe)
	return tools
}

// openingWith has the pool open a source with open.
func openingWith(open func(string) (io.ReadCloser, error)) PoolOption {
	return func(p *Pool) { p.openSource = open }
}

// TestARefusalForWantOfAToolKeepsTheOldMeasurements: classic sox reads no .m4a,
// and gets one to decode only where there is no ffmpeg. Its refusal says
// nothing of the file, at any count. ffmpeg's does, once it is installed.
func TestARefusalForWantOfAToolKeepsTheOldMeasurements(t *testing.T) {
	standInSox(t, "exit 1\n")
	tools := ffmpegToInstall(t)
	f := newReplacedSource(t)
	p := f.pool(t)
	for n := 1; n <= 3; n++ {
		f.keeps(t, p, n)
	}
	if got, want := f.strike(t).Reason, "sox: exit status 1 (stderr: )"; got != want {
		t.Errorf("the strike's reason is %q, want %q", got, want)
	}
	tools.there.Store(true)
	f.loses(t, p, 4)
	if got, want := f.strike(t).Reason, "ffmpeg: exit status 1 (stderr: )"; got != want {
		t.Errorf("the strike's reason is %q, want %q", got, want)
	}
}

// TestToolsInstalledAfterTheRefusalChangeNothing: that sox was only the last
// resort is known as it is chosen. Asked again after its refusal, a host on
// which ffmpeg has been installed meanwhile would say that it was not.
func TestToolsInstalledAfterTheRefusalChangeNothing(t *testing.T) {
	soxRuns := standInSox(t, "exit 1\n")
	tools := ffmpegToInstall(t)
	f := newReplacedSource(t)
	p := f.pool(t, WithRunner(func(ctx context.Context, spec AnalyzeSpec) (Result, error) {
		tools.there.Store(false)
		res, err := RunAnalysis(ctx, spec)
		tools.there.Store(true)
		tools.asked.Store(0)
		return res, err
	}))
	for n := 1; n <= 3; n++ {
		f.keeps(t, p, n)
		if got := tools.asked.Load(); got != 0 {
			t.Errorf("refusal %d: ffmpeg's tools were looked for %d times after it", n, got)
		}
		if got := soxRuns(); got != 2*n { // the probe and the decode
			t.Errorf("after refusal %d sox has run %d times, want %d", n, got, 2*n)
		}
	}
}

// TestAFileThatCannotBeOpenedOrReadKeepsTheOldMeasurements: a decoder that
// cannot open the file ends as one that cannot make sense of it does, and a
// permission that changed leaves the file's size and date as they were.
func TestAFileThatCannotBeOpenedOrReadKeepsTheOldMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state int32
	}{
		{"it cannot be opened", sourceOpenFails},
		{"it opens and cannot be read", sourceReadFails},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var state atomic.Int32
			state.Store(tc.state)
			f := newReplacedSource(t)
			p := f.pool(t, WithRunner(aDecoderRefuses), openingWith(openerFailingAs(&state)))
			for n := 1; n <= 3; n++ {
				f.keeps(t, p, n)
			}
			state.Store(sourceOpensAndReads)
			f.loses(t, p, 4)
		})
	}
}

// TestAFileReplacedAfterItsRefusalKeepsTheOldMeasurements: the recording that
// was measured may be back by the time its successor's refusal is counted, and
// its row is then right.
func TestAFileReplacedAfterItsRefusalKeepsTheOldMeasurements(t *testing.T) {
	recordingBack := func(path string) error { return writeVersion(path, measuredVersion) }
	for _, tc := range []struct {
		name   string
		change func(path string) error
		inOpen bool // as the pool opens the file, and not right after the refusal
	}{
		{"the recording is back after the refusal", recordingBack, false},
		{"the recording is back as the file is opened", recordingBack, true},
		{"the file is gone after the refusal", os.Remove, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplacedSource(t)
			var changes atomic.Bool
			changes.Store(true)
			changeIf := func(now bool) {
				if !now || !changes.Load() {
					return
				}
				if err := tc.change(f.path); err != nil {
					f.faults.report(err)
				}
			}
			p := f.pool(t,
				WithRunner(func(ctx context.Context, spec AnalyzeSpec) (Result, error) {
					res, err := aDecoderRefuses(ctx, spec)
					changeIf(!tc.inOpen)
					return res, err
				}),
				openingWith(func(path string) (io.ReadCloser, error) {
					changeIf(tc.inOpen)
					return openSourceFile(path)
				}))
			for n := 1; n <= 3; n++ {
				f.put(t, onDiskVersion)
				f.keeps(t, p, n)
			}
			changes.Store(false)
			f.put(t, onDiskVersion)
			f.loses(t, p, 4)
		})
	}
}

// TestTheThirdRefusalDropsARowOfAThirdVersion: a decoder that is there refuses
// a file that can be read and is still the one it was given. That the scanner
// has yet another version is no reason to keep the row.
func TestTheThirdRefusalDropsARowOfAThirdVersion(t *testing.T) {
	f := newReplacedSource(t)
	p := f.pool(t, WithRunner(aDecoderRefuses))
	f.keeps(t, p, 1)
	f.keeps(t, p, 2)
	f.loses(t, p, 3)
}

// TestAFileReallyCutShortLosesTheOldRecordingsMeasurements is the case the drop
// is for, with the host's own decoders: a song replaced by a file that an
// upload cut off.
func TestAFileReallyCutShortLosesTheOldRecordingsMeasurements(t *testing.T) {
	if !ffmpegToolsAvailable() {
		t.Skip("ffmpeg toolchain not installed")
	}
	dir := t.TempDir()
	whole := filepath.Join(dir, "whole.m4a")
	runFFmpeg(t, "-f", "lavfi", "-i", "sine=d=5", "-c:a", "aac", "-movflags", "+faststart", whole)
	f := &replacedSource{store: newStore(t), path: cutBytes(t, dir, whole, "01.m4a", 0.6)}
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertTrack(context.Background(), &manifest.Track{
		Path: replacedRel, Size: info.Size(), ModTime: info.ModTime(),
	}); err != nil {
		t.Fatal(err)
	}
	f.measure(t)

	p := f.pool(t)
	f.keeps(t, p, 1)
	if got := f.strike(t).Reason; !strings.Contains(got, "truncated") {
		t.Fatalf("the file was refused with %q, want it found too short", got)
	}
	f.keeps(t, p, 2)
	f.loses(t, p, 3)
}
