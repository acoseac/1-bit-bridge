//go:build nativeintegration

package playback

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsa"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/player/dacprofile"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdconv"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
	"github.com/acoseac/1-bit-bridge/internal/player/qualification"
)

type nativeFiles map[string][]byte

func (f nativeFiles) Open(_ context.Context, r engine.Reference) (Content, error) {
	b := f[r.String()]
	return Content{Data: bytes.NewReader(b), Size: int64(len(b))}, nil
}

type nativeLocator struct{}

func (nativeLocator) Locate(context.Context) (Unit, error) {
	return Unit{Endpoint: alsapcm.Endpoint{Card: 5, Device: 0}}, nil
}

type nativeEvents struct {
	mu      sync.Mutex
	records []string
	done    chan struct{}
	once    sync.Once
}

func (e *nativeEvents) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = append(e.records, s)
}
func (e *nativeEvents) Prepared(_ engine.SessionID, o engine.OccurrenceID, _ engine.Join) {
	e.add(fmt.Sprintf("prepared:%d", o))
}
func (e *nativeEvents) Refused(_ engine.SessionID, o engine.OccurrenceID, u engine.Unplayable) {
	e.add(fmt.Sprintf("refused:%d:%s", o, u.Reason))
}
func (e *nativeEvents) Submitted(_ engine.SessionID, o engine.OccurrenceID) {
	e.add(fmt.Sprintf("submitted:%d", o))
}
func (e *nativeEvents) Audible(_ engine.SessionID, o engine.OccurrenceID) {
	e.add(fmt.Sprintf("audible:%d", o))
}
func (e *nativeEvents) Details(_ engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	e.add(fmt.Sprintf("details:%d:%d:%d:%s:%t", o, d.Bits, d.RateHz, d.Codec, d.Lossless))
}
func (e *nativeEvents) Position(_ engine.SessionID, p engine.Position) {
	e.add(fmt.Sprintf("position:%d:%d:%d", p.Occurrence, p.Frames, p.RateHz))
}
func (e *nativeEvents) Fault(_ engine.SessionID, f engine.Fault) {
	e.add("fault:" + string(f.Reason))
	e.once.Do(func() { close(e.done) })
}
func (e *nativeEvents) Finished(engine.SessionID) {
	e.add("finished")
	e.once.Do(func() { close(e.done) })
}
func (e *nativeEvents) DeviceReleased(engine.SessionID) {}
func (e *nativeEvents) Released(engine.SessionID)       { e.add("released") }

func nativeDSF(t *testing.T, bits int) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("..", "decode", "testdata", "dsd-goldens", "lsb_dsd64_partial_block.dsf"))
	if e != nil {
		t.Fatal(e)
	}
	binary.LittleEndian.PutUint64(b[64:72], uint64(bits))
	return b
}
func nativeTestPlan(d format.NativeDSD) (engine.NativePlan, error) {
	return engine.NativePlan{Tuple: engine.NativeTuple{Format: string(format.DSDU32BE), BitRate: d.BitRateHz}, PolicyID: "test-policy", Pause: "kernel", Tail: time.Millisecond}, nil
}
func TestNativeIntegrationTinyBackend(t *testing.T) {
	for _, bits := range []int{1, 7, 15, 31} {
		t.Run(fmt.Sprint(bits), func(t *testing.T) {
			k := alsapcm.NewFakeKernel(t)
			k.HardwareFormats(49, 50, 52)
			k.Free()
			b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, bits)}, Locator: nativeLocator{}})
			if e != nil {
				t.Fatal(e)
			}
			AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
			ev := &nativeEvents{done: make(chan struct{})}
			r, _ := engine.NewReference("a")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: r}, Events: ev}); e != nil {
				t.Fatal(e)
			}
			if e = b.Prepare(ctx, 1, 1, nil); e != nil {
				t.Fatal(e)
			}
			select {
			case <-ev.done:
			case <-ctx.Done():
				t.Fatal("tiny accepted bits did not reach explicit final end")
			}
			if e = b.Release(ctx, 1); e != nil {
				t.Fatal(e)
			}
			ev.mu.Lock()
			defer ev.mu.Unlock()
			want := fmt.Sprintf("position:1:%d:2822400", bits)
			found := false
			for _, r := range ev.records {
				if r == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("logical position absent: %v", ev.records)
			}
			detail := false
			for _, r := range ev.records {
				if r == "details:1:1:2822400:DSD:true" {
					detail = true
				}
			}
			if !detail {
				t.Fatalf("native details absent: %v", ev.records)
			}
			k.CheckClosedEach(t)
		})
	}
}

type nativeTee struct {
	engine.Events
	log *nativeEvents
}

func (v nativeTee) Details(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	v.log.Details(s, o, d)
	v.Events.(engine.DetailsEvents).Details(s, o, d)
}
func (v nativeTee) Audible(s engine.SessionID, o engine.OccurrenceID) {
	v.log.Audible(s, o)
	v.Events.Audible(s, o)
}
func (v nativeTee) Position(s engine.SessionID, p engine.Position) {
	v.log.Position(s, p)
	v.Events.Position(s, p)
}
func (v nativeTee) NativePlan(s engine.SessionID, o engine.OccurrenceID, p engine.NativePlan) {
	v.Events.(engine.NativePlanEvents).NativePlan(s, o, p)
}
func (v nativeTee) Retiring(t engine.ReleaseToken, n engine.NativeEvent) {
	v.Events.(engine.NativeReleaseEvents).Retiring(t, n)
}

type nativeRecordingBackend struct {
	*Backend
	events *nativeEvents
}

func (b nativeRecordingBackend) Start(c context.Context, r engine.StartRequest) error {
	r.Events = nativeTee{r.Events, b.events}
	return b.Backend.Start(c, r)
}

// nativeEngineStorage isolates playback tests from a TMPDIR on tmpfs. The
// medium seam is process-global: callers must not run in parallel, and must
// register engine/backend cleanup after this so they join before its restore.
func nativeEngineStorage(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the engine keeps its IDs durable with a directory fsync, which Windows has not: the player runs on Linux")
	}
	t.Cleanup(atomicwrite.SetMediumForTest(func(string) error { return nil }))
}

// nativeEngine runs an engine over backend, b or a wrapper of it, on ctx
// until the test ends. Its cleanup calls before, when there is one, to let
// go of what the test holds, then cancels, joins Run and waits for b's
// goroutines; a check the test registered before this call runs after that.
func nativeEngine(t *testing.T, ctx context.Context, cancel context.CancelFunc, b *Backend, backend engine.Backend, before func()) *engine.Engine {
	t.Helper()
	return nativeEngineWith(t, ctx, cancel, b, backend, before, nil)
}

// nativeEngineWith is nativeEngine with the engine's configuration edited
// by edit, its seams and its clock among it (engine.Seams.Clock), nil for
// none.
func nativeEngineWith(t *testing.T, ctx context.Context, cancel context.CancelFunc, b *Backend, backend engine.Backend, before func(), edit func(*engine.Config)) *engine.Engine {
	t.Helper()
	dir := t.TempDir()
	cfg := engine.Config{Backend: backend, PlayerUUID: "0f8fad5b-d9cb-469f-a165-70867728950e", DataDir: dir, QueuePath: filepath.Join(dir, "queue.json")}
	if edit != nil {
		edit(&cfg)
	}
	eng, e := engine.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = eng.Run(ctx) }()
	t.Cleanup(func() {
		if before != nil {
			before()
		}
		cancel()
		<-done
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if e := b.Wait(c); e != nil {
			t.Error(e)
		}
	})
	return eng
}

// queueWithOutput queues the references names, each after the one before,
// makes the output available, and returns the entries' IDs in order.
func queueWithOutput(t *testing.T, ctx context.Context, eng *engine.Engine, names ...string) []uint32 {
	t.Helper()
	var ids []uint32
	var prev uint32
	for _, name := range names {
		ref, _ := engine.NewReference(name)
		id, e := eng.InsertAfter(ctx, prev, ref, nil)
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
		prev = id
	}
	if e := eng.ReportOutput(ctx, engine.OutputReport{Generation: 1, Available: true}); e != nil {
		t.Fatal(e)
	}
	return ids
}

// playUntilStopped plays and waits for the engine to stop; what names the
// play in the failure a stall gives.
func playUntilStopped(t *testing.T, ctx context.Context, eng *engine.Engine, what string) {
	t.Helper()
	if e := eng.Play(ctx); e != nil {
		t.Fatal(e)
	}
	for {
		ch := eng.Changed()
		if eng.Snapshot().State() == engine.Stopped {
			break
		}
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal(what + " stalled")
		}
	}
}

// playToParkedWrite plays until the hardware write the test parked
// (FakeKernel.ParkNextWrite) holds the two-occurrence prefix. late, when
// set, runs once the play has answered and before that wait: the test's
// hold on the writer (nativeLateWriter).
func playToParkedWrite(t *testing.T, ctx context.Context, eng *engine.Engine, parked <-chan struct{}, late func()) {
	t.Helper()
	if e := eng.Play(ctx); e != nil {
		t.Fatal(e)
	}
	if late != nil {
		late()
	}
	select {
	case <-parked:
	case <-ctx.Done():
		t.Fatal("two-occurrence hardware prefix did not park")
	}
}

func TestNativeIntegrationTinyThroughEngine(t *testing.T) {
	nativeEngineStorage(t)
	for _, bits := range []int{1, 7, 15, 31} {
		t.Run(fmt.Sprint(bits), func(t *testing.T) { testTinyThroughEngine(t, bits, nativeTestPlan, []uint32{49, 50, 52}, nil) })
	}
}

// testTinyThroughEngine plays two queued occurrences of a bits-long track
// through the engine's real Run, the backend and the fake kernel, admitted
// by plan on a DAC that takes formats, and checks that the natural advance
// kept one open, both occurrences were heard, and each reported its
// details, its audible and its logical position. dac, when there is one,
// checks what the DAC was given, before the events are.
func testTinyThroughEngine(t *testing.T, bits int, plan func(format.NativeDSD) (engine.NativePlan, error), formats []uint32, dac func(*alsapcm.FakeKernel)) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(formats...)
	k.Free()
	b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, bits)}, Locator: nativeLocator{}})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, plan, k.OpenNativeSink)
	events := &nativeEvents{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { k.CheckClosedEach(t) })
	eng := nativeEngine(t, ctx, cancel, b, nativeRecordingBackend{b, events}, nil)
	queueWithOutput(t, ctx, eng, "a", "a")
	playUntilStopped(t, ctx, eng, "tiny engine")
	if k.View().Opens != 1 {
		t.Errorf("natural compatible advance reopened: %d", k.View().Opens)
	}
	if n := eng.Snapshot().TrackCount(); n != 2 {
		t.Fatalf("heard %d occurrences, want two", n)
	}
	if dac != nil {
		dac(k)
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	for _, id := range []int{1, 2} {
		for _, want := range []string{fmt.Sprintf("details:%d:1:2822400:DSD:true", id), fmt.Sprintf("audible:%d", id), fmt.Sprintf("position:%d:%d:2822400", id, bits)} {
			if !slices.Contains(events.records, want) {
				t.Errorf("missing %s: %v", want, events.records)
			}
		}
	}
}

func TestNativeIntegrationReleaseCleanup(t *testing.T) { testNativeReleaseCleanup(t, false) }
func testNativeReleaseCleanup(t *testing.T, dop bool) {
	plan := nativeTestPlan
	if dop {
		plan = dopTestPlan
	}
	for _, where := range []string{"drop", "hw_free", "close"} {
		t.Run(where, func(t *testing.T) {
			k := alsapcm.NewFakeKernel(t)
			k.HardwareFormats(10, 49, 50, 52)
			b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
			if e != nil {
				t.Fatal(e)
			}
			AdmitNativeForIntegration(b, plan, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
				return k.OpenNativeSinkWithCleanupError(ctx, c, where)
			})
			ev := &nativeEvents{done: make(chan struct{})}
			r, _ := engine.NewReference("a")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: r}, Events: ev}); e != nil {
				t.Fatal(e)
			}
			e = b.ReleaseNative(ctx, engine.ReleaseRequest{Token: engine.ReleaseToken{Session: 1, Generation: 1}, Mode: engine.ReleaseImmediate})
			if !errors.Is(e, engine.ErrReleaseUnconfirmed) {
				t.Fatalf("failed cleanup acknowledged: %v", e)
			}
			if e = b.Wait(ctx); e != nil {
				t.Fatal(e)
			}
			ev.mu.Lock()
			defer ev.mu.Unlock()
			fault := false
			for _, r := range ev.records {
				if strings.HasPrefix(r, "fault:") {
					fault = true
				}
				if r == "released" {
					t.Fatal("failed cleanup sent success acknowledgement")
				}
			}
			if !fault {
				t.Fatalf("cleanup fault not delivered: %v", ev.records)
			}
			if e = b.hold(context.Background(), newSession(b, 2)); !errors.Is(e, engine.ErrReleaseUnconfirmed) {
				t.Fatalf("failed cleanup authorized successor: %v", e)
			}
			if k.View().Opens != 1 {
				t.Fatal("failed cleanup opened a successor")
			}
		})
	}
}

func TestNativeIntegrationReleasePrefix(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			k := alsapcm.NewFakeKernel(t)
			k.HardwareFormats(49, 50, 52)
			k.Free()
			b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
			if e != nil {
				t.Fatal(e)
			}
			AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
			ev := &nativeEvents{done: make(chan struct{})}
			r, _ := engine.NewReference("a")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: r}, Events: ev}); e != nil {
				t.Fatal(e)
			}
			parked, unpark := k.ParkNextWrite()
			defer unpark()
			if e = b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 2, Entry: 2, Ref: r}); e != nil {
				t.Fatal(e)
			}
			select {
			case <-parked:
			case <-ctx.Done():
				t.Fatal("mixed word did not enter write")
			}
			relctx, stop := context.WithCancel(ctx)
			answer := make(chan error, 1)
			go func() {
				answer <- b.ReleaseNative(relctx, engine.ReleaseRequest{Token: engine.ReleaseToken{Session: 1, Generation: 1}, Mode: engine.ReleaseTrackChange})
			}()
			// Observe the producer lifetime cancellation: BeginRelease has already
			// fenced every native sink while the partial hardware write is parked.
			<-b.known(1).ctx.Done()
			if late {
				stop()
				if e = <-answer; !errors.Is(e, engine.ErrReleaseUnconfirmed) {
					t.Fatal(e)
				}
			}
			unpark()
			if !late {
				if e = <-answer; e != nil {
					t.Fatal(e)
				}
			}
			stop()
			if e = b.Wait(ctx); e != nil {
				t.Fatal(e)
			}
			ev.mu.Lock()
			defer ev.mu.Unlock()
			want := []string{"details:1:1:2822400:DSD:true", "audible:1", "details:2:1:2822400:DSD:true", "audible:2", "position:2:1:2822400"}
			at := 0
			for _, r := range ev.records {
				if at < len(want) && r == want[at] {
					at++
				}
			}
			if at != len(want) {
				t.Fatalf("accepted two-occurrence prefix lost: %v", ev.records)
			}
			if late {
				lastPosition, firstAck := -1, len(ev.records)
				for i, r := range ev.records {
					if strings.HasPrefix(r, "position:") {
						lastPosition = i
					}
					if r == "released" && i < firstAck {
						firstAck = i
					}
				}
				if firstAck < lastPosition {
					t.Fatalf("ack preceded final progress: %v", ev.records)
				}
			}
			if late && ev.records[len(ev.records)-1] != "released" {
				t.Fatalf("ack preceded final progress: %v", ev.records)
			}
		})
	}
}

func (v nativeTee) CurrentOccurrence(s engine.SessionID, o engine.OccurrenceID, p *engine.NativePlan) {
	v.Events.(engine.CurrentOccurrenceEvents).CurrentOccurrence(s, o, p)
}

func TestNativeIntegrationMixedPolicy(t *testing.T) { testMixedPolicy(t, nativeTestPlan) }

// testMixedPolicy plays a track at 2822400 and then one at 5644800, each
// admitted by plan under a policy ID naming its rate, and checks that the
// session crossed to the second's policy with its logical position kept.
func testMixedPolicy(t *testing.T, plan func(format.NativeDSD) (engine.NativePlan, error)) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(2, 10, 49, 50, 52)
	k.Free()
	second := nativeDSF(t, 31)
	binary.LittleEndian.PutUint32(second[56:60], 5644800)
	b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31), "b": second}, Locator: nativeLocator{}})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, func(d format.NativeDSD) (engine.NativePlan, error) {
		p, _ := plan(d)
		p.PolicyID = fmt.Sprint(d.BitRateHz)
		return p, nil
	}, k.OpenNativeSink)
	ev := &nativeEvents{done: make(chan struct{})}
	r, _ := engine.NewReference("a")
	r2, _ := engine.NewReference("b")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: r}, Events: ev}); e != nil {
		t.Fatal(e)
	}
	if e = b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 2, Entry: 2, Ref: r2}); e != nil {
		t.Fatal(e)
	}
	s := b.known(1)
	for {
		s.mu.Lock()
		o := s.find(2)
		done := o != nil && o.opened()
		var ch <-chan struct{}
		if o != nil {
			ch = o.done
		}
		s.mu.Unlock()
		if done {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("successor open stalled")
		}
	}
	if e = b.Prepare(ctx, 1, 2, nil); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ev.done:
	case <-ctx.Done():
		t.Fatal("mixed transition stalled")
	}
	s.mu.Lock()
	cur := s.cur
	id := cur.policyID
	s.mu.Unlock()
	if id != "5644800" {
		t.Fatalf("mixed boundary changed policy ID: %q", id)
	}
	if e = b.Release(ctx, 1); e != nil {
		t.Fatal(e)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	found := false
	for _, r := range ev.records {
		if r == "position:2:31:5644800" {
			found = true
		}
	}
	if !found {
		t.Fatalf("mixed boundary lost logical position: %v", ev.records)
	}
}

type nativeStalledReader struct {
	*bytes.Reader
	entered, gate chan struct{}
	once          sync.Once
}

func (r *nativeStalledReader) ReadAt(p []byte, off int64) (int, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.gate
	return r.Reader.ReadAt(p, off)
}

type nativeStalledResolver struct {
	first []byte
	held  map[string]*nativeStalledReader
}

func (r nativeStalledResolver) Open(_ context.Context, ref engine.Reference) (Content, error) {
	if s := r.held[ref.String()]; s != nil {
		return Content{Data: s, Size: s.Size()}, nil
	}
	return Content{Data: bytes.NewReader(r.first), Size: int64(len(r.first))}, nil
}
func TestNativeIntegrationStalledReservations(t *testing.T) { testNativeStalledReservations(t, false) }
func testNativeStalledReservations(t *testing.T, dop bool) {
	plan := nativeTestPlan
	if dop {
		plan = dopTestPlan
	}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(10, 49, 50, 52)
	data := nativeDSF(t, 31)
	resolver := nativeStalledResolver{first: data, held: map[string]*nativeStalledReader{}}
	for i := 2; i <= 4; i++ {
		resolver.held[fmt.Sprint(i)] = &nativeStalledReader{Reader: bytes.NewReader(data), entered: make(chan struct{}), gate: make(chan struct{})}
	}
	var free sync.Once
	unblock := func() {
		free.Do(func() {
			for _, r := range resolver.held {
				close(r.gate)
			}
		})
	}
	defer unblock()
	b, e := New(Config{Resolver: resolver, Locator: nativeLocator{}})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, plan, k.OpenNativeSink)
	budget := engine.NewOccurrenceBudget(4)
	var leases []*engine.OccurrenceReservation
	take := func(id int) engine.Occurrence {
		r := budget.Reserve()
		if r == nil {
			t.Fatal("early budget refusal")
		}
		leases = append(leases, r)
		ref, _ := engine.NewReference(fmt.Sprint(id))
		return engine.Occurrence{ID: engine.OccurrenceID(id), Entry: uint32(id), Ref: ref, Reservation: r}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev := &nativeEvents{done: make(chan struct{})}
	if e = b.Start(ctx, engine.StartRequest{Session: 1, First: take(1), Events: ev}); e != nil {
		t.Fatal(e)
	}
	for i := 2; i <= 4; i++ {
		o := take(i)
		if e = b.Prepare(ctx, 1, 1, &o); e != nil {
			t.Fatal(e)
		}
		select {
		case <-resolver.held[fmt.Sprint(i)].entered:
		case <-ctx.Done():
			t.Fatal("reader did not stall")
		}
		o.Reservation.ReleaseEngine()
		o.Reservation.ReleaseEngine()
	}
	if extra := budget.Reserve(); extra != nil {
		t.Fatal("fifth allocation while cancelled readers retained four slots")
	}
	unblock()
	if e = b.Release(ctx, 1); e != nil {
		t.Fatal(e)
	}
	if e = b.Wait(ctx); e != nil {
		t.Fatal(e)
	}
	for _, r := range leases {
		r.ReleaseEngine()
	}
	if budget.Used() != 0 {
		t.Fatalf("reservation leak: %d", budget.Used())
	}
}

// These are regression pins for the newly connected backend boundary. The
// lower sink's cancellation and mixed-word rules were pinned before this phase.
func TestNativeIntegrationCarryCancel(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err != nil {
		t.Fatal(err)
	}
	out := b.known(1).cur
	if err = b.ReleaseNative(ctx, engine.ReleaseRequest{Token: engine.ReleaseToken{Session: 1, Generation: 1}, Mode: engine.ReleaseImmediate}); err != nil {
		t.Fatal(err)
	}
	if k.View().Writes != 0 || out.native.Position().Written != 0 {
		t.Fatal("cancel emitted uncommitted carry or tail")
	}
}
func TestNativeIntegrationTypedRevoke(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err != nil {
		t.Fatal(err)
	}
	out := b.known(1).cur
	b.Revoke(engine.RevokeInput{Session: 1, Reason: "test revocation"})
	n, err := out.native.WriteDSD(ctx, 2, []byte{255}, []byte{255}, 0, 1)
	if n != 0 || err == nil {
		t.Errorf("revoked session accepted bits: %d %v", n, err)
	}
	if err = b.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if k.View().Writes != 0 {
		t.Fatal("revocation emitted bytes")
	}
}
func TestNativeIntegrationCarryMixedCut(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err != nil {
		t.Fatal(err)
	}
	parked, unpark := k.ParkNextWrite()
	defer unpark()
	if err = b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 2, Ref: ref}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-parked:
	case <-ctx.Done():
		t.Fatal("mixed word did not enter kernel")
	}
	// Kernel ownership starts before the parked write returns. Cutting through
	// its two-occurrence word is refused even though accepted-prefix is pending.
	out := b.known(1).cur
	ok, err := out.native.Cut(31)
	if err != nil || ok {
		t.Errorf("mixed committed word was cut: %t %v", ok, err)
	}
	unpark()
	if err = b.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
}

func TestNativeIntegrationPauseKeepsPlan(t *testing.T) { testNativePauseKeepsPlan(t, false) }
func testNativePauseKeepsPlan(t *testing.T, dop bool) {
	plan := nativeTestPlan
	if dop {
		plan = dopTestPlan
	}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(10, 49, 50, 52)
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	admissions := 0
	AdmitNativeForIntegration(b, func(d format.NativeDSD) (engine.NativePlan, error) { admissions++; return plan(d) }, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err != nil {
		t.Fatal(err)
	}
	s := b.known(1)
	s.mu.Lock()
	out := s.cur
	policy := out.policyID
	s.mu.Unlock()
	if err = b.Pause(ctx, 1); err != nil {
		t.Fatal(err)
	}
	k.Grant(31 * time.Second)
	for {
		ch := out.native.Changed()
		if out.native.Position().Released {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("native pause did not release at 30 seconds")
		}
	}
	if _, err = b.Resume(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if out.policyID != policy || out.policyID != "test-policy" || admissions != 1 || k.View().Opens != 2 {
		t.Fatalf("reopen changed plan: policy=%s admissions=%d opens=%d", out.policyID, admissions, k.View().Opens)
	}
	if out.native.Position().Submitted != 31 {
		t.Fatal("reopen lost retained content")
	}
	if err = b.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
}

type nativeSuccessorBarrier struct {
	nativeRecordingBackend
	entered, allow chan struct{}
}

func (b nativeSuccessorBarrier) Start(ctx context.Context, r engine.StartRequest) error {
	if r.Session > 1 {
		close(b.entered)
		select {
		case <-b.allow:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.nativeRecordingBackend.Start(ctx, r)
}

func TestNativeIntegrationRetiringThroughEngine(t *testing.T) {
	native := retiringTwin{plan: nativeTestPlan, formats: []uint32{49, 50, 52}, word: 32, tail: 89, dac: nativeWords}
	for _, selector := range []string{"Next", "Previous", "SeekId", "SeekIndex"} {
		t.Run(selector, func(t *testing.T) { testRetiring(t, native, selector) })
	}
}

// retiringTwin is one transport's run of testRetiring: its plan, the
// formats its DAC takes, the bits of each channel one hardware frame
// carries, the track change's tail in frames (1 ms), and the bytes the DAC
// must be given for the first bits of each channel and that tail, worked out
// apart from the sink.
type retiringTwin struct {
	plan    func(format.NativeDSD) (engine.NativePlan, error)
	formats []uint32
	word    int
	tail    int
	dac     func(l, r []byte, bits, silence int) []byte
}

// testRetiring navigates while the first hardware write is parked. Each of
// the tracks a, b and c is one bit shorter than the transport's word, so
// that write's word holds all of a and b's first bit: a two-occurrence
// prefix. c's content is held until the navigation's release has begun, so
// no word holding c's bits can join that write whatever the scheduler does,
// the latest writer included (nativeLateWriter), and the DAC is given
// exactly that one word and the track change's tail (backlog B563; B470 2d.1
// closed the window first in the DoP twin).
func testRetiring(t *testing.T, tw retiringTwin, selector string) {
	nativeEngineStorage(t)
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(tw.formats...)
	k.Free()
	data := nativeDSF(t, tw.word-1)
	third := &nativeStalledReader{Reader: bytes.NewReader(data), entered: make(chan struct{}), gate: make(chan struct{})}
	var thirdOnce sync.Once
	letC := func() { thirdOnce.Do(func() { close(third.gate) }) }
	b, err := New(Config{Resolver: nativeStalledResolver{first: data, held: map[string]*nativeStalledReader{"c": third}}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	AdmitNativeForIntegration(b, tw.plan, k.OpenNativeSink)
	events := &nativeEvents{done: make(chan struct{})}
	barrier := nativeSuccessorBarrier{nativeRecordingBackend{b, events}, make(chan struct{}), make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var once sync.Once
	allow := func() { once.Do(func() { close(barrier.allow) }) }
	eng := nativeEngine(t, ctx, cancel, b, barrier, func() { allow(); letC() })
	ids := queueWithOutput(t, ctx, eng, "a", "b", "c")
	parked, unpark := k.ParkNextWrite()
	defer unpark()
	polled, wake := k.ParkNextPoll()
	defer wake()
	// c's open reads its content first: from there it waits for letC.
	playToParkedWrite(t, ctx, eng, parked, func() { nativeLateWriter(t, ctx, b, polled, wake, third.entered, int64(2*tw.word)) })
	s := b.known(1)
	nav := make(chan error, 1)
	target := ids[2]
	navigate := func() error { return eng.PlayID(ctx, ids[2]) }
	switch selector {
	case "Next":
		target = ids[1]
		navigate = func() error { return eng.Next(ctx) }
	case "Previous":
		target = ids[0]
		navigate = func() error { return eng.Previous(ctx) }
	case "SeekIndex":
		navigate = func() error { return eng.PlayIndex(ctx, 2) }
	}
	go func() { nav <- navigate() }()
	select {
	case <-s.ctx.Done():
	case <-ctx.Done():
		t.Fatal("navigation did not establish release")
	}
	unpark()
	// The cutoff is fixed: c's open may finish now and write nothing.
	letC()
	select {
	case <-barrier.entered:
	case <-ctx.Done():
		t.Fatal("release did not authorize successor")
	}
	sn := eng.Snapshot()
	if sn.Selected() != target || sn.TrackCount() != 2 {
		t.Fatalf("retiring accounting changed destination or lost a boundary: selected=%d count=%d", sn.Selected(), sn.TrackCount())
	}
	// The DAC was given the parked word, a's bits and b's first, and the
	// track change's tail: none of c, and nothing of b past its first bit.
	l, r := dsdPattern(t)
	cl, cr, _ := dsdChain(l, r, tw.word-1, 2)
	if got, want := k.Given(), tw.dac(cl, cr, tw.word, tw.tail); !bytes.Equal(got, want) {
		t.Fatalf("the retiring run gave the DAC %d bytes, beginning %x; want %d, the two-occurrence word %x and the tail", len(got), got[:min(len(got), 8)], len(want), want[:8])
	}
	// The barrier is entered only after final release events and acknowledgement
	// were consumed; the successor has not opened or submitted any content yet.
	if k.View().Opens != 1 {
		t.Fatal("successor opened before release barrier")
	}
	allow()
	select {
	case err = <-nav:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("navigation stalled")
	}
	if err = eng.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

// nativeLateWriter is session 1's writer run as late as the scheduler can
// run it (backlog B563): its first wait is parked in the fake kernel
// (ParkNextPoll) while the producer hands the sink everything it can, and
// it is let go once the sink holds bits bits of each channel, a second word
// that carries the third occurrence's first bits, or once held closes, the
// third occurrence's content held where none of it can be submitted. A test
// that counts on the writer taking its first word before the producer
// moves on cannot pass under it.
func nativeLateWriter(t *testing.T, ctx context.Context, b *Backend, polled <-chan struct{}, wake func(), held <-chan struct{}, bits int64) {
	t.Helper()
	select {
	case <-polled:
	case <-ctx.Done():
		t.Fatal("the writer never waited")
	}
	s := b.known(1)
	if s == nil {
		t.Fatal("the backend holds no session 1 for the late writer")
	}
	s.mu.Lock()
	sink := s.cur.native
	s.mu.Unlock()
	for {
		ch := sink.Changed()
		if sink.Position().Submitted >= bits {
			break
		}
		select {
		case <-ch:
			continue
		case <-held:
		case <-ctx.Done():
			t.Fatal("the producer stopped short of the third occurrence")
		}
		break
	}
	wake()
}

func TestNativeIntegrationDeleteDuringActivation(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	entered, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(gate) }) }
	defer unblock()
	AdmitNativeForIntegration(b, func(d format.NativeDSD) (engine.NativePlan, error) {
		p, _ := nativeTestPlan(d)
		p.Prefill = time.Millisecond
		return p, nil
	}, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		before := c.Check
		calls := 0
		c.Check = func(n alsapcm.NodeInfo) error {
			calls++
			if calls == 2 {
				close(entered)
				<-gate
			}
			return before(n)
		}
		return k.OpenNativeSink(ctx, c)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	answer := make(chan error, 1)
	go func() {
		answer <- b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("activation did not park")
	}
	if ok, e := b.Cut(ctx, 1, 1); e != nil || !ok {
		t.Fatalf("delete inert current: %t %v", ok, e)
	}
	unblock()
	select {
	case <-answer:
	case <-ctx.Done():
		t.Fatal("start did not retire")
	}
	_ = b.Release(ctx, 1)
	if err = b.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if k.View().Writes != 0 {
		t.Fatalf("deleted occurrence wrote prefill/music: %+v", k.View())
	}
}

func TestNativeIntegrationPlaybackErrorReleases(t *testing.T) {
	testNativePlaybackErrorReleases(t, false)
}
func testNativePlaybackErrorReleases(t *testing.T, dop bool) {
	plan := nativeTestPlan
	if dop {
		plan = dopTestPlan
	}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(10, 49, 50, 52)
	b, _ := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	AdmitNativeForIntegration(b, plan, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		checks := 0
		c.Check = func(alsapcm.NodeInfo) error {
			checks++
			if checks == 2 {
				return errors.New("activation refusal")
			}
			return nil
		}
		return k.OpenNativeSink(ctx, c)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if err := b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err == nil {
		t.Fatal("activation succeeded")
	}
	if err := b.Release(ctx, 1); err != nil {
		t.Fatalf("playback error poisoned successful cleanup: %v", err)
	}
	if err := b.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.hold(context.Background(), newSession(b, 2)); err != nil {
		t.Fatalf("successful cleanup refused explicit next play: %v", err)
	}
	k.CheckClosedEach(t)
}

// TestNativeIntegrationInstallationResume: a Resume while the producer adopts
// the native sink a Resume handed over into the pause waits for that sink's
// decision, held at its activation, then resumes it: one activation, the
// Resume's, after the decision. In a bubble, the Resume is seen waiting, its
// sink given no step, before the decision goes on (B1233).
func TestNativeIntegrationInstallationResume(t *testing.T) {
	synctest.Test(t, installationResume)
}

// installationResume is TestNativeIntegrationInstallationResume's bubble.
func installationResume(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	held, gate, steps := make(chan struct{}), make(chan struct{}), make(chan string, 8)
	let := sync.OnceFunc(func() { close(gate) })
	defer let()
	seams := &Seams{Activation: func(engine.OccurrenceID) { close(held); <-gate }, NativeActivate: func(_ engine.OccurrenceID, step string) { steps <- step }}
	b, _ := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}, Seams: seams})
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	s := newSession(b, 1)
	defer s.cancel()
	s.ev = &nativeEvents{done: make(chan struct{})}
	ref, _ := engine.NewReference("a")
	o := &occ{id: 1, ref: ref, done: make(chan struct{})}
	b.open(s.ctx, o)
	close(o.done)
	out, err := s.openOutput(s.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.closeOutput(out)
	s.paused = true
	s.handed = out
	s.chain = []*occ{o}
	var adopted bool
	var resumed error
	installed, answered := make(chan struct{}), make(chan struct{})
	var got []string
	take := func() []string {
		for len(steps) > 0 {
			got = append(got, <-steps)
		}
		return got
	}
	go func() { defer close(installed); adopted = s.transition(o) }()
	synctest.Wait()
	go func() { defer close(answered); _, resumed = s.resume(context.Background()) }()
	synctest.Wait()
	if !signalled(held) || !slices.Equal(take(), []string{"waiting"}) {
		t.Fatalf("the decision held at its activation %v: steps %v; want the Resume waiting, no resume", signalled(held), got)
	}
	let()
	synctest.Wait()
	s.mu.Lock()
	fault := s.fault
	s.mu.Unlock()
	if !signalled(answered) || !signalled(installed) || resumed != nil || !adopted || !slices.Equal(take(), []string{"waiting", "deciding", "resume"}) || fault != nil {
		t.Fatalf("a Resume beside the adoption: answered %v, %v, adopted %v, the sink's steps %v, fault %+v; want nil, adopted, the Resume's one activation after the decision, no fault", signalled(answered), resumed, adopted, got, fault)
	}
}

func TestNativeIntegrationBetweenTransportPauseDeadline(t *testing.T) {
	nativeEngineStorage(t)
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	second := nativeDSF(t, 31)
	binary.LittleEndian.PutUint32(second[56:60], 5644800)
	entered, allow := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(allow) }) }
	defer unblock()
	type timerCall struct {
		delay time.Duration
		fire  func()
	}
	timer := make(chan timerCall, 8)
	b, _ := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31), "b": second}, Locator: nativeLocator{}, Seams: &Seams{TransportDrained: func() { close(entered); <-allow }}, AfterFunc: func(d time.Duration, f func()) func() bool {
		timer <- timerCall{d, f}
		return func() bool { return true }
	}})
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	dir := t.TempDir()
	eng, err := engine.New(engine.Config{Backend: b, PlayerUUID: "0f8fad5b-d9cb-469f-a165-70867728950e", DataDir: dir, QueuePath: filepath.Join(dir, "q.json"), PauseRelease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = eng.Run(ctx) }()
	t.Cleanup(func() {
		unblock()
		cancel()
		<-done
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := b.Wait(c); err != nil {
			t.Error(err)
		}
	})
	a, _ := engine.NewReference("a")
	bb, _ := engine.NewReference("b")
	id, _ := eng.InsertAfter(ctx, 0, a, nil)
	_, _ = eng.InsertAfter(ctx, id, bb, nil)
	_ = eng.ReportOutput(ctx, engine.OutputReport{Generation: 1, Available: true})
	if err := eng.Play(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("transition did not drain")
	}
	if err := eng.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	var call timerCall
	select {
	case call = <-timer:
	case <-ctx.Done():
		t.Fatal("no transition timer")
	}
	if call.delay != 30*time.Second {
		t.Errorf("native no-device pause armed %v, engine expects 30s", call.delay)
	}
	unblock()
	call.fire()
	for {
		ch := eng.Changed()
		if eng.Snapshot().DeviceReleased() {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("no-device release not reported")
		}
	}
	if _, bad := eng.Snapshot().ReleaseUnconfirmed(); bad {
		t.Fatal("confirmed empty transition marked unconfirmed")
	}
}

// TestNativeIntegrationSuccessfulCutReplacement: the cut lands while the
// producer's WriteDSD waits on the full ring, which the session ends through
// the write's context (wcancel); the write answers its own stop at once and
// leaves the sink as it was, so the cut succeeds and the replacement plays
// (B728 B9 PR 1 round 4: a write that revoked on its own stop refused this
// cut).
func TestNativeIntegrationSuccessfulCutReplacement(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	b, _ := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31), "b": nativeDSF(t, 131071)}, Locator: nativeLocator{}})
	AdmitNativeForIntegration(b, nativeTestPlan, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		c.RingBytes = 32000
		c.BufferTime = time.Millisecond
		return k.OpenNativeSink(ctx, c)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, _ := engine.NewReference("a")
	bb, _ := engine.NewReference("b")
	ev := &nativeEvents{done: make(chan struct{})}
	if err := b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: a}, Events: ev}); err != nil {
		t.Fatal(err)
	}
	defer b.Release(context.Background(), 1)
	if err := b.Pause(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 2, Ref: bb}); err != nil {
		t.Fatal(err)
	}
	out := b.known(1).cur
	for {
		ch := out.native.Changed()
		if out.native.Position().Submitted == 128000 {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("successor did not fill software ring")
		}
	}
	if ok, err := b.Cut(ctx, 1, 2); err != nil || !ok {
		t.Fatalf("software cut: %t %v", ok, err)
	}
	if err := b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 3, Ref: a}); err != nil {
		t.Fatal(err)
	}
	if err := b.Prepare(ctx, 1, 3, nil); err != nil {
		t.Fatal(err)
	}
	// Free the DAC before the resume (B1038): the resume can meet the queue
	// end's release already begun and wait for it, which on a held DAC never
	// ends, its budget timed by the fake's clock that a held DAC never moves.
	// Paused until the resume, the sink plays nothing before it.
	k.Free()
	if _, err := b.Resume(ctx, 1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ev.done:
	case <-ctx.Done():
		t.Fatal("replacement never completed after successful cut")
	}
	if err := b.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if !slices.Contains(ev.records, "position:3:31:2822400") {
		t.Fatalf("replacement not played: %v", ev.records)
	}
}

func TestNativeIntegrationFaultThenExplicitPCM(t *testing.T) {
	nativeEngineStorage(t)
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(2, 6, 10, 49, 50, 52)
	k.Free()
	pcm, err := os.ReadFile(filepath.Join("..", "decode", "testdata", "goldens", "decorrelated_16bit_44100.wav"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := New(Config{Resolver: nativeFiles{"dsd": nativeDSF(t, 31), "pcm": pcm}, Locator: nativeLocator{}, OpenSink: k.OpenSink})
	AdmitNativeForIntegration(b, nativeTestPlan, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		checks := 0
		c.Check = func(alsapcm.NodeInfo) error {
			checks++
			if checks == 2 {
				return errors.New("native activation refused")
			}
			return nil
		}
		return k.OpenNativeSink(ctx, c)
	})
	dir := t.TempDir()
	eng, err := engine.New(engine.Config{Backend: b, PlayerUUID: "0f8fad5b-d9cb-469f-a165-70867728950e", DataDir: dir, QueuePath: filepath.Join(dir, "q.json")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = eng.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := b.Wait(c); err != nil {
			t.Error(err)
		}
		k.CheckClosedEach(t)
	})
	d, _ := engine.NewReference("dsd")
	p, _ := engine.NewReference("pcm")
	id, _ := eng.InsertAfter(ctx, 0, d, nil)
	pcmID, _ := eng.InsertAfter(ctx, id, p, nil)
	_ = eng.ReportOutput(ctx, engine.OutputReport{Generation: 1, Available: true})
	if err := eng.Play(ctx); err == nil {
		t.Fatal("native activation succeeded")
	}
	for {
		ch := eng.Changed()
		if eng.Snapshot().State() == engine.Stopped {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("native fault cleanup stalled")
		}
	}
	sn := eng.Snapshot()
	if _, bad := sn.ReleaseUnconfirmed(); bad {
		t.Fatal("playback error classified as failed cleanup")
	}
	if len(sn.Faults()) != 1 {
		t.Fatalf("fault count %d", len(sn.Faults()))
	}
	if err := eng.PlayID(ctx, pcmID); err != nil {
		t.Fatalf("explicit PCM after confirmed cleanup refused: %v", err)
	}
}

func TestNativeIntegrationApprovedConstructor(t *testing.T) {
	for _, mode := range []string{"valid", "legacy_version", "newer_version", "missing", "version", "identity", "tampered", "candidate", "replaced_before_activation", "revoke_before_publication"} {
		t.Run(mode, func(t *testing.T) {
			cfg, record := approvedBackendFixture(t)
			cfg.Resolver = nativeFiles{"a": nativeDSF(t, 31)}
			switch mode {
			case "legacy_version":
				// An owner's record of LegacyVersion: since the cutover (B728
				// B7) the harness's admission reads its own version alone, and
				// the migration is the legacy reader's one caller.
				recordAtVersion(t, cfg.Authorization, &record, qualification.LegacyVersion)
			case "newer_version":
				// A record past this build's version, which it cannot vouch for.
				recordAtVersion(t, cfg.Authorization, &record, qualification.Version+1)
			case "missing":
				os.Remove(cfg.Authorization.path())
			case "version":
				// Below LegacyVersion, which production no longer takes.
				record.Body.QualificationVersion = qualification.LegacyVersion - 1
				saveApprovedFixture(t, cfg.Authorization, record)
			case "identity":
				record.Body.Identity.BCDDevice = "ffff"
				saveApprovedFixture(t, cfg.Authorization, record)
			case "tampered":
				os.WriteFile(cfg.Authorization.path(), []byte(`{"Body":{},"SHA256":"bad"}`), 0600)
			case "candidate":
				record.Body.Confirmation = "CLI candidate; not approved"
				saveApprovedFixture(t, cfg.Authorization, record)
			}
			b, e := New(cfg)
			if e != nil {
				t.Fatal(e)
			}
			k := alsapcm.NewFakeKernel(t)
			k.HardwareFormats(49, 50, 52)
			k.Free()
			b.nativeOpen = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
				sink, e := k.OpenNativeSink(ctx, c)
				if mode == "replaced_before_activation" {
					os.Remove(cfg.Authorization.path())
				}
				if mode == "revoke_before_publication" {
					b.Revoke(engine.RevokeInput{Session: 1, Reason: "before publication"})
				}
				return sink, e
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ref, _ := engine.NewReference("a")
			ev := &nativeEvents{done: make(chan struct{})}
			e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev})
			plays := mode == "valid"
			if (e == nil) != plays {
				t.Fatalf("start=%v", e)
			}
			if !plays && k.View().Writes != 0 {
				t.Fatal("invalid approval wrote hardware")
			}
			if !plays && mode != "replaced_before_activation" && mode != "revoke_before_publication" && k.View().Opens != 0 {
				t.Fatal("invalid approval opened hardware")
			}
			if err := b.Release(ctx, 1); err != nil {
				t.Fatal(err)
			}
			if err := b.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			k.CheckClosedEach(t)
		})
	}
}

func TestNativeIntegrationRevokeRetiringTail(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, err := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}})
	if err != nil {
		t.Fatal(err)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: &nativeEvents{done: make(chan struct{})}}); err != nil {
		t.Fatal(err)
	}
	parked, unpark := k.ParkNextWrite()
	defer unpark()
	result := make(chan error, 1)
	go func() {
		result <- b.ReleaseNative(ctx, engine.ReleaseRequest{Token: engine.ReleaseToken{Session: 1, Generation: 1}, Mode: engine.ReleaseTrackChange})
	}()
	select {
	case <-parked:
	case <-ctx.Done():
		t.Fatal("retiring tail did not reach write")
	}
	s := b.known(1)
	if s == nil {
		t.Fatal("retired before tail completion")
	}
	b.Revoke(engine.RevokeInput{Session: 1, Reason: "record revoked during tail"})
	unpark()
	select {
	case err = <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("revoked tail did not finish")
	}
	if err = b.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if k.View().Drains != 0 {
		t.Fatal("revoked retiring tail drained instead of Immediate")
	}
	b.Revoke(engine.RevokeInput{Session: 1, Reason: "late monitor callback"})
	if b.Stats().Sessions != 0 {
		t.Fatal("late monitor recreated session")
	}
	k.CheckClosedEach(t)
}

func TestNativeIntegrationApprovedPCMGapless(t *testing.T) {
	cfg, _ := approvedBackendFixture(t)
	pcm, e := os.ReadFile(filepath.Join("..", "decode", "testdata", "goldens", "decorrelated_16bit_44100.wav"))
	if e != nil {
		t.Fatal(e)
	}
	cfg.Resolver = nativeFiles{"a": pcm}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(2, 6, 10)
	k.Free()
	cfg.OpenSink = k.OpenSink
	b, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = b.Release(context.Background(), 1); _ = b.Wait(context.Background()); k.CheckClosedEach(t) })
	b.RefreshAuthorization(ctx)
	generation := b.Policy().Generation
	ev := &nativeEvents{done: make(chan struct{})}
	ref, _ := engine.NewReference("a")
	if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); e != nil {
		t.Fatal(e)
	}
	if e = b.Prepare(ctx, 1, 1, &engine.Occurrence{ID: 2, Ref: ref}); e != nil {
		t.Fatal(e)
	}
	if e = b.Prepare(ctx, 1, 2, nil); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ev.done:
	case <-ctx.Done():
		t.Fatal("approved PCM sequence stalled")
	}
	ev.mu.Lock()
	records := slices.Clone(ev.records)
	ev.mu.Unlock()
	if !slices.Contains(records, "audible:2") || k.View().Opens != 1 {
		t.Fatalf("PCM gapless refused: %v opens=%d", records, k.View().Opens)
	}
	if b.Policy().Generation != generation {
		t.Fatal("PCM changed authorization epoch")
	}
}

func TestNativeIntegrationPausedAdmissionEdge(t *testing.T) {
	cfg, record := approvedBackendFixture(t)
	record.Body.Edges = nil
	saveApprovedFixture(t, cfg.Authorization, record)
	cfg.Resolver = nativeFiles{"a": nativeDSF(t, 31)}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	b.nativeOpen = k.OpenNativeSink
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = b.Release(context.Background(), 1); _ = b.Wait(context.Background()); k.CheckClosedEach(t) })
	s := b.session(1)
	s.paused = true
	ref, _ := engine.NewReference("a")
	ev := &nativeEvents{done: make(chan struct{})}
	if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); e != nil {
		t.Fatal(e)
	}
	s.mu.Lock()
	first := s.chain[0]
	s.mu.Unlock()
	if e = b.checkEdge(first.transport, first.plan, first.permission); e == nil {
		t.Fatal("paused native installation omitted its outgoing edge")
	}
	if k.View().Writes != 0 {
		t.Fatal("paused installation wrote audio")
	}
}

func TestNativeIntegrationPausedAdmissionConstraints(t *testing.T) {
	cfg, _ := approvedBackendFixture(t)
	cfg.Resolver = nativeFiles{"a": nativeDSF(t, 31)}
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	b, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	b.nativeOpen = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		sink, e := k.OpenNativeSink(ctx, c)
		if e == nil {
			if e = os.Remove(cfg.Authorization.path()); e != nil {
				t.Fatal(e)
			}
		}
		return sink, e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = b.Release(context.Background(), 1); _ = b.Wait(context.Background()); k.CheckClosedEach(t) })
	s := b.session(1)
	s.paused = true
	ref, _ := engine.NewReference("a")
	e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: &nativeEvents{done: make(chan struct{})}})
	if e == nil || k.View().Writes != 0 {
		t.Fatal("paused installation bypassed changed permission", e)
	}
}

func dopTestPlan(d format.NativeDSD) (engine.NativePlan, error) {
	p, e := nativeTestPlan(d)
	p.Tuple.Transport = "dop"
	p.Tuple.Format = "S32_LE"
	return p, e
}

// dsdPattern is the canonical audio nativeDSF's fixture decodes to: the
// goldens' pattern.bin, left plane then right.
func dsdPattern(t *testing.T) (l, r []byte) {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("..", "decode", "testdata", "dsd-goldens", "pattern.bin"))
	if e != nil {
		t.Fatal(e)
	}
	return b[:len(b)/2], b[len(b)/2:]
}

// dsdChain is n bits of each plane, repeated times back to back, bit
// against bit: compatible occurrences of one track joined with nothing
// between them.
func dsdChain(l, r []byte, n, times int) (cl, cr []byte, bits int) {
	bits = n * times
	cl, cr = make([]byte, (bits+7)/8), make([]byte, (bits+7)/8)
	for i := range bits {
		at := i % n
		cl[i/8] |= ((l[at/8] >> (7 - at%8)) & 1) << (7 - i%8)
		cr[i/8] |= ((r[at/8] >> (7 - at%8)) & 1) << (7 - i%8)
	}
	return cl, cr, bits
}

// dopBytes is the independent DoP the DAC must be given for bits of each
// plane, the last word padded by the 0x69 pattern's bits at their own
// positions, then silence frames: S32_LE words 00, low byte, high byte,
// marker, the earliest bit at the word's bit 15, both channels of a frame
// sharing a marker that starts at 05 and alternates once per frame.
func dopBytes(l, r []byte, bits, silence int) []byte {
	var out []byte
	marker := byte(0x05)
	frames := (bits + 15) / 16
	for f := 0; f < frames+silence; f++ {
		for _, p := range [][]byte{l, r} {
			var v uint16
			for j := range 16 {
				at := f*16 + j
				b := (byte(0x69) >> (7 - j%8)) & 1
				if f < frames && at < bits {
					b = (p[at/8] >> (7 - at%8)) & 1
				}
				v |= uint16(b) << (15 - j)
			}
			out = append(out, 0, byte(v), byte(v>>8), marker)
		}
		if marker == 0x05 {
			marker = 0xfa
		} else {
			marker = 0x05
		}
	}
	return out
}

// nativeWords is what a DSD_U32_BE DAC must be given for bits of each
// plane, worked out apart from the sink: frames of a left then a right
// 32-bit word, the earliest bit at the first byte's bit 7, a last partial
// word padded by 0x69's bits at their own positions, then silence frames of
// 0x69.
func nativeWords(l, r []byte, bits, silence int) []byte {
	var out []byte
	for f := range (bits + 31) / 32 {
		for _, p := range [][]byte{l, r} {
			for i := range 4 {
				var v byte
				for j := range 8 {
					at := f*32 + i*8 + j
					b := (byte(0x69) >> (7 - j)) & 1
					if at < bits {
						b = (p[at/8] >> (7 - at%8)) & 1
					}
					v |= b << (7 - j)
				}
				out = append(out, v)
			}
		}
	}
	return append(out, bytes.Repeat([]byte{0x69}, 8*silence)...)
}

func TestNativeIntegrationDoPThroughEngine(t *testing.T) {
	t.Run("StalledReservations", func(t *testing.T) { testNativeStalledReservations(t, true) })
	t.Run("PauseKeepsPlan", func(t *testing.T) { testNativePauseKeepsPlan(t, true) })
	t.Run("ReleaseCleanup", func(t *testing.T) { testNativeReleaseCleanup(t, true) })
	t.Run("PlaybackErrorReleases", func(t *testing.T) { testNativePlaybackErrorReleases(t, true) })

	nativeEngineStorage(t)
	for _, bits := range []int{1, 7, 15, 31} {
		t.Run(fmt.Sprint(bits), func(t *testing.T) {
			testTinyThroughEngine(t, bits, dopTestPlan, []uint32{2, 10, 32, 49, 50, 52}, func(k *alsapcm.FakeKernel) {
				// Bit transparency through the engine, the backend, the decoder and
				// the sink: the DAC was given exactly the DoP of the two occurrences'
				// bits joined, padded once at the end, then the plan's 1 ms tail.
				l, r := dsdPattern(t)
				cl, cr, n := dsdChain(l, r, bits, 2)
				if got, want := k.Given(), dopBytes(cl, cr, n, 177); !bytes.Equal(got, want) {
					t.Errorf("the DAC was given %d bytes that are not the DoP of the content (%d bytes)", len(got), len(want))
				}
			})
		})
	}
}

// TestNativeIntegrationDoPRetiring is testRetiring over DoP: 15-bit tracks,
// so DoP's first 16-bit word holds all of a and b's first bit.
func TestNativeIntegrationDoPRetiring(t *testing.T) {
	dop := retiringTwin{plan: dopTestPlan, formats: []uint32{2, 10, 32, 49, 50, 52}, word: 16, tail: 177, dac: dopBytes}
	for _, selector := range []string{"Next", "Previous", "SeekId", "SeekIndex"} {
		t.Run(selector, func(t *testing.T) { testRetiring(t, dop, selector) })
	}
}

func TestNativeIntegrationDoPTransitions(t *testing.T) {
	for _, mode := range []string{"same_carrier", "cross_rate", "policy"} {
		t.Run(mode, func(t *testing.T) { doPTransitionEngine(t, mode) })
	}
	testMixedPolicy(t, dopTestPlan)
}

func doPTransitionEngine(t *testing.T, mode string) {
	nativeEngineStorage(t)
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(2, 10, 49, 50, 52)
	k.Free()
	rate := 176400
	if mode == "cross_rate" {
		rate = 44100
	}
	pcm := make([]byte, 44+32*8)
	copy(pcm, "RIFF")
	binary.LittleEndian.PutUint32(pcm[4:], uint32(len(pcm)-8))
	copy(pcm[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(pcm[16:], 16)
	binary.LittleEndian.PutUint16(pcm[20:], 1)
	binary.LittleEndian.PutUint16(pcm[22:], 2)
	binary.LittleEndian.PutUint32(pcm[24:], uint32(rate))
	binary.LittleEndian.PutUint32(pcm[28:], uint32(rate*8))
	binary.LittleEndian.PutUint16(pcm[32:], 8)
	binary.LittleEndian.PutUint16(pcm[34:], 32)
	copy(pcm[36:], "data")
	binary.LittleEndian.PutUint32(pcm[40:], 256)
	for i := 44; i < len(pcm); i++ {
		pcm[i] = byte(i)
	}
	first := pcm
	if mode == "policy" {
		first = nativeDSF(t, 31)
	}
	b, e := New(Config{Resolver: nativeFiles{"a": first, "b": nativeDSF(t, 15)}, Locator: nativeLocator{}, OpenSink: k.OpenSink})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, func(d format.NativeDSD) (engine.NativePlan, error) {
		p, e := dopTestPlan(d)
		p.PolicyID = fmt.Sprint(d.Frames)
		return p, e
	}, k.OpenNativeSink)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { k.CheckClosedEach(t) })
	eng := nativeEngine(t, ctx, cancel, b, b, nil)
	queueWithOutput(t, ctx, eng, "a", "b", "a")
	playUntilStopped(t, ctx, eng, "transition")
	if skips := eng.Snapshot().Skips(); len(skips) != 0 {
		t.Fatal("transition refused", skips)
	}
	if k.View().Opens != 3 {
		t.Fatalf("different kind/policy reused sink: %+v", k.View())
	}
	if mode != "policy" {
		got := k.Given()
		at := k.View().OpenAt
		if len(at) != 3 || !bytes.Equal(got[:at[1]], pcm[44:]) || !bytes.Equal(got[at[2]:], pcm[44:]) {
			t.Fatal("PCM edge changed bytes or added PCM silence")
		}
	}
}

// pcmEdgeWAV is a 32-bit stereo WAV of 32 frames at rate, each data byte
// its own offset: a PCM edge whose bytes the DAC must be given unchanged.
func pcmEdgeWAV(rate int) []byte {
	pcm := make([]byte, 44+32*8)
	copy(pcm, "RIFF")
	binary.LittleEndian.PutUint32(pcm[4:], uint32(len(pcm)-8))
	copy(pcm[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(pcm[16:], 16)
	binary.LittleEndian.PutUint16(pcm[20:], 1)
	binary.LittleEndian.PutUint16(pcm[22:], 2)
	binary.LittleEndian.PutUint32(pcm[24:], uint32(rate))
	binary.LittleEndian.PutUint32(pcm[28:], uint32(rate*8))
	binary.LittleEndian.PutUint16(pcm[32:], 8)
	binary.LittleEndian.PutUint16(pcm[34:], 32)
	copy(pcm[36:], "data")
	binary.LittleEndian.PutUint32(pcm[40:], 256)
	for i := 44; i < len(pcm); i++ {
		pcm[i] = byte(i)
	}
	return pcm
}

// playApprovedToStop plays the queue and waits for the engine to stop: no
// entry refused, no fault.
func playApprovedToStop(t *testing.T, ctx context.Context, eng *engine.Engine) {
	t.Helper()
	if err := eng.Play(ctx); err != nil {
		t.Fatalf("the approved play was refused: %v", err)
	}
	for {
		ch := eng.Changed()
		if eng.Snapshot().State() == engine.Stopped {
			break
		}
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("the approved play stalled")
		}
	}
	if skips := eng.Snapshot().Skips(); len(skips) != 0 {
		t.Fatalf("approved content was refused: %+v", skips)
	}
	if faults := eng.Snapshot().Faults(); len(faults) != 0 {
		t.Fatalf("approved content faulted: %+v", faults)
	}
}

// TestNativeIntegrationApprovedDoPConstructor plays DoP through the approved
// path, the real reader admitting it, never the integration seam
// (AdmitNativeForIntegration): the engine's real Run over the backend and
// the fake kernel, and the DAC given exactly the independent bit-level DoP
// of the content (dopBytes). dop: dsdMode dop, a native policy approved at
// the same rate beside it; auto_fallback: auto at a rate the record holds no
// native policy for; same_carrier and cross_rate: PCM, DoP, PCM, each
// boundary a close and a reopen (three opens) even where the carrier is the
// PCM's own rate and format, the PCM bytes as the file holds them;
// reopen_keeps_policy: a pause past the 30 s release reopens under the same
// approved policy, its run's markers starting at 05 again.
func TestNativeIntegrationApprovedDoPConstructor(t *testing.T) {
	nativeEngineStorage(t)
	dop := dopSpec("dop64", dsd64)
	dopKey := specKey(dop)
	l, r := dsdPattern(t)
	for _, mode := range []string{"dop", "auto_fallback", "reopen_keeps_policy", "same_carrier", "cross_rate"} {
		t.Run(mode, func(t *testing.T) {
			k := alsapcm.NewFakeKernel(t)
			k.HardwareFormats(2, 10, 32, 49, 50, 52)
			t.Cleanup(func() { k.CheckClosedEach(t) })
			switch mode {
			case "reopen_keeps_policy":
				cfg, _ := approvedDSDFixture(t, "dop", true, nil, dop)
				cfg.Resolver = nativeFiles{"a": nativeDSF(t, 31)}
				cfg.OpenNative = k.OpenNativeSink
				b, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				ref, _ := engine.NewReference("a")
				ev := &nativeEvents{done: make(chan struct{})}
				if err = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: ev}); err != nil {
					t.Fatalf("the approved DoP start was refused: %v", err)
				}
				s := b.known(1)
				s.mu.Lock()
				out := s.cur
				s.mu.Unlock()
				if err = b.Pause(ctx, 1); err != nil {
					t.Fatal(err)
				}
				k.Grant(31 * time.Second)
				for {
					ch := out.native.Changed()
					if out.native.Position().Released {
						break
					}
					select {
					case <-ch:
					case <-ctx.Done():
						t.Fatal("the DoP pause did not release at 30 seconds")
					}
				}
				if _, err = b.Resume(ctx, 1); err != nil {
					t.Fatalf("the released DoP pause did not reopen: %v", err)
				}
				if out.policyID != "dop64" || out.plan == nil || out.plan.Tail != time.Millisecond || out.plan.Pause != "kernel" || out.transport.Kind != format.KindDoP || k.View().Opens != 2 {
					t.Fatalf("the reopen changed the approved policy: %+v %+v, %d opens", out.plan, out.transport, k.View().Opens)
				}
				if err = b.Prepare(ctx, 1, 1, nil); err != nil {
					t.Fatal(err)
				}
				k.Free()
				select {
				case <-ev.done:
				case <-ctx.Done():
					t.Fatal("the reopened DoP run did not finish")
				}
				if err = b.Release(ctx, 1); err != nil {
					t.Fatal(err)
				}
				if err = b.Wait(ctx); err != nil {
					t.Fatal(err)
				}
				if got, want := k.Heard(), dopBytes(l, r, 31, 177); !bytes.Equal(got, want) {
					t.Fatalf("the DAC heard %d bytes that are not the DoP of the content from marker 05 (%d bytes)", len(got), len(want))
				}
				return
			case "dop", "auto_fallback":
				specs, auth := []policySpec{dop, nativeSpec("n64", "DSD_U32_BE", dsd64)}, "dop"
				if mode == "auto_fallback" {
					specs, auth = []policySpec{nativeSpec("n128", "DSD_U32_BE", dsd128), dop}, "auto"
				}
				cfg, _ := approvedDSDFixture(t, auth, true, []qualification.Edge{{From: dopKey, To: dopKey}}, specs...)
				k.Free()
				cfg.Resolver = nativeFiles{"a": nativeDSF(t, 15)}
				cfg.OpenNative = k.OpenNativeSink
				b, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				eng := nativeEngine(t, ctx, cancel, b, b, nil)
				queueWithOutput(t, ctx, eng, "a", "a")
				playApprovedToStop(t, ctx, eng)
				cl, cr, n := dsdChain(l, r, 15, 2)
				if got, want := k.Given(), dopBytes(cl, cr, n, 177); k.View().Opens != 1 || !bytes.Equal(got, want) {
					t.Fatalf("%d opens; the DAC was given %d bytes that are not the DoP of the two occurrences joined (%d bytes)", k.View().Opens, len(got), len(want))
				}
				_, live := b.Facts()
				if live == nil || live.Transport != "dop" || live.PackingVersion != 1 || live.QualificationRevision != "r1" || live.ObservedAt.IsZero() || live.Format != "S32_LE" || live.LogicalRate != dsd64 || live.PolicyID != "dop64" {
					t.Fatalf("the DoP observation %+v", live)
				}
			default:
				rate := 176400
				if mode == "cross_rate" {
					rate = 44100
				}
				pcmKey := fmt.Sprintf("pcm/S32_LE/%d/2/32/zero", rate)
				cfg, _ := approvedDSDFixture(t, "dop", true, []qualification.Edge{{From: pcmKey, To: dopKey}, {From: dopKey, To: pcmKey}}, dop)
				k.Free()
				pcm := pcmEdgeWAV(rate)
				cfg.Resolver = nativeFiles{"pcm": pcm, "dsd": nativeDSF(t, 15)}
				cfg.OpenSink = k.OpenSink
				cfg.OpenNative = k.OpenNativeSink
				b, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				eng := nativeEngine(t, ctx, cancel, b, b, nil)
				queueWithOutput(t, ctx, eng, "pcm", "dsd", "pcm")
				playApprovedToStop(t, ctx, eng)
				got, at := k.Given(), k.View().OpenAt
				if len(at) != 3 {
					t.Fatalf("PCM, DoP and PCM opened %d times, want each boundary a close and a reopen (3 opens)", len(at))
				}
				if !bytes.Equal(got[:at[1]], pcm[44:]) || !bytes.Equal(got[at[2]:], pcm[44:]) {
					t.Fatal("a PCM edge changed bytes or added PCM silence")
				}
				if want := dopBytes(l, r, 15, 177); !bytes.Equal(got[at[1]:at[2]], want) {
					t.Fatalf("the DoP run between the PCM edges is %d bytes that are not the DoP of the content (%d bytes)", at[2]-at[1], len(want))
				}
			}
		})
	}
}

// nativeFence is a Start's engine.StartRequest.Released that the test closes
// itself (take), as the engine does in the step that takes the session's
// release, before any Release reaches the backend (B674 round 3), and the
// steps the backend refused for it (Seams.Fenced); first is closed at the
// first.
type nativeFence struct {
	released chan struct{}
	first    chan struct{}
	once     sync.Once
	mu       sync.Mutex
	steps    []string
}

func newNativeFence() *nativeFence {
	return &nativeFence{released: make(chan struct{}), first: make(chan struct{})}
}

func (f *nativeFence) take() { close(f.released) }

func (f *nativeFence) fenced(step string) {
	f.mu.Lock()
	f.steps = append(f.steps, step)
	f.mu.Unlock()
	f.once.Do(func() { close(f.first) })
}

func (f *nativeFence) refused() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.steps)
}

// TestNativeIntegrationFenceOpensNoDevice pins the native open (B674 round
// 3): the Start's content read held, the release taken and its Release still
// to come, and the Start let on opens no device.
func TestNativeIntegrationFenceOpensNoDevice(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	stalled := &nativeStalledReader{Reader: bytes.NewReader(nativeDSF(t, 31)), entered: make(chan struct{}), gate: make(chan struct{})}
	var free sync.Once
	unblock := func() { free.Do(func() { close(stalled.gate) }) }
	defer unblock()
	fence := newNativeFence()
	b, e := New(Config{Resolver: nativeStalledResolver{held: map[string]*nativeStalledReader{"a": stalled}}, Locator: nativeLocator{}, Seams: &Seams{Fenced: fence.fenced}})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	answer := make(chan error, 1)
	go func() {
		answer <- b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: ref}, Events: &nativeEvents{done: make(chan struct{})}, Released: fence.released})
	}()
	select {
	case <-stalled.entered:
	case <-ctx.Done():
		t.Fatal("the start's read did not stall")
	}
	fence.take()
	unblock()
	select {
	case e = <-answer:
	case <-ctx.Done():
		t.Fatal("the start did not answer")
	}
	if !errors.Is(e, errReleased) {
		t.Errorf("the start answered %v once its release was taken; want errReleased", e)
	}
	if v := k.View(); v.Opens != 0 {
		t.Errorf("the start opened the device %d times once its release was taken; want none", v.Opens)
	}
	if got := fence.refused(); !slices.Equal(got, []string{"open"}) {
		t.Errorf("the steps refused: %q, want open", got)
	}
	if e = b.Release(ctx, 1); e != nil {
		t.Fatal(e)
	}
	if e = b.Wait(ctx); e != nil {
		t.Fatal(e)
	}
	k.CheckClosedEach(t)
}

// TestNativeIntegrationFenceRefusesActivation pins the native activation, the
// first write to the device (its prefill): its check after open held, the
// release taken and its Release still to come, and the check refuses it, so
// nothing is written.
func TestNativeIntegrationFenceRefusesActivation(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	fence := newNativeFence()
	b, e := New(Config{Resolver: nativeFiles{"a": nativeDSF(t, 31)}, Locator: nativeLocator{}, Seams: &Seams{Fenced: fence.fenced}})
	if e != nil {
		t.Fatal(e)
	}
	entered, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(gate) }) }
	defer unblock()
	AdmitNativeForIntegration(b, func(d format.NativeDSD) (engine.NativePlan, error) {
		p, _ := nativeTestPlan(d)
		p.Prefill = time.Millisecond
		return p, nil
	}, func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
		before := c.Check
		calls := 0
		c.Check = func(n alsapcm.NodeInfo) error {
			calls++
			if calls == 2 {
				close(entered)
				<-gate
			}
			return before(n)
		}
		return k.OpenNativeSink(ctx, c)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	answer := make(chan error, 1)
	go func() {
		answer <- b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Ref: ref}, Events: &nativeEvents{done: make(chan struct{})}, Released: fence.released})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the activation's check after open did not park")
	}
	fence.take()
	unblock()
	select {
	case e = <-answer:
	case <-ctx.Done():
		t.Fatal("the start did not answer")
	}
	if e == nil {
		t.Errorf("the start answered success once its release was taken")
	}
	if v := k.View(); v.Writes != 0 {
		t.Errorf("the activation wrote to the device %d times once the release was taken; want nothing written", v.Writes)
	}
	if got := fence.refused(); !slices.Equal(got, []string{"admit"}) {
		t.Errorf("the steps refused: %q, want admit", got)
	}
	_ = b.Release(ctx, 1)
	if e = b.Wait(ctx); e != nil {
		t.Fatal(e)
	}
	k.CheckClosedEach(t)
}

// nativeTwoStalls is content whose reads at or past at[i] wait for gate[i],
// entered[i] closed at the first: the later stall is asked first.
type nativeTwoStalls struct {
	*bytes.Reader
	at      [2]int64
	entered [2]chan struct{}
	gate    [2]chan struct{}
	once    [2]sync.Once
	opened  [2]sync.Once
}

// letGo opens gate i, once.
func (r *nativeTwoStalls) letGo(i int) { r.opened[i].Do(func() { close(r.gate[i]) }) }

func (r *nativeTwoStalls) ReadAt(p []byte, off int64) (int, error) {
	for i := len(r.at) - 1; i >= 0; i-- {
		if off >= r.at[i] {
			r.once[i].Do(func() { close(r.entered[i]) })
			<-r.gate[i]
			break
		}
	}
	return r.Reader.ReadAt(p, off)
}

type nativeTwoStallsResolver struct{ r *nativeTwoStalls }

func (s nativeTwoStallsResolver) Open(context.Context, engine.Reference) (Content, error) {
	return Content{Data: s.r, Size: s.r.Size()}, nil
}

// TestNativeIntegrationFenceStopsTheWrites pins the native writes after the
// first chunk: the producer's read of the second chunk held, the release
// taken and its Release still to come, and the producer let on hands the
// native sink nothing more: it never reads the third.
func TestNativeIntegrationFenceStopsTheWrites(t *testing.T) {
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(49, 50, 52)
	k.Free()
	// DSF blocks are 4,096 bytes a channel, two channels interleaved after a
	// 92-byte header: the producer's chunk k (4,096 bytes a channel) is read
	// at 92 + k * 8,192; the Start reads chunk 0 at its open.
	content := &nativeTwoStalls{Reader: bytes.NewReader(nativeDSF(t, 106304)), at: [2]int64{92 + 8192, 92 + 2*8192}}
	for i := range content.at {
		content.entered[i], content.gate[i] = make(chan struct{}), make(chan struct{})
	}
	defer content.letGo(1)
	defer content.letGo(0)
	fence := newNativeFence()
	b, e := New(Config{Resolver: nativeTwoStallsResolver{content}, Locator: nativeLocator{}, Seams: &Seams{Fenced: fence.fenced}})
	if e != nil {
		t.Fatal(e)
	}
	AdmitNativeForIntegration(b, nativeTestPlan, k.OpenNativeSink)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref, _ := engine.NewReference("a")
	if e = b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: ref}, Events: &nativeEvents{done: make(chan struct{})}, Released: fence.released}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-content.entered[0]:
	case <-ctx.Done():
		t.Fatal("the producer's read of the second chunk did not stall")
	}
	submitted := func() int64 {
		s := b.known(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outs[0].native.Position().Submitted
	}
	before := submitted()
	fence.take()
	content.letGo(0)
	select {
	case <-fence.first:
	case <-content.entered[1]:
	case <-ctx.Done():
		t.Fatal("the producer neither wrote the second chunk nor refused it")
	}
	select {
	case <-content.entered[1]:
		t.Errorf("the producer handed the native sink the second chunk once the release was taken, and read the third")
	default:
	}
	if after := submitted(); after != before {
		t.Errorf("the native sink took %d bits more once the release was taken; want none", after-before)
	}
	if got := fence.refused(); !slices.Equal(got, []string{"write"}) {
		t.Errorf("the steps refused: %q, want write", got)
	}
	content.letGo(1)
	if e = b.Release(ctx, 1); e != nil {
		t.Fatal(e)
	}
	if e = b.Wait(ctx); e != nil {
		t.Fatal(e)
	}
	k.CheckClosedEach(t)
}

// The occurrence whose Write is under way (B903). The producer hands the sink
// an occurrence's frames in a Write (writeAll) and counts them (written) only
// once that Write has returned, under the session's lock; the sink takes and
// publishes them as the Write goes, and its writer may hand them to the
// kernel, and the DAC play them, before that count. These tests hold one of
// the producer's Writes to the real Sink over the fake kernel there, through
// a wrapper of the session's sink installed as the sink opens (heldWrite),
// and read what the reporter says of the occurrence meanwhile: what the sink
// played of it, which the sink never counts past what it took (Played is at
// most its Written, which is at most what it took), never the producer's
// count from before the Write.

// heldWAV is a canonical WAV of frames stereo 24-bit frames at 48 kHz, no
// sample zero.
func heldWAV(frames int) []byte {
	const rate, width = 48000, 3
	data := make([]byte, 0, frames*2*width)
	for f := range frames {
		for c := range 2 {
			v := int32((f*7919+c*31)%(1<<23-2) + 1)
			if (f+c)%2 == 1 {
				v = -v
			}
			data = append(data, byte(v), byte(v>>8), byte(v>>16))
		}
	}
	var w bytes.Buffer
	w.WriteString("RIFF")
	_ = binary.Write(&w, binary.LittleEndian, uint32(36+len(data)))
	w.WriteString("WAVEfmt ")
	_ = binary.Write(&w, binary.LittleEndian, uint32(16))
	_ = binary.Write(&w, binary.LittleEndian, uint16(1))
	_ = binary.Write(&w, binary.LittleEndian, uint16(2))
	_ = binary.Write(&w, binary.LittleEndian, uint32(rate))
	_ = binary.Write(&w, binary.LittleEndian, uint32(rate*2*width))
	_ = binary.Write(&w, binary.LittleEndian, uint16(2*width))
	_ = binary.Write(&w, binary.LittleEndian, uint16(8*width))
	w.WriteString("data")
	_ = binary.Write(&w, binary.LittleEndian, uint32(len(data)))
	w.Write(data)
	return w.Bytes()
}

// heldWrite is a session's sink with one of the producer's Writes held: the
// first for which hold is true, given the frames the sink took before it (at)
// and its own (frames). The sink takes the first take of its frames (all of
// them for take 0) before the hold and the rest after it, as a Write that
// waits for room part of the way does; held is closed once it holds, and
// release lets it go on, or panic in place of going on when panics is set.
// Only the producer calls Write, so took is its alone.
type heldWrite struct {
	streamSink
	hold   func(at, frames int64) bool
	take   int64
	panics bool

	took  int64
	first atomic.Bool
	// before and after are what the sink had taken before the Write held,
	// and once it held.
	before, after atomic.Int64
	held, gate    chan struct{}
	letGo         sync.Once
}

func newHeldWrite(hold func(at, frames int64) bool, take int64, panics bool) *heldWrite {
	return &heldWrite{hold: hold, take: take, panics: panics, held: make(chan struct{}), gate: make(chan struct{})}
}

// install wraps the first sink a session opens (Config.Notify's NoteOpened),
// on the goroutine that opened it, before the session makes it current or
// starts the goroutines that use it.
func (w *heldWrite) install(n Note) {
	if n.Kind == NoteOpened && w.streamSink == nil && n.output != nil && n.output.native == nil {
		w.streamSink = n.output.sink
		n.output.sink = w
	}
}

// release lets the Write held go on.
func (w *heldWrite) release() { w.letGo.Do(func() { close(w.gate) }) }

func (w *heldWrite) Write(ctx context.Context, b []byte) (int, error) {
	fb := int64(w.Params().FrameBytes())
	at, frames := w.took, int64(len(b))/fb
	if !w.hold(at, frames) || !w.first.CompareAndSwap(false, true) {
		n, err := w.streamSink.Write(ctx, b)
		w.took += int64(n)
		return n, err
	}
	take := frames
	if w.take > 0 {
		take = min(w.take, frames)
	}
	n, err := w.streamSink.Write(ctx, b[:take*fb])
	w.took += int64(n)
	w.before.Store(at)
	w.after.Store(w.took)
	close(w.held)
	<-w.gate
	if w.panics {
		panic("a test's sink Write panics, part of its frames taken")
	}
	if err != nil || take == frames {
		return n, err
	}
	m, err := w.streamSink.Write(ctx, b[take*fb:])
	w.took += int64(m)
	return n + m, err
}

// stepHold holds the producer at the first step it takes once armed
// (Seams.ProducerStep: no session lock held, and no Write under way), until
// release; held is closed once it holds.
type stepHold struct {
	armed      atomic.Bool
	held, gate chan struct{}
	letGo      sync.Once
}

func newStepHold() *stepHold { return &stepHold{held: make(chan struct{}), gate: make(chan struct{})} }

func (h *stepHold) seam(engine.SessionID, string, engine.OccurrenceID) {
	if h.armed.CompareAndSwap(true, false) {
		close(h.held)
		<-h.gate
	}
}

func (h *stepHold) release() { h.letGo.Do(func() { close(h.gate) }) }

// heldEvent is one event a session reported: its kind, its occurrence, and a
// position's or a fault's frames.
type heldEvent struct {
	kind   string
	o      engine.OccurrenceID
	frames int64
	fault  engine.Fault
}

func (e heldEvent) String() string {
	if e.kind == "fault" {
		return fmt.Sprintf("fault %s at %d+%d", e.fault.Reason, e.o, e.frames)
	}
	return fmt.Sprintf("%s %d+%d", e.kind, e.o, e.frames)
}

// heldEvents keeps what a session reported, in order, and tells waiters of
// each.
type heldEvents struct {
	mu      sync.Mutex
	evs     []heldEvent
	changed chan struct{}
}

func (e *heldEvents) add(x heldEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.evs = append(e.evs, x)
	close(e.changed)
	e.changed = make(chan struct{})
}

func (e *heldEvents) Prepared(_ engine.SessionID, o engine.OccurrenceID, _ engine.Join) {
	e.add(heldEvent{kind: "prepared", o: o})
}
func (e *heldEvents) Refused(_ engine.SessionID, o engine.OccurrenceID, _ engine.Unplayable) {
	e.add(heldEvent{kind: "refused", o: o})
}
func (e *heldEvents) Submitted(_ engine.SessionID, o engine.OccurrenceID) {
	e.add(heldEvent{kind: "submitted", o: o})
}
func (e *heldEvents) Audible(_ engine.SessionID, o engine.OccurrenceID) {
	e.add(heldEvent{kind: "audible", o: o})
}
func (e *heldEvents) Position(_ engine.SessionID, p engine.Position) {
	e.add(heldEvent{kind: "position", o: p.Occurrence, frames: p.Frames})
}
func (e *heldEvents) Fault(_ engine.SessionID, f engine.Fault) {
	e.add(heldEvent{kind: "fault", o: f.Occurrence, frames: f.Frames, fault: f})
}
func (e *heldEvents) Finished(engine.SessionID)       { e.add(heldEvent{kind: "finished"}) }
func (e *heldEvents) DeviceReleased(engine.SessionID) { e.add(heldEvent{kind: "device released"}) }
func (e *heldEvents) Released(engine.SessionID)       { e.add(heldEvent{kind: "released"}) }

// events is what was reported so far.
func (e *heldEvents) events() []heldEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.evs)
}

// await waits until cond holds of what was reported, under the fake's
// watchdog.
func (e *heldEvents) await(t *testing.T, what string, cond func([]heldEvent) bool) []heldEvent {
	t.Helper()
	timer := time.NewTimer(alsapcm.Watchdog())
	defer timer.Stop()
	for {
		e.mu.Lock()
		evs, ch := slices.Clone(e.evs), e.changed
		e.mu.Unlock()
		if cond(evs) {
			return evs
		}
		select {
		case <-ch:
		case <-timer.C:
			alsapcm.LogGoroutines(t)
			t.Fatalf("waited %v for %s: %+v", alsapcm.Watchdog(), what, evs)
		}
	}
}

// heldFault is the fault reported, if one was.
func heldFault(evs []heldEvent) (engine.Fault, bool) {
	for _, e := range evs {
		if e.kind == "fault" {
			return e.fault, true
		}
	}
	return engine.Fault{}, false
}

func hasHeldFault(evs []heldEvent) bool {
	_, ok := heldFault(evs)
	return ok
}

// lastHeldPosition is the last position reported, if one was.
func lastHeldPosition(evs []heldEvent) (heldEvent, bool) {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].kind == "position" {
			return evs[i], true
		}
	}
	return heldEvent{}, false
}

// receiveHeld waits for ch under the fake's watchdog.
func receiveHeld(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	timer := time.NewTimer(alsapcm.Watchdog())
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		alsapcm.LogGoroutines(t)
		t.Fatalf("waited %v for %s", alsapcm.Watchdog(), what)
	}
}

// runningAndStarved is the stream started and its writer waiting on the DAC
// for time none was granted: a grant from here plays content.
func runningAndStarved(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved }

// heldFiles is the heldRig's resolver: the content each reference names, and
// every content it handed out, to check each was closed.
type heldFiles struct {
	content map[string][]byte

	mu     sync.Mutex
	opened []*heldContent
}

// heldContent is one content heldFiles handed out.
type heldContent struct {
	f      *heldFiles
	ref    string
	closed bool
}

func (c *heldContent) Close() error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.closed = true
	return nil
}

func (f *heldFiles) Open(_ context.Context, r engine.Reference) (Content, error) {
	b, ok := f.content[r.String()]
	if !ok {
		return Content{}, fmt.Errorf("no content %q", r)
	}
	c := &heldContent{f: f, ref: r.String()}
	f.mu.Lock()
	f.opened = append(f.opened, c)
	f.mu.Unlock()
	return Content{Data: bytes.NewReader(b), Size: int64(len(b)), Closer: c}, nil
}

// allClosed fails the test unless every content handed out was closed.
func (f *heldFiles) allClosed(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.opened {
		if !c.closed {
			t.Errorf("the content of %q was never closed", c.ref)
		}
	}
}

// heldRig is a backend over the fake kernel playing session 1, its first
// sink wrapped by a heldWrite, its reporter measuring on the test's ticks.
type heldRig struct {
	t     *testing.T
	k     *alsapcm.FakeKernel
	b     *Backend
	files *heldFiles
	ev    *heldEvents
	ticks chan time.Time
	// lets let go of what the test holds, first at the end: the release joins
	// the producer, and a sink's close waits for its writer.
	lets    []func()
	stopped sync.Once
}

// newHeldRig is a heldRig over content, edit, when there is one, changing the
// backend's Config before it is built.
func newHeldRig(t *testing.T, w *heldWrite, content map[string][]byte, edit func(*Config)) *heldRig {
	t.Helper()
	r := &heldRig{t: t, k: alsapcm.NewFakeKernel(t), files: &heldFiles{content: content}, ev: &heldEvents{changed: make(chan struct{})},
		ticks: make(chan time.Time)}
	cfg := Config{Resolver: r.files, Locator: nativeLocator{}, OpenSink: r.k.OpenSink, Notify: w.install,
		Tick: func() (<-chan time.Time, func()) { return r.ticks, func() {} }}
	if edit != nil {
		edit(&cfg)
	}
	b, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.b = b
	r.lets = append(r.lets, w.release)
	t.Cleanup(r.stop)
	return r
}

// start starts session 1 on refs, each named after the one before.
func (r *heldRig) start(refs ...string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), alsapcm.Watchdog())
	defer cancel()
	first, _ := engine.NewReference(refs[0])
	if err := r.b.Start(ctx, engine.StartRequest{Session: 1, First: engine.Occurrence{ID: 1, Entry: 1, Ref: first}, Events: r.ev}); err != nil {
		r.t.Fatal(err)
	}
	for i, name := range refs[1:] {
		ref, _ := engine.NewReference(name)
		id := engine.OccurrenceID(i + 2)
		if err := r.b.Prepare(ctx, 1, id-1, &engine.Occurrence{ID: id, Entry: uint32(id), Ref: ref}); err != nil {
			r.t.Fatal(err)
		}
	}
}

// tick has the reporter measure once: a send returns when the reporter took
// it, and the second when it has done what the first asked.
func (r *heldRig) tick() {
	r.t.Helper()
	for range 2 {
		select {
		case r.ticks <- time.Time{}:
		case <-time.After(alsapcm.Watchdog()):
			alsapcm.LogGoroutines(r.t)
			r.t.Fatalf("no reporter took a tick within %v", alsapcm.Watchdog())
		}
	}
}

// stop lets go of what the test holds, releases the session, joins the
// backend's goroutines and checks what the session left: no overlap, every
// content closed, every open of the node closed once. A test calls it to read
// what the session reported to its end.
func (r *heldRig) stop() {
	r.stopped.Do(func() {
		for _, f := range r.lets {
			f()
		}
		ctx, cancel := context.WithTimeout(context.Background(), alsapcm.Watchdog())
		defer cancel()
		if err := r.b.Release(ctx, 1); err != nil {
			r.t.Errorf("Release: %v", err)
		}
		if err := r.b.Wait(ctx); err != nil {
			r.t.Errorf("the backend's goroutines: %v", err)
		}
		if st := r.b.Stats(); st.Overlaps != 0 || st.Goroutines != 0 {
			r.t.Errorf("backend stats %+v: want no overlap and every goroutine joined", st)
		}
		r.files.allClosed(r.t)
		r.k.CheckClosedEach(r.t)
	})
}

// TestNativeIntegrationAFaultInALaterWriteFreezesWhatTheSinkPlayed pins an
// xrun inside a later Write (B903): the sink took that Write's frames and its
// writer handed them to the kernel, which stopped once 30000 frames were
// written in all, while the producer had not counted them yet, where the
// scheduler left it on CI's macOS runner four times
// (TestPlaybackFaultsOnAnXrunAndNeverRecovers in internal/alsapcm reported
// 28672 frames, seven Writes, against 30080 to 31200 written). The fault
// names the frames the kernel was given, every one of which the sink counts
// played at an xrun, and the position stops there; the producer's count
// stopped it a Write short.
func TestNativeIntegrationAFaultInALaterWriteFreezesWhatTheSinkPlayed(t *testing.T) {
	const xrunAt = 30000
	w := newHeldWrite(func(at, frames int64) bool { return at > 0 && at+frames > xrunAt }, 0, false)
	r := newHeldRig(t, w, map[string][]byte{"a": heldWAV(100000)}, nil)
	r.k.Free()
	r.k.XrunAt(xrunAt)
	r.start("a")
	receiveHeld(t, w.held, "a later Write held before it returns, its frames taken")
	f, _ := heldFault(r.ev.await(t, "the xrun's fault while that Write is held", hasHeldFault))
	v := r.k.View()
	counted := w.before.Load()
	if counted == 0 || int64(v.Total) <= counted {
		t.Fatalf("the Write held began at frame %d, and the kernel was given %d: want a later Write, some of whose frames reached the kernel", counted, v.Total)
	}
	// Red before B903: the reporter capped the frames at what the producer had
	// counted, the Writes before the one held.
	if f.Reason != engine.ReasonXrun || f.Occurrence != 1 || f.Frames != int64(v.Total) {
		t.Errorf("fault %+v; want an xrun in occurrence 1 at the %d frames the kernel was given, every one of which the sink counts played (the producer had counted %d)", f, v.Total, counted)
	}
	// Green before B903 too: the position stops where the fault does, the
	// Write counted since.
	r.stop()
	evs := r.ev.events()
	at := slices.IndexFunc(evs, func(e heldEvent) bool { return e.kind == "fault" })
	if p, ok := lastHeldPosition(evs[:at]); !ok || p.o != 1 || p.frames != f.Frames {
		t.Errorf("the last position before the fault is %+v; want occurrence 1 at the fault's %d frames", p, f.Frames)
	}
	if p, ok := lastHeldPosition(evs[at:]); ok {
		t.Errorf("a position after the fault: %+v", p)
	}
}

// TestNativeIntegrationThePositionIsOneQuantityAcrossAWritesBookkeeping pins
// a Write's bookkeeping as no move of the position (B903). The DAC played
// into a Write the sink took part of and the producer had not counted, and
// playback is held there: the reporter says what the sink played of the
// occurrence. Once the Write returns and the producer counts it, the
// reporter's cap, all the occurrence gave the sink, covers what was played,
// so the position is the same frame. The cap before the count said the
// frames counted before the Write: a position that never stepped back, and
// jumped at the count.
func TestNativeIntegrationThePositionIsOneQuantityAcrossAWritesBookkeeping(t *testing.T) {
	step := newStepHold()
	// The third Write, of which the sink takes 4000 frames before it holds:
	// 8192 counted before it.
	w := newHeldWrite(func(at, _ int64) bool { return at == 2*chunkFrames }, 4000, false)
	r := newHeldRig(t, w, map[string][]byte{"a": heldWAV(40000)}, func(c *Config) { c.Seams = &Seams{ProducerStep: step.seam} })
	r.lets = append(r.lets, step.release)
	r.start("a")
	receiveHeld(t, w.held, "the third Write held, part of its frames taken")
	r.k.Await(t, "the stream to run and its writer to wait on the DAC", runningAndStarved)
	r.k.Play(t, 200*time.Millisecond)
	// Playback is held from here: no time is granted, and the sink's next
	// measurement is parked, so what it counts played cannot move.
	_, unpark := r.k.ParkNextStatus()
	r.lets = append(r.lets, unpark)
	r.tick()
	played, counted, taken := w.Position().Played, w.before.Load(), w.after.Load()
	if played <= counted || played >= taken {
		t.Fatalf("the sink counts %d frames played; want some of the held Write's frames played, past the %d the producer counted, and some not, short of the %d the sink took", played, counted, taken)
	}
	// Red before B903: the reporter said the frames the producer had counted.
	if p, ok := lastHeldPosition(r.ev.events()); !ok || p.o != 1 || p.frames != played {
		t.Errorf("before the Write is counted the position is %+v; want occurrence 1 at the %d frames the sink played of it (the producer had counted %d)", p, played, counted)
	}
	// The Write takes the rest of its frames and returns; the producer counts
	// it and holds at its next step, no Write under way.
	step.armed.Store(true)
	w.release()
	receiveHeld(t, step.held, "the producer's next step, the held Write counted")
	r.tick()
	if p := w.Position().Played; p != played {
		t.Fatalf("playback moved across the count: %d frames played, then %d", played, p)
	}
	// Green before B903 too: the cap, what the occurrence gave the sink,
	// covers what was played.
	if p, ok := lastHeldPosition(r.ev.events()); !ok || p.o != 1 || p.frames != played {
		t.Errorf("once the Write is counted the position is %+v; want occurrence 1 still at the %d frames played", p, played)
	}
}

// TestNativeIntegrationAPredecessorsPositionStopsAtItsOwnEnd pins the cap the
// reporter keeps for every occurrence but the one whose Write is under way
// (B903): a gapless successor's first Write held, part of its frames taken
// and played past its predecessor's end, the successor having counted none
// of them, so the occurrence heard is still the predecessor, whose position
// is its own frames, never what the sink played past them: green before B903
// as after, red with the cap gone for every occurrence. Which occurrence a
// fault in a successor's first Write names is B903G's.
func TestNativeIntegrationAPredecessorsPositionStopsAtItsOwnEnd(t *testing.T) {
	const aFrames = 2 * chunkFrames
	w := newHeldWrite(func(at, _ int64) bool { return at == aFrames }, 4000, false)
	r := newHeldRig(t, w, map[string][]byte{"a": heldWAV(aFrames), "b": heldWAV(20000)}, nil)
	r.start("a", "b")
	receiveHeld(t, w.held, "the successor's first Write held, part of its frames taken")
	r.k.Await(t, "the stream to run and its writer to wait on the DAC", runningAndStarved)
	r.k.Play(t, 200*time.Millisecond)
	r.tick()
	played, taken := w.Position().Played, w.after.Load()
	if played <= aFrames || played >= taken {
		t.Fatalf("the sink counts %d frames played; want the DAC past the predecessor's %d frames, into the successor's first %d", played, aFrames, taken-aFrames)
	}
	evs := r.ev.events()
	for _, e := range evs {
		if e.kind == "position" && e.o == 1 && e.frames > aFrames {
			t.Errorf("the predecessor's position ran past its own %d frames: %+v", aFrames, e)
		}
	}
	if p, ok := lastHeldPosition(evs); !ok || p.o != 1 || p.frames != aFrames {
		t.Errorf("the position is %+v; want the predecessor, occurrence 1, at its own end, %d frames", p, aFrames)
	}
}

// TestNativeIntegrationAPanicInALaterWriteFreezesWhatTheSinkPlayed pins a
// panic inside a later Write (B903), the sink having taken part of its frames
// and the DAC played some of them: the producer dies in the Write and never
// counts it, so the session holds it under way for good, and the session's
// fault (backend_failed) names what the sink played of the occurrence. That
// is exact: nothing is written after the panic, so every frame the sink took
// past the occurrence's start is the occurrence's own, and Played never
// passes them.
func TestNativeIntegrationAPanicInALaterWriteFreezesWhatTheSinkPlayed(t *testing.T) {
	w := newHeldWrite(func(at, _ int64) bool { return at == 2*chunkFrames }, 4000, true)
	// The log discarded: the recovery's line for the panic is expected here.
	r := newHeldRig(t, w, map[string][]byte{"a": heldWAV(40000)}, func(c *Config) { c.Log = slog.New(slog.NewTextHandler(io.Discard, nil)) })
	r.start("a")
	receiveHeld(t, w.held, "the third Write held, part of its frames taken")
	r.k.Await(t, "the stream to run and its writer to wait on the DAC", runningAndStarved)
	r.k.Play(t, 200*time.Millisecond)
	played, counted, taken := w.Position().Played, w.before.Load(), w.after.Load()
	if played <= counted || played >= taken {
		t.Fatalf("the sink counts %d frames played; want some of the held Write's frames played, past the %d the producer counted, and some not, short of the %d the sink took", played, counted, taken)
	}
	w.release()
	f, _ := heldFault(r.ev.await(t, "the producer's panic reported as the session's fault", hasHeldFault))
	s := r.b.known(1)
	s.mu.Lock()
	underWay := s.inWrite && s.writing != nil && s.writing.id == 1
	s.mu.Unlock()
	if !underWay {
		t.Fatalf("the producer's panic left no Write of occurrence 1 under way")
	}
	// Red before B903: the reporter said the frames the producer had counted.
	if f.Reason != ReasonFailed || f.Occurrence != 1 || f.Frames != played {
		t.Errorf("fault %+v; want %s in occurrence 1 at the %d frames the sink played of it (the producer had counted %d)", f, ReasonFailed, played, counted)
	}
	if p := w.Position().Played; p != played {
		t.Errorf("the sink counts %d frames played once the session faulted, %d before: no time was granted", p, played)
	}
}

// b782Refusal is the fault an activation refused by the set published now
// records: the device_error's detail (openFailed).
const b782Refusal = "the device could not be opened for the next transport: the effective DSD set no longer plays this occurrence's plan"

// TestNativeIntegrationPreparedDSDActivationAcrossPublication (B782): a DSD64
// successor behind a 48 kHz PCM track, its sink opened and adopted at the
// transport boundary, meets at its activation check a set a refresh has
// published and not yet judged it by. Where that set plays another plan at
// the rate, the producer closes the adopted output unwritten and waits, bounded
// once by engine.CallTimeout, for the reconciliation's hand-off, and the fresh
// occurrence plays; where it withdraws the rate, the activation's refusal
// stands. The real DSD policy over the fixture DAC, both fake-kernel openers,
// the playback backend and a running engine on a clock that does not move.
func TestNativeIntegrationPreparedDSDActivationAcrossPublication(t *testing.T) {
	full, retarget := b782Alts(false, 44100, 88200, 176400), b782Alts(false, 44100, 88200)
	converted := func(hz int) func(PlayerPolicy) bool {
		return func(p PlayerPolicy) bool {
			want := dsdconv.Plan{RateHz: hz, ValidBits: 24}
			return len(p.Tuples) == 0 && slices.ContainsFunc(p.Converted, func(c ConvertedRate) bool {
				return c.BitRate == dsdstate.DSD64 && c.Plan == want && c.Packing == format.S243LE
			})
		}
	}
	native := func(p PlayerPolicy) bool {
		return slices.ContainsFunc(p.Tuples, func(n engine.NativePlan) bool {
			return n.Tuple.BitRate == dsdstate.DSD64 && n.Tuple.Transport == "" && n.Tuple.Format == string(format.DSDU32BE) && n.Prefill > 0
		})
	}
	refusing := func(p PlayerPolicy) bool { return !p.PlaysDSD() && p.Reason == "conversion_not_offered" }
	natives := func(hz int) func(PlayerPolicy) bool {
		return func(p PlayerPolicy) bool {
			want := dsdconv.Plan{RateHz: hz, ValidBits: 24}
			return slices.ContainsFunc(p.Tuples, func(n engine.NativePlan) bool { return n.Tuple.BitRate == dsdstate.DSD64 && n.Tuple.Transport == "" }) &&
				slices.ContainsFunc(p.Converted, func(c ConvertedRate) bool { return c.BitRate == dsdstate.DSD128 && c.Plan == want })
		}
	}

	t.Run("retarget_before_judgment", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.closedUnwritten("at the wait, its judgment held")
		r.gPub.Load().open()
		r.playsFresh(88200)
		r.contestedStopped("the hand-off")
	})
	t.Run("withdrawal_before_judgment", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), b782Alts(false, 48000, 96000, 192000), refusing)
		r.gAct.Load().open()
		r.stoppedOn("the activation's refusal, its judgment held", engine.ReasonDeviceError, b782Refusal, false)
		r.gPub.Load().open()
		r.await("the refresh's end", func() bool { return r.has("refreshed") })
		if s := r.eng.Snapshot(); s.State() != engine.Stopped || len(s.Faults()) != 1 || s.LastStop().Reason != engine.ReasonFault {
			t.Fatalf("once the refresh ended: %v, faults %+v, stop %+v; want stopped on the one fault", s.State(), s.Faults(), s.LastStop())
		}
	})
	t.Run("already_stale", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gPrep.Load().arm()
		r.gPub.Load().open()
		r.await("the judgment's hand-off, its Prepare held short of the backend", func() bool { return r.has("held:prepare") && r.has("refreshed") })
		r.gAct.Load().open()
		r.await("the old successor's sink closed", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) })
		r.closedUnwritten("before the replacement's Prepare is forwarded")
		r.gPrep.Load().open()
		r.playsFresh(88200)
	})
	t.Run("native_pause_play", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeAuto, b782Alts(true, 44100, 88200), 2, 32, 10, 52)
		r.contest(native, b782Alts(false, 44100, 88200), converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatalf("a Pause at the wait: %v", err)
		}
		r.await("the pause", func() bool { return r.eng.Snapshot().State() == engine.Paused })
		if err := r.eng.Play(r.ctx); err != nil {
			t.Fatalf("a Play at the wait: %v", err)
		}
		r.await("the resume", func() bool { return r.eng.Snapshot().State() == engine.Playing })
		if r.count(fmt.Sprintf("opened:%d:88200:DSD_U32_BE:", r.old.Load())) != 1 {
			t.Fatalf("the old successor's open was not native DSD64: %v", r.records())
		}
		r.closedUnwritten("past a Pause and a Play at the wait, its judgment held")
		r.gPub.Load().open()
		r.playsFresh(88200)
	})
	t.Run("restored_plan", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.gStep.Load().arm()
		r.gPrep.Load().arm()
		r.gPub.Load().open()
		r.await("the hand-off's Prepare held and the producer at its wait for it", func() bool {
			return r.has("held:prepare") && r.has("held:step") && r.has("refreshed")
		})
		// The plan restored and judged again while the producer is held at its
		// wait: the set published now keeps the old occurrence, still stale.
		r.box.set(full)
		r.b.RefreshDSD(true)
		s := r.b.known(engine.SessionID(r.sess.Load()))
		s.mu.Lock()
		o := s.find(engine.OccurrenceID(r.old.Load()))
		stale, kept := o != nil && o.stale, o != nil && o.admitted == r.b.dsd.Load()
		s.mu.Unlock()
		if !stale || !kept || !converted(176400)(r.b.Policy()) {
			t.Fatalf("with the plan restored: stale %v, kept by the set published %v; want both, the set converting at 176.4 kHz", stale, kept)
		}
		r.gStep.Swap(newB782Gate().arm()).open()
		r.await("the producer's next wait for the replacement", func() bool {
			return r.count("held:step") == 2 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) || len(r.eng.Snapshot().Faults()) > 0
		})
		if r.count("held:step") != 2 {
			t.Fatalf("past the plan's return the producer did not wait again for the replacement: records %v, faults %+v", r.records(), r.eng.Snapshot().Faults())
		}
		r.gStep.Load().open()
		r.gPrep.Load().open()
		r.playsFresh(176400)
	})
	t.Run("expiry_before_judgment", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gUnj.Load().arm()
		r.gAct.Load().open()
		r.awaitWait()
		r.await("the producer held at its wait", func() bool { return r.has("held:unjudged") })
		r.expire("the bound's end, its judgment held", r.gUnj.Load())
		r.gPub.Load().open()
	})
	t.Run("expiry_after_judgment", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.gStep.Load().arm()
		r.gPrep.Load().arm()
		r.gPub.Load().open()
		r.await("the hand-off's Prepare held and the producer at its wait for it", func() bool {
			return r.has("held:prepare") && r.has("held:step") && r.has("refreshed")
		})
		r.closedUnwritten("at the wait for the replacement")
		r.expire("the bound's end, the replacement's Prepare held", r.gStep.Load())
		r.gPrep.Load().open()
	})
	t.Run("stop_before_release_call", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gUnj.Load().arm()
		r.gAct.Load().open()
		r.awaitWait()
		r.await("the producer held at its wait", func() bool { return r.has("held:unjudged") })
		r.drain()
		r.gRel.Load().arm()
		r.bg.Add(1)
		go func() { defer r.bg.Done(); r.add(fmt.Sprintf("stop:%v", r.eng.Stop(r.ctx))) }()
		r.await("the engine's Release, held short of the backend", func() bool { return r.has("held:release") })
		if s := r.b.known(engine.SessionID(r.sess.Load())); s.ctx.Err() != nil {
			t.Fatal("the session's life ended before its Release reached the backend")
		}
		r.gUnj.Load().open()
		r.await("the activation's fence at the wait, the Release held", func() bool { return r.has("fenced:activate") })
		r.gRel.Load().open()
		r.gPub.Load().open()
		r.await("the Stop's end", func() bool { return r.has("stop:<nil>") && r.eng.Snapshot().State() == engine.Stopped })
		s := r.eng.Snapshot()
		if _, unconfirmed := s.ReleaseUnconfirmed(); unconfirmed || len(s.Faults()) != 0 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
			t.Fatalf("after the Stop: release unconfirmed %v, faults %+v, records %v; want a confirmed release and no fault", unconfirmed, s.Faults(), r.records())
		}
		r.contestedStopped("the release")
	})
	t.Run("revoked_at_the_activation", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		const why = "b782: revoked while the adopted sink is current"
		r.gFault.Load().arm()
		r.b.Revoke(engine.RevokeInput{Session: engine.SessionID(r.sess.Load()), Reason: why})
		r.await("the revocation's fault, held short of the engine", func() bool { return r.has("held:fault") })
		r.gAct.Load().open()
		r.producerDone()
		if n := len(r.timers.at(engine.CallTimeout)); n != 0 {
			t.Fatalf("the producer, its session's fault standing, armed %d waits for a hand-off", n)
		}
		r.gFault.Load().open()
		r.stoppedOn("a revocation at the activation, its judgment held", "native_revoked", why, false)
		r.gPub.Load().open()
	})
	t.Run("fault_at_the_wait", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.gFault.Load().arm()
		err := r.session().faulted("b782's recorded fault")
		r.await("the producer's exit on the fault, the engine not told of it", func() bool { return r.has("step:stop") })
		r.contestedStopped("the fault")
		r.gFault.Load().open()
		r.stoppedOn("the fault recorded at the wait", ReasonFailed, err.Error(), true)
		r.gPub.Load().open()
	})
	t.Run("identity_after_detach", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		var was *dsdSet
		r.contestWith(converted(176400), func() { was = r.b.dsd.Load(); r.box.bcd.Store(&b782BCD) }, converted(176400))
		now := r.b.dsd.Load()
		if a, b := was.set.Identity(), now.set.Identity(); a.BCDDevice == b.BCDDevice || a.Key != b.Key || a.Stamp != b.Stamp ||
			now.gen != was.gen+1 || !now.set.At(dsdstate.DSD64).Plan.Same(was.set.At(dsdstate.DSD64).Plan) {
			t.Fatalf("published %+v at %d after %+v at %d; want the firmware alone changed, the next generation, the plan as it was", b, now.gen, a, was.gen)
		}
		r.gClosed.Load().arm()
		r.gPrep.Load().arm()
		r.gAct.Load().open()
		r.await("the old node closed, its producer held before its wait", func() bool { return r.has("held:closed") })
		r.gPub.Load().open()
		r.await("the refresh's end", func() bool { return r.has("refreshed") })
		stale, current, _ := r.disposition()
		if n := r.count(fmt.Sprintf("replan:%d", r.old.Load())); !stale || n != 1 {
			t.Errorf("judged by the identity its node passed: stale %v, admission repointed %v, %d hand-offs; want stale, handed off once", stale, current, n)
			r.gClosed.Load().open()
			r.stoppedOn("the producer gone on past the judgment", engine.ReasonDeviceError, b782Refusal, true)
			t.FailNow()
		}
		r.gClosed.Load().open()
		r.gPrep.Load().open()
		r.playsFresh(176400)
		if !r.has(fmt.Sprintf("checked:%d:%s", r.fresh(), b782BCD)) {
			t.Fatalf("the fresh successor's node did not pass as firmware %s: %v", b782BCD, r.records())
		}
	})
	for _, c := range []struct {
		name, gate string
		resume     bool
	}{
		{"identity_before_adoption", "opened", false},
		{"identity_before_registration", "sinkret", false},
		{"identity_before_a_resumes_handover", "sinkret", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeConvert, full)
			r.start(converted(176400))
			gate := map[string]*atomic.Pointer[b782Gate]{"opened": &r.gOpened, "sinkret": &r.gSinkRet}[c.gate]
			r.gPrep.Load().arm()
			if c.resume {
				r.gDrained.Load().arm()
				r.k.Free()
				r.await("the predecessor drained", func() bool { return r.has("held:drained") })
				if err := r.eng.Pause(r.ctx); err != nil {
					t.Fatal(err)
				}
				gate.Load().arm()
				r.gDrained.Load().open()
				r.async("play", func() error { return r.eng.Play(r.ctx) })
			} else {
				gate.Load().arm()
				r.k.Free()
			}
			r.await("the old open, its check passed, held before its handover", func() bool { return r.has("held:" + c.gate) })
			r.box.bcd.Store(&b782BCD)
			r.b.RefreshDSD(true)
			stale, current, unadopted := r.disposition()
			t.Logf("judged before the handover: stale %v, admission repointed %v, no output %v", stale, current, unadopted)
			if c.gate == "opened" && (!stale || current) {
				t.Fatalf("judged with its check registered, before its handover: stale %v, admission repointed %v; want handed off by that judgment", stale, current)
			}
			gate.Load().open()
			old := r.old.Load()
			r.await("the old installation or its hand-off", func() bool {
				return r.has(fmt.Sprintf("installed:%d", old)) || r.has(fmt.Sprintf("replan:%d", old))
			})
			if r.has(fmt.Sprintf("installed:%d", old)) {
				t.Fatalf("the old successor was installed, its node passed as firmware %s before the judgment: %v", fixtureBCD, r.records())
			}
			r.gPrep.Load().open()
			r.playsFresh(176400)
		})
	}
	emptySlot := func(t *testing.T, gated bool) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAnswer.Load().arm()
		r.async("pause", func() error { return r.eng.Pause(r.ctx) })
		r.await("the old sink's answer to the Pause, held", func() bool { return r.has("held:answer") })
		r.gAct.Load().open()
		r.awaitWait()
		r.closedUnwritten("at the wait, the Pause's answer held")
		r.gAnswer.Load().open()
		r.await("the Pause's end", func() bool { return r.has("pause:<nil>") && r.eng.Snapshot().State() == engine.Paused })
		paused, empty := r.pauseState()
		arms := r.timers.at(time.Minute)
		if !paused || !empty || len(arms) != 1 || len(r.timers.at(engine.CallTimeout)) != 1 {
			t.Fatalf("the Pause answered: paused %v, no current output %v, %d releases armed at the configured minute; want one, beside the wait's own", paused, empty, len(arms))
		}
		r.gPub.Load().open()
		r.await("the replacement prepared", func() bool { f := r.fresh(); return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) })
		origin := r.pauseOrigin()
		if gated {
			r.gRelAppend.Load().arm()
		}
		r.timers.fire(arms[0])
		r.probeRelease(origin, gated)
		r.releasedOnce("the pause's release")
		r.resume()
		r.playsFresh(88200)
	}
	t.Run("pause_answers_to_an_empty_slot", func(t *testing.T) { emptySlot(t, true) })
	t.Run("pause_answers_to_an_empty_slot_ungated", func(t *testing.T) { emptySlot(t, false) })
	t.Run("pause_answers_to_a_fresh_sink", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.k.Hold()
		r.gAnswer.Load().arm()
		r.async("pause", func() error { return r.eng.Pause(r.ctx) })
		r.await("the old sink's answer to the Pause, held", func() bool { return r.has("held:answer") })
		r.gAct.Load().open()
		r.awaitWait()
		r.gPub.Load().open()
		r.await("the fresh successor installed", func() bool { f := r.fresh(); return f != 0 && r.has(fmt.Sprintf("installed:%d", f)) })
		r.gAnswer.Load().open()
		r.await("the Pause's end", func() bool { return r.has("pause:<nil>") })
		s := r.session()
		s.mu.Lock()
		cur, state := s.cur, alsapcm.SinkState(0)
		if cur != nil {
			state = cur.position().State
		}
		s.mu.Unlock()
		if cur == nil || uint64(cur.occurrence) != r.fresh() || state != alsapcm.SinkPaused || !r.has("cmd:88200:pause") {
			t.Fatalf("the Pause answered with the fresh sink current: %+v in %v; want it paused by a command of its own: %v", cur, state, r.records())
		}
		r.k.Free()
		r.resume()
		r.playsFresh(88200)
	})
	for _, mark := range []string{"drained", "closed"} {
		t.Run("pause_answers_to_a_"+mark+"_sink", func(t *testing.T) {
			var timers b782Timers
			var s *session
			var out *output
			_, s = b782Session(t, &timers, &Seams{SinkCall: func(context.Context) func(error) {
				return func(err error) {
					if err == nil {
						s.mu.Lock()
						out.drained, out.closed = mark == "drained", mark == "closed"
						s.mu.Unlock()
					}
				}
			}})
			out = &output{occurrence: 1, s: s, sink: b782Sink{}}
			s.cur = out
			if err := s.pause(context.Background()); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			paused := s.paused
			s.mu.Unlock()
			if n := len(timers.at(time.Minute)); !paused || n != 1 {
				t.Fatalf("a Pause answered by the %s sink still current: paused %v, %d releases armed; want the pause held by no device", mark, paused, n)
			}
		})
	}
	t.Run("release_waits_for_the_close", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.k.Hold()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		entered, unpark := r.k.ParkNextClose()
		r.parked = append(r.parked, unpark)
		r.gAct.Load().open()
		r.waitFor("the old node's close, parked", entered)
		r.await("the wait's arm and the pause's", func() bool {
			return len(r.timers.at(engine.CallTimeout)) == 1 && len(r.timers.at(time.Minute)) == 1
		})
		if _, empty := r.pauseState(); !empty {
			t.Fatal("the old output is still current with its close under way")
		}
		r.timers.fire(r.timers.at(time.Minute)[0])
		r.step()
		s := r.session()
		s.mu.Lock()
		sent := s.relSent
		s.mu.Unlock()
		if !r.k.View().Open || sent || r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())) != 0 || r.eng.Snapshot().DeviceReleased() {
			t.Fatalf("with the old node's close parked: node open %v, release sent %v, records %v; want nothing acknowledged", r.k.View().Open, sent, r.records())
		}
		unpark()
		r.await("the old node closed", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) })
		r.step()
		if g := r.given(); r.k.View().Open || g[1] != 0 || len(r.timers.at(time.Minute)) != 1 {
			t.Fatalf("after the close: node open %v, bytes by open %v, %d releases armed", r.k.View().Open, g, len(r.timers.at(time.Minute)))
		}
		r.await("the pause's release reported", func() bool { return r.eng.Snapshot().DeviceReleased() })
		r.releasedOnce("the release once the close ended")
		r.gPub.Load().open()
		r.k.Free()
		r.resume()
		r.playsFresh(88200)
	})
	t.Run("release_before_the_pause_reply", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.gPauseRet.Load().arm()
		r.async("pause", func() error { return r.eng.Pause(r.ctx) })
		r.await("the backend's Pause answered, held short of the engine", func() bool { return r.has("held:pauseret") })
		arms := r.timers.at(time.Minute)
		if len(arms) != 1 {
			t.Fatalf("%d releases armed at the minute", len(arms))
		}
		r.timers.fire(arms[0])
		r.await("the release forwarded", func() bool { return r.has(fmt.Sprintf("devreleased:%d:", r.sess.Load())) })
		r.gPauseRet.Load().open()
		r.await("the Pause's end", func() bool { return r.has("pause:<nil>") })
		r.releasedOnce("the release reported before the Pause's reply")
		r.gPub.Load().open()
		r.resume()
		r.playsFresh(88200)
	})
	installedNative := func(t *testing.T, gated bool) {
		r := newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"n", "h"}})
		r.early = true
		r.contest(natives(176400), b782Alts(true, 44100, 88200), natives(88200))
		pred := r.session().chain[0].id
		r.gAct.Load().open()
		r.awaitWait()
		if !r.has(fmt.Sprintf("installed:%d", pred)) || !r.has(fmt.Sprintf("current:%d:true", pred)) || r.count(fmt.Sprintf("opened:%d:", r.old.Load())) != 1 {
			t.Fatalf("the native predecessor's installation, its native current occurrence and the old open: %v", r.records())
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		arms, overdue := r.timers.at(30*time.Second), r.clock.live(30*time.Second+engine.ReleaseTimeout)
		if len(arms) != 1 || len(r.timers.at(time.Minute)) != 0 || len(overdue) != 1 || len(r.timers.at(engine.CallTimeout)) != 1 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
			t.Fatalf("paused at the wait: %d releases armed at 30 s and %d at the minute, %d engine deadlines at 32 s; want the native predecessor's 30 s on both sides: %v", len(arms), len(r.timers.at(time.Minute)), len(overdue), r.records())
		}
		origin := r.pauseOrigin()
		if gated {
			r.gRelAppend.Load().arm()
		}
		r.timers.fire(arms[0])
		r.probeRelease(origin, gated)
		overdue[0].f()
		r.barrier(pred)
		r.releasedOnce("the release before the engine's deadline")
		r.gPub.Load().open()
		r.await("the replacement prepared", func() bool { f := r.fresh(); return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) })
		r.resume()
		r.playsFresh(88200)
	}
	t.Run("installed_native_deadline", func(t *testing.T) { installedNative(t, true) })
	t.Run("installed_native_deadline_ungated", func(t *testing.T) { installedNative(t, false) })
	t.Run("a_release_reported_before_the_detach", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.k.Hold()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Grant(time.Minute + time.Second)
		r.await("the sink's own release reported", func() bool { return r.eng.Snapshot().DeviceReleased() })
		before := len(r.timers.at(time.Minute))
		if r.k.View().Open {
			t.Fatal("the sink's release left its node open")
		}
		r.gAct.Load().open()
		r.awaitWait()
		for _, a := range r.timers.at(time.Minute)[before:] {
			r.timers.fire(a)
		}
		r.step()
		s := r.session()
		s.mu.Lock()
		sent := s.relSent
		s.mu.Unlock()
		if n := len(r.timers.at(time.Minute)); !sent || n != before {
			t.Errorf("the detach of a sink whose release was reported: release sent %v, %d releases armed after %d", sent, n, before)
		}
		r.releasedOnce("one release in the pause")
		r.gPub.Load().open()
		r.await("the replacement prepared", func() bool { f := r.fresh(); return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) })
		if err := r.eng.Play(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.await("the fresh successor installed", func() bool { return r.has(fmt.Sprintf("installed:%d", r.fresh())) })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Grant(time.Minute + time.Second)
		r.await("the later pause's own release", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())) == 2 })
		r.k.Free()
		r.resume()
		r.playsFresh(88200)
	})
	t.Run("a_panic_arming_the_detached_release", func(t *testing.T) {
		var timers b782Timers
		b, s := b782Session(t, &timers, nil)
		o := openedOcc(b, 1)
		out := &output{occurrence: 1, s: s, sink: b782Sink{}, admitted: b.dsd.Load()}
		s.chain, s.outs, s.cur, s.writing, o.out, o.claimed = []*occ{o}, []*output{out}, out, o, out, true
		s.mu.Lock()
		_ = s.pausedLocked(false)
		s.mu.Unlock()
		timers.panicD.Store(int64(time.Minute))
		var got any
		func() {
			defer func() { got = recover() }()
			s.awaitReplan(o, out, errUnjudged)
		}()
		timers.mu.Lock()
		arms := slices.Clone(timers.arms)
		timers.mu.Unlock()
		if got != b782ArmPanic || len(arms) != 2 || arms[0].d != engine.CallTimeout || arms[1].d != time.Minute || !timers.stopped(arms[0]) {
			t.Fatalf("the wait answered %v with arms %+v; want the injected panic at the second arm, the wait's own stopped", got, arms)
		}
		if !s.mu.TryLock() {
			t.Fatal("the panic left the session's lock held")
		}
		s.mu.Unlock()
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.timers.panicD.Store(int64(time.Minute))
		r.gAct.Load().open()
		r.stoppedOn("the panic arming the release at the detach", ReasonFailed, "player backend: the producer panicked; the bridge's log has why", true)
		r.await("the old node closed by the teardown", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) })
		if _, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed(); unconfirmed || r.k.View().Open || r.given()[1] != 0 {
			t.Fatalf("after the teardown: release unconfirmed %v, node open %v, bytes by open %v", unconfirmed, r.k.View().Open, r.given())
		}
		r.gPub.Load().open()
	})
	t.Run("eligibility", func(t *testing.T) {
		b, s := b782Session(t, &b782Timers{}, nil)
		cur, v := b.dsd.Load(), policy.Verdict{Action: policy.Replan}
		for _, c := range []struct {
			name string
			edit func(*occ)
			want bool
		}{
			{"eligible", func(*occ) {}, true},
			{"an engine that hands nothing off again", func(*occ) { s.ev = plainEvents{} }, false},
			{"not claimed", func(o *occ) { o.claimed = false }, false},
			{"leading", func(o *occ) { o.leading = true }, false},
			{"written", func(o *occ) { o.written = 1 }, false},
		} {
			s.ev = &replans{}
			o := openedOcc(b, 1)
			o.claimed = true
			c.edit(o)
			s.mu.Lock()
			got := s.awaitsReplanLocked(o, cur, v)
			s.mu.Unlock()
			if got != c.want {
				t.Errorf("%s: awaits the hand-off %v, want %v", c.name, got, c.want)
			}
		}
	})
	t.Run("identity_provenance", func(t *testing.T) {
		b, s := b782Session(t, &b782Timers{}, nil)
		cur := b.dsd.Load()
		id, other := cur.set.Identity(), cur.set.Identity()
		other.BCDDevice = b782BCD
		n := *cur
		next := &n
		adopt := func(o *occ, checked *policy.Identity) *output {
			out := &output{occurrence: o.id, s: s, sink: b782Sink{}, admitted: cur}
			if checked != nil {
				out.setOpenedIdentity(*checked)
			}
			s.mu.Lock()
			s.outs = append(s.outs, out)
			s.cur, o.out, o.claimed = out, out, true
			s.mu.Unlock()
			return out
		}
		facts := func(o *occ) policy.Occurrence {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.occurrenceFactsLocked(o)
		}
		unchecked, checked := openedOcc(b, 1), openedOcc(b, 2)
		s.detach(unchecked, adopt(unchecked, nil))
		if f := facts(unchecked); f.Opened != nil {
			t.Errorf("an output with no check left the detached occurrence opened as %+v", *f.Opened)
		}
		out := adopt(checked, &other)
		s.detach(checked, out)
		if f := facts(checked); f.Opened == nil || !f.Opened.Same(other) || f.Submitted != 0 || f.Written != 0 || f.Played != 0 || f.Retiring {
			t.Errorf("detached: %+v; want the identity its node passed, no frame and nothing retiring", f)
		}
		out.setOpenedIdentity(id)
		if f := facts(checked); f.Opened == nil || !f.Opened.Same(other) {
			t.Errorf("the output's later check moved the detached copy: %+v", f.Opened)
		}
		adopt(checked, &id)
		if f := facts(checked); f.Opened == nil || !f.Opened.Same(id) {
			t.Errorf("a live output's check did not stand over the detached copy: %+v", f.Opened)
		}
		dropped, stale := openedOcc(b, 3), openedOcc(b, 4)
		dropped.dropped = true
		s.unadopt(dropped, adopt(dropped, &other))
		s.mu.Lock()
		j := s.judgeDSDLocked(dropped, next, true)
		s.mu.Unlock()
		if j != (dsdJudgement{}) || !dropped.dropped || dropped.stale {
			t.Errorf("a dropped occurrence taken back was judged %+v (dropped %v, stale %v)", j, dropped.dropped, dropped.stale)
		}
		stale.stale = true
		s.detach(stale, adopt(stale, &id))
		s.chain = []*occ{stale}
		s.judgeDSDStep(next)
		if stale.admitted != next || !stale.stale {
			t.Errorf("a stale occurrence a later set keeps: admitted under it %v, stale %v; want kept and stale", stale.admitted == next, stale.stale)
		}
	})
	t.Run("restored_plan_then_withdrawn", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.gAct.Load().open()
		r.awaitWait()
		r.gStep.Load().arm()
		r.gPrep.Load().arm()
		r.gPub.Load().open()
		r.await("the hand-off's Prepare held and the producer at its wait for it", func() bool {
			return r.has("held:prepare") && r.has("held:step") && r.has("refreshed")
		})
		r.box.set(b782Alts(false, 48000, 96000, 192000))
		r.b.RefreshDSD(true)
		if stale, _, _ := r.disposition(); !stale || r.b.Policy().Reason != "conversion_not_offered" {
			t.Fatalf("the second judgment: stale %v under %+v", stale, r.b.Policy())
		}
		r.gStep.Load().open()
		r.gPrep.Load().open()
		r.await("the queue's end", func() bool { s := r.eng.Snapshot(); return s.State() == engine.Stopped && s.LastStop().Reason != "" })
		sn := r.eng.Snapshot()
		if sk, ok := sn.Skipped(r.ids[1]); !ok || sk.Reason != "conversion_not_offered" || len(sn.Faults()) != 0 ||
			r.has(fmt.Sprintf("installed:%d", r.old.Load())) || !r.has(fmt.Sprintf("refused:%d:conversion_not_offered", r.fresh())) {
			t.Fatalf("the withdrawal after the hand-off: skip %+v (%v), faults %+v, records %v; want the fresh admission's conversion_not_offered", sk, ok, sn.Faults(), r.records())
		}
	})
	for _, busy := range []bool{true, false} {
		t.Run(map[bool]string{true: "resume_displaced_with_the_node_busy", false: "resume_displaced_with_the_node_free"}[busy], func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeConvert, full)
			r.contest(converted(176400), retarget, converted(88200))
			r.k.Hold()
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.gAnswer.Load().arm()
			played := r.play()
			r.await("the old sink's answer to the Resume, held", func() bool { return r.has("held:answer") })
			r.gAct.Load().open()
			r.gPub.Load().open()
			r.await("the old output closed and the fresh successor prepared", func() bool {
				f := r.fresh()
				return f != 0 && r.has(fmt.Sprintf("closed:%d", r.old.Load())) && r.has(fmt.Sprintf("prepared:%d", f))
			})
			r.awaitState("the fresh successor waiting, paused, between transports", func(s *session) bool {
				return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.fresh()
			})
			if busy {
				r.k.Busy(true)
			}
			r.gAnswer.Load().open()
			err := r.answer("the displaced Resume's answer", played)
			sn := r.eng.Snapshot()
			how, _ := sn.LastResume()
			if busy {
				if err == nil || !errors.Is(err, engine.ErrDeviceBusy) || sn.State() != engine.Paused {
					t.Fatalf("a Resume answered by a displaced sink, the next node busy: %v, %v; want busy, paused", err, sn.State())
				}
				r.k.Busy(false)
				err = r.answer("the Resume once the node is free", r.play())
				how, _ = r.eng.Snapshot().LastResume()
			}
			if err != nil || how != engine.ResumeReopened {
				t.Fatalf("a Resume answered by a displaced sink, the next node free: %v, %v; want the fresh node opened", err, how)
			}
			r.await("the fresh successor installed", func() bool { return r.has(fmt.Sprintf("installed:%d", r.fresh())) })
			r.k.Free()
			r.playsFresh(88200)
			if n := r.count(fmt.Sprintf("closed:%d", r.old.Load())); n != 1 {
				t.Fatalf("the old output closed %d times", n)
			}
		})
	}
	t.Run("resume_serves_the_open_handover", func(t *testing.T) {
		k := alsapcm.NewFakeKernel(t)
		k.Exclusive()
		var opens atomic.Int32
		b, s := b782Session(t, &b782Timers{}, nil)
		b.cfg.Locator = nativeLocator{}
		b.cfg.OpenSink = func(ctx context.Context, c alsapcm.SinkConfig) (*alsapcm.Sink, error) {
			opens.Add(1)
			return k.OpenSink(ctx, c)
		}
		done := make(chan struct{})
		close(done)
		o := &occ{owner: s, id: 2, done: done, pcm: format.PCM{RateHz: 48000, Channels: 2, ValidBits: 24}}
		handed, err := s.openOutput(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer s.closeOutput(handed)
		s.chain, s.paused, s.between, s.handed, o.claimed = []*occ{o}, true, o, handed, true
		how, err := s.resume(context.Background())
		s.mu.Lock()
		paused, kept := s.paused, s.handed == handed
		s.mu.Unlock()
		if err != nil || how != engine.ResumeContinued || paused || !kept || opens.Load() != 1 {
			t.Fatalf("a Resume with the occurrence's open already handed over: %v, %v, paused %v, the handover kept %v, %d opens; want it served by that open", how, err, paused, kept, opens.Load())
		}
	})
	for _, c := range []struct {
		name   string
		native bool
	}{{"pause_due_across_the_detach_pcm", false}, {"pause_due_across_the_detach_native", true}} {
		t.Run(c.name, func(t *testing.T) {
			var r *b782Rig
			interval := time.Minute
			if c.native {
				r = newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"n", "h"}})
				r.early, interval = true, 30*time.Second
				r.contest(natives(176400), b782Alts(true, 44100, 88200), natives(88200))
			} else {
				r = newB782Rig(t, dsdstate.ModeConvert, full)
				r.contest(converted(176400), retarget, converted(88200))
			}
			heard := r.session().chain[0].id
			r.k.Hold()
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.now.Store(int64(5 * time.Second))
			if n := len(r.timers.at(engine.CallTimeout)); n != 0 {
				t.Fatalf("%d waits armed before the detach", n)
			}
			r.gAct.Load().open()
			r.awaitWait()
			r.closedUnwritten("detached 5 s into the pause")
			if left, whole := len(r.timers.at(interval-5*time.Second)), len(r.timers.at(interval)); left != 1 || whole != 0 {
				t.Errorf("detached 5 s into the pause: %d releases armed for the %v left, %d for a whole %v; want the remaining interval alone", left, interval-5*time.Second, whole, interval)
			}
			r.gPub.Load().open()
			r.awaitState("the fresh successor waiting, paused, between transports", func(s *session) bool {
				f := r.fresh()
				return f != 0 && s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == f
			})
			r.contestedStopped("the hand-off")
			// The engine's deadline is taken while it is live: the release due
			// first stops it once the owner takes it, so it is dispatched after
			// a barrier behind that release, live or stopped.
			overdue := r.clock.live(interval + engine.ReleaseTimeout)
			if len(overdue) != 1 {
				t.Fatalf("%d engine deadlines at %v", len(overdue), interval+engine.ReleaseTimeout)
			}
			r.now.Store(int64(interval))
			r.timers.fireDue(interval)
			r.step()
			r.barrier(heard)
			overdue[0].f()
			r.barrier(heard)
			r.releasedOnce(fmt.Sprintf("past the pause's due instant %v and the engine's %v", interval, interval+engine.ReleaseTimeout))
			r.resume()
			r.k.Free()
			r.playsFresh(88200)
		})
	}
	t.Run("a_settled_opens_close_holds_the_release", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.start(converted(176400))
		r.gSinkRet.Load().arm()
		r.gPrep.Load().arm()
		r.k.Free()
		r.await("the old open, checked, held before its registration", func() bool { return r.has("held:sinkret") })
		r.box.bcd.Store(&b782BCD)
		r.b.RefreshDSD(true)
		entered, unpark := r.k.ParkNextClose()
		r.parked = append(r.parked, unpark)
		r.gSinkRet.Load().open()
		r.waitFor("the settled open's close, parked", entered)
		old := r.old.Load()
		if _, empty := r.pauseState(); !empty || !r.has(fmt.Sprintf("checked:%d:%s", old, fixtureBCD)) || r.has(fmt.Sprintf("installed:%d", old)) || !r.k.View().Open {
			t.Fatalf("the settled open: no current output %v, node open %v, records %v; want the old check, nothing installed, the node held", empty, r.k.View().Open, r.records())
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		arms := r.timers.at(time.Minute)
		if len(arms) != 1 {
			t.Fatalf("%d releases armed at the minute", len(arms))
		}
		r.timers.fire(arms[0])
		r.step()
		if n := r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())); n != 0 {
			t.Fatalf("%d releases forwarded with the settled open's close parked", n)
		}
		unpark()
		r.await("the old node closed", func() bool { return r.has(fmt.Sprintf("closed:%d", old)) })
		r.step()
		r.await("the pause's release once the close ended", func() bool { return r.eng.Snapshot().DeviceReleased() })
		r.releasedOnce("the release once the settled open's close ended")
		if g := r.given(); len(g) < 2 || g[1] != 0 || len(r.timers.at(time.Minute)) != 1 {
			t.Fatalf("bytes by open %v, %d arms at the minute; want none to the old open, no second arm", g, len(r.timers.at(time.Minute)))
		}
		r.gPrep.Load().open()
		r.await("the replacement prepared", func() bool { f := r.fresh(); return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) })
		r.resume()
		r.playsFresh(176400)
	})
	for _, fire := range []bool{true, false} {
		t.Run(map[bool]string{true: "a_release_owed_while_the_open_holds_the_node", false: "a_paused_adoption_keeps_its_pause"}[fire], func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeConvert, full)
			r.start(converted(176400))
			r.gSinkRet.Load().arm()
			r.k.Free()
			r.await("the old open, checked, held before its registration", func() bool { return r.has("held:sinkret") })
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			s, sid := r.session(), r.sess.Load()
			s.mu.Lock()
			seq := s.pauseSeq
			s.mu.Unlock()
			if fire {
				arms := r.timers.at(time.Minute)
				if len(arms) != 1 {
					t.Fatalf("%d releases armed at the minute", len(arms))
				}
				r.timers.fire(arms[0])
				r.step()
				if n := r.count(fmt.Sprintf("devreleased:%d:", sid)); n != 0 {
					t.Errorf("%d releases forwarded while the open holds the node", n)
				}
			}
			r.gSinkRet.Load().open()
			r.await("the old successor installed, paused", func() bool { return r.has(fmt.Sprintf("installed:%d", r.old.Load())) })
			s.mu.Lock()
			after := s.pauseSeq
			s.mu.Unlock()
			if after != seq {
				t.Errorf("the adoption into the pause moved its sequence from %d to %d", seq, after)
			}
			if fire {
				r.k.Hold()
				r.k.Grant(time.Minute + time.Second)
				r.k.Await(t, "the old sink's own release of its node", func(v alsapcm.KernelView) bool { return !v.Open })
				r.step()
				r.await("the pause's release confirmed", func() bool { return r.eng.Snapshot().DeviceReleased() })
				if n := r.count(fmt.Sprintf("devreleased:%d:", sid)); n != 1 {
					t.Fatalf("%d releases forwarded in the pause; want the sink's one", n)
				}
			}
		})
	}
	for _, failed := range []bool{true, false} {
		t.Run(map[bool]string{true: "a_refused_native_open_whose_close_failed", false: "a_refused_native_open_closed_cleanly"}[failed], func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeAuto, b782Alts(true, 44100, 88200, 176400), 2, 32, 10, 52)
			r.start(native)
			r.gDrained.Load().arm()
			r.k.Free()
			r.await("the predecessor drained", func() bool { return r.has("held:drained") })
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.gDrained.Load().open()
			r.awaitState("the old successor waiting, paused, between transports", func(s *session) bool {
				return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.old.Load()
			})
			r.box.bcd.Store(&b782BCD)
			if failed {
				r.k.FailNextClose(errors.New("b782: the refused node's close failed"))
			}
			err := r.answer("the Resume's refused open", r.play())
			s, sid := r.session(), r.sess.Load()
			s.mu.Lock()
			handed := s.handed
			s.mu.Unlock()
			if err == nil || !strings.Contains(err.Error(), "is not the DAC the effective DSD set was computed for") || errors.Is(err, alsapcm.ErrReleaseUnconfirmed) != failed ||
				handed != nil || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
				t.Fatalf("the Resume's open refused at its check, its close failed %v: %v, handed %v; want the check's refusal and the close's verdict, nothing handed or installed", failed, err, handed != nil)
			}
			arms := r.timers.at(time.Minute)
			if len(arms) != 1 {
				t.Fatalf("%d releases armed at the minute", len(arms))
			}
			r.timers.fire(arms[0])
			r.step()
			want := 1
			if failed {
				want = 0
			}
			if n := r.count(fmt.Sprintf("devreleased:%d:", sid)); n != want {
				t.Errorf("after the refused open, its close failed %v: %d releases forwarded; want %d", failed, n, want)
			}
			if failed {
				opens := r.k.View().Opens
				if err := r.eng.Stop(r.ctx); err != nil {
					t.Fatal(err)
				}
				r.await("the session's release", func() bool {
					return r.eng.Snapshot().State() == engine.Stopped && r.b.known(engine.SessionID(sid)) == nil
				})
				_, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed()
				err := r.eng.Play(r.ctx)
				if !unconfirmed || err == nil || r.k.View().Opens != opens {
					t.Fatalf("after a close that failed: release unconfirmed %v, the next Play %v, %d opens after %d; want the device fenced, the Play refused, nothing opened", unconfirmed, err, r.k.View().Opens, opens)
				}
				return
			}
			r.box.bcd.Store(nil)
			if err := r.eng.Play(r.ctx); err != nil {
				t.Fatalf("the next Play once the node checks again: %v", err)
			}
			r.await("the queue's end", func() bool {
				s := r.eng.Snapshot()
				return s.State() == engine.Stopped && s.LastStop().Reason == engine.ReasonEndOfQueue
			})
			if !r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
				t.Fatalf("the old successor did not play once its node checked: %v", r.records())
			}
		})
	}
	for _, pending := range []bool{true, false} {
		t.Run(map[bool]string{true: "a_release_during_the_next_pauses_reply", false: "a_release_after_the_next_pause"}[pending], func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeConvert, full)
			r.contest(converted(176400), retarget, converted(88200))
			r.k.Hold()
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.gRelEv.Load().arm()
			r.k.Grant(time.Minute + time.Second)
			r.await("the first pause's release, selected and held short of the engine", func() bool { return r.has("held:relev") })
			if r.k.View().Open {
				t.Fatal("the first pause's sink still holds its node")
			}
			if err := r.eng.Play(r.ctx); err != nil {
				t.Fatal(err)
			}
			if how, _ := r.eng.Snapshot().LastResume(); how != engine.ResumeReopened || !r.k.View().Open {
				t.Fatalf("the Play after the release: %v, node open %v; want the node reopened", how, r.k.View().Open)
			}
			heard := r.session().chain[0].id
			var second <-chan error
			if pending {
				r.gPauseRet.Load().arm()
				ch := make(chan error, 1)
				r.bg.Add(1)
				go func() { defer r.bg.Done(); ch <- r.eng.Pause(r.ctx) }()
				second = ch
				r.await("the second pause answered, held short of the engine", func() bool { return r.has("held:pauseret") })
			} else if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			sid := r.sess.Load()
			r.gRelEv.Load().open()
			r.await("the first pause's release forwarded", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", sid)) == 1 })
			r.barrier(heard)
			if pending {
				r.gPauseRet.Load().open()
				if err := r.answer("the second pause's answer", second); err != nil {
					t.Fatal(err)
				}
			}
			if sn := r.eng.Snapshot(); sn.State() != engine.Paused || sn.DeviceReleased() || !r.k.View().Open {
				t.Fatalf("the second pause, its node open: %v, device released %v; want it unreleased by the first pause's release", sn.State(), sn.DeviceReleased())
			}
			for _, a := range r.clock.live(time.Minute + engine.ReleaseTimeout) {
				a.f()
			}
			r.barrier(heard)
			if _, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed(); !unconfirmed || r.eng.Play(r.ctx) == nil {
				t.Fatalf("past the second pause's deadline: release unconfirmed %v; want unconfirmed, a Play refused", unconfirmed)
			}
			r.k.Grant(time.Minute + time.Second)
			r.await("the second pause's own release", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", sid)) == 2 })
			r.barrier(heard)
			if _, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed(); unconfirmed || !r.eng.Snapshot().DeviceReleased() {
				t.Fatalf("the second pause's own release, late: release unconfirmed %v; want it confirmed", unconfirmed)
			}
			origins := map[string]int{}
			for _, x := range r.records() {
				if o, ok := strings.CutPrefix(x, fmt.Sprintf("devreleased:%d:", sid)); ok && o != "0" {
					origins[o]++
				}
			}
			if len(origins) != 2 || r.count(fmt.Sprintf("devreleased:%d:", sid)) != 2 {
				t.Fatalf("releases by origin %v; want each pause's one", origins)
			}
		})
	}
	for _, pending := range []bool{true, false} {
		t.Run(map[bool]string{true: "a_no_device_release_during_the_next_pauses_reply", false: "a_no_device_release_after_the_next_pause"}[pending], func(t *testing.T) {
			r := newB782Rig(t, dsdstate.ModeConvert, full)
			r.start(converted(176400))
			r.gDrained.Load().arm()
			r.k.Free()
			r.await("the predecessor drained", func() bool { return r.has("held:drained") })
			if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.gDrained.Load().open()
			r.awaitState("the old successor waiting, paused, between transports", func(s *session) bool {
				return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.old.Load()
			})
			r.k.Hold()
			arms := r.timers.at(time.Minute)
			if len(arms) != 1 {
				t.Fatalf("%d releases armed at the minute", len(arms))
			}
			r.gRelNo.Load().arm()
			r.timers.fire(arms[0])
			r.await("the first pause's release, held as it reaches the engine's events", func() bool { return r.has("held:relno") })
			if err := r.eng.Play(r.ctx); err != nil {
				t.Fatal(err)
			}
			if how, _ := r.eng.Snapshot().LastResume(); how != engine.ResumeReopened || !r.k.View().Open {
				t.Fatalf("the Play after the release: %v, node open %v; want the node reopened", how, r.k.View().Open)
			}
			r.await("the reopened successor installed", func() bool { return r.has(fmt.Sprintf("installed:%d", r.old.Load())) })
			heard := r.session().chain[0].id
			var second <-chan error
			if pending {
				r.gPauseRet.Load().arm()
				ch := make(chan error, 1)
				r.bg.Add(1)
				go func() { defer r.bg.Done(); ch <- r.eng.Pause(r.ctx) }()
				second = ch
				r.await("the second pause answered, held short of the engine", func() bool { return r.has("held:pauseret") })
			} else if err := r.eng.Pause(r.ctx); err != nil {
				t.Fatal(err)
			}
			sid := r.sess.Load()
			r.gRelNo.Load().open()
			r.await("the first pause's release forwarded", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", sid)) == 1 })
			r.barrier(heard)
			if pending {
				r.gPauseRet.Load().open()
				if err := r.answer("the second pause's answer", second); err != nil {
					t.Fatal(err)
				}
			}
			if sn := r.eng.Snapshot(); sn.State() != engine.Paused || sn.DeviceReleased() || !r.k.View().Open {
				t.Fatalf("the second pause, its node open: %v, device released %v; want it unreleased by the first pause's release", sn.State(), sn.DeviceReleased())
			}
			for _, a := range r.clock.live(time.Minute + engine.ReleaseTimeout) {
				a.f()
			}
			r.barrier(heard)
			if _, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed(); !unconfirmed || r.eng.Play(r.ctx) == nil {
				t.Fatalf("past the second pause's deadline: release unconfirmed %v; want unconfirmed, a Play refused", unconfirmed)
			}
			r.k.Grant(time.Minute + time.Second)
			r.await("the second pause's own release", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", sid)) == 2 })
			r.barrier(heard)
			if _, unconfirmed := r.eng.Snapshot().ReleaseUnconfirmed(); unconfirmed || !r.eng.Snapshot().DeviceReleased() {
				t.Fatalf("the second pause's own release, late: release unconfirmed %v; want it confirmed", unconfirmed)
			}
			origins := map[string]int{}
			for _, x := range r.records() {
				if o, ok := strings.CutPrefix(x, fmt.Sprintf("devreleased:%d:", sid)); ok && o != "0" {
					origins[o]++
				}
			}
			if len(origins) != 2 || r.count(fmt.Sprintf("devreleased:%d:", sid)) != 2 {
				t.Fatalf("releases by origin %v; want each pause's one", origins)
			}
		})
	}
	// B1255: a release no sink made, decided before the Resume's hand-over and
	// reaching the engine once the handed sink is installed, the Resume's answer
	// held, confirms nothing of that sink, which holds the device.
	t.Run("a_no_device_release_after_the_resumes_hand_over", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.start(converted(176400))
		r.gDrained.Load().arm()
		r.k.Free()
		r.await("the predecessor drained", func() bool { return r.has("held:drained") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.gDrained.Load().open()
		r.awaitState("the old successor waiting, paused, between transports", func(s *session) bool {
			return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.old.Load()
		})
		r.k.Hold()
		arms := r.timers.at(time.Minute)
		if len(arms) != 1 {
			t.Fatalf("%d releases armed at the minute", len(arms))
		}
		r.gRelNo.Load().arm()
		r.timers.fire(arms[0])
		r.await("the pause's release, held as it reaches the engine's events", func() bool { return r.has("held:relno") })
		r.gResumeRet.Load().arm()
		played := r.play()
		r.await("the Resume's answer, held short of the engine", func() bool { return r.has("held:resumeret") })
		r.await("the handed sink installed", func() bool { return r.has(fmt.Sprintf("current:%d:false", r.old.Load())) })
		heard, sid := r.session().chain[0].id, r.sess.Load()
		r.barrier(heard)
		r.gRelNo.Load().open()
		r.await("the pause's release forwarded", func() bool { return r.count(fmt.Sprintf("devreleased:%d:", sid)) == 1 })
		r.barrier(heard)
		if sn := r.eng.Snapshot(); sn.State() != engine.Paused || sn.DeviceReleased() {
			t.Fatalf("a no-device release decided before the Resume's hand-over confirmed the installed sink: %v, device released %v", sn.State(), sn.DeviceReleased())
		}
		r.gResumeRet.Load().open()
		if err := r.answer("the Play", played); err != nil {
			t.Fatal(err)
		}
		if sn := r.eng.Snapshot(); sn.State() != engine.Playing || !r.k.View().Open {
			t.Fatalf("the Resume answered: %v, node open %v; want playing, the node open", sn.State(), r.k.View().Open)
		}
	})
	t.Run("resume_after_an_adoption_into_its_pause", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.start(converted(176400))
		r.gSinkRet.Load().arm()
		r.k.Free()
		r.await("the successor's open, held inside openOutput", func() bool { return r.has("held:sinkret") })
		r.k.Hold()
		if _, empty := r.pauseState(); !empty {
			t.Fatal("a sink is current while the successor's open is held")
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.gLook.Load().arm()
		played := r.play()
		r.await("the Resume, held once it found no sink", func() bool { return r.has("held:looked") })
		old := r.old.Load()
		r.gSinkRet.Load().open()
		r.await("the successor adopted into the pause", func() bool { return r.has(fmt.Sprintf("installed:%d", old)) })
		pauses := r.count("cmd:176400:pause")
		r.gLook.Load().open()
		err := r.answer("the Play", played)
		how, _ := r.eng.Snapshot().LastResume()
		if resumes := r.count("cmd:176400:resume"); err != nil || pauses != 1 || resumes != 1 {
			t.Fatalf("a Resume past a successor adopted into its pause: %v, %v, the adopted sink paused %d times and resumed %d; want it resumed", err, how, pauses, resumes)
		}
		r.k.Free()
		r.await("the adopted successor heard", func() bool { return r.has(fmt.Sprintf("audible:%d", old)) })
	})
	t.Run("a_second_play_after_a_refused_open_whose_close_failed", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeAuto, b782Alts(true, 44100, 88200, 176400), 2, 32, 10, 52)
		r.start(native)
		r.gDrained.Load().arm()
		r.k.Free()
		r.await("the predecessor drained", func() bool { return r.has("held:drained") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.gDrained.Load().open()
		r.awaitState("the old successor waiting, paused, between transports", func(s *session) bool {
			return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.old.Load()
		})
		r.box.bcd.Store(&b782BCD)
		r.k.FailNextClose(errors.New("b782: the refused node's close failed"))
		if err := r.answer("the Resume's refused open", r.play()); err == nil || !errors.Is(err, alsapcm.ErrReleaseUnconfirmed) {
			t.Fatalf("the Resume's open refused at its check, its close failed: %v; want the close's verdict", err)
		}
		r.box.bcd.Store(nil)
		before := r.count("opener:native")
		err := r.answer("the second Play", r.play())
		if n := r.count("opener:native") - before; err == nil || !errors.Is(err, engine.ErrReleaseUnconfirmed) || engine.ReasonOf(err) != engine.ReasonBackend || n != 0 {
			t.Fatalf("a second Play after a refused open whose close failed: %v (reason %q), %d opener calls; want the unconfirmed release, the backend's at the owner, no opener call", err, engine.ReasonOf(err), n)
		}
	})
	// A: a Resume that waited for a judgment resumes the sink the producer
	// adopted meanwhile, the Resume's own handed open.
	t.Run("a_resume_after_its_judgment_wait_resumes_the_adopted_sink", func(t *testing.T) {
		r := newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD128, alts: full})
		before := r.start(converted(176400))
		r.gDrained.Load().arm()
		r.k.Free()
		r.await("the predecessor drained", func() bool { return r.has("held:drained") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Hold()
		r.gWaiting.Load().arm()
		r.gDrained.Load().open()
		r.await("the producer waiting, held once it published the old successor", func() bool { return r.has("held:waiting") })
		old := r.old.Load()
		if err := r.answer("the first Play", r.play()); err != nil {
			t.Fatal(err)
		}
		s := r.session()
		s.mu.Lock()
		handed := s.handed
		s.mu.Unlock()
		if handed == nil {
			t.Fatalf("the first Play handed nothing over: %v", r.records())
		}
		s.mu.Lock()
		checked := handed.openedIdentity()
		s.mu.Unlock()
		if how, _ := r.eng.Snapshot().LastResume(); how != engine.ResumeReopened || handed.occurrence != engine.OccurrenceID(old) || checked == nil || r.count("opener:") != 2 {
			t.Fatalf("the first Play: %v, checked %v, %d opener calls; want one open, handed over, reopened", how, checked != nil, r.count("opener:"))
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		if _, empty := r.pauseState(); !empty {
			t.Fatal("the second Pause found a current sink")
		}
		mixed := func(p PlayerPolicy) bool {
			return converted(176400)(PlayerPolicy{Converted: p.Converted}) && !slices.ContainsFunc(p.Tuples, func(n engine.NativePlan) bool { return n.Tuple.BitRate == dsdstate.DSD64 }) &&
				slices.ContainsFunc(p.Tuples, func(n engine.NativePlan) bool {
					return n.Tuple.BitRate == dsdstate.DSD128 && n.Tuple.Format == string(format.DSDU32BE)
				})
		}
		two, one, alt, nat, b24, b32 := 2, 1, 2, 3, 24, 32
		r.box.set([]alsa.Altset{{Interface: &one, Altset: &alt, Formats: []string{"S24_3LE"}, Channels: &two, Rates: []int{44100, 88200, 176400}, Bits: &b24},
			{Interface: &one, Altset: &nat, Formats: []string{"SPECIAL", "DSD_U32_BE"}, Channels: &two, Rates: []int{176400}, Bits: &b32}})
		r.gPub.Load().arm()
		r.bg.Add(1)
		go func() { defer r.bg.Done(); r.b.RefreshDSD(true); r.add("refreshed") }()
		r.await("the refresh's publication", func() bool { return r.has("held:published") })
		q := r.b.Policy()
		dsd64 := func(p PlayerPolicy) ConvertedRate {
			for _, c := range p.Converted {
				if c.BitRate == dsdstate.DSD64 {
					return c
				}
			}
			return ConvertedRate{}
		}
		if q.Generation != before.Generation+1 || !mixed(q) || dsd64(q).Plan != dsd64(before).Plan || dsd64(q).Packing != dsd64(before).Packing {
			t.Fatalf("published generation %d after %d: %+v, converted %+v; want the next, DSD64 converted as before and native DSD128", q.Generation, before.Generation, q.Tuples, q.Converted)
		}
		unjudged := r.count(fmt.Sprintf("unjudged:%d", old))
		played := r.play()
		r.await("the second Play's Resume waiting for the judgment", func() bool { return r.count(fmt.Sprintf("unjudged:%d", old)) > unjudged })
		r.gWaiting.Load().open()
		r.awaitState("the handed sink adopted into the pause", func(s *session) bool {
			return s.cur == handed && handed.position().State == alsapcm.SinkPaused
		})
		r.gPub.Load().open()
		err := r.answer("the second Play", played)
		resumes := r.count("cmd:176400:resume")
		s.mu.Lock()
		o := s.find(engine.OccurrenceID(old))
		repointed := o != nil && o.admitted == r.b.dsd.Load()
		same := handed.openedIdentity() != nil && handed.openedIdentity().Same(*checked)
		cur := s.cur
		s.mu.Unlock()
		if err != nil || r.count("bresume:enter") != 2 || r.count("opener:") != 2 || cur != handed || resumes != 1 || !repointed || !same {
			t.Fatalf("the second Play after its judgment wait: %v, %d backend Resumes, %d opener calls, the handed sink current %v, %d sink resumes, repointed %v, identity kept %v; want the adopted sink resumed once", err, r.count("bresume:enter"), r.count("opener:"), cur == handed, resumes, repointed, same)
		}
		r.k.Free()
		r.await("the successor heard", func() bool { return r.has(fmt.Sprintf("audible:%d", old)) })
	})
	// B1233: that Resume with the handed sink native, adopted into the pause, its
	// decision held at gAct: it waits on the decision, the handed node given no
	// byte, then plays.
	t.Run("a_resume_after_its_judgment_wait_holds_a_native_sink", func(t *testing.T) {
		r := newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD128, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}})
		t.Cleanup(r.k.Free)
		r.start(native)
		r.gDrained.Load().arm()
		r.k.Free()
		r.await("the predecessor drained", func() bool { return r.has("held:drained") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Hold()
		r.gWaiting.Load().arm()
		r.gDrained.Load().open()
		r.await("the producer waiting, held once it published the old successor", func() bool { return r.has("held:waiting") })
		old := r.old.Load()
		if err := r.answer("the first Play", r.play()); err != nil {
			t.Fatal(err)
		}
		s := r.session()
		s.mu.Lock()
		handed := s.handed
		s.mu.Unlock()
		if err := r.eng.Pause(r.ctx); err != nil || handed == nil || handed.native == nil {
			t.Fatalf("the second Pause %v, the first Play's handed sink %v: %v; want a native sink handed over", err, handed, r.records())
		}
		two, one, alt, nat, b24, b32 := 2, 1, 2, 3, 24, 32
		r.box.set([]alsa.Altset{{Interface: &one, Altset: &alt, Formats: []string{"S24_3LE"}, Channels: &two, Rates: []int{44100, 88200, 176400}, Bits: &b24},
			{Interface: &one, Altset: &nat, Formats: []string{"SPECIAL", "DSD_U32_BE"}, Channels: &two, Rates: []int{88200}, Bits: &b32}})
		r.gPub.Load().arm()
		r.bg.Add(1)
		go func() { defer r.bg.Done(); r.b.RefreshDSD(true); r.add("refreshed") }()
		r.await("the refresh's publication", func() bool { return r.has("held:published") })
		unjudged := r.count(fmt.Sprintf("unjudged:%d", old))
		played := r.play()
		r.await("the second Play's Resume waiting for the judgment", func() bool { return r.count(fmt.Sprintf("unjudged:%d", old)) > unjudged })
		r.gAct.Load().arm()
		r.gWrite.Load().arm()
		r.gWaiting.Load().open()
		r.awaitState("the handed sink adopted into the pause", func(s *session) bool { return s.cur == handed && handed.position().State == alsapcm.SinkPaused })
		r.gPub.Load().open()
		if first := r.firstOf(0); first != "waiting" || bGiven(r.k.View()) != 0 {
			t.Fatalf("the second Play past its judgment wait, b's decision held: %s, the handed node given %d bytes: %v; want it waiting, no byte", first, bGiven(r.k.View()), r.records())
		}
		r.await("b's decision, held", func() bool { return r.has("held:activating") })
		r.gAct.Load().open()
		if err := r.playRest(played); err != nil || r.eng.Snapshot().State() != engine.Playing {
			t.Fatalf("the second Play once b's decision was let go: %v, %v; want playing", err, r.eng.Snapshot().State())
		}
	})
	// B: the producer opens no replacement once the close of the sink it
	// leaves failed.
	for _, fails := range []bool{true, false} {
		t.Run(map[bool]string{true: "a_revoked_unwritten_native_successor_whose_close_failed", false: "a_revoked_unwritten_native_successor_closed_cleanly"}[fails], func(t *testing.T) {
			r := newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"p", "a", "p"}})
			r.start(native)
			r.gInst.Load().arm()
			r.k.Free()
			r.await("the native successor installed, held before its first write", func() bool { return r.has("held:inst") })
			old := r.old.Load()
			s := r.session()
			s.mu.Lock()
			out := s.cur
			o := s.find(engine.OccurrenceID(old))
			ok := out != nil && out.native != nil && out.occurrence == engine.OccurrenceID(old) && o != nil && o.written == 0 && out.openedIdentity() != nil
			s.mu.Unlock()
			if !ok {
				t.Fatalf("the installed native successor: %v", r.records())
			}
			entered, unpark := r.k.ParkNextClose()
			r.parked = append(r.parked, unpark)
			if fails {
				r.k.FailNextClose(errors.New("b782: the revoked node's close failed"))
			}
			r.gFault.Load().arm()
			if err := r.eng.Delete(r.ctx, r.ids[1]); err != nil {
				t.Fatal(err)
			}
			r.waitFor("the revoked node's close, parked", entered)
			var repl uint64
			r.await("the replacement prepared", func() bool {
				for _, x := range r.records() {
					var entry uint32
					var id uint64
					if n, _ := fmt.Sscanf(x, "prepare:%d:%d", &entry, &id); n == 2 && entry == r.ids[2] {
						repl = id
						return true
					}
				}
				return false
			})
			r.gInst.Load().open()
			r.await("the producer's transition to the replacement", func() bool { return r.has(fmt.Sprintf("step:transition:%d", repl)) })
			r.awaitState("the old sink closing, drained and still current", func(s *session) bool { return s.cur == out && out.drained && out.closed })
			pos, opens := len(r.records()), r.count("opener:")
			unpark()
			r.closeWait(fails, pos, repl)
			s.mu.Lock()
			fault, cleanup, cur := s.fault, s.releaseErr, s.cur
			result := out.native.Result()
			s.mu.Unlock()
			if fails {
				if n := r.count("opener:") - opens; n != 0 || result == nil || fault == nil || !errors.Is(cleanup, engine.ErrReleaseUnconfirmed) || cur == out {
					t.Fatalf("after the revoked node's close failed: %d replacement opener calls, result %v, fault %+v, cleanup %v, the old sink current %v; want none, the failure recorded and the old sink no longer current", n, result, fault, cleanup, cur == out)
				}
				return
			}
			if n := r.count("opener:") - opens; n == 0 || cleanup != nil {
				t.Fatalf("after the revoked node's close: %d replacement opener calls, cleanup %v; want the replacement opened", n, cleanup)
			}
		})
	}
	// B's failed-close wait in a bubble: the producer's exit, after the
	// fault's last record and with no record or publication of its own, wakes
	// s.wakeR alone, which the wait must take.
	t.Run("the_failed_close_wait_wakes_at_the_producers_exit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			nativeEngineStorage(t)
			r := &b782Rig{t: t, tick: make(chan struct{})}
			r.gFault.Store(newB782Gate())
			var err error
			if r.b, err = New(Config{Resolver: nativeFiles{}, Locator: nativeLocator{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if r.eng, err = engine.New(engine.Config{Backend: r.b, PlayerUUID: "0f8fad5b-d9cb-469f-a165-70867728950e", DataDir: dir, QueuePath: filepath.Join(dir, "queue.json")}); err != nil {
				t.Fatal(err)
			}
			id := engine.SessionID(1)
			s := r.b.session(id)
			if r.sess.Store(uint64(id)); r.session() != s {
				t.Fatal("the rig's session is not the backend's")
			}
			s.signalFirst(nil)
			forwarded, probed, waited := make(chan struct{}), make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { r.gFault.Load().open(); <-forwarded })
			r.gFault.Load().arm()
			go func() {
				defer close(forwarded)
				b782Events{&nativeEvents{done: make(chan struct{})}, r}.Fault(id, engine.Fault{Reason: ReasonFailed})
			}()
			synctest.Wait()
			if rec := r.records(); len(rec) == 0 || rec[len(rec)-1] != "held:fault" {
				t.Fatalf("forwarding: %v; want it held at its last record", rec)
			}
			// The probe: the wait blocked with no exit and no open, then the
			// exit, then whether the wait returned; the exit always comes before
			// its record, which wakes the old wait, so no watchdog decides.
			var verdict string
			t.Cleanup(func() { <-probed })
			go func() {
				defer close(probed)
				synctest.Wait()
				s.mu.Lock()
				done := s.producerDone
				s.mu.Unlock()
				select {
				case <-waited:
					verdict = "the wait returned before the producer's exit"
				default:
					if done || r.count("opener:") != 0 {
						verdict = fmt.Sprintf("before the exit: exited %v, %d opener calls", done, r.count("opener:"))
					}
				}
				s.producerExit()
				synctest.Wait()
				s.mu.Lock()
				done = s.producerDone
				s.mu.Unlock()
				select {
				case <-waited:
				default:
					if verdict == "" {
						verdict = fmt.Sprintf("the producer's exit %v, the fault's delivery held, and the wait has not returned", done)
					}
				}
				r.add("probed")
			}()
			func() { defer close(waited); r.closeWait(true, 0, 0) }()
			<-probed
			if verdict != "" {
				t.Fatal(verdict)
			}
		})
	})
	// B1186: a revoked unwritten successor's failed close, a Pause while its
	// node's close is parked, and a Play while the producer cancels the old
	// sink's life: the Play answers the cleanup, the sentinel and the close's
	// error, whichever fault stood first, and the pause keeps its arm.
	t.Run("play_at_failed_native_close_cancel", func(t *testing.T) {
		for _, earlier := range []bool{false, true} {
			t.Run(map[bool]string{false: "the_close_faults_first", true: "an_earlier_fault_stands"}[earlier], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newB782RigWith(t, b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"p", "a", "p"}, manual: true})
					r.start(native)
					r.gInst.Load().arm()
					r.k.Free()
					r.await("the native successor installed, held before its first write", func() bool { return r.has("held:inst") })
					s, entered, permit, cancel := r.session(), make(chan struct{}), make(chan struct{}), context.CancelFunc(nil)
					let := sync.OnceFunc(func() { close(permit) })
					t.Cleanup(let)
					s.mu.Lock()
					out := s.cur
					if out != nil && uint64(out.occurrence) == r.old.Load() && out.native != nil && out.submitted == 0 && out.nativeCancel != nil {
						cancel = out.nativeCancel
						out.nativeCancel = func() { close(entered); <-permit; cancel() }
					}
					s.mu.Unlock()
					if cancel == nil {
						t.Fatalf("no unwritten native successor current at its installation: %v", r.records())
					}
					parked, unpark := r.k.ParkNextClose()
					r.parked = append(r.parked, unpark)
					failed := errors.New("b1186: the revoked node's close failed")
					r.k.FailNextClose(failed)
					r.gFault.Load().arm()
					steps := r.count("step:transition:")
					if err := r.eng.Delete(r.ctx, r.ids[1]); err != nil {
						t.Fatal(err)
					}
					r.waitFor("the revoked node's close, parked", parked)
					r.await("the replacement prepared", func() bool { return r.has(fmt.Sprintf("prepare:%d:", r.ids[2])) })
					r.gInst.Load().open()
					r.await("the producer's transition to the replacement", func() bool { return r.count("step:transition:") > steps })
					synctest.Wait()
					if claimed := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.cur == out && out.drained && out.closed }(); !claimed {
						t.Fatalf("the old sink not claimed closed, drained and current, its node's close parked: %v", r.records())
					}
					if err := r.eng.Pause(r.ctx); err != nil {
						t.Fatalf("a Pause beside the parked close: %v", err)
					}
					view := func() b782Pause { return r.pauseAt(30 * time.Second) }
					fault := func() *engine.Fault { s.mu.Lock(); defer s.mu.Unlock(); return s.fault }
					held, want, f := view(), engine.Fault{}, fault()
					if !held.paused || held.arms != 1 || held.stopped || held.fired || f != nil {
						t.Fatalf("the Pause beside the parked close: %+v, fault %+v; want paused, one live native release arm, no fault", held, f)
					}
					if earlier {
						s.faulted("an earlier step")
						want = *fault()
						r.await("the earlier fault held at its forwarding", func() bool { return r.has("held:fault") })
					}
					unpark()
					r.waitFor("the old sink's life's cancellation, held", entered)
					res, f := out.native.Result(), fault()
					if rel := s.releaseResult(); earlier && (!errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, failed)) {
						t.Fatalf("at the cancellation, an earlier fault held, releaseErr %v; want both errors", rel)
					}
					if !earlier {
						want = engine.Fault{Reason: faultReason(res), Detail: errorText(res)}
					}
					if res == nil || f == nil || f.Reason != want.Reason || f.Detail != want.Detail {
						t.Fatalf("at the cancellation the fault %+v, the node's result %v; want %s: %s", f, res, want.Reason, want.Detail)
					}
					calls, opens := r.calls.Load(), r.count("opener:")
					err := r.answer("the Play at the cancellation", r.play())
					synctest.Wait()
					if engine.ReasonOf(err) != engine.ReasonBackend || r.calls.Load() != calls || r.count("opener:") != opens || view() != held {
						t.Fatalf("the Play at the cancellation: %v, %d sink and %d opener calls after %d and %d, the pause %+v after %+v; want the backend's refusal, no call, the pause and its arm as they were", err, r.calls.Load(), r.count("opener:"), calls, opens, view(), held)
					}
					var miss string
					switch sentinel, cause := errors.Is(err, engine.ErrReleaseUnconfirmed), errors.Is(err, failed); {
					case !sentinel:
						miss = fmt.Sprintf("Play at nativeCancel lost engine.ErrReleaseUnconfirmed: %v", err)
						if c := errors.Unwrap(err); c == nil || c.Error() != want.Detail || cause {
							t.Fatalf("%s; its backend cause %v (the close's error in it %v), want the stored fault's detail alone", miss, c, cause)
						}
					case !cause:
						t.Fatalf("the Play at the cancellation: %v wraps engine.ErrReleaseUnconfirmed without the close's error", err)
					}
					let()
					r.gFault.Load().open()
					r.await("the owner's fault", func() bool { sn := r.eng.Snapshot(); return sn.State() == engine.Stopped && len(sn.Faults()) > 0 })
					if fs := r.eng.Snapshot().Faults(); len(fs) != 1 || fs[0].Reason != want.Reason || fs[0].Detail != want.Detail {
						t.Fatalf("the owner's faults %+v; want one, %s: %s", fs, want.Reason, want.Detail)
					}
					r.waitFor("the session's end", s.down)
					if rel := s.releaseResult(); !errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, failed) {
						t.Fatalf("the session's release %v; want the unconfirmed cleanup with the close's error", rel)
					}
					if miss != "" {
						t.Fatal(miss)
					}
				})
			})
		}
	})
	// B1186: a failed native close the reporter meets first, or ending behind an earlier fault, its
	// writer held before Done: a Play answers the cleanup, the pause and its arm kept. notePanics has
	// the teardown's close note panic, the cleanup counted once all the same.
	nat := b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"p", "a", "p"}, manual: true}
	// revoked is that schedule to the Delete's quiescence, the revoked sink read; pos wraps its sink.
	revoked := func(t *testing.T, pos *b1186Pos) (*b782Rig, *session, uint64, *output, bool, error, error, func(), <-chan struct{}) {
		r := newB782RigWith(t, nat)
		r.pos = pos
		r.start(native)
		ended, end := r.k.ParkNextEnding()
		r.parked = append(r.parked, end)
		r.gInst.Load().arm()
		r.k.Free()
		r.await("the native successor installed, held before its first write", func() bool { return r.has("held:inst") })
		s, old := r.session(), r.old.Load()
		parked, unpark := r.k.ParkNextClose()
		r.parked = append(r.parked, unpark)
		failed := errors.New("b1186: the reported node's close failed")
		r.k.FailNextClose(failed)
		r.gFault.Load().arm()
		deleted := r.eng.Delete(r.ctx, r.ids[1])
		r.waitFor("the revoked node's close, parked", parked)
		r.await("the replacement prepared", func() bool { return r.has(fmt.Sprintf("prepare:%d:", r.ids[2])) })
		synctest.Wait()
		s.mu.Lock()
		out := s.cur
		ok := out != nil && uint64(out.occurrence) == old && out.native != nil && out.drained && !out.closed
		s.mu.Unlock()
		return r, s, old, out, ok, deleted, failed, unpark, ended
	}
	// claimed has the producer claim the revoked sink's close, its writer's end parked, before the Pause.
	reported := func(t *testing.T, earlier, notePanics, claimed bool) {
		r, s, old, out, ok, deleted, failed, unpark, ended := revoked(t, nil)
		if claimed {
			r.gInst.Load().open()
			synctest.Wait()
			ok = ok && func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.cur == out && out.closed && s.between == nil }()
		}
		if err := r.eng.Pause(r.ctx); deleted != nil || !ok || err != nil {
			t.Fatalf("a Delete %v, a Pause %v, the revoked successor current, drained and unclaimed, then claimed if asked, %v: %v", deleted, err, ok, r.records())
		}
		held, fault := r.pauseAt(30*time.Second), func() *engine.Fault { s.mu.Lock(); defer s.mu.Unlock(); return s.fault }
		var want engine.Fault
		if earlier {
			s.faulted("an earlier step")
			want = *fault()
			r.await("the earlier fault held at its forwarding", func() bool { return r.has("held:fault") })
		}
		unpark()
		r.waitFor("the writer at its end, Done open", ended)
		r.await("a fault held at its forwarding", func() bool { return claimed || r.has("held:fault") })
		synctest.Wait()
		res := out.native.Result()
		if !earlier {
			want = engine.Fault{Reason: faultReason(res), Detail: errorText(res)}
		}
		s.mu.Lock()
		f, cleanup, n := s.fault, s.releaseErr, out.submitted
		s.mu.Unlock()
		if !held.paused || held.arms != 1 || held.stopped || held.fired || res == nil || (f == nil) != (claimed && !earlier) || f != nil && *f != want || earlier && (cleanup != nil || !errors.Is(out.native.CleanupResult(), failed)) || n != 0 || r.count(fmt.Sprintf("installed:%d", old)) != 1 {
			t.Fatalf("before the Play: the pause %+v, the fault %+v, the result %v, the cleanup %v (the sink's %v), %d frames submitted, %d installations; want one live 30 s arm, %+v (none for a claimed close alone), the sink's alone behind an earlier fault, none and one", held, f, res, cleanup, out.native.CleanupResult(), n, r.count(fmt.Sprintf("installed:%d", old)), want)
		}
		calls, before := r.calls.Load(), r.count("opener:")
		misses := r.playMisses(map[bool]string{false: "reported close", true: "claimed close"}[claimed], "earlier fault", r.answer("the Play", r.play()), failed, calls, before, 0, 30*time.Second, held)
		if !earlier && (!errors.Is(cleanup, engine.ErrReleaseUnconfirmed) || !errors.Is(cleanup, failed)) {
			misses = append(misses, fmt.Sprintf("before the Play releaseErr %v", cleanup))
		}
		r.closePanics.Store(notePanics)
		r.downChecked(want, failed, misses)
	}
	t.Run("play_after_reported_native_close", func(t *testing.T) {
		for _, earlier := range []bool{false, true} {
			t.Run(map[bool]string{false: "the_close_faults_first", true: "an_earlier_fault_stands"}[earlier], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { reported(t, earlier, false, false) })
			})
		}
	})
	t.Run("teardown_counts_a_reported_cleanup_once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { reported(t, false, true, false) })
	})
	// B1186: the Resume's own open of the successor between transports, dropped while it opened, its
	// close failing: the Play answers that cleanup before it touches the pause, whose arm stays (v 4).
	// Left selected, the open is refused at unpausedLocked beside an earlier fault (v 0; 1 with its
	// close's note panicking) or a release timer whose stop panics (2; 3 with the engine taking the
	// release during the open's close), then closed: the answer keeps that fault's words, the close's
	// cleanup in its chain.
	stale := func(t *testing.T, v int) {
		synctest.Test(t, func(t *testing.T) {
			r := newB782RigWith(t, nat)
			r.start(native)
			r.gDrained.Load().arm()
			r.k.Free()
			r.await("the predecessor drained, held", func() bool { return r.has("held:drained") })
			err := r.eng.Pause(r.ctx)
			held := r.pauseAt(time.Minute)
			r.gWaiting.Load().arm()
			r.gDrained.Load().open()
			r.await("the producer parked, the successor between", func() bool { return r.has("held:waiting") })
			synctest.Wait()
			s, old := r.session(), r.old.Load()
			between := func() *occ { s.mu.Lock(); defer s.mu.Unlock(); return s.between }()
			if err != nil || !held.paused || held.arms != 1 || held.stopped || held.fired || between == nil || uint64(between.id) != old {
				t.Fatalf("the Pause %v, %+v, the successor between %v: %v; want paused, one live release arm, the old successor", err, held, between != nil, r.records())
			}
			r.gOpened.Load().arm()
			r.gFault.Load().arm()
			r.gRel.Load().arm()
			calls, before := r.calls.Load(), r.count("opener:")
			played := r.play()
			r.await("the Resume's open of the successor, held at its note", func() bool { return r.has("held:opened") })
			pos := len(r.records())
			var deleted error
			if v == 4 {
				deleted = r.eng.Delete(r.ctx, r.ids[1])
				r.since(pos, "returned:", "")
			}
			dropped := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return between.dropped }()
			parked, unpark := r.k.ParkNextClose()
			r.parked = append(r.parked, unpark)
			failed := errors.New("b1186: the stale successor's close failed")
			r.k.FailNextClose(failed)
			want := engine.Fault{Reason: ReasonFailed, Detail: "player backend: the pause release timer's stop panicked; the bridge's log has why"}
			if r.timers.panicS.Store(v == 2 || v == 3); v < 2 {
				want.Detail = s.faulted("an earlier step").Error()
				r.await("the earlier fault held at its forwarding", func() bool { return r.has("held:fault") })
			}
			if r.closePanics.Store(v == 1); v == 3 {
				r.gFault.Load().open()
			}
			r.gOpened.Load().open()
			r.waitFor("the stale successor's close, parked", parked)
			if v == 3 {
				r.await("the release taken, its Release held", func() bool { return s.releaseTaken() && r.has("held:release") })
			}
			unpark()
			var answer error
			if v != 3 {
				answer = r.answer("the Play", played)
			}
			r.await("the backend Resume's answer", func() bool { return r.resumeErr.Load() != nil })
			synctest.Wait()
			s.mu.Lock()
			outs, handed, cleanup, closing, relStop := slices.Clone(s.outs), s.handed, s.releaseErr, s.closing, s.relStop
			s.mu.Unlock()
			var misses []string
			if v == 4 {
				misses = r.refused(answer, failed, calls, before, 1, time.Minute, held)
			} else {
				// The selected open's answer: the Play's, the backend's beneath the engine's words, or,
				// where the engine took the release first, the backend's own as it answered.
				got, words, prefix := answer, errors.Unwrap(answer), "selected open: Play"
				if v == 3 {
					got, prefix = *r.resumeErr.Load(), "selected open: backend Resume"
					words = got
				}
				what := []string{"earlier fault", "earlier fault", "timer-stop fault", "timer-stop fault"}[v]
				switch {
				case got == nil:
					misses = append(misses, prefix+" returned nil")
				case v != 3 && engine.ReasonOf(got) != engine.ReasonBackend:
					misses = append(misses, fmt.Sprintf("%s answered reason %q (%v)", prefix, engine.ReasonOf(got), got))
				case words == nil || words.Error() != want.Detail:
					misses = append(misses, prefix+" lost the selected text ("+got.Error()+")")
				case !errors.Is(got, engine.ErrReleaseUnconfirmed) || !errors.Is(got, failed):
					misses = append(misses, prefix+" returned "+what+" without cleanup ("+got.Error()+")")
				}
				if closing != 0 {
					misses = append(misses, fmt.Sprintf("selected open: s.closing %d at the answer", closing))
				}
			}
			// The pause stays as it was for the stale open; a selected one stops its arm on the earlier
			// fault's path and, on the panic's, forgets a stop attempted once before it marked the arm.
			p := r.pauseAt(time.Minute)
			kept := v == 4 && p == held || v < 4 && p.paused && p.seq == held.seq && p.arms == 1 && p.arm == held.arm && !p.fired && p.stopped == (v < 2) && relStop == nil
			i := slices.IndexFunc(outs, func(o *output) bool { return uint64(o.occurrence) == old && o.native != nil })
			if g := r.given(); deleted != nil || dropped != (v == 4) || i < 0 || outs[i].native.Position().Submitted != 0 || handed != nil || r.has(fmt.Sprintf("installed:%d", old)) || len(g) != 2 || g[1] != 0 || !errors.Is(cleanup, engine.ErrReleaseUnconfirmed) || !errors.Is(cleanup, failed) || r.calls.Load() != calls || r.count("opener:")-before != 1 || r.timers.stops.Load() != []int64{1, 1, 1, 1, 0}[v] || !kept {
				t.Fatalf("the Resume's open: deleted %v, dropped %v, opened %v, handed %v, bytes by open %v, cleanup %v, %d sink and %d opener calls, %d stops, the pause %+v after %+v (its stop forgotten %v): %v; want it dropped at v 4 alone, opened once, never handed, installed or written, the cleanup both errors", deleted, dropped, i >= 0, handed != nil, g, cleanup, r.calls.Load()-calls, r.count("opener:")-before, r.timers.stops.Load(), p, held, relStop == nil, r.records())
			}
			if v == 4 {
				res := outs[i].native.Result()
				want = engine.Fault{Reason: faultReason(res), Detail: errorText(res)}
			}
			r.downChecked(want, failed, misses)
		})
	}
	t.Run("play_after_stale_resume_close", func(t *testing.T) { stale(t, 4) })
	// B1186: stale's variants that keep the Resume's open selected.
	t.Run("selected_open_rollback", func(t *testing.T) {
		for v, c := range []string{"an_earlier_fault", "an_earlier_fault_its_close_note_panicking", "a_timer_stop_panic", "a_timer_stop_panic_the_release_during_the_close"} {
			t.Run(c, func(t *testing.T) { stale(t, v) })
		}
	})
	// bubbles runs f as each case of the row name, by its index, each in a synctest bubble (B1186).
	bubbles := func(name string, f func(t *testing.T, i int), cases ...string) {
		t.Run(name, func(t *testing.T) {
			for i, c := range cases {
				t.Run(c, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { f(t, i) }) })
			}
		})
	}
	// B1186: a Play while the producer's claimed close waits for its writer's end, Done open, with no
	// fault standing or an earlier one held at its forwarding.
	bubbles("play_during_a_claimed_close", func(t *testing.T, i int) { reported(t, i == 1, false, true) }, "no_standing_fault", "an_earlier_fault")
	// B1186: the reporter's first sample of the revoked successor's position, held in its step until
	// the writer has ended its failed close, then read or panicking: its fault forwarded with the cleanup.
	bubbles("reporter_reads_cleanup_after_its_sample", func(t *testing.T, panics int) {
		r, s, _, out, ok, deleted, failed, unpark, ended := revoked(t, &b1186Pos{panics: panics == 1})
		if deleted != nil || !ok {
			t.Fatalf("a Delete %v, the revoked successor current, drained and unclaimed %v: %v", deleted, ok, r.records())
		}
		r.gPos.Load().arm()
		r.ticks <- time.Time{}
		r.await("the reporter's first sample, held", func() bool { return r.has("held:position") })
		unpark()
		r.waitFor("the writer at its end", ended)
		r.gPos.Load().open()
		r.await("the fault held at its forwarding", func() bool { return r.has("held:fault") })
		rel, res := s.releaseResult(), out.native.Result()
		var misses []string
		if !errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, failed) {
			misses = append(misses, fmt.Sprintf("reporter forwarded the %s fault with releaseErr %v", []string{"close", "panic"}[panics], rel))
		}
		r.downChecked([]engine.Fault{{Reason: faultReason(res), Detail: errorText(res)}, {Reason: ReasonFailed, Detail: "player backend: the reporter panicked; the bridge's log has why"}}[panics], failed, misses)
	}, "close_fault", "panic_fault")
	// B1186: the reporter's sample of the unwritten native successor, its producer held at the
	// activation check, panics with the node's failed close recorded before it or only once the
	// producer has detached that sink: the reporter's recovery forwards its fault with that cleanup.
	bubbles("panic_then_detach_before_recovery", func(t *testing.T, late int) {
		r := newB782RigWith(t, nat)
		r.pos = &b1186Pos{panics: true}
		r.start(native)
		ended, end := r.k.ParkNextEnding()
		r.parked = append(r.parked, end)
		r.gAct.Load().arm()
		r.k.Free()
		r.await("the native successor's activation check, held", func() bool { return r.has("held:activating") })
		s, old := r.session(), r.old.Load()
		parked, unpark := r.k.ParkNextClose()
		r.parked = append(r.parked, unpark)
		failed := errors.New("b1186: the detached node's close failed")
		r.k.FailNextClose(failed)
		r.gFault.Load().arm()
		deleted := r.eng.Delete(r.ctx, r.ids[1])
		r.waitFor("the deleted successor's node close, parked", parked)
		err := r.eng.Pause(r.ctx)
		synctest.Wait()
		held := r.pauseAt(time.Minute)
		s.mu.Lock()
		o, out, closing, f, rel := s.find(engine.OccurrenceID(old)), s.cur, s.closing, s.fault, s.releaseErr
		ok := o != nil && o.claimed && out != nil && uint64(out.occurrence) == old && out.native != nil && out.drained && !out.closed
		s.mu.Unlock()
		if deleted != nil || err != nil || !ok || closing != 0 || f != nil || rel != nil || !held.paused || held.arms != 1 || held.stopped || held.fired {
			t.Fatalf("a Delete %v, a Pause %v: the successor claimed, current, drained and unclosed %v, closing %d, the fault %+v, releaseErr %v, the pause %+v: %v; want one live one-minute arm and nothing standing", deleted, err, ok, closing, f, rel, held, r.records())
		}
		recorded := func(when string) {
			unpark()
			r.waitFor("the writer at its end, Done open", ended)
			if c := out.native.CleanupResult(); !errors.Is(c, failed) {
				t.Fatalf("%s, the sink's cleanup %v; want the close's error", when, c)
			}
		}
		r.gTickStop.Load().arm()
		r.gPos.Load().arm()
		r.ticks <- time.Time{}
		r.await("the reporter's sample of the successor, held", func() bool { return r.has("held:position") })
		if late == 0 {
			recorded("before the panic")
		}
		r.gPos.Load().open()
		r.await("the reporter's tick stop, held as its panic unwinds", func() bool { return r.has("held:tickstop") })
		r.gAct.Load().open()
		synctest.Wait()
		if detached := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.cur == nil && out.closed && s.closing == 1 }(); !detached {
			t.Fatalf("the successor not detached with its close outstanding: %v", r.records())
		}
		if late == 1 {
			recorded("after the detach")
		}
		r.gTickStop.Load().open()
		r.await("the reporter's fault held at its forwarding", func() bool { return r.has("held:fault") })
		var misses []string
		if rel := s.releaseResult(); !errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, failed) {
			misses = append(misses, fmt.Sprintf("reporter forwarded the panic fault after detach with releaseErr %v", rel))
		}
		if answer := r.answer("the Play", r.play()); engine.ReasonOf(answer) != engine.ReasonBackend || !errors.Is(answer, engine.ErrReleaseUnconfirmed) || !errors.Is(answer, failed) {
			misses = append(misses, fmt.Sprintf("panic then detach: the Play answered %v (reason %q); want the backend's refusal with both errors", answer, engine.ReasonOf(answer)))
		}
		r.downChecked(engine.Fault{Reason: ReasonFailed, Detail: "player backend: the reporter panicked; the bridge's log has why"}, failed, misses)
	}, "cleanup_before_the_panic", "cleanup_after_the_detach")
	// B1186 beside B1228 and B1233: the old successor's native sink adopted into pause A, its decision
	// held, a Play waiting on it and pause B parked behind that Play; B moves the sink's due to B's, and
	// its close failing there, a Play answers.
	bubbles("close_failed_at_a_later_pauses_due", func(t *testing.T, _ int) {
		r, starved := newB782RigWith(t, nat), func(v alsapcm.KernelView) bool { return v.Starved }
		r.start(native)
		r.gOpened.Load().arm()
		r.k.Free()
		r.await("the old successor's open, held at its note", func() bool { return r.has("held:opened") })
		errA := r.eng.Pause(r.ctx)
		r.k.Hold()
		r.gAct.Load().arm()
		r.gOpened.Load().open()
		r.await("the sink's decision, held", func() bool { return r.has("held:activating") })
		r.k.AdvanceUnwatched(10 * time.Second)
		played := r.play()
		r.await("the Play waiting on the decision", func() bool { return r.has(fmt.Sprintf("native:waiting:%d", r.old.Load())) })
		paused := make(chan error, 1)
		r.async("pause", func() error { err := r.eng.Pause(r.ctx); paused <- err; return err })
		failed := errors.New("b1186: the node's close at B's due failed")
		r.k.FailNextClose(failed)
		r.gFault.Load().arm()
		r.gWrite.Load().arm()
		r.gAct.Load().open()
		if err := r.playRest(played); err != nil {
			t.Fatalf("the Play waiting on the decision: %v", err)
		}
		errB := r.answer("pause B", paused)
		r.k.Grant(25 * time.Second)
		r.k.Await(t, "the sink's writer holding B past A's due", starved)
		kv := r.k.View()
		r.k.Grant(5 * time.Second)
		r.k.Await(t, "the node's close at B's due", func(v alsapcm.KernelView) bool { return !v.Open })
		if errA != nil || errB != nil || !kv.Open || kv.Closes != 1 {
			t.Fatalf("pauses A %v and B %v; past A's due the node open %v after %d closes; want it open, the predecessor's closed alone", errA, errB, kv.Open, kv.Closes)
		}
		if synctest.Wait(); !r.has("held:fault") {
			r.ticks <- time.Time{}
		}
		r.await("the sink's fault held at its forwarding", func() bool { return r.has("held:fault") })
		s, calls, before, held := r.session(), r.calls.Load(), r.count("opener:"), r.pauseAt(time.Minute)
		misses := r.refused(r.answer("the Play", r.play()), failed, calls, before, 0, time.Minute, held)
		res := func() error { s.mu.Lock(); defer s.mu.Unlock(); return s.cur.native.Result() }()
		r.downChecked(engine.Fault{Reason: faultReason(res), Detail: errorText(res)}, failed, misses)
	}, "after_As_stamp")
	// B1186: two outputs' cleanups, A's, B's and A's again, each joined once under the session's lock.
	t.Run("cleanup_counts_each_output_once", func(t *testing.T) {
		s, a, b, ea, eb := &session{}, &output{}, &output{}, errors.New("b1186: A's close failed"), errors.New("b1186: B's close failed")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.cleanedLocked(a, ea)
		s.cleanedLocked(b, eb)
		s.cleanedLocked(a, ea)
		if rel := s.releaseErr; !errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, ea) || !errors.Is(rel, eb) || strings.Count(rel.Error(), ea.Error()) != 1 || strings.Count(rel.Error(), eb.Error()) != 1 {
			t.Fatalf("the release after A, B and A again: %v; want both, each once", rel)
		}
	})
	// Stop's answer check takes a Resume's answer for the release only where
	// it is the release: errReleased's words alone are not.
	t.Run("stops_answer_check_tells_the_release_by_identity", func(t *testing.T) {
		impostor := errors.New(errReleased.Error())
		if impostor.Error() != errReleased.Error() || errors.Is(impostor, errReleased) {
			t.Fatalf("%v: want errReleased's words and not errReleased", impostor)
		}
		for _, c := range []struct {
			err  error
			want bool
		}{{errReleased, true}, {fmt.Errorf("resume:%w", errReleased), true}, {impostor, false}, {fmt.Errorf("resume: %w", errReleased), true}} {
			if got := b782Released(c.err); got != c.want {
				t.Fatalf("Stop's answer check on %q (%T): %v; want %v", c.err, c.err, got, c.want)
			}
		}
	})
	// C and D: a producer's own native open held at its node's check.
	heldAdmission := func(t *testing.T) *b782Rig {
		t.Helper()
		r := newB782Rig(t, dsdstate.ModeAuto, b782Alts(true, 44100, 88200, 176400), 2, 32, 10, 52)
		r.start(native)
		r.checkHold.Store(true)
		r.gCheck.Load().arm()
		r.k.Free()
		r.await("the successor's check after open, held", func() bool { return r.has("held:check") })
		s := r.session()
		s.mu.Lock()
		o := s.find(engine.OccurrenceID(r.old.Load()))
		ok := s.cur == nil && s.between == nil && o != nil && o.claimed && s.closing == 1
		s.mu.Unlock()
		if !ok {
			t.Fatalf("the producer's own open, held at its check: %v", r.records())
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		if paused, empty := r.pauseState(); !paused || !empty || len(r.timers.at(time.Minute)) != 1 {
			t.Fatalf("the Pause beside the held open: paused %v, empty %v, %d releases armed", paused, empty, len(r.timers.at(time.Minute)))
		}
		return r
	}
	refused := func(t *testing.T, r *b782Rig) {
		t.Helper()
		v := "refuse"
		r.checkVerdict.Store(&v)
		r.k.FailNextClose(errors.New("b782: the refused node's close failed"))
	}
	// unanswered reads, under the session's lock, the pause and its release
	// timer as an answered Play left them.
	unanswered := func(t *testing.T, r *b782Rig, err error, opens, resumes int, what string) {
		t.Helper()
		paused, _ := r.pauseState()
		stopped := r.timers.stopped(r.timers.at(time.Minute)[0])
		if err == nil || !errors.Is(err, engine.ErrReleaseUnconfirmed) || engine.ReasonOf(err) != engine.ReasonBackend || !paused || stopped ||
			r.count("opener:") != opens || r.count("cmd:") != resumes {
			t.Fatalf("%s: %v (reason %q), paused %v, its release timer stopped %v, %d opener calls after %d, %d sink commands after %d; want the unconfirmed release refused as the backend's, the pause and its timer intact", what, err, engine.ReasonOf(err), paused, stopped, r.count("opener:"), opens, r.count("cmd:"), resumes)
		}
	}
	t.Run("an_empty_look_beside_a_refused_open_before_its_fault", func(t *testing.T) {
		r := heldAdmission(t)
		r.gLook.Load().arm()
		played := r.play()
		r.await("the Resume held at its look", func() bool { return r.has("held:looked") })
		refused(t, r)
		r.gClassify.Load().arm()
		r.gCheck.Load().open()
		r.await("the refused open's classification, held", func() bool { return r.has("held:classify") })
		s := r.session()
		s.mu.Lock()
		cleanup, fault := s.releaseErr, s.fault
		s.mu.Unlock()
		if !errors.Is(cleanup, engine.ErrReleaseUnconfirmed) || fault != nil {
			t.Fatalf("at the classification: cleanup %v, fault %+v; want the cleanup recorded, no fault", cleanup, fault)
		}
		opens, cmds := r.count("opener:"), r.count("cmd:")
		r.gLook.Load().open()
		err := r.answer("the Play", played)
		unanswered(t, r, err, opens, cmds, "a Play whose look met a refused open before its fault")
		r.gClassify.Load().open()
	})
	t.Run("an_empty_look_after_a_refused_open_faulted", func(t *testing.T) {
		r := heldAdmission(t)
		r.gLook.Load().arm()
		played := r.play()
		r.await("the Resume held at its look", func() bool { return r.has("held:looked") })
		refused(t, r)
		r.gFault.Load().arm()
		r.gCheck.Load().open()
		r.await("the refused open's fault, its delivery held", func() bool { return r.has("held:fault") })
		opens, cmds := r.count("opener:"), r.count("cmd:")
		r.gLook.Load().open()
		err := r.answer("the Play", played)
		unanswered(t, r, err, opens, cmds, "a Play whose look met a refused open's fault")
	})
	t.Run("a_fresh_play_after_a_refused_open_faulted", func(t *testing.T) {
		r := heldAdmission(t)
		refused(t, r)
		r.gFault.Load().arm()
		r.gCheck.Load().open()
		r.await("the refused open's fault, its delivery held", func() bool { return r.has("held:fault") })
		opens, cmds := r.count("opener:"), r.count("cmd:")
		err := r.answer("the fresh Play", r.play())
		unanswered(t, r, err, opens, cmds, "a fresh Play after a refused open's fault")
	})
	t.Run("an_empty_look_after_a_stop_took_the_release", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.start(converted(176400))
		r.gSinkRet.Load().arm()
		r.k.Free()
		r.await("the successor's open, held inside openOutput", func() bool { return r.has("held:sinkret") })
		r.k.Hold()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		n, arm, stopped, fired := r.timers.state(time.Minute)
		if n != 1 || stopped || fired {
			t.Fatalf("the Pause's release: %d arms of a minute, the first stopped %v, fired %v; want one, live", n, stopped, fired)
		}
		r.gLook.Load().arm()
		r.async("play", func() error { return r.eng.Play(r.ctx) })
		r.await("the Resume held at its look", func() bool { return r.has("held:looked") })
		r.gRel.Load().arm()
		r.async("stop", func() error { return r.eng.Stop(r.ctx) })
		s := r.session()
		r.await("the Stop's release taken, its backend call held", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.releaseTaken() && !s.releasing && r.has("held:release")
		})
		opens, cmds := r.count("opener:"), r.count("cmd:")
		r.gLook.Load().open()
		r.await("the backend's Resume answer", func() bool { return r.resumeErr.Load() != nil })
		// Its Release still held: the answer as the backend gave it, and the
		// pause, its release and the counts as the look left them.
		err := *r.resumeErr.Load()
		paused, _ := r.pauseState()
		m, a, stopped, fired := r.timers.state(time.Minute)
		if !paused || r.count("opener:") != opens || r.count("cmd:") != cmds || m != 1 || a != arm || stopped || fired {
			t.Fatalf("a Resume whose look a Stop's release overtook: %v (released %v), paused %v, %d opener calls after %d, %d sink commands after %d, %d arms of a minute, the Pause's %v, stopped %v, fired %v; want the pause and its release intact", err, b782Released(err), paused, r.count("opener:"), opens, r.count("cmd:"), cmds, m, a == arm, stopped, fired)
		}
		if !b782Released(err) {
			t.Fatalf("a Resume whose look a Stop's release overtook answered %v (%T); want its release", err, err)
		}
		r.gRel.Load().open()
		r.gSinkRet.Load().open()
		r.await("the Stop's answer and the Play's", func() bool { return r.has("stop:<nil>") && r.has("play:") })
	})
	t.Run("a_clean_opener_panic_holds_its_claim_to_its_fault", func(t *testing.T) {
		r := heldAdmission(t)
		r.timers.fire(r.timers.at(time.Minute)[0])
		r.step()
		s := r.session()
		old := r.old.Load()
		sid := r.sess.Load()
		s.mu.Lock()
		o := s.find(engine.OccurrenceID(old))
		due := s.paused && s.relFired && s.cur == nil && o.claimed && s.closing == 1
		s.mu.Unlock()
		if !due || r.count(fmt.Sprintf("devreleased:%d:", sid)) != 0 {
			t.Fatalf("the due empty pause beside the held open: due and claimed %v, %d releases; want due, claimed, none", due, r.count(fmt.Sprintf("devreleased:%d:", sid)))
		}
		r.gFault.Load().arm()
		r.gClassify.Load().arm()
		closes, opens := r.k.View().Closes, len(r.given())
		v := "panic"
		r.checkVerdict.Store(&v)
		r.gCheck.Load().open()
		r.await("the panicked open's classification, held", func() bool { return r.has("held:classify") })
		var openErr error
		if e := r.openErr.Load(); e != nil {
			openErr = *e
		}
		s.mu.Lock()
		claimed, closing, fault, cleanup := o.claimed, s.closing, s.fault, s.releaseErr
		s.mu.Unlock()
		if g := r.given(); !errors.Is(openErr, alsapcm.ErrPanicked) || alsapcm.ReasonOf(openErr) != alsapcm.ReasonPanicked || cleanup != nil ||
			r.k.View().Closes != closes+1 || r.k.View().Open || len(g) != opens || g[len(g)-1] != 0 {
			t.Fatalf("the open's panic: %v, cleanup %v, %d closes after %d, node open %v, bytes by open %v; want one clean close of the panicked open, given nothing", openErr, cleanup, r.k.View().Closes, closes, r.k.View().Open, g)
		}
		r.step()
		if n := r.count(fmt.Sprintf("devreleased:%d:", sid)); !claimed || closing != 1 || fault != nil || n != 0 {
			t.Fatalf("with the panicked open's classification held: claimed %v, closing %d, fault %+v, %d releases; want the claim held to the fault, none released", claimed, closing, fault, n)
		}
		r.gClassify.Load().open()
		r.await("the panic's fault, its delivery held", func() bool { return r.has("held:fault") })
		r.producerDone()
		s.mu.Lock()
		closing, claimed, fault = s.closing, o.claimed, s.fault
		s.mu.Unlock()
		if closing != 0 || claimed || fault == nil || fault.Reason != ReasonFailed || r.count(fmt.Sprintf("devreleased:%d:", sid)) != 0 {
			t.Fatalf("at the producer's exit: closing %d, claimed %v, fault %+v, %d releases; want the claim let go behind the panic's fault, none released", closing, claimed, fault, r.count(fmt.Sprintf("devreleased:%d:", sid)))
		}
		r.gFault.Load().open()
		r.await("the owner's fault", func() bool {
			f := r.eng.Snapshot().Faults()
			return len(f) == 1 && f[0].Reason == ReasonFailed
		})
	})
	t.Run("a_due_clean_empty_pause_delivers_once", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeAuto, b782Alts(true, 44100, 88200, 176400), 2, 32, 10, 52)
		r.start(native)
		r.gDrained.Load().arm()
		r.k.Free()
		r.await("the predecessor drained", func() bool { return r.has("held:drained") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.gDrained.Load().open()
		r.awaitState("the old successor waiting, paused, between transports", func(s *session) bool {
			return s.cur == nil && s.paused && s.between != nil && uint64(s.between.id) == r.old.Load() && s.closing == 0
		})
		r.timers.fire(r.timers.at(time.Minute)[0])
		r.step()
		r.step()
		if n := r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())); n != 1 {
			t.Fatalf("a due clean empty pause: %d releases; want one", n)
		}
	})
	t.Run("pause_due_before_the_detach", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeConvert, full)
		r.contest(converted(176400), retarget, converted(88200))
		r.k.Hold()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.now.Store(int64(time.Minute + time.Second))
		entered, unpark := r.k.ParkNextClose()
		r.parked = append(r.parked, unpark)
		r.gAct.Load().open()
		r.waitFor("the old node's close, parked", entered)
		r.step()
		if n := r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())); n != 0 {
			t.Fatalf("%d releases reported with the old node's close parked", n)
		}
		unpark()
		r.await("the old node closed", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) })
		r.step()
		if fresh, n := len(r.timers.at(time.Minute)), r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())); fresh != 0 || n != 1 {
			t.Fatalf("detached past the pause's due instant: %d fresh arms, %d releases once the close ended; want none and one", fresh, n)
		}
		r.gPub.Load().open()
	})
	// B1234: an adopted native sink's own release reported and confirmed with
	// its installation held before its current occurrence reaches the owner:
	// the installation keeps the release, which stays confirmed past the
	// deadline, no second one forwarded.
	t.Run("release_before_current_occurrence", func(t *testing.T) {
		r := newB782Rig(t, dsdstate.ModeNative, b782Alts(true, 44100, 88200, 176400), 2, 32, 10, 52)
		r.start(native)
		heard := r.session().chain[0].id
		r.gOpened.Load().arm()
		r.k.Free()
		r.await("the old open, held", func() bool { return r.has("held:opened") })
		r.k.Hold()
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		origin := r.pauseOrigin()
		r.gInst.Load().arm()
		r.gOpened.Load().open()
		r.await("the installation, held before its current occurrence", func() bool { return r.has("held:inst") })
		r.k.Grant(31 * time.Second)
		r.k.Await(t, "the adopted node's own release", func(v alsapcm.KernelView) bool { return !v.Open })
		r.step()
		r.await("the owner's acceptance", func() bool { return r.releaseReady(origin) })
		r.gInst.Load().open()
		r.await("the current occurrence forwarded", func() bool { return r.has(fmt.Sprintf("current:%d:true", r.old.Load())) })
		r.barrier(heard)
		if sn := r.eng.Snapshot(); !sn.DeviceReleased() {
			t.Fatalf("installation lost the adopted sink's confirmed release: %v, %d owner deadlines at 32 s: %v", sn.State(), len(r.clock.live(30*time.Second+engine.ReleaseTimeout)), r.records())
		}
		for _, a := range r.clock.live(30*time.Second + engine.ReleaseTimeout) {
			a.f()
		}
		r.step()
		r.barrier(heard)
		sn := r.eng.Snapshot()
		if _, unconfirmed := sn.ReleaseUnconfirmed(); unconfirmed || !sn.DeviceReleased() || r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())) != 1 {
			t.Fatalf("past the deadline: unconfirmed %v, released %v, records %v; want the one release, confirmed", unconfirmed, sn.DeviceReleased(), r.records())
		}
	})
	// B1233: b, p's native successor, adopted into pause A with the kernel
	// held, its decision held at gAct or, deciding, at gDeciding, gInst armed
	// where inst; and the sink calls made since b's open was held.
	plain := b782Opts{mode: dsdstate.ModeAuto, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}}
	adopted := func(t *testing.T, opts b782Opts, deciding, inst bool) (*b782Rig, int64) {
		t.Helper()
		r := newB782RigWith(t, opts)
		t.Cleanup(r.k.Free)
		r.start(native)
		r.gOpened.Load().arm()
		r.k.Free()
		r.await("b's open, held at its note", func() bool { return r.has("held:opened") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Hold()
		g, held := &r.gAct, "held:activating"
		if deciding {
			g, held = &r.gDeciding, "held:deciding"
		}
		g.Load().arm()
		if inst {
			r.gInst.Load().arm()
		}
		c0 := r.calls.Load()
		r.gOpened.Load().open()
		r.await("b's decision, held", func() bool { return r.has(held) })
		return r, r.calls.Load() - c0
	}
	// waits is leaf 1's start: a Play beside b's decision held at gAct waits on
	// it, b given no byte; leaf 1 (inst) also wants no sink call aligning b.
	waits := func(t *testing.T, inst bool) (*b782Rig, <-chan error) {
		t.Helper()
		r, calls := adopted(t, plain, false, inst)
		played := r.play()
		first, answered := r.firstOf(0), "nothing"
		if len(played) > 0 {
			answered = fmt.Sprint(<-played)
		}
		if g := bGiven(r.k.View()); first != "waiting" || g != 0 || inst && calls != 0 || answered != "nothing" {
			t.Fatalf("a Play while b's decision was held: %s, b given %d bytes, %d sink calls at the adoption, the Play answered %s; want no byte, no call, the Play waiting", first, g, calls, answered)
		}
		return r, played
	}
	t.Run("a_play_while_the_decision_is_held", func(t *testing.T) {
		r, played := waits(t, true)
		old := r.old.Load()
		r.gWrite.Load().arm() // b's producer held: no drain of b's meets the Play's prefill
		r.gAct.Load().open()
		r.await("b's installation, held", func() bool { return r.has("held:inst") })
		s := r.session()
		s.mu.Lock()
		undecided := s.cur != nil && uint64(s.cur.occurrence) == old && s.cur.undecided && !signalled(s.cur.decided)
		s.mu.Unlock()
		if !undecided {
			t.Fatalf("b's installation held: b current, undecided and its decided open %v; want all three", undecided)
		}
		if r.has(fmt.Sprintf("native:resume:%d", old)) || bGiven(r.k.View()) != 0 || len(played) > 0 {
			t.Fatalf("b's installation held: records %v, b given %d bytes, the Play answered %v; want no resume, no byte, the Play waiting", r.records(), bGiven(r.k.View()), len(played) > 0)
		}
		r.gInst.Load().open()
		if err := r.playRest(played); err != nil {
			t.Fatalf("the Play once b was installed: %v", err)
		}
		s.mu.Lock()
		cur := s.cur != nil && uint64(s.cur.occurrence) == old
		s.mu.Unlock()
		rec, sn := r.records(), r.eng.Snapshot()
		i, j := slices.Index(rec, fmt.Sprintf("current:%d:true", old)), slices.Index(rec, fmt.Sprintf("native:resume:%d", old))
		if r.count(fmt.Sprintf("installed:%d", old)) != 1 || sn.State() != engine.Playing || bGiven(r.k.View()) == 0 || !slices.Equal(r.steps(), []string{"resume"}) || !cur || i < 0 || j < i || len(sn.Faults()) != 0 {
			t.Fatalf("the Play once b was installed: %v, b given %d bytes, b's steps %v, b current %v, faults %+v, records %v; want b installed once, playing, given bytes, one activation, the Play's, after its current occurrence, no fault", sn.State(), bGiven(r.k.View()), r.steps(), cur, sn.Faults(), rec)
		}
		// b's decision's step comes before its first activation, which comes (B1333).
		act, res := fmt.Sprintf("native:activate:%d", old), fmt.Sprintf("native:resume:%d", old)
		if d, a := slices.Index(rec, fmt.Sprintf("native:deciding:%d", old)), slices.IndexFunc(rec, func(x string) bool { return x == act || x == res }); d < 0 || a < d {
			t.Fatalf("b's decision's step at %d, its first activation at %d: %v; want an activation, after the decision", d, a, rec)
		}
	})
	t.Run("a_release_while_a_play_waits_on_the_decision", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := waits(t, false)
			// The bubble quiescent, the Play's Resume waits: b has no step, no byte (B1333).
			if synctest.Wait(); len(r.steps()) != 0 || bGiven(r.k.View()) != 0 {
				t.Fatalf("a Play waiting on b's decision, the bubble quiescent: b's steps %v, b given %d bytes; want none", r.steps(), bGiven(r.k.View()))
			}
			r.async("stop", func() error { return r.eng.Stop(r.ctx) })
			r.await("the backend's Resume answered", func() bool { return r.resumeErr.Load() != nil })
			if err := *r.resumeErr.Load(); !b782Released(err) || bGiven(r.k.View()) != 0 {
				t.Fatalf("a Stop while a Play waits on b's decision: the backend's Resume answered %v, b given %d bytes; want its release, no byte", err, bGiven(r.k.View()))
			}
			r.gAct.Load().open()
			r.await("the Stop's answer", func() bool { return r.has("stop:") })
			if !r.has("stop:<nil>") || bGiven(r.k.View()) != 0 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
				t.Fatalf("the Stop past b's decision: b given %d bytes, records %v; want the Stop's nil, no byte, b installed nowhere", bGiven(r.k.View()), r.records())
			}
		})
	})
	t.Run("a_panic_while_a_play_waits_on_the_decision", func(t *testing.T) {
		r, _ := waits(t, false)
		r.gFault.Load().arm()
		r.actPanics.Store(true)
		r.gAct.Load().open()
		r.await("the backend's Resume answered", func() bool { return r.resumeErr.Load() != nil })
		const want = "player backend: the producer panicked; the bridge's log has why"
		if err := *r.resumeErr.Load(); err == nil || err.Error() != want || bGiven(r.k.View()) != 0 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
			t.Fatalf("a panic at b's decision, a Play waiting: the backend's Resume answered %v, b given %d bytes, records %v; want %q, no byte, b installed nowhere", err, bGiven(r.k.View()), r.records(), want)
		}
		r.gFault.Load().open()
	})
	t.Run("a_pause_while_the_decision_is_held", func(t *testing.T) {
		r := newB782RigWith(t, plain)
		t.Cleanup(r.k.Free)
		r.start(native)
		r.gAct.Load().arm()
		r.k.Free()
		r.await("b's decision, held, the session playing", func() bool { return r.has("held:activating") })
		r.k.Hold()
		s, b := r.session(), r.bOut().native
		read := func() string {
			s.mu.Lock()
			defer s.mu.Unlock()
			return fmt.Sprint(s.paused, s.pauseSeq, s.pauseOrigin)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if was, err := read(), s.pause(ctx); err == nil || read() != was || b.Position().Paused {
			t.Fatalf("a cancelled pause at b's decision: %v, the pause %s after %s, b paused %v; want its error, nothing changed", err, read(), was, b.Position().Paused)
		}
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.await("paused", func() bool { return r.eng.Snapshot().State() == engine.Paused })
		r.gWrite.Load().arm()
		r.gInst.Load().arm()
		r.gAct.Load().open()
		r.await("b's installation, held", func() bool { return r.has("held:inst") })
		out := r.bOut()
		s.mu.Lock()
		held := s.cur == out && out.undecided && !signalled(out.decided) && s.paused
		s.mu.Unlock()
		if !held || !b.Position().Paused || len(r.steps()) != 0 || bGiven(r.k.View()) != 0 {
			t.Fatalf("b's installation held: b current, undecided, its decided open and the session paused %v, b paused %v, steps %v, b given %d bytes; want all, paused, no step, no byte", held, b.Position().Paused, r.steps(), bGiven(r.k.View()))
		}
		r.gInst.Load().open()
		r.await("b installed", func() bool { return r.has(fmt.Sprintf("installed:%d", r.old.Load())) })
		if p := b.Position(); len(r.eng.Snapshot().Faults()) != 0 || !p.Paused || p.Released || bGiven(r.k.View()) != 0 || len(r.steps()) != 0 {
			t.Fatalf("b installed in the pause: faults %+v, b paused %v and released %v, given %d bytes, steps %v; want no fault, b paused, unreleased, given nothing, no step", r.eng.Snapshot().Faults(), p.Paused, p.Released, bGiven(r.k.View()), r.steps())
		}
		if err := r.playRest(r.play()); err != nil || r.eng.Snapshot().State() != engine.Playing || bGiven(r.k.View()) == 0 {
			t.Fatalf("the Play past the pause: %v, %v, b given %d bytes; want playing, b given bytes", err, r.eng.Snapshot().State(), bGiven(r.k.View()))
		}
	})
	// The pins of PR 2's window: a Pause while b's activation check holds, the
	// check answering verdict (the real one for ""), a Play at its answer.
	refusedActivation := func(t *testing.T, verdict, words string) {
		r := newB782RigWith(t, plain)
		t.Cleanup(r.k.Free)
		r.start(native)
		r.checkHold.Store(true)
		r.gOpened.Load().arm()
		r.k.Free()
		r.await("b's open, its check passed, held at its note", func() bool { return r.has("held:opened") })
		r.k.Hold()
		r.gCheck.Load().arm()
		r.gOpened.Load().open()
		r.await("b's activation check, held", func() bool { return r.has("held:check") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.await("paused", func() bool { return r.eng.Snapshot().State() == engine.Paused })
		if verdict != "" {
			r.checkVerdict.Store(&verdict)
		}
		r.gAnswered.Load().arm()
		r.gCheck.Load().open()
		r.await("the activation's answer, held", func() bool { return r.has("held:answered") })
		r.checkVerdict.Store(nil)
		if err := r.playRest(r.play()); err != nil || bGiven(r.k.View()) == 0 {
			t.Fatalf("a Play at the activation's answer: %v, b given %d bytes; want nil, b given bytes", err, bGiven(r.k.View()))
		}
		r.gAnswered.Load().open()
		r.await("the owner's fault", func() bool { return len(r.eng.Snapshot().Faults()) > 0 })
		if f := r.eng.Snapshot().Faults(); len(f) != 1 || !strings.Contains(f[0].Detail, "the device could not be opened for the next transport") || !strings.Contains(f[0].Detail, words) {
			t.Fatalf("faults %+v; want one, the next transport's open naming %q", f, words)
		}
	}
	t.Run("a_play_after_a_refused_activation_check_is_unchanged", func(t *testing.T) { refusedActivation(t, "refuse", "b782: the node's check refused it") })
	t.Run("a_play_before_a_fenced_answer_is_read_is_unchanged", func(t *testing.T) { refusedActivation(t, "", "native activation fenced") })
	// B1265: a Pause cuts b's first prefill at its node's full buffer, the
	// activation's answer held; and the record of b's installation.
	cutAtAnswer := func(t *testing.T, prefill time.Duration) (r *b782Rig, installed string) {
		t.Helper()
		r = newB782RigWith(t, plain)
		t.Cleanup(r.k.Free)
		r.prefill = prefill
		r.start(native)
		r.gOpened.Load().arm()
		r.gAnswered.Load().arm()
		r.k.Free()
		r.await("b's open, held at its note", func() bool { return r.has("held:opened") })
		r.k.Hold()
		r.gOpened.Load().open()
		r.k.Await(t, "b's first prefill waiting for room", func(v alsapcm.KernelView) bool { return v.Opens == 2 && runningAndStarved(v) })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.await("the cut activation's answer, held", func() bool { return r.has("held:answered") })
		return r, fmt.Sprintf("installed:%d", r.old.Load())
	}
	t.Run("a_play_with_a_long_prefill_unpaid", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, installed := cutAtAnswer(t, alsapcm.MaxDSDPrefill)
			r.gAnswered.Load().open()
			r.await("b installed, or a fault", func() bool { return r.has(installed) || len(r.eng.Snapshot().Faults()) > 0 })
			if f := r.eng.Snapshot().Faults(); len(f) != 0 {
				t.Fatalf("b's cut activation, answered: installed %v, faults %+v; want b installed, no fault", r.has(installed), f)
			}
			played := r.play()
			if synctest.Wait(); len(played) == 0 { // it waits on a DAC that plays nothing: its call's deadline passes
				for _, a := range r.clock.live(engine.CallTimeout) {
					a.f()
				}
			}
			const second, whole = 88200, 5 * 88200 // b's frames
			err, sn, given := r.answer("the Play", played), r.eng.Snapshot(), bGiven(r.k.View())/8
			if err != nil || sn.State() != engine.Playing || len(sn.Faults()) != 0 || whole-given <= 2*second {
				t.Fatalf("a Play with %d of the prefill's %d frames given, the DAC playing nothing: %v, %v, faults %+v; want nil, playing, over 2 s of it unpaid", given, whole, err, sn.State(), sn.Faults())
			}
			r.k.Free()
			r.await("the queue played out", func() bool { return r.eng.Snapshot().State() == engine.Stopped })
			left, right := dsdPattern(t)
			got, want := r.k.Given()[r.k.View().OpenAt[1]:], append(bytes.Repeat([]byte{0x69}, 8*whole), nativeWords(left, right, 106304, second/10)...)
			if f := r.eng.Snapshot().Faults(); !bytes.Equal(got, want) || r.count(installed) != 1 || len(f) != 0 {
				t.Fatalf("b's run: %d bytes, installed %d times, faults %+v; want its whole prefill, its bits and its tail, %d bytes, once, no fault", len(got), r.count(installed), f, len(want))
			}
		})
	})
	t.Run("a_delete_at_a_cut_prefills_answer", func(t *testing.T) {
		r, installed := cutAtAnswer(t, 0)
		r.async("delete", func() error { return r.eng.Delete(r.ctx, r.ids[1]) })
		r.k.Await(t, "b's node closed by its drop", func(v alsapcm.KernelView) bool { return !v.Open })
		r.gAnswered.Load().open()
		r.await("b closed or installed", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) || r.has(installed) })
		if f := r.eng.Snapshot().Faults(); r.has(installed) || len(f) != 0 {
			t.Fatalf("b dropped at its cut activation's answer: faults %+v, records %v; want it closed, installed nowhere, no fault", f, r.records())
		}
		r.await("the delete's answer", func() bool { return r.has("delete:<nil>") })
		// Nothing is left to play: the pause ends as a stop.
		r.await("the queue stopped", func() bool { return r.eng.Snapshot().State() == engine.Stopped })
	})
	t.Run("a_track_change_at_a_cut_prefills_answer", func(t *testing.T) {
		r, installed := cutAtAnswer(t, 0)
		if err := r.answer("the Play", r.play()); err != nil {
			t.Fatalf("a Play at the cut activation's answer: %v; want nil", err)
		}
		before := r.k.View().Drains
		// The rig's backend passes the engine's own releases on as immediate ones.
		change := engine.ReleaseRequest{Token: engine.ReleaseToken{Session: engine.SessionID(r.sess.Load()), Generation: 1}, Mode: engine.ReleaseTrackChange}
		s := r.session()
		r.async("changed", func() error { return r.b.ReleaseNative(r.ctx, change) })
		select {
		case <-s.ctx.Done(): // the release has begun on every sink
		case <-time.After(alsapcm.Watchdog()):
			t.Fatalf("the track change's release did not begin: %v", r.records())
		}
		r.gAnswered.Load().open()
		r.await("the refused answer", func() bool { return r.has("fenced:activate") })
		r.k.Free()
		r.await("b closed", func() bool { return r.has(fmt.Sprintf("closed:%d", r.old.Load())) })
		if f := r.eng.Snapshot().Faults(); r.k.View().Drains != before+1 || r.has(installed) || len(f) != 0 {
			t.Fatalf("a track change at b's cut activation's answer: %d drains since, installed %v, faults %+v; want its tail drained once, installed nowhere, no fault", r.k.View().Drains-before, r.has(installed), f)
		}
	})
	t.Run("a_set_published_at_a_cut_prefills_answer", func(t *testing.T) {
		r, installed := cutAtAnswer(t, 0)
		r.gPub.Load().arm()
		r.box.set(b782Alts(false, 44100, 88200))
		r.async("refreshed", func() error { r.b.RefreshDSD(true); return nil })
		r.await("the set published, its judgement held", func() bool { return r.has("held:published") })
		r.gAnswered.Load().open()
		r.await("b's wait for its judgement, its installation or a fault", func() bool {
			return r.has(fmt.Sprintf("unjudged:%d", r.old.Load())) || r.has(installed) || len(r.eng.Snapshot().Faults()) > 0
		})
		if f := r.eng.Snapshot().Faults(); r.has(installed) || len(f) != 0 {
			t.Fatalf("a set published at b's cut activation's answer: installed %v, faults %+v; want b waiting for its judgement, installed nowhere, no fault", r.has(installed), f)
		}
		r.gPub.Load().open()
		r.await("b handed off again", func() bool { return r.has(fmt.Sprintf("replan:%d", r.old.Load())) })
	})
	t.Run("a_replan_between_the_checks_and_the_decision", func(t *testing.T) {
		r, _ := adopted(t, plain, true, false)
		r.gPrep.Load().arm()
		r.box.set(b782Alts(false, 44100, 88200))
		r.b.RefreshDSD(true)
		old := r.old.Load()
		r.await("b handed off again, its replacement's Prepare held", func() bool { return r.has(fmt.Sprintf("replan:%d", old)) && r.has("held:prepare") })
		s := r.session()
		s.mu.Lock()
		o := s.find(engine.OccurrenceID(old))
		ok := s.cur != nil && uint64(s.cur.occurrence) == old && o != nil && o.stale && s.cur.drained && !o.dropped
		s.mu.Unlock()
		if !ok {
			t.Fatalf("the re-plan at b's decision: %v; want b current, stale and drained, not dropped", r.records())
		}
		r.gDeciding.Load().open()
		closed, installed := fmt.Sprintf("closed:%d", old), fmt.Sprintf("installed:%d", old)
		r.await("b closed or installed", func() bool { return r.has(closed) || r.has(installed) })
		if r.has(installed) || bGiven(r.k.View()) != 0 {
			t.Fatalf("b re-planned before its decision: given %d bytes, records %v; want it closed unwritten, installed nowhere", bGiven(r.k.View()), r.records())
		}
		r.gPrep.Load().open()
		r.await("the replacement prepared, or a fault", func() bool {
			f := r.fresh()
			return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) || len(r.eng.Snapshot().Faults()) > 0
		})
		if f := r.eng.Snapshot().Faults(); len(f) != 0 || r.k.View().Open {
			t.Fatalf("after b's re-plan: faults %+v, node open %v; want no fault, b's node closed", f, r.k.View().Open)
		}
	})
	t.Run("a_release_the_backend_has_not_heard_while_a_play_waits", func(t *testing.T) {
		r, _ := waits(t, false)
		r.gRel.Load().arm()
		r.async("stop", func() error { return r.eng.Stop(r.ctx) })
		r.await("the Stop's Release, held short of the backend", func() bool { return r.has("held:release") })
		r.await("the backend's Resume answered", func() bool { return r.resumeErr.Load() != nil })
		if err := *r.resumeErr.Load(); !b782Released(err) || bGiven(r.k.View()) != 0 {
			t.Fatalf("a release the backend has not heard, a Play waiting: the backend's Resume answered %v, b given %d bytes; want its release, no byte", err, bGiven(r.k.View()))
		}
		r.gAct.Load().open()
		installed := fmt.Sprintf("installed:%d", r.old.Load())
		r.await("the activation's fence or b's installation", func() bool { return r.has("fenced:activate") || r.has(installed) })
		if r.has(installed) || bGiven(r.k.View()) != 0 {
			t.Fatalf("b's decision past a release the backend has not heard: b given %d bytes, records %v; want its fence, no installation, no byte", bGiven(r.k.View()), r.records())
		}
		r.gRel.Load().open()
		r.await("the Stop's answer", func() bool { return r.has("stop:") })
		if !r.has("stop:<nil>") {
			t.Fatalf("the Stop: %v; want nil", r.records())
		}
	})
	// ended is leaves 10's and 12's end: b's decision let go once b's sink has
	// ended, the fault's forwarding held: nothing installed or given, a Play's
	// answer as ok says, then one fault.
	ended := func(t *testing.T, r *b782Rig, ok func(error) bool) {
		t.Helper()
		r.gDeciding.Load().open()
		synctest.Wait()
		old, err := r.old.Load(), r.answer("the Play", r.play())
		if r.has(fmt.Sprintf("installed:%d", old)) || r.has(fmt.Sprintf("current:%d:true", old)) || bGiven(r.k.View()) != 0 || !ok(err) {
			t.Fatalf("b's decision past its sink's end: the Play answered %v, b given %d bytes, records %v; want no installation, no byte", err, bGiven(r.k.View()), r.records())
		}
		if synctest.Wait(); !r.has("held:fault") {
			r.ticks <- time.Time{}
		}
		r.gFault.Load().open()
		r.await("the owner's fault", func() bool { return len(r.eng.Snapshot().Faults()) > 0 })
		if f := r.eng.Snapshot().Faults(); len(f) != 1 {
			t.Fatalf("faults %+v; want one", f)
		}
	}
	t.Run("a_close_failed_while_the_decision_is_held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := adopted(t, nat, true, false)
			failed := errors.New("b1233: b's node's close failed")
			r.k.FailNextClose(failed)
			r.gFault.Load().arm()
			r.k.Grant(31 * time.Second)
			r.k.Await(t, "b's node closed at its pause's due", func(v alsapcm.KernelView) bool { return !v.Open })
			b := r.bOut().native
			r.waitFor("b's writer's end", b.Done())
			if !errors.Is(b.CleanupResult(), failed) {
				t.Fatalf("b's cleanup %v; want the close's error", b.CleanupResult())
			}
			ended(t, r, func(err error) bool { return errors.Is(err, engine.ErrReleaseUnconfirmed) && errors.Is(err, failed) })
		})
	})
	t.Run("a_writer_failure_while_the_decision_is_held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := adopted(t, nat, true, false)
			r.gFault.Load().arm()
			r.k.Await(t, "b's writer starved in its pause", func(v alsapcm.KernelView) bool { return v.Starved })
			r.k.PanicAtNextClockRead("b1233: b's paused writer panics")
			r.k.Grant(time.Second)
			b := r.bOut().native
			r.waitFor("b's writer's end", b.Done())
			if !errors.Is(b.Result(), alsapcm.ErrPanicked) || b.CleanupResult() != nil {
				t.Fatalf("b's writer: result %v, cleanup %v; want its panic, a clean close", b.Result(), b.CleanupResult())
			}
			ended(t, r, func(err error) bool { return err != nil })
		})
	})
	t.Run("a_policy_refusal_while_a_play_waits", func(t *testing.T) {
		r, _ := waits(t, false)
		r.gFault.Load().arm()
		r.gPub.Load().arm() // the withdrawal's judgment held: an unwritten b's would hand it off again
		r.box.set(b782Alts(false, 48000, 96000, 192000))
		r.bg.Add(1)
		go func() { defer r.bg.Done(); r.b.RefreshDSD(true); r.add("refreshed") }()
		r.await("the withdrawal published, its judgment held", func() bool { return r.has("held:published") })
		r.gAct.Load().open()
		r.await("the backend's Resume answered", func() bool { return r.resumeErr.Load() != nil })
		if err := *r.resumeErr.Load(); err == nil || r.eng.Snapshot().State() == engine.Playing || bGiven(r.k.View()) != 0 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
			t.Fatalf("a refusal at b's decision, a Play waiting: the backend's Resume answered %v, %v, b given %d bytes, records %v; want an error, no byte, b installed nowhere", err, r.eng.Snapshot().State(), bGiven(r.k.View()), r.records())
		}
		r.gFault.Load().open()
		r.await("the owner's fault", func() bool { return len(r.eng.Snapshot().Faults()) > 0 })
		if f := r.eng.Snapshot().Faults(); len(f) != 1 {
			t.Fatalf("faults %+v; want one", f)
		}
	})
	// B1233: a drop or a re-plan of b while a Play waits on its decision.
	// bState is b as the session's lock holds it.
	type bSt struct{ current, drained, dropped, stale, undecided, decided bool }
	bState := func(r *b782Rig) (st bSt) {
		s, old := r.session(), r.old.Load()
		s.mu.Lock()
		defer s.mu.Unlock()
		if o := s.find(engine.OccurrenceID(old)); o != nil {
			st.dropped, st.stale = o.dropped, o.stale
		}
		if c := s.cur; c != nil && uint64(c.occurrence) == old {
			st.current, st.drained, st.undecided, st.decided = true, c.drained, c.undecided, signalled(c.decided)
		}
		return st
	}
	// resumed is the waiting Play's answer, b's decision still held at gAct:
	// nil, playing, no fault, b given nothing.
	resumed := func(t *testing.T, r *b782Rig, played <-chan error) {
		t.Helper()
		err, sn := r.answer("the Play", played), r.eng.Snapshot()
		if err != nil || sn.State() != engine.Playing || len(sn.Faults()) != 0 || bGiven(r.k.View()) != 0 {
			t.Fatalf("the Play, b's decision held: %v, %v, faults %+v, b given %d bytes; want nil, playing, no fault, no byte", err, sn.State(), sn.Faults(), bGiven(r.k.View()))
		}
	}
	// closedOnly lets b's decision go at gAct: b closed, installed nowhere, no
	// fault, no byte and no step.
	closedOnly := func(t *testing.T, r *b782Rig) {
		t.Helper()
		r.gAct.Load().open()
		closed, installed := fmt.Sprintf("closed:%d", r.old.Load()), fmt.Sprintf("installed:%d", r.old.Load())
		r.await("b closed or installed", func() bool { return r.has(closed) || r.has(installed) })
		if r.has(installed) || len(r.eng.Snapshot().Faults()) != 0 || bGiven(r.k.View()) != 0 || len(r.steps()) != 0 {
			t.Fatalf("b's decision let go: faults %+v, b given %d bytes, b's steps %v, records %v; want b closed, installed nowhere, no fault, no byte, no step", r.eng.Snapshot().Faults(), bGiven(r.k.View()), r.steps(), r.records())
		}
	}
	// decidedFirst: each native occurrence a transition adopted is decided
	// before its first activation or resume.
	decidedFirst := func(t *testing.T, r *b782Rig) {
		t.Helper()
		seen := map[string]bool{}
		for _, x := range r.records() {
			i := strings.LastIndexByte(x, ':') + 1
			if k := x[:i]; (k == "native:activate:" || k == "native:resume:") && seen["step:transition:"+x[i:]] && !seen["native:deciding:"+x[i:]] {
				t.Fatalf("%s before its occurrence's decision: %v", x, r.records())
			}
			seen[x] = true
		}
	}
	t.Run("a_delete_while_a_play_waits_on_the_decision", func(t *testing.T) {
		r, played := waits(t, false)
		r.async("delete", func() error { return r.eng.Delete(r.ctx, r.ids[1]) })
		r.k.Await(t, "b's node closed by its drop", func(v alsapcm.KernelView) bool { return !v.Open })
		if st := bState(r); !st.current || !st.drained || !st.dropped || st.undecided || !st.decided {
			t.Fatalf("b dropped while a Play waits on its decision: %+v; want it current, drained, dropped and decided", st)
		}
		resumed(t, r, played)
		closedOnly(t, r)
		r.k.Free()
		r.await("the queue played out", func() bool { return r.eng.Snapshot().State() == engine.Stopped })
		if f := r.eng.Snapshot().Faults(); len(f) != 0 {
			t.Fatalf("faults %+v; want none", f)
		}
		decidedFirst(t, r)
	})
	t.Run("a_replan_while_a_play_waits_on_the_decision", func(t *testing.T) {
		r, played := waits(t, false)
		old := r.old.Load()
		r.gPrep.Load().arm()
		r.box.set(b782Alts(false, 44100, 88200))
		r.b.RefreshDSD(true)
		r.await("b handed off again, its replacement's Prepare held", func() bool { return r.has(fmt.Sprintf("replan:%d", old)) && r.has("held:prepare") })
		if st := bState(r); !st.current || !st.stale || !st.drained || st.dropped || st.undecided || !st.decided {
			t.Fatalf("b re-planned while a Play waits on its decision: %+v; want it current, stale, drained, not dropped, decided", st)
		}
		resumed(t, r, played)
		closedOnly(t, r)
		r.gPrep.Load().open()
		r.k.Free()
		r.await("the replacement prepared, or a fault", func() bool {
			f := r.fresh()
			return f != 0 && r.has(fmt.Sprintf("prepared:%d", f)) || len(r.eng.Snapshot().Faults()) > 0
		})
		r.k.Await(t, "the replacement given frames", func(v alsapcm.KernelView) bool { return len(v.OpenAt) > 2 && v.GivenBytes > v.OpenAt[2] })
		if f := r.eng.Snapshot().Faults(); len(f) != 0 {
			t.Fatalf("faults %+v; want none", f)
		}
		decidedFirst(t, r)
	})
	// panicked is C's and C2's start: b adopted into the pause, its decision held
	// at gDeciding, its writer starved, the fault's forwarding held.
	panicked := func(t *testing.T) (*b782Rig, error) {
		t.Helper()
		r, _ := adopted(t, nat, true, false)
		r.gFault.Load().arm()
		r.k.Await(t, "b's writer starved in its pause", func(v alsapcm.KernelView) bool { return v.Starved })
		return r, errors.New("b1233: b's node's close failed")
	}
	t.Run("a_writer_panic_and_a_failed_close_before_the_decision", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, failed := panicked(t)
			r.k.FailNextClose(&alsapcm.Error{Reason: alsapcm.ReasonDisconnected, Op: "close", Err: failed})
			r.k.PanicAtNextClockRead("b1233: b's paused writer panics")
			r.k.Grant(time.Second)
			b := r.bOut().native
			r.waitFor("b's writer's end", b.Done())
			if !errors.Is(b.Result(), alsapcm.ErrPanicked) || !errors.Is(b.CleanupResult(), failed) {
				t.Fatalf("b's writer: result %v, cleanup %v; want its panic, the close's error", b.Result(), b.CleanupResult())
			}
			var answer error
			ended(t, r, func(err error) bool {
				answer = err
				return errors.Is(err, alsapcm.ErrPanicked) && errors.Is(err, engine.ErrReleaseUnconfirmed) && errors.Is(err, failed) && strings.Count(err.Error(), failed.Error()) == 1
			})
			if reason := alsapcm.ReasonOf(answer); reason != alsapcm.ReasonPanicked {
				t.Fatalf("the Play's answer's reason %q; want %q, the panic's ahead of the typed close's: %v", reason, alsapcm.ReasonPanicked, answer)
			}
			f := r.eng.Snapshot().Faults()[0]
			t.Logf("the fault: %s: %s", f.Reason, f.Detail)
			if f.Reason != ReasonFailed || strings.Count(f.Detail, failed.Error()) != 1 {
				t.Fatalf("the fault %+v; want %s, the close's error once", f, ReasonFailed)
			}
		})
	})
	// C2: the close alone panics, at the pause's due; the Play's answer holds
	// that panic once.
	t.Run("a_close_only_panic_at_the_decision", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := panicked(t)
			r.k.PanicAtNextClose("b1233: b's node's close panics")
			r.k.Grant(31 * time.Second)
			r.k.Await(t, "b's node closed at its pause's due", func(v alsapcm.KernelView) bool { return !v.Open })
			b := r.bOut().native
			r.waitFor("b's writer's end", b.Done())
			if !errors.Is(b.CleanupResult(), alsapcm.ErrPanicked) {
				t.Fatalf("b's cleanup %v; want the close's panic", b.CleanupResult())
			}
			const closed = "the native sink's close panicked"
			ended(t, r, func(err error) bool {
				return errors.Is(err, alsapcm.ErrPanicked) && errors.Is(err, engine.ErrReleaseUnconfirmed) && strings.Count(err.Error(), closed) == 1
			})
		})
	})
	// C3: the writer and its close both panic before the decision; both match
	// ErrPanicked, so the Play's answer holds each panic's own *alsapcm.Error, by
	// identity, and each operation's words once (B1333).
	t.Run("a_writer_panic_and_a_close_panic_before_the_decision", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := panicked(t)
			r.k.PanicAtNextClose("b1233: b's node's close panics")
			r.k.PanicAtNextClockRead("b1233: b's paused writer panics")
			r.k.Grant(time.Second)
			b, wp, cp := r.bOut().native, (*alsapcm.Error)(nil), (*alsapcm.Error)(nil)
			r.waitFor("b's writer's end", b.Done())
			if !errors.As(b.Result(), &wp) || !errors.As(b.CleanupResult(), &cp) || wp == cp || wp.Reason != cp.Reason || cp.Reason != alsapcm.ReasonPanicked {
				t.Fatalf("b's writer: result %v, cleanup %v; want its panic, the close's own", b.Result(), b.CleanupResult())
			}
			ended(t, r, func(err error) bool {
				return errors.Is(err, wp) && errors.Is(err, cp) && strings.Count(err.Error(), "the native sink's writer panicked") == 1 && strings.Count(err.Error(), "the native sink's close panicked") == 1
			})
		})
	})
	// B1332: a Play waits on b's decision, b's paused writer panics and its close
	// stays parked; the fault is selected at the decision (openFailed), the
	// reporter held at the top of a step (gReport) from before the panic until
	// the selector is read, or by the reporter, sent a tick unless a wake took it
	// to the fault's hold first. The Play's answer is that fault's words with
	// the panic's own error in its chain, never engine.ErrReleaseUnconfirmed.
	for _, tick := range []bool{false, true} {
		t.Run(map[bool]string{false: "a_parked_panics_identity_selected_at_the_decision", true: "a_parked_panics_identity_selected_by_the_reporter"}[tick], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _ := panicked(t)
				s, played := r.session(), r.play()
				r.await("the Play waiting on b's decision", func() bool { return r.has(fmt.Sprintf("native:waiting:%d", r.old.Load())) })
				if !tick {
					r.gReport.Load().arm()
					if synctest.Wait(); !r.has("held:report") {
						r.ticks <- time.Time{}
					}
					r.await("the reporter, held before the panic", func() bool { return r.has("held:report") })
				}
				parked, unpark := r.k.ParkNextClose()
				r.parked = append(r.parked, unpark)
				r.k.PanicAtNextClockRead("b1233: b's paused writer panics")
				r.k.Grant(time.Second)
				r.waitFor("b's close, parked", parked)
				b, pe := r.bOut().native, (*alsapcm.Error)(nil)
				if !errors.As(b.Result(), &pe) || pe.Reason != alsapcm.ReasonPanicked || b.CleanupResult() != nil {
					t.Fatalf("b's writer, its close parked: result %v, cleanup %v; want its panic, no cleanup yet", b.Result(), b.CleanupResult())
				}
				if tick {
					if synctest.Wait(); !r.has("held:fault") {
						r.ticks <- time.Time{}
					}
					r.await("the reporter's fault, held", func() bool { return r.has("held:fault") })
				}
				r.gDeciding.Load().open()
				err, got, answered := r.answer("the Play", played), (*alsapcm.Error)(nil), error(nil)
				if p := r.resumeErr.Load(); p != nil {
					answered = *p
				}
				s.mu.Lock()
				f := s.fault
				s.mu.Unlock()
				if f == nil || answered == nil || answered.Error() != f.Detail || tick == strings.HasPrefix(f.Detail, "the device could not be opened") {
					t.Fatalf("the Play past b's decision: the fault %+v, the backend's Resume answered %v; want that fault's words, selected by the reporter %v", f, answered, tick)
				}
				r.gReport.Load().open()
				// Left open in ops/History-rules-player.md: a paused writer's failure whose close is in flight at
				// the decision is answered without ErrReleaseUnconfirmed. That item's fix inverts this check on purpose.
				if !errors.As(err, &got) || got != pe || errors.Is(err, engine.ErrReleaseUnconfirmed) || signalled(b.Done()) {
					t.Fatalf("the Play, b's close parked: %v; want the panic's own error (%p, got %p), no engine.ErrReleaseUnconfirmed, b's close still parked", err, pe, got)
				}
			})
		})
	}
}

// TestNativeIntegrationPausedRevoked: a pause taken while a's native successor
// b opens adopts b, a Play's Resume waiting at its look with no sink to resume;
// a Delete of b's entry before b submitted anything revokes b's sink and drains
// it while it is current. Once the producer has let b go and b's cleanup ended
// clean, the pause's release is b's own, reported once, naming the Pause and b,
// so a Resume refused busy leaves the device released and b's deadline fences
// nothing; a failed cleanup reports none, a newer holder's deadline outlives
// it, a sink not revoked reports its own as before, and a deletion before b's
// decision keeps the detach's timed release (B1233).
func TestNativeIntegrationPausedRevoked(t *testing.T) {
	native := func(p PlayerPolicy) bool {
		return slices.ContainsFunc(p.Tuples, func(n engine.NativePlan) bool {
			return n.Tuple.BitRate == dsdstate.DSD64 && n.Tuple.Transport == "" && n.Tuple.Format == string(format.DSDU32BE) && n.Prefill > 0
		})
	}
	nat := b782Opts{mode: dsdstate.ModeAuto, max: dsdstate.DSD64, alts: b782Alts(true, 44100, 88200, 176400), formats: []uint32{2, 32, 10, 52}, refs: []string{"p", "a", "p"}, manual: true}
	// paused is a case's start: a heard, the Pause taken with no device held
	// while b's open is held at its note, the kernel held, and with resume a
	// Play whose Resume waits at its look.
	type paused struct {
		r        *b782Rig
		s        *session
		sid      engine.SessionID
		b, heard engine.OccurrenceID
		origin   uint64
		played   <-chan error
	}
	pause := func(t *testing.T, resume bool) paused {
		t.Helper()
		r := newB782RigWith(t, nat)
		t.Cleanup(r.k.Free)
		r.start(native)
		x := paused{r: r, s: r.session(), sid: engine.SessionID(r.sess.Load()), b: engine.OccurrenceID(r.old.Load())}
		x.s.mu.Lock()
		x.heard = x.s.chain[0].id
		x.s.mu.Unlock()
		r.gOpened.Load().arm()
		r.k.Free()
		r.await("b's open, held at its note", func() bool { return r.has("held:opened") })
		if err := r.eng.Pause(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.k.Hold()
		x.origin = r.pauseOrigin()
		if resume {
			r.gLook.Load().arm()
			x.played = r.play()
			r.await("the Resume, held at its look", func() bool { return r.has("held:looked") })
		}
		return x
	}
	// install lets b's open go: b adopted into the pause, decided and installed,
	// its producer held at its first write, the engine past its installation,
	// whose one deadline it answers.
	install := func(t *testing.T, x paused) *b782EngineArm {
		t.Helper()
		r := x.r
		r.gWrite.Load().arm()
		r.gOpened.Load().open()
		r.await("b's producer, held at its first write", func() bool { return r.has("held:write") })
		r.await("b's installation forwarded", func() bool { return r.has(fmt.Sprintf("current:%d:true", x.b)) })
		x.s.mu.Lock()
		cur, held, relSent, closing := x.s.cur, x.s.paused, x.s.relSent, x.s.closing
		ok := cur != nil && cur.occurrence == x.b && cur.native != nil && !cur.drained && !cur.undecided
		x.s.mu.Unlock()
		if !ok || !held || relSent || closing != 0 {
			t.Fatalf("b adopted: b current, native and decided %v, paused %v, release sent %v, %d claims; want b, paused, none sent, none: %v", ok, held, relSent, closing, r.records())
		}
		r.step()
		r.barrier(x.heard)
		arms := r.clock.live(30*time.Second + engine.ReleaseTimeout)
		if len(arms) != 1 {
			t.Fatalf("b installed: %d live deadlines at 30 s and the release's budget; want b's own", len(arms))
		}
		return arms[0]
	}
	// revoke deletes b's entry: the engine's Prepare after a names c, the third
	// entry, and the backend drops b unwritten, its sink revoked and drained
	// while current. It answers c and b's output.
	revoke := func(t *testing.T, x paused) (engine.OccurrenceID, *output) {
		t.Helper()
		r, pos := x.r, len(x.r.records())
		if err := r.eng.Delete(r.ctx, r.ids[1]); err != nil {
			t.Fatal(err)
		}
		var c engine.OccurrenceID
		r.await("c's Prepare answered", func() bool {
			for _, rec := range r.records()[pos:] {
				var entry uint32
				var id uint64
				if n, _ := fmt.Sscanf(rec, "prepare:%d:%d", &entry, &id); n == 2 && entry == r.ids[2] {
					c = engine.OccurrenceID(id)
				}
			}
			return c != 0 && r.has(fmt.Sprintf("returned:%d:<nil>", c))
		})
		x.s.mu.Lock()
		o, out := x.s.find(x.b), (*output)(nil)
		ok := o != nil && o.dropped && o.written == 0 && o.out != nil && o.out.drained && o.out.submitted == 0 && x.s.cur == o.out
		if o != nil {
			out = o.out
		}
		x.s.mu.Unlock()
		if !ok {
			t.Fatalf("b's entry deleted: b dropped, unwritten, its sink drained, given nothing and current %v; want all: %v", ok, r.records())
		}
		return c, out
	}
	// between waits for quiescence and requires the producer past b: b's sink
	// closed, none current, c between transports, nothing claimed.
	between := func(t *testing.T, x paused, c engine.OccurrenceID, bout *output) {
		t.Helper()
		synctest.Wait()
		x.s.mu.Lock()
		cur, bt, closing, closed := x.s.cur, x.s.between, x.s.closing, bout.closed
		x.s.mu.Unlock()
		if cur != nil || bt == nil || bt.id != c || closing != 0 || !closed {
			t.Fatalf("past b: a sink current %v, c between %v, %d claims, b's sink closed %v; want none, c, none, closed: %v", cur != nil, bt != nil && bt.id == c, closing, closed, x.r.records())
		}
	}
	// refusedBusy lets the Resume go on with the device busy: its open of c is
	// refused, the Play answers engine.ErrDeviceBusy and the engine stays
	// paused; then the bubble is quiescent.
	refusedBusy := func(t *testing.T, x paused) {
		t.Helper()
		x.r.k.Busy(true)
		x.r.gLook.Load().open()
		err := x.r.answer("the Play", x.played)
		if st := x.r.eng.Snapshot().State(); !errors.Is(err, engine.ErrDeviceBusy) || st != engine.Paused {
			t.Fatalf("the Resume, the device busy: %v, %v; want engine.ErrDeviceBusy, %v", err, st, engine.Paused)
		}
		synctest.Wait()
	}
	// one is whether r's releases are want alone.
	one := func(r *b782Rig, want b782Release) bool {
		got := r.releases()
		return len(got) == 1 && got[0] == want
	}
	// b's cleanup ended clean and the producer let b go: the release is b's,
	// so b's deadline fences nothing once the Resume is refused busy.
	t.Run("revoked_release_reported", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, true)
			r := x.r
			arm := install(t, x)
			c, bout := revoke(t, x)
			r.gWrite.Load().open()
			between(t, x, c, bout)
			refusedBusy(t, x)
			if want := (b782Release{s: x.sid, origin: x.origin, source: x.b}); !one(r, want) {
				t.Errorf("b revoked, the Resume refused busy: releases %+v; want %+v alone", r.releases(), want)
			}
			arm.f()
			r.barrier(x.heard)
			r.k.Busy(false)
			if err := r.answer("the Play", r.play()); err != nil {
				t.Errorf("a Play past b's deadline: %v (%q); want it admitted", err, engine.ReasonOf(err))
			}
		})
	})
	// Not while b's close is parked, nor at its close note with b current:
	// once, after the cleanup.
	t.Run("release_after_cleanup", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, true)
			r := x.r
			install(t, x)
			parked, unpark := r.k.ParkNextClose()
			r.parked = append(r.parked, unpark)
			c, bout := revoke(t, x)
			r.waitFor("b's node's close, parked", parked)
			r.gClosed.Load().arm()
			r.gWrite.Load().open()
			look := func() (*output, bool) { x.s.mu.Lock(); defer x.s.mu.Unlock(); return x.s.cur, bout.closed }
			if synctest.Wait(); func() bool { cur, closed := look(); return cur != bout || !closed }() {
				t.Fatalf("b's close parked: b's sink current and closing; want both: %v", r.records())
			}
			r.step()
			whileParked := len(r.releases())
			unpark()
			r.await("b's close note, held", func() bool { return r.has("held:closed") })
			if cur, _ := look(); cur != bout {
				t.Fatalf("at b's close note: b's sink no longer current; want it current: %v", r.records())
			}
			r.step()
			atNote := len(r.releases())
			r.gClosed.Load().open()
			between(t, x, c, bout)
			refusedBusy(t, x)
			if whileParked != 0 {
				t.Errorf("b's close parked: %d releases; want none", whileParked)
			}
			if atNote != 0 {
				t.Errorf("at b's close note, b current: %d releases; want none", atNote)
			}
			if want := (b782Release{s: x.sid, origin: x.origin, source: x.b}); !one(r, want) {
				t.Errorf("past b's cleanup: releases %+v; want %+v alone", r.releases(), want)
			}
		})
	})
	// b's close fails: the cleanup is unconfirmed, a fault, and no release is
	// reported for b, the reporter held from before the Delete to its end.
	t.Run("failed_cleanup_unreported", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, true)
			r := x.r
			install(t, x)
			r.gReport.Load().arm()
			if synctest.Wait(); !r.has("held:report") {
				r.ticks <- time.Time{}
			}
			r.await("the reporter, held before its step", func() bool { return r.has("held:report") })
			failed := errors.New("b1233: the revoked node's close failed")
			r.k.FailNextClose(failed)
			c, bout := revoke(t, x)
			r.gWrite.Load().open()
			synctest.Wait()
			x.s.mu.Lock()
			cur, bt, closed, fault, cleanup := x.s.cur, x.s.between, bout.closed, x.s.fault, x.s.releaseErr
			x.s.mu.Unlock()
			if cur != nil || bt == nil || bt.id != c || !closed || fault == nil || !errors.Is(cleanup, engine.ErrReleaseUnconfirmed) || !errors.Is(cleanup, failed) {
				t.Fatalf("past b's failed close: a sink current %v, c between %v, b's sink closed %v, the fault %+v, the cleanup %v; want none, c, closed, a fault, the close's error unconfirmed: %v", cur != nil, bt != nil && bt.id == c, closed, fault, cleanup, r.records())
			}
			r.gTickStop.Load().arm()
			r.gReport.Load().open()
			r.await("the reporter's end", func() bool { return r.has("held:tickstop") })
			if rels := r.releases(); len(rels) != 0 {
				t.Errorf("b's cleanup failed: releases %+v; want none", rels)
			}
		})
	})
	// b's release, held before the engine hears it, arrives once c is
	// installed by a Resume whose answer is held: c's deadline stands.
	t.Run("newer_holder_kept", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, true)
			r := x.r
			install(t, x)
			c, bout := revoke(t, x)
			r.gRelSrc.Load().arm()
			r.gWrite.Load().open()
			between(t, x, c, bout)
			if !r.has("held:relsrc") {
				t.Fatalf("past b, c between: no release naming b held before the engine (releases %+v): %v", r.releases(), r.records())
			}
			r.gResumeRet.Load().arm()
			r.gLook.Load().open()
			r.await("the Resume's answer, held", func() bool { return r.has("held:resumeret") })
			r.await("c's installation forwarded", func() bool { return r.has(fmt.Sprintf("current:%d:false", c)) })
			r.barrier(x.heard)
			arms := r.clock.live(time.Minute + engine.ReleaseTimeout)
			if len(arms) != 1 {
				t.Fatalf("c installed: %d live deadlines at a minute and the release's budget; want c's own", len(arms))
			}
			r.gRelSrc.Load().open()
			r.await("b's release handed on", func() bool { return len(r.releases()) > 0 })
			r.barrier(x.heard)
			sn, live := r.eng.Snapshot(), r.clock.live(time.Minute+engine.ReleaseTimeout)
			if len(live) != 1 || live[0] != arms[0] || sn.State() != engine.Paused || sn.DeviceReleased() {
				t.Errorf("b's release past c's installation: %d live deadlines (c's %v), %v, released %v; want c's alone, %v, not released", len(live), len(live) == 1 && live[0] == arms[0], sn.State(), sn.DeviceReleased(), engine.Paused)
			}
			if want := (b782Release{s: x.sid, origin: x.origin, source: x.b}); !one(r, want) {
				t.Errorf("past c's installation: releases %+v; want %+v alone", r.releases(), want)
			}
		})
	})
	// A paused current sink not revoked releases at its pause's due, reported
	// once by the sink's own case.
	t.Run("not_revoked_unchanged", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, false)
			r := x.r
			install(t, x)
			r.k.Grant(31 * time.Second)
			r.k.Await(t, "b's node released at its pause's due", func(v alsapcm.KernelView) bool { return !v.Open })
			r.step()
			r.step()
			if want := (b782Release{s: x.sid, origin: x.origin, source: x.b}); !one(r, want) {
				t.Errorf("b's own release: releases %+v; want %+v alone", r.releases(), want)
			}
		})
	})
	// Deleted before its decision, b is detached: the detach's timed release,
	// naming no sink, is the one reported.
	t.Run("undecided_deletion_unchanged", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := pause(t, false)
			r := x.r
			r.gDeciding.Load().arm()
			r.gOpened.Load().open()
			r.await("b's decision, held", func() bool { return r.has("held:deciding") })
			c, bout := revoke(t, x)
			r.gDeciding.Load().open()
			between(t, x, c, bout)
			arms := r.timers.at(time.Minute)
			if len(arms) != 2 || !r.timers.stopped(arms[0]) || r.timers.stopped(arms[1]) {
				t.Fatalf("b detached: %d pause release arms of a minute; want the Pause's, stopped at the adoption, and the detach's, live: %v", len(arms), r.records())
			}
			r.timers.fire(arms[1])
			synctest.Wait()
			r.step()
			if want := (b782Release{s: x.sid, origin: x.origin}); !one(r, want) {
				t.Errorf("b detached, its release due: releases %+v; want %+v alone", r.releases(), want)
			}
		})
	})
}

// b782Rig is the rig of TestNativeIntegrationPreparedDSDActivationAcrossPublication:
// every observation recorded by name in order, and a gate at each step the
// test holds, armed by the test and held once: the old successor's activation
// check (Seams.Activating), a refresh once it has published (Published), the
// producer at its wait for the judgment (Unjudged) and for the replacement
// (ProducerStep's wait), the engine's replacement Prepare and its Release
// short of the backend, and the fault before the engine hears it.
type b782Rig struct {
	t      *testing.T
	ctx    context.Context
	k      *alsapcm.FakeKernel
	b      *Backend
	eng    *engine.Engine
	box    *b782Box
	clock  *b782Clock
	timers b782Timers
	ids    []uint32
	bg     sync.WaitGroup
	// sess is the session the engine started first, old the DSD entry's
	// first occurrence and act the occurrence activating now.
	sess, old, act                               atomic.Uint64
	gAct, gPub, gUnj, gStep, gPrep, gRel, gFault atomic.Pointer[b782Gate]
	// The old successor's open note and close note, the next sink open's
	// return, the next successful sink call's answer, a Pause's return to the
	// engine and the predecessor drained for a change of transport.
	gOpened, gClosed, gSinkRet, gAnswer, gPauseRet, gDrained atomic.Pointer[b782Gate]
	// gResumeRet holds a Resume's successful answer before the engine hears it.
	gResumeRet atomic.Pointer[b782Gate]
	// gRelEv holds a sink's release the reporter selected, at its note, before
	// anything of it is forwarded; gRelNo a release no sink made, as it reaches
	// the engine's events, and gRelSrc one that names the occurrence whose sink
	// released (B1233); gLook a Resume once it has found no sink to resume.
	gRelEv, gRelNo, gRelSrc, gLook atomic.Pointer[b782Gate]
	// gWaiting holds the producer once it has published the old successor as
	// the one it waits to open; gInst the old successor's installation; gCheck
	// a native node's check after open (checkHold); gClassify the
	// classification of a native opener's error (b782ParkErr); gRelAppend a
	// forwarded release before its record; gPos a b1186Pos's next Position;
	// gTickStop the reporter's manual tick's stop, deferred as it ends.
	gWaiting, gInst, gCheck, gClassify, gRelAppend, gPos, gTickStop atomic.Pointer[b782Gate]
	// gAnswered and gDeciding hold the old successor's activation at its steps
	// answered and deciding, gWrite its producer at its first write (B1233);
	// actPanics makes the Activating hook panic once its hold is let go, once.
	// gReport holds the reporter at the top of a step, before it samples (B1332).
	gAnswered, gDeciding, gWrite atomic.Pointer[b782Gate]
	gReport                      atomic.Pointer[b782Gate]
	actPanics                    atomic.Bool
	// checkHold makes the next native open's check wait at gCheck, then answer
	// by checkVerdict ("refuse", "panic", or the real check); openErr is the
	// last native opener's error, resumeErr the last backend Resume's, as the
	// backend answered it.
	checkHold    atomic.Bool
	checkVerdict atomic.Pointer[string]
	openErr      atomic.Pointer[error]
	resumeErr    atomic.Pointer[error]
	closePanics  atomic.Bool // the old successor's next close note panics
	pos          *b1186Pos   // wraps the old successor's sink at its open note
	// ticks is the reporter's tick, which the test sends on as a timer does.
	ticks chan time.Time
	// early holds the old successor's activation and frees the DAC before
	// Play: a native first occurrence activates only with the DAC running.
	early  bool
	manual bool // the reporter's tick is the test's sends alone (b782Opts)
	parked []func()
	mu     sync.Mutex
	log    []string
	tick   chan struct{}
	// rels is each release of the device the engine's events were handed, kept
	// apart from log, which the cases compare (B1233).
	rels []b782Release

	// now is the backend's time past fixtureT0 (DSDPolicy.Now), which the test
	// moves; marks counts the barriers' position markers, calls the SinkCalls.
	now, marks, calls atomic.Int64
	// prefill is what native sinks prefill, their plan's own for 0 (B1265).
	prefill time.Duration
}

// b782Opts is a rig's DAC and queue: its choice, capped at max, the playback
// altsets, the formats the node takes (the fake's own for none), the queue's
// references ("p", 48 kHz PCM, and "a", the stereo DSD64 golden, for none;
// "n" and "h" are the DSD64 and DSD128 goldens); manual, a tick with no pump.
type b782Opts struct {
	mode    string
	max     int
	alts    []alsa.Altset
	formats []uint32
	refs    []string
	manual  bool
}

// b782BCD is the firmware the fixture DAC reports once a case changes it.
var b782BCD = "0200"

// newB782Rig is the rig over the fixture DAC whose choice is mode and whose
// playback altsets are alts, its node taking formats, the queue holding "p"
// and "a" (newB782RigWith).
func newB782Rig(t *testing.T, mode string, alts []alsa.Altset, formats ...uint32) *b782Rig {
	return newB782RigWith(t, b782Opts{mode: mode, alts: alts, formats: formats})
}

// newB782RigWith is the rig of opts, the engine's pause release configured
// at a minute.
func newB782RigWith(t *testing.T, opts b782Opts) *b782Rig {
	t.Helper()
	nativeEngineStorage(t)
	r := &b782Rig{t: t, k: alsapcm.NewFakeKernel(t), box: &b782Box{alts: opts.alts}, clock: &b782Clock{at: fixtureT0}, tick: make(chan struct{}), ticks: make(chan time.Time), manual: opts.manual}
	for _, g := range r.gates() {
		g.Store(newB782Gate())
	}
	if len(opts.formats) > 0 {
		r.k.HardwareFormats(opts.formats...)
	}
	r.k.OnCommand(func(c alsapcm.SinkConfig, op string) { r.add(fmt.Sprintf("cmd:%d:%s", c.Transport.RateHz, op)) })
	files := nativeFiles{"p": heldWAV(2400)}
	for ref, name := range map[string]string{"a": "lsb_dsd64_partial_block.dsf", "n": "lsb_dsd64_partial_block.dsf", "h": "msb_dsd128_partial_block.dsf"} {
		b, err := os.ReadFile(filepath.Join("..", "decode", "testdata", "dsd-goldens", name))
		if err != nil {
			t.Fatal(err)
		}
		files[ref] = b
	}
	db, err := dacprofile.Default()
	if err != nil {
		t.Fatal(err)
	}
	st := nativeFixture(t)
	st.DACs[0].Choice = &dsdstate.Choice{Mode: opts.mode, MaxBitRate: opts.max, Revision: 1, SetAt: fixtureT0, SetBy: dsdstate.ByApp}
	pol := &DSDPolicy{Store: &fixtureStore{st: st}, Kernel: fixtureKernel, Box: r.box, Probes: alsapcm.NewProbeCache(), Profiles: db,
		Bound: func() (BoundDAC, bool) { return BoundDAC{Card: 5, Identity: fixtureUSB(), Enumeration: "test/2"}, true },
		Now:   func() time.Time { return fixtureT0.Add(time.Duration(r.now.Load())) }, Tick: func() (<-chan time.Time, func()) { return nil, func() {} }}
	r.timers.now = func() time.Duration { return time.Duration(r.now.Load()) }
	r.timers.onArm = func(d time.Duration) { r.add("arm:" + d.String()) }
	r.b, err = New(Config{Resolver: files, Locator: nativeLocator{}, DSD: pol, OpenSink: r.openSink, OpenNative: r.openNative,
		AfterFunc: r.timers.afterFunc, Notify: r.note, Tick: r.tickSource,
		Installed: func(n Note) {
			r.add(fmt.Sprintf("installed:%d", n.Occurrence))
			if uint64(n.Occurrence) == r.old.Load() {
				r.hold(&r.gInst, "inst")
			}
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Seams: r.seams()})
	if err != nil {
		t.Fatal(err)
	}
	r.b.RefreshDSD(true)
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	t.Cleanup(r.clock.wg.Wait)
	r.eng = nativeEngineWith(t, ctx, cancel, r.b, b782Backend{r.b, r}, r.openAll, func(c *engine.Config) {
		c.Seams, c.PauseRelease = &engine.Seams{Clock: r.clock}, time.Minute
	})
	refs := opts.refs
	if refs == nil {
		refs = []string{"p", "a"}
	}
	r.ids = queueWithOutput(t, ctx, r.eng, refs...)
	return r
}

// openSink is the fake kernel's opener, each call recorded at its entry, its
// return held at its gate once the real open and its check after open have
// succeeded.
func (r *b782Rig) openSink(ctx context.Context, c alsapcm.SinkConfig) (*alsapcm.Sink, error) {
	r.add("opener:pcm")
	sk, err := r.k.OpenSink(ctx, c)
	if err == nil {
		r.hold(&r.gSinkRet, "sinkret")
	}
	return sk, err
}

// openNative is the fake kernel's native opener, each call recorded at its
// entry.
func (r *b782Rig) openNative(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
	r.add("opener:native")
	if r.prefill > 0 {
		c.Prefill = r.prefill
	}
	if r.checkHold.CompareAndSwap(true, false) {
		check := c.Check
		c.Check = func(n alsapcm.NodeInfo) error {
			r.hold(&r.gCheck, "check")
			if v := r.checkVerdict.Load(); v != nil {
				switch *v {
				case "refuse":
					return errors.New("b782: the node's check refused it")
				case "panic":
					panic("b782: the node's check panics")
				}
			}
			return check(n)
		}
	}
	sk, err := r.k.OpenNativeSink(ctx, c)
	if err != nil {
		r.openErr.Store(&err)
		err = &b782ParkErr{err: err, r: r}
	}
	return sk, err
}

// b782ParkErr is a native opener's error whose classification can be held:
// asked whether it is errReleased, which openFailed asks unlocked first, it
// holds at gClassify, once armed, and answers false; Unwrap leaves every
// other verdict the error's own.
type b782ParkErr struct {
	err error
	r   *b782Rig
}

func (e *b782ParkErr) Error() string { return e.err.Error() }

func (e *b782ParkErr) Unwrap() error { return e.err }

func (e *b782ParkErr) Is(target error) bool {
	if target == errReleased {
		e.r.hold(&e.r.gClassify, "classify")
	}
	return false
}

// pauseOrigin is the Pause the session's pause answers.
func (r *b782Rig) pauseOrigin() uint64 {
	s := r.session()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pauseOrigin
}

// releaseReady is the release rows' readiness: the owner's snapshot says the
// device was released, and the complete record of the release of the Pause
// origin names is in.
func (r *b782Rig) releaseReady(origin uint64) bool {
	return r.eng.Snapshot().DeviceReleased() && r.has(fmt.Sprintf("devreleased:%d:%d", r.sess.Load(), origin))
}

// tickSource is the reporter's tick: the test's sends on ticks, beside a
// pump of the measuring interval that keeps positions moving, unless manual.
func (r *b782Rig) tickSource() (<-chan time.Time, func()) {
	if r.manual {
		return r.ticks, func() { r.hold(&r.gTickStop, "tickstop") }
	}
	t, quit := time.NewTicker(MeasureEvery), make(chan struct{})
	go func() {
		for {
			select {
			case v := <-t.C:
				select {
				case r.ticks <- v:
				case <-quit:
					return
				}
			case <-quit:
				return
			}
		}
	}()
	return r.ticks, func() { t.Stop(); close(quit) }
}

// step drives one whole reporter step: of two sends on its unbuffered tick,
// the second is taken only once the step the first began, its callbacks
// included, has returned.
func (r *b782Rig) step() {
	r.t.Helper()
	for range 2 {
		select {
		case r.ticks <- time.Time{}:
		case <-time.After(alsapcm.Watchdog()):
			r.t.Fatalf("the reporter took no tick within %v", alsapcm.Watchdog())
		}
	}
}

// seams are the rig's: each records what it sees and holds at its gate.
func (r *b782Rig) seams() *Seams {
	return &Seams{
		Activation: func(o engine.OccurrenceID) { r.act.Store(uint64(o)) },
		Activating: func() {
			if o := r.old.Load(); o != 0 && r.act.Load() == o {
				r.hold(&r.gAct, "activating")
				if r.actPanics.CompareAndSwap(true, false) {
					panic("b1233: the old successor's activation check panics")
				}
			}
		},
		NativeActivate: func(o engine.OccurrenceID, step string) {
			r.add(fmt.Sprintf("native:%s:%d", step, o))
			if g := map[string]*atomic.Pointer[b782Gate]{"answered": &r.gAnswered, "deciding": &r.gDeciding}[step]; g != nil && uint64(o) == r.old.Load() {
				r.hold(g, step)
			}
		},
		Published: func() { r.hold(&r.gPub, "published") },
		Reporting: func(engine.SessionID) { r.hold(&r.gReport, "report") },
		Unjudged: func(o engine.OccurrenceID) {
			r.add(fmt.Sprintf("unjudged:%d", o))
			if uint64(o) == r.old.Load() {
				r.hold(&r.gUnj, "unjudged")
			}
		},
		Fenced:           func(step string) { r.add("fenced:" + step) },
		TransportDrained: func() { r.hold(&r.gDrained, "drained") },
		ResumeLooked:     func() { r.hold(&r.gLook, "looked") },
		Waiting: func(o engine.OccurrenceID) {
			if uint64(o) == r.old.Load() {
				r.hold(&r.gWaiting, "waiting")
			}
		},
		SinkCall: func(context.Context) func(error) {
			r.calls.Add(1)
			return func(err error) {
				if err == nil {
					r.hold(&r.gAnswer, "answer")
				}
			}
		},
		ProducerStep: func(_ engine.SessionID, step string, o engine.OccurrenceID) {
			switch {
			case step == "stop":
				r.add("step:stop")
			case step == "transition":
				r.add(fmt.Sprintf("step:transition:%d", o))
			case step == "wait" && o != 0 && uint64(o) == r.old.Load():
				r.add(fmt.Sprintf("step:wait:%d", o))
				r.hold(&r.gStep, "step")
			case step == "write" && o != 0 && uint64(o) == r.old.Load():
				r.hold(&r.gWrite, "write")
			}
		},
	}
}

// note records each sink's open, with what the kernel committed and the
// firmware its node passed as, and close, the old successor's held at their
// gates, and holds a sink's release at its gate.
func (r *b782Rig) note(n Note) {
	old := n.Occurrence != 0 && uint64(n.Occurrence) == r.old.Load()
	switch n.Kind {
	case NoteOpened:
		if old && r.pos != nil && r.pos.streamSink == nil {
			r.pos.r, r.pos.streamSink, n.output.sink = r, n.output.sink, r.pos
		}
		r.add(fmt.Sprintf("opened:%d:%d:%s:%d", n.Occurrence, n.Params.RateHz, n.Params.Format, n.Transport.ValidBits))
		if id := n.output.openedIdentity(); id != nil {
			r.add(fmt.Sprintf("checked:%d:%s", n.Occurrence, id.BCDDevice))
		}
		if old {
			r.hold(&r.gOpened, "opened")
		}
	case NoteClosed:
		r.add(fmt.Sprintf("closed:%d", n.Occurrence))
		if old {
			r.hold(&r.gClosed, "closed")
		}
		if old && r.closePanics.CompareAndSwap(true, false) {
			panic("b1186: the close's note panics")
		}
	case NoteReleased:
		r.hold(&r.gRelEv, "relev")
	}
}

// contest plays the queue to the boundary the case holds: the old DSD
// successor prepared under the set was keeps, the PCM's tail held (no time
// granted to the DAC); its activation check held once the tail has drained
// and its sink is adopted; the DAC's altsets set to alts and a refresh held
// once it has published the next generation, which now keeps, as the
// detached policy reads it here, on the test's goroutine.
func (r *b782Rig) contest(was func(PlayerPolicy) bool, alts []alsa.Altset, now func(PlayerPolicy) bool) {
	r.t.Helper()
	r.contestWith(was, func() { r.box.set(alts) }, now)
}

// start plays the queue until the old DSD successor is prepared under the set
// was keeps, the predecessor's tail held, and answers that policy.
func (r *b782Rig) start(was func(PlayerPolicy) bool) PlayerPolicy {
	r.t.Helper()
	if r.early {
		r.gAct.Load().arm()
		r.k.Free()
	}
	if err := r.eng.Play(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	r.await("the DSD successor prepared", func() bool { o := r.old.Load(); return o != 0 && r.has(fmt.Sprintf("prepared:%d", o)) })
	p := r.b.Policy()
	if !was(p) || !r.early && r.k.View().Opens != 1 {
		r.t.Fatalf("prepared under %+v, converted %+v, with %d opens; want the case's first plan, the predecessor's open alone", p.Tuples, p.Converted, r.k.View().Opens)
	}
	return p
}

// contestWith is contest whose change of the DAC is change.
func (r *b782Rig) contestWith(was func(PlayerPolicy) bool, change func(), now func(PlayerPolicy) bool) {
	r.t.Helper()
	p := r.start(was)
	if !r.early {
		r.gAct.Load().arm()
		r.k.Free()
	}
	r.await("the old successor's activation check", func() bool { return r.has("held:activating") })
	change()
	r.gPub.Load().arm()
	r.bg.Add(1)
	go func() { defer r.bg.Done(); r.b.RefreshDSD(true); r.add("refreshed") }()
	r.await("the refresh's publication", func() bool { return r.has("held:published") })
	if q := r.b.Policy(); q.Generation != p.Generation+1 || !now(q) {
		r.t.Fatalf("published generation %d (%+v, converted %+v, %q) after %d; want the next, the case's set", q.Generation, q.Tuples, q.Converted, q.Reason, p.Generation)
	}
}

// awaitWait waits for the producer's wait for the judgment (Unjudged of the
// old successor) and fails, saying what it was, on the engine's fault where
// the activation's refusal came first.
func (r *b782Rig) awaitWait() {
	r.t.Helper()
	wait := fmt.Sprintf("unjudged:%d", r.old.Load())
	r.await("the producer's wait for the hand-off", func() bool {
		s := r.eng.Snapshot()
		return r.has(wait) || s.State() == engine.Stopped && len(s.Faults()) > 0
	})
	if s := r.eng.Snapshot(); !r.has(wait) {
		r.t.Fatalf("the activation faulted where a hand-off was owed: faults %+v, stop %+v", s.Faults(), s.LastStop())
	}
}

// play issues Play on a goroutine of the rig's, its answer on the channel.
func (r *b782Rig) play() <-chan error {
	ch := make(chan error, 1)
	r.bg.Add(1)
	go func() { defer r.bg.Done(); ch <- r.eng.Play(r.ctx) }()
	return ch
}

// answer is the error ch carries, under the watchdog.
func (r *b782Rig) answer(what string, ch <-chan error) error {
	r.t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(alsapcm.Watchdog()):
		r.t.Fatalf("%s did not come within %v: %v", what, alsapcm.Watchdog(), r.records())
		return nil
	}
}

// awaitState waits for cond, read under the session's lock, a whole reporter
// step between two reads.
func (r *b782Rig) awaitState(what string, cond func(*session) bool) {
	r.t.Helper()
	s, stall := r.session(), time.After(alsapcm.Watchdog())
	for {
		s.mu.Lock()
		ok := cond(s)
		s.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-stall:
			r.t.Fatalf("%s did not come within %v: %v", what, alsapcm.Watchdog(), r.records())
		default:
		}
		r.step()
	}
}

// session is the session the engine started first.
func (r *b782Rig) session() *session { return r.b.known(engine.SessionID(r.sess.Load())) }

// disposition reads, under the session's lock, whether the old occurrence is
// stale, whether its admission is the set published now, and whether it has
// no output.
func (r *b782Rig) disposition() (stale, current, unadopted bool) {
	s := r.session()
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.find(engine.OccurrenceID(r.old.Load()))
	return o != nil && o.stale, o != nil && o.admitted == r.b.dsd.Load(), o != nil && o.out == nil
}

// pauseState reads, under the session's lock, whether it is paused and holds
// no current output.
func (r *b782Rig) pauseState() (paused, empty bool) {
	s := r.session()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused, s.cur == nil
}

// async runs f on a goroutine of the rig's, recording its answer as name.
func (r *b782Rig) async(name string, f func() error) {
	r.bg.Add(1)
	go func() { defer r.bg.Done(); r.add(fmt.Sprintf("%s:%v", name, f())) }()
}

// resume plays on from the pause: its answer is success, or superseded where
// the fresh content played out before the resume answered.
func (r *b782Rig) resume() {
	r.t.Helper()
	if err := r.eng.Play(r.ctx); err != nil && engine.ReasonOf(err) != engine.ReasonSuperseded {
		r.t.Fatal(err)
	}
}

// waitFor waits for ch under the watchdog.
func (r *b782Rig) waitFor(what string, ch <-chan struct{}) {
	r.t.Helper()
	select {
	case <-ch:
	case <-time.After(alsapcm.Watchdog()):
		r.t.Fatalf("%s did not come within %v: %v", what, alsapcm.Watchdog(), r.records())
	}
}

// producerDone waits, its reporter held, for the producer's exit, which sets
// producerDone and then wakes the reporter, rechecked at each such wake.
func (r *b782Rig) producerDone() {
	r.t.Helper()
	s, stall := r.session(), time.After(alsapcm.Watchdog())
	for {
		s.mu.Lock()
		done := s.producerDone
		s.mu.Unlock()
		if done {
			return
		}
		select {
		case <-s.wakeR:
		case <-stall:
			r.t.Fatalf("the producer did not exit within %v: %v", alsapcm.Watchdog(), r.records())
		}
	}
}

// closeWait is B's wait once the revoked node's close is let go, reading the
// records from pos, taken before, in order. A failed close waits for the
// fault's delivery, held at its last record, then for the producer's exit,
// which records and publishes nothing and wakes s.wakeR alone; a clean one
// for an open entered, then repl's open, a fault before either failing.
func (r *b782Rig) closeWait(fails bool, pos int, repl uint64) {
	r.t.Helper()
	if fails {
		r.since(pos, "held:fault", "")
		r.producerDone()
		return
	}
	r.since(pos, "opener:", "fault:")
	r.since(pos, fmt.Sprintf("opened:%d:", repl), "fault:")
}

// since waits for a record from pos on that begins with want, read in order,
// failing at one before it that begins with bad, unless bad is empty.
func (r *b782Rig) since(pos int, want, bad string) {
	r.t.Helper()
	r.await(want, func() bool {
		for _, x := range r.records()[pos:] {
			if strings.HasPrefix(x, want) {
				return true
			}
			if bad != "" && strings.HasPrefix(x, bad) {
				r.t.Fatalf("%s before %s: %v", x, want, r.records()[pos:])
			}
		}
		return false
	})
}

// b782Released is Stop's answer check: whether a backend Resume's error, as
// the backend answered it, is its session's release, by identity: errReleased
// or a wrap of it, never another error with its words.
func b782Released(err error) bool { return errors.Is(err, errReleased) }

// b782Pause is a session's pause, its sequence, and its release's arms at one interval.
type b782Pause struct {
	paused, stopped, fired bool
	seq, arms              int
	arm                    *b782Arm
}

// pauseAt reads, under the session's lock, its pause and the arms at d.
func (r *b782Rig) pauseAt(d time.Duration) (v b782Pause) {
	s := r.session()
	s.mu.Lock()
	defer s.mu.Unlock()
	v.arms, v.arm, v.stopped, v.fired = r.timers.state(d)
	v.paused, v.seq = s.paused, s.pauseSeq
	return v
}

// refused checks a Play's answer err, the bubble quiescent, after a native close failed with
// failed (B1186): the backend's refusal, no sink call, opens opener calls, the stored fault's
// detail alone where the sentinel is missing; it answers the pause moved or the sentinel lost.
func (r *b782Rig) refused(err, failed error, calls int64, before, opens int, d time.Duration, held b782Pause) (misses []string) {
	r.t.Helper()
	synctest.Wait()
	if engine.ReasonOf(err) != engine.ReasonBackend || r.calls.Load() != calls || r.count("opener:")-before != opens {
		r.t.Fatalf("the Play: %v (reason %q), %d sink and %d opener calls; want the backend's refusal, none and %d", err, engine.ReasonOf(err), r.calls.Load()-calls, r.count("opener:")-before, opens)
	}
	if v := r.pauseAt(d); v != held {
		misses = append(misses, fmt.Sprintf("the pause %+v after the Play, %+v before", v, held))
	}
	f := func() *engine.Fault { s := r.session(); s.mu.Lock(); defer s.mu.Unlock(); return s.fault }()
	switch sentinel, cause := errors.Is(err, engine.ErrReleaseUnconfirmed), errors.Is(err, failed); {
	case !sentinel:
		misses = append(misses, "Play lost engine.ErrReleaseUnconfirmed: "+err.Error())
		if c := errors.Unwrap(err); f == nil || c == nil || c.Error() != f.Detail || cause {
			r.t.Fatalf("the Play's backend cause %v (the close's error in it %v); want the stored fault's detail alone, %+v", c, cause, f)
		}
	case !cause:
		r.t.Fatalf("the Play: %v wraps engine.ErrReleaseUnconfirmed without the close's error", err)
	}
	return misses
}

// downChecked lets every hold go, requires the owner's one fault, want, the session's end and
// its release wrapping both errors, failed's words once, and only then fails on misses.
func (r *b782Rig) downChecked(want engine.Fault, failed error, misses []string) {
	r.t.Helper()
	s := r.session()
	r.openAll()
	r.await("the owner's fault", func() bool { sn := r.eng.Snapshot(); return sn.State() == engine.Stopped && len(sn.Faults()) > 0 })
	r.waitFor("the session's end", s.down)
	fs, rel := r.eng.Snapshot().Faults(), s.releaseResult()
	if len(fs) != 1 || fs[0].Reason != want.Reason || fs[0].Detail != want.Detail || !errors.Is(rel, engine.ErrReleaseUnconfirmed) || !errors.Is(rel, failed) || strings.Count(rel.Error(), failed.Error()) != 1 {
		r.t.Fatalf("the owner's faults %+v, the session's release %v; want one, %s: %s, and engine.ErrReleaseUnconfirmed with the close's error once", fs, rel, want.Reason, want.Detail)
	}
	if len(misses) > 0 {
		r.t.Fatal(strings.Join(misses, "; "))
	}
}

// playMisses is a Play's answer's misses after a native close failed with failed (B1186): a nil
// answer, or one without engine.ErrReleaseUnconfirmed (what names it), saved under prefix; else refused's.
func (r *b782Rig) playMisses(prefix, what string, err, failed error, calls int64, before, opens int, d time.Duration, held b782Pause) []string {
	switch {
	case err == nil:
		return []string{prefix + ": Play returned nil"}
	case !errors.Is(err, engine.ErrReleaseUnconfirmed):
		return []string{prefix + ": Play returned " + what + " without cleanup (" + err.Error() + ")"}
	}
	return r.refused(err, failed, calls, before, opens, d, held)
}

// b1186Pos is the old successor's sink whose next Position, once gPos is armed, holds at that
// gate inside the reporter's step, its locks held, then reads, or panics (B1186).
type b1186Pos struct {
	streamSink
	r      *b782Rig
	panics bool
}

func (p *b1186Pos) Position() alsapcm.Position {
	if g := p.r.gPos.Load(); g.armed.CompareAndSwap(true, false) {
		p.r.add("held:position")
		if <-g.gate; p.panics {
			panic("b1186: the successor's position panics")
		}
	}
	return p.streamSink.Position()
}

// contestedStopped requires the wait's one arm, at engine.CallTimeout,
// stopped once the producer has left it by exit.
func (r *b782Rig) contestedStopped(exit string) {
	r.t.Helper()
	if arms := r.timers.at(engine.CallTimeout); len(arms) != 1 || !r.timers.stopped(arms[0]) {
		r.t.Fatalf("past the wait's exit by %s: %d arms at %v, the first stopped %v; want the one, stopped", exit, len(arms), engine.CallTimeout, len(arms) > 0 && r.timers.stopped(arms[0]))
	}
}

// releasedOnce requires the engine paused, the device released by the one
// release forwarded in this pause, confirmed, with no current output.
func (r *b782Rig) releasedOnce(when string) {
	r.t.Helper()
	sn := r.eng.Snapshot()
	_, unconfirmed := sn.ReleaseUnconfirmed()
	if _, empty := r.pauseState(); sn.State() != engine.Paused || !sn.DeviceReleased() || unconfirmed || !empty ||
		r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())) != 1 {
		r.t.Fatalf("%s: %v, device released %v, unconfirmed %v, no current output %v, records %v; want paused, one release, confirmed", when, sn.State(), sn.DeviceReleased(), unconfirmed, empty, r.records())
	}
}

// probeRelease waits for the release of the Pause origin names: where gated,
// it first holds the release forwarded and short of its record, the owner's
// snapshot saying the device was released, and requires the readiness
// predicate to wait there; then the snapshot and the complete record.
func (r *b782Rig) probeRelease(origin uint64, gated bool) {
	r.t.Helper()
	record := fmt.Sprintf("devreleased:%d:%d", r.sess.Load(), origin)
	if gated {
		r.await("the release forwarded and held short of its record", func() bool {
			return r.has("held:relappend") && r.eng.Snapshot().DeviceReleased()
		})
		if n, ready := r.count(fmt.Sprintf("devreleased:%d:", r.sess.Load())), r.releaseReady(origin); n != 0 || ready {
			r.t.Errorf("the released snapshot with %d matching records: ready %v; want still waiting", n, ready)
		}
		r.gRelAppend.Load().open()
	}
	r.await("the pause's release reported", func() bool { return r.releaseReady(origin) })
	r.await("the release's record", func() bool { return r.eng.Snapshot().DeviceReleased() && r.has(record) })
}

// barrier waits until the engine has taken every message posted before it:
// a position of the occurrence heard with a marker of its own, read back from
// the owner's snapshot.
func (r *b782Rig) barrier(heard engine.OccurrenceID) {
	r.t.Helper()
	mark := 1<<40 + r.marks.Add(1)
	r.session().ev.Position(engine.SessionID(r.sess.Load()), engine.Position{Occurrence: heard, Frames: mark})
	r.await("the engine's taking a position posted after the step", func() bool {
		p := r.eng.Snapshot().Position()
		return p.Occurrence == heard && p.Frames == mark
	})
}

// closedUnwritten requires the old successor's node opened once, closed and
// given nothing, prefill included, its occurrence installed nowhere.
func (r *b782Rig) closedUnwritten(when string) {
	r.t.Helper()
	old, v, g := r.old.Load(), r.k.View(), r.given()
	if v.Open || len(g) != 2 || g[1] != 0 || !r.has(fmt.Sprintf("closed:%d", old)) || r.count(fmt.Sprintf("opened:%d:", old)) != 1 || r.has(fmt.Sprintf("installed:%d", old)) {
		r.t.Fatalf("%s: node open %v, bytes by open %v, records %v; want the old successor's node opened once, closed, given nothing and installed nowhere", when, v.Open, g, r.records())
	}
}

// stoppedOn waits for the engine to stop on one fault, reason and detail, the
// old successor's open given nothing and its occurrence installed nowhere;
// unless waits, the producer's wait for a hand-off fails it at once.
func (r *b782Rig) stoppedOn(when string, reason engine.Reason, detail string, waits bool) {
	r.t.Helper()
	wait := fmt.Sprintf("unjudged:%d", r.old.Load())
	r.await(when, func() bool {
		s := r.eng.Snapshot()
		return !waits && r.has(wait) || s.State() == engine.Stopped && len(s.Faults()) > 0
	})
	if !waits && r.has(wait) {
		r.t.Fatalf("%s: the producer waited for a hand-off: %v", when, r.records())
	}
	s, g := r.eng.Snapshot(), r.given()
	if f := s.Faults(); len(f) != 1 || f[0].Reason != reason || f[0].Detail != detail || s.LastStop().Reason != engine.ReasonFault ||
		len(g) < 2 || g[1] != 0 || r.has(fmt.Sprintf("installed:%d", r.old.Load())) {
		r.t.Fatalf("%s: faults %+v, stop %+v, bytes by open %v, records %v; want one %s, %q, stopped for it, the old successor's open given nothing", when, f, s.LastStop(), g, r.records(), reason, detail)
	}
}

// expire lets the producer held at g go, its pending wake drained, fires the
// one timer armed at engine.CallTimeout, the wait's, and requires the
// activation's refusal of it, the engine's clock still and no second arm.
func (r *b782Rig) expire(when string, g *b782Gate) {
	r.t.Helper()
	r.drain()
	arms := r.timers.at(engine.CallTimeout)
	if len(arms) != 1 {
		r.t.Fatalf("%s: %d timers armed at %v; want the wait's one", when, len(arms), engine.CallTimeout)
	}
	g.open()
	r.timers.fire(arms[0])
	r.stoppedOn(when, engine.ReasonDeviceError, b782Refusal, true)
	if n := len(r.timers.at(engine.CallTimeout)); n != 1 {
		r.t.Fatalf("%s: %d timers armed at %v; want the wait's one alone", when, n, engine.CallTimeout)
	}
}

// playsFresh waits for the queue's end and requires the DSD entry's fresh
// occurrence alone installed, heard once and given content at hz and 24 bits
// on an open of its own, the old one handed off again, opened once and
// installed nowhere, with no skip and no fault.
func (r *b782Rig) playsFresh(hz int) {
	r.t.Helper()
	r.await("the queue's end", func() bool { s := r.eng.Snapshot(); return s.State() == engine.Stopped && s.LastStop().Reason != "" })
	s, old, fresh := r.eng.Snapshot(), r.old.Load(), r.fresh()
	if s.LastStop().Reason != engine.ReasonEndOfQueue || len(s.Faults()) != 0 || len(s.Skips()) != 0 {
		r.t.Fatalf("stopped %+v, faults %+v, skips %+v; want the queue's end alone", s.LastStop(), s.Faults(), s.Skips())
	}
	if fresh == 0 || !r.has(fmt.Sprintf("replan:%d", old)) || !r.has(fmt.Sprintf("returned:%d:<nil>", fresh)) || r.count(fmt.Sprintf("opened:%d:", old)) != 1 || r.has(fmt.Sprintf("installed:%d", old)) ||
		r.count(fmt.Sprintf("installed:%d", fresh)) != 1 || r.count(fmt.Sprintf("audible:%d", fresh)) != 1 || r.count(fmt.Sprintf("opened:%d:%d:S24_3LE:24", fresh, hz)) != 1 {
		r.t.Fatalf("records %v; want %d handed off again, opened once and installed nowhere, and %d alone installed and heard once, at %d Hz and 24 bits", r.records(), old, fresh, hz)
	}
	if g := r.given(); len(g) < 3 || g[1] != 0 || slices.Max(g[2:]) == 0 {
		r.t.Fatalf("bytes by open %v; want the PCM's, none to the old successor's open and the fresh one's content (a reopen's included)", g)
	}
}

// fresh is the DSD entry's occurrence the engine prepared after the old
// one, 0 before it did.
func (r *b782Rig) fresh() uint64 {
	for _, x := range r.records() {
		var entry uint32
		var id uint64
		if n, _ := fmt.Sscanf(x, "prepare:%d:%d", &entry, &id); n == 2 && entry == r.ids[1] && id != r.old.Load() {
			return id
		}
	}
	return 0
}

// given is the bytes each open of the node was given, in order.
func (r *b782Rig) given() []int {
	v := r.k.View()
	g := make([]int, len(v.OpenAt))
	for i, at := range v.OpenAt {
		end := v.GivenBytes
		if i+1 < len(v.OpenAt) {
			end = v.OpenAt[i+1]
		}
		g[i] = end - at
	}
	return g
}

// bGiven is the bytes the old successor's opens were given in v: every open
// after the predecessor's.
func bGiven(v alsapcm.KernelView) int {
	if len(v.OpenAt) < 2 {
		return 0
	}
	return v.GivenBytes - v.OpenAt[1]
}

// firstOf waits, under the watchdog, for the first of a Play's wait on the
// old successor's decision (native:waiting) and that successor's opens given
// more than base bytes, and says which came (B1233).
func (r *b782Rig) firstOf(base int) string {
	r.t.Helper()
	gave := r.k.When(func(v alsapcm.KernelView) bool { return bGiven(v) > base })
	waiting, stall := fmt.Sprintf("native:waiting:%d", r.old.Load()), time.After(alsapcm.Watchdog())
	for {
		r.mu.Lock()
		tick := r.tick
		r.mu.Unlock()
		if r.has(waiting) {
			return "waiting"
		}
		select {
		case <-gave:
			return "a byte came first"
		case <-tick:
		case <-stall:
			r.t.Fatalf("neither a Play's wait on b's decision nor a byte on b's opens within %v: %v", alsapcm.Watchdog(), r.records())
		}
	}
}

// steps are the old successor's sink steps recorded, activate and resume.
func (r *b782Rig) steps() (out []string) {
	for _, x := range r.records() {
		if s, ok := strings.CutSuffix(x, fmt.Sprintf(":%d", r.old.Load())); ok && (s == "native:activate" || s == "native:resume") {
			out = append(out, strings.TrimPrefix(s, "native:"))
		}
	}
	return out
}

// bOut is the old successor's native output, nil before its open.
func (r *b782Rig) bOut() *output {
	s := r.session()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, out := range s.outs {
		if uint64(out.occurrence) == r.old.Load() && out.native != nil {
			return out
		}
	}
	return nil
}

// playRest is the answer of a Play that activates the old successor: once its
// prefill's first bufferful is in and the writer waits, the kernel is granted
// the time that prefill needs past it, which the first takes none of (its
// plan's prefill less its sink's buffer); granted before, the time is the
// paused writer's to idle away. A Play that answers first answers as it is.
func (r *b782Rig) playRest(played <-chan error) error {
	r.t.Helper()
	select {
	case <-r.k.When(runningAndStarved):
	case err := <-played:
		return err
	case <-time.After(alsapcm.Watchdog()):
		r.t.Fatalf("neither b's prefill's first bufferful nor the Play's answer within %v: %v", alsapcm.Watchdog(), r.records())
	}
	out := r.bOut()
	p := out.native.Params()
	rate := int64(p.RateHz)
	frames := (rate*int64(out.plan.Prefill)+int64(time.Second)-1)/int64(time.Second) - int64(p.BufferFrames)
	r.k.Grant(time.Duration((frames*int64(time.Second) + rate - 1) / rate))
	return r.answer("the Play", played)
}

// drain takes a wake the producer has not taken yet while the test holds it
// outside its wait, so only what the test does next wakes it there.
func (r *b782Rig) drain() {
	select {
	case <-r.b.known(engine.SessionID(r.sess.Load())).wakeP:
	default:
	}
}

func (r *b782Rig) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, s)
	close(r.tick)
	r.tick = make(chan struct{})
}

func (r *b782Rig) records() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// b782Release is a release of the device the engine's events were handed:
// its session, the Pause it names and the occurrence whose sink released (0
// for none), or, legacy, a DeviceReleased, which names neither (B1233).
type b782Release struct {
	s      engine.SessionID
	origin uint64
	source engine.OccurrenceID
	legacy bool
}

// rel records x among the releases, apart from the log, and wakes the awaits.
func (r *b782Rig) rel(x b782Release) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rels = append(r.rels, x)
	close(r.tick)
	r.tick = make(chan struct{})
}

// releases is the releases recorded, in order.
func (r *b782Rig) releases() []b782Release {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.rels)
}

// count is how many records are s, or begin with s where it ends in ':'.
func (r *b782Rig) count(s string) (n int) {
	for _, x := range r.records() {
		if x == s || strings.HasSuffix(s, ":") && strings.HasPrefix(x, s) {
			n++
		}
	}
	return n
}

func (r *b782Rig) has(s string) bool { return r.count(s) > 0 }

// await waits for cond, asked again at every record and every change the
// engine publishes; the watchdog only diagnoses a stall.
func (r *b782Rig) await(what string, cond func() bool) {
	r.t.Helper()
	stall := time.After(alsapcm.Watchdog())
	for {
		r.mu.Lock()
		tick := r.tick
		r.mu.Unlock()
		changed := r.eng.Changed()
		if cond() {
			return
		}
		select {
		case <-tick:
		case <-changed:
		case <-stall:
			s := r.eng.Snapshot()
			r.t.Fatalf("%s did not come within %v: records %v, engine %v, faults %+v, stop %+v", what, alsapcm.Watchdog(), r.records(), s.State(), s.Faults(), s.LastStop())
		}
	}
}

func (r *b782Rig) gates() []*atomic.Pointer[b782Gate] {
	return []*atomic.Pointer[b782Gate]{&r.gAct, &r.gPub, &r.gUnj, &r.gStep, &r.gPrep, &r.gRel, &r.gFault,
		&r.gOpened, &r.gClosed, &r.gSinkRet, &r.gAnswer, &r.gPauseRet, &r.gDrained, &r.gRelEv, &r.gRelNo, &r.gRelSrc, &r.gLook,
		&r.gResumeRet, &r.gAnswered, &r.gDeciding, &r.gWrite, &r.gReport,
		&r.gWaiting, &r.gInst, &r.gCheck, &r.gClassify, &r.gRelAppend, &r.gPos, &r.gTickStop}
}

// hold holds the goroutine that reaches slot's gate while it is armed, once,
// saying so first.
func (r *b782Rig) hold(slot *atomic.Pointer[b782Gate], name string) {
	if g := slot.Load(); g.armed.CompareAndSwap(true, false) {
		r.add("held:" + name)
		<-g.gate
	}
}

// openAll opens every gate and lets go of the kernel's parks, then joins
// the rig's goroutines: the engine's cleanup runs it before it cancels, joins
// Run and waits for the backend.
func (r *b782Rig) openAll() {
	for _, g := range r.gates() {
		g.Load().armed.Store(false)
		g.Load().open()
	}
	for _, release := range r.parked {
		release()
	}
	r.bg.Wait()
}

// b782Gate holds, once armed, the first goroutine that reaches it until the
// test opens it.
type b782Gate struct {
	armed  atomic.Bool
	gate   chan struct{}
	opened sync.Once
}

func newB782Gate() *b782Gate { return &b782Gate{gate: make(chan struct{})} }

func (g *b782Gate) arm() *b782Gate { g.armed.Store(true); return g }

func (g *b782Gate) open() { g.opened.Do(func() { close(g.gate) }) }

// b782Backend is the backend as the rig's engine sees it: each session's
// events through the rig (b782Events), every Prepare recorded, the
// replacement's Prepare and the Release held at their gates short of it.
type b782Backend struct {
	*Backend
	r *b782Rig
}

func (w b782Backend) Start(ctx context.Context, req engine.StartRequest) error {
	w.r.sess.CompareAndSwap(0, uint64(req.Session))
	req.Events = b782Events{req.Events, w.r}
	return w.Backend.Start(ctx, req)
}

func (w b782Backend) Prepare(ctx context.Context, s engine.SessionID, after engine.OccurrenceID, next *engine.Occurrence) error {
	if next != nil {
		w.r.add(fmt.Sprintf("prepare:%d:%d", next.Entry, next.ID))
		if next.Entry == w.r.ids[1] && !w.r.old.CompareAndSwap(0, uint64(next.ID)) {
			w.r.hold(&w.r.gPrep, "prepare")
		}
	}
	err := w.Backend.Prepare(ctx, s, after, next)
	if next != nil {
		w.r.add(fmt.Sprintf("returned:%d:%v", next.ID, err))
	}
	return err
}

// Pause holds a successful answer at its gate before the engine hears it.
func (w b782Backend) Pause(ctx context.Context, s engine.SessionID) error {
	err := w.Backend.Pause(ctx, s)
	if err == nil {
		w.r.hold(&w.r.gPauseRet, "pauseret")
	}
	return err
}

// Resume records each entry and answer, the answer's error published first
// as the backend answered it (resumeErr), and holds a successful answer at its
// gate before the engine hears it.
func (w b782Backend) Resume(ctx context.Context, s engine.SessionID) (engine.ResumeResult, error) {
	w.r.add("bresume:enter")
	how, err := w.Backend.Resume(ctx, s)
	w.r.resumeErr.Store(&err)
	w.r.add(fmt.Sprintf("bresume:%v:%v", how, err))
	if err == nil {
		w.r.hold(&w.r.gResumeRet, "resumeret")
	}
	return how, err
}

func (w b782Backend) Release(ctx context.Context, s engine.SessionID) error {
	w.r.hold(&w.r.gRel, "release")
	return w.Backend.Release(ctx, s)
}

// b782Events are a session's events as the engine takes them, each optional
// one passed on (Replan, Details, NativePlan, CurrentOccurrence and the
// retiring tail's), those the rig reads recorded first (a current occurrence
// once passed on), and the fault held at its gate before the engine hears it.
type b782Events struct {
	engine.Events
	r *b782Rig
}

func (v b782Events) Prepared(s engine.SessionID, o engine.OccurrenceID, j engine.Join) {
	v.r.add(fmt.Sprintf("prepared:%d", o))
	v.Events.Prepared(s, o, j)
}

func (v b782Events) Refused(s engine.SessionID, o engine.OccurrenceID, u engine.Unplayable) {
	v.r.add(fmt.Sprintf("refused:%d:%s", o, u.Reason))
	v.Events.Refused(s, o, u)
}

func (v b782Events) Audible(s engine.SessionID, o engine.OccurrenceID) {
	v.r.add(fmt.Sprintf("audible:%d", o))
	v.Events.Audible(s, o)
}

func (v b782Events) Fault(s engine.SessionID, f engine.Fault) {
	v.r.add("fault:" + string(f.Reason))
	v.r.hold(&v.r.gFault, "fault")
	v.Events.Fault(s, f)
}

func (v b782Events) Replan(s engine.SessionID, o engine.OccurrenceID, why string) {
	v.r.add(fmt.Sprintf("replan:%d", o))
	v.Events.(engine.ReplanEvents).Replan(s, o, why)
}

func (v b782Events) Details(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	v.Events.(engine.DetailsEvents).Details(s, o, d)
}

func (v b782Events) NativePlan(s engine.SessionID, o engine.OccurrenceID, p engine.NativePlan) {
	v.Events.(engine.NativePlanEvents).NativePlan(s, o, p)
}

func (v b782Events) CurrentOccurrence(s engine.SessionID, o engine.OccurrenceID, p *engine.NativePlan) {
	v.Events.(engine.CurrentOccurrenceEvents).CurrentOccurrence(s, o, p)
	v.r.add(fmt.Sprintf("current:%d:%t", o, p != nil))
}

// DeviceReleased is held at its gate for a release no sink made, then
// recorded, naming no Pause, once the engine has been handed it, as a legacy
// release among the rig's releases too (B1233).
func (v b782Events) DeviceReleased(s engine.SessionID) {
	v.r.hold(&v.r.gRelNo, "relno")
	v.Events.DeviceReleased(s)
	v.r.rel(b782Release{s: s, legacy: true})
	v.r.add(fmt.Sprintf("devreleased:%d:0", s))
}

// DeviceReleasedFrom is DeviceReleased naming the Pause it releases, passed
// on where the engine takes it and as DeviceReleased where it does not, held
// at gRelNo or, naming a source, at gRelSrc, and recorded whole among the
// rig's releases once handed on (B1233).
func (v b782Events) DeviceReleasedFrom(s engine.SessionID, origin uint64, source engine.OccurrenceID) {
	if source == 0 {
		v.r.hold(&v.r.gRelNo, "relno")
	} else {
		v.r.hold(&v.r.gRelSrc, "relsrc")
	}
	if re, ok := v.Events.(interface {
		DeviceReleasedFrom(engine.SessionID, uint64, engine.OccurrenceID)
	}); ok {
		re.DeviceReleasedFrom(s, origin, source)
	} else {
		v.Events.DeviceReleased(s)
	}
	v.r.rel(b782Release{s: s, origin: origin, source: source})
	v.r.hold(&v.r.gRelAppend, "relappend")
	v.r.add(fmt.Sprintf("devreleased:%d:%d", s, origin))
}

func (v b782Events) Retiring(t engine.ReleaseToken, n engine.NativeEvent) {
	v.Events.(engine.NativeReleaseEvents).Retiring(t, n)
}

// b782Box is the fixture DAC whose firmware (firmwareBox) and playback
// altsets the test sets, each read a copy of the slice set last, whose values
// nothing changes.
type b782Box struct {
	firmwareBox
	mu   sync.Mutex
	alts []alsa.Altset
}

func (x *b782Box) PlaybackAltsets(int, int) ([]alsa.Altset, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.alts), nil
}

func (x *b782Box) set(a []alsa.Altset) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.alts = a
}

// b782Alts are the fixture DAC's altsets: stereo S24_3LE of 24 significant
// bits at rates and, with native, its DSD_U32_BE offer, each made anew.
func b782Alts(native bool, rates ...int) []alsa.Altset {
	two, one, alt, nat, b24, b32 := 2, 1, 2, 3, 24, 32
	a := []alsa.Altset{{Interface: &one, Altset: &alt, Formats: []string{"S24_3LE"}, Channels: &two, Rates: rates, Bits: &b24}}
	if native {
		a = append(a, alsa.Altset{Interface: &one, Altset: &nat, Formats: []string{"SPECIAL", "DSD_U32_BE"}, Channels: &two, Rates: []int{88200, 176400, 352800}, Bits: &b32})
	}
	return a
}

// b782Timers is the backend's AfterFunc as the test drives it: each arm kept
// with its duration, and fired by the test alone, once, unless stopped.
// onArm is told of each arm, and an arm of panicD panics once it is kept,
// once, when panicD is set.
type b782Timers struct {
	mu     sync.Mutex
	arms   []*b782Arm
	onArm  func(time.Duration)
	panicD atomic.Int64
	now    func() time.Duration
	stops  atomic.Int64 // the stops called
	panicS atomic.Bool  // the next stop panics, before it marks its arm
}

// fireDue fires, in the order they fall due, the arms neither stopped nor
// fired whose instant (at and d) is upTo or earlier.
func (x *b782Timers) fireDue(upTo time.Duration) {
	x.mu.Lock()
	var due []*b782Arm
	for _, a := range x.arms {
		if !a.stopped && !a.fired && a.at+a.d <= upTo {
			due = append(due, a)
		}
	}
	x.mu.Unlock()
	slices.SortStableFunc(due, func(a, b *b782Arm) int { return cmp.Compare(a.at+a.d, b.at+b.d) })
	for _, a := range due {
		x.fire(a)
	}
}

// b782ArmPanic is what an arm the test makes panic panics with.
const b782ArmPanic = "b782: the release timer's arm panics"

type b782Arm struct {
	d, at          time.Duration // its delay, and the time it was armed at (now)
	f              func()
	stopped, fired bool
}

func (x *b782Timers) afterFunc(d time.Duration, f func()) func() bool {
	a := &b782Arm{d: d, f: f}
	if x.now != nil {
		a.at = x.now()
	}
	x.mu.Lock()
	x.arms = append(x.arms, a)
	x.mu.Unlock()
	if x.onArm != nil {
		x.onArm(d)
	}
	if x.panicD.CompareAndSwap(int64(d), 0) {
		panic(b782ArmPanic)
	}
	return func() bool {
		if x.stops.Add(1); x.panicS.CompareAndSwap(true, false) {
			panic("b1186: the release timer's stop panics")
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		live := !a.stopped && !a.fired
		a.stopped = true
		return live
	}
}

func (x *b782Timers) at(d time.Duration) (out []*b782Arm) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, a := range x.arms {
		if a.d == d {
			out = append(out, a)
		}
	}
	return out
}

// state is how many arms of d there are, and the first with its flags, read
// under the fixture's lock.
func (x *b782Timers) state(d time.Duration) (n int, first *b782Arm, stopped, fired bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, a := range x.arms {
		if a.d == d {
			if n++; n == 1 {
				first, stopped, fired = a, a.stopped, a.fired
			}
		}
	}
	return n, first, stopped, fired
}

// stopped reports, under the fixture's lock, whether a was stopped.
func (x *b782Timers) stopped(a *b782Arm) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return a.stopped
}

func (x *b782Timers) fire(a *b782Arm) {
	x.mu.Lock()
	live := !a.stopped && !a.fired
	a.fired = true
	x.mu.Unlock()
	if live {
		a.f()
	}
}

// b782Clock is an engine's time that does not move: a timer for a later
// instant fires only when the test fires it (kept in arms), one due at once
// fires on a goroutine of its own, never inside At (engine.Clock), which wg
// counts.
type b782Clock struct {
	at   time.Time
	wg   sync.WaitGroup
	mu   sync.Mutex
	arms []*b782EngineArm
}

// b782EngineArm is a b782Clock's timer for a later instant, d after its
// arming.
type b782EngineArm struct {
	c       *b782Clock
	d       time.Duration
	f       func()
	stopped bool
}

func (a *b782EngineArm) Stop() bool {
	a.c.mu.Lock()
	defer a.c.mu.Unlock()
	live := !a.stopped
	a.stopped = true
	return live
}

// live is the timers of d armed and not stopped.
func (c *b782Clock) live(d time.Duration) (out []*b782EngineArm) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.arms {
		if a.d == d && !a.stopped {
			out = append(out, a)
		}
	}
	return out
}

func (c *b782Clock) Now() time.Time { return c.at }

func (c *b782Clock) AfterFunc(d time.Duration, f func()) engine.Timer { return c.At(c.at.Add(d), f) }

func (c *b782Clock) At(t time.Time, f func()) engine.Timer {
	if t.After(c.at) {
		a := &b782EngineArm{c: c, d: t.Sub(c.at), f: f}
		c.mu.Lock()
		c.arms = append(c.arms, a)
		c.mu.Unlock()
		return a
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		f()
	}()
	return b782Timer(true)
}

// b782Session is an isolated session of a backend over the fixture DAC,
// converting at every rate, its pause release a minute and its timers the
// test's: no engine and no goroutine of its own.
func b782Session(t *testing.T, timers *b782Timers, seams *Seams) (*Backend, *session) {
	t.Helper()
	st := nativeFixture(t)
	st.DACs[0].Choice = &dsdstate.Choice{Mode: dsdstate.ModeConvert, Revision: 1, SetAt: fixtureT0, SetBy: dsdstate.ByApp}
	pol := &DSDPolicy{Store: &fixtureStore{st: st}, Kernel: fixtureKernel, Box: &b782Box{alts: b782Alts(false, 44100, 88200, 176400)},
		Bound: func() (BoundDAC, bool) { return BoundDAC{Card: 5, Identity: fixtureUSB(), Enumeration: "test/2"}, true },
		Now:   func() time.Time { return fixtureT0 }}
	b, err := New(Config{Resolver: nativeFilesForRefusal{}, Locator: refuseLocator{}, DSD: pol, AfterFunc: timers.afterFunc, Seams: seams,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	b.RefreshDSD(true)
	s := newSession(b, 9)
	s.opts.PauseRelease, s.ev = time.Minute, &replans{}
	return b, s
}

// b782Sink is a sink that takes a Pause and a Close and holds nothing.
type b782Sink struct{ fixtureSink }

func (b782Sink) Pause() error { return nil }

// b782Timer is a b782Clock's timer that fired at once.
type b782Timer bool

func (t b782Timer) Stop() bool { return !bool(t) }
