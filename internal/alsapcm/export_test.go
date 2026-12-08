package alsapcm

import (
	"bytes"
	"context"
	"errors"
	"runtime/pprof"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/format"
)

// This file lends the fake kernel to the tests of the package alsapcm_test,
// the player's backend's (internal/player/playback) among them, which drive
// the real Sink through it: a test in another directory cannot reach this
// package's test files, and an external test package in this one can, but
// only through what this file exports.

// FakeKernel is the fake kernel as an external test drives it: one PCM node
// at card 5 device 0, the DAC that plays only the simulated time a test
// grants (newModel).
type FakeKernel struct {
	k *fakeKernel

	mu        sync.Mutex
	commanded func(SinkConfig, string) // OnCommand's
	lifeEnded func()                   // ParkNextLifeEnd's, for the next OpenNativeSink
	ending    func()                   // ParkNextEnding's, for the next OpenNativeSink
}

// NewFakeKernel is a fake node with the playback model on and the kernel's
// PAUSE offered, as USB audio does.
func NewFakeKernel(t *testing.T) *FakeKernel { return &FakeKernel{k: newModel(t)} }

// FakeEndpoint is the endpoint the fake node is, before Renumber.
func FakeEndpoint() Endpoint { return testEndpoint }

// Watchdog is how long the fake's tests wait for an event before they call
// it a hang (-watchdog).
func Watchdog() time.Duration { return *watchdog }

// Ordered is the bound an ordered wait uses: the watchdog itself (ordered).
func Ordered() time.Duration { return ordered() }

// Open opens the fake node as Open opens a real one, on the fake's clock: what
// the player's backend takes as its Config.OpenTone (B601), the console's test
// tone's own open.
func (tk *FakeKernel) Open(ep Endpoint, cfg Config) (*Device, error) {
	return open(tk.k, tk.k.now, ep, cfg)
}

// FailNextClose makes the next close of the node answer err once it has
// closed the node, and PanicAtNextClose makes it panic with v there: a close
// whose answer leaves it unknown what the caller holds (B601).
func (tk *FakeKernel) FailNextClose(err error) {
	tk.k.inspect(func(k *fakeKernel) { k.closeErr = err })
}

func (tk *FakeKernel) PanicAtNextClose(v any) {
	tk.k.inspect(func(k *fakeKernel) { k.closePanic = v })
}

// RefuseNextSetUp makes the next HW_PARAMS commit one channel, which the
// open's read-back refuses once the hardware is set: a refused setup that
// frees its parameters and closes its node.
func (tk *FakeKernel) RefuseNextSetUp() {
	tk.k.inspect(func(k *fakeKernel) {
		k.commit = func(p *hwParams) { p.setInteger(hwParamChannels, 1); k.commit = nil }
	})
}

// Rates sets the rates the DAC takes, in place of the eight the iFi GO bar
// lists.
func (tk *FakeKernel) Rates(hz ...uint32) {
	tk.k.inspect(func(k *fakeKernel) { k.hw.rates = append([]uint32(nil), hz...) })
}

// OpenSink opens a sink on the fake node, on the fake's clock: what the
// player's backend takes as its Config.OpenSink.
func (tk *FakeKernel) OpenSink(ctx context.Context, cfg SinkConfig) (*Sink, error) {
	k := tk.k
	return openSink(ctx, cfg, sinkSeams{open: func(ep Endpoint, c Config) (*Device, error) { return open(k, k.now, ep, c) }, now: k.now,
		commanded: func(op string) { tk.onCommand(cfg, op) }})
}

// OnCommand calls f each time a sink opened on the fake has handed its
// writer a command (pause, resume, recover, drain or drop), on the sender's
// goroutine as it begins to wait for the answer: a test learns that a
// command was sent, and that its sender waits on the writer, which the
// kernel may hold in a call. cfg is the sink's, as it was opened.
func (tk *FakeKernel) OnCommand(f func(cfg SinkConfig, op string)) {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	tk.commanded = f
}

func (tk *FakeKernel) onCommand(cfg SinkConfig, op string) {
	tk.mu.Lock()
	f := tk.commanded
	tk.mu.Unlock()
	if f != nil {
		f(cfg, op)
	}
}

// Formats sets what the DAC takes, in place of S16_LE, S24_3LE and S32_LE.
func (tk *FakeKernel) Formats(fs ...format.ALSAFormat) {
	tk.k.inspect(func(k *fakeKernel) {
		k.hw.formats = nil
		for _, f := range fs {
			k.hw.formats = append(k.hw.formats, sampleFormats[f].code)
		}
	})
}

// NoPause takes the kernel's PAUSE away: a pause is by zeros.
func (tk *FakeKernel) NoPause() { tk.k.inspect(func(k *fakeKernel) { k.hw.info &^= infoPause }) }

// Free lets the DAC play as fast as the waits need: no grant is needed.
func (tk *FakeKernel) Free() { tk.k.free() }

// Grant lets the DAC play d more of simulated time; Revoke takes back what
// is left of it.
func (tk *FakeKernel) Grant(d time.Duration) { tk.k.grant(d) }

func (tk *FakeKernel) Revoke() { tk.k.revoke() }

// Hold stops the DAC: what is left of a grant is taken back and Free ends,
// so no wait plays on, one for room or for a drain's end included, until the
// next Grant.
func (tk *FakeKernel) Hold() { tk.k.hold() }

// Play lets the DAC play d and returns once the writer has used it all and
// waits on the DAC for more.
func (tk *FakeKernel) Play(t *testing.T, d time.Duration) { tk.k.play(t, d) }

// Heard is the bytes the DAC consumed, across every open, and Given the
// bytes the kernel was given by every write.
func (tk *FakeKernel) Heard() []byte { return heard(tk.k) }

func (tk *FakeKernel) Given() []byte { return given(tk.k) }

// KernelView is what a test asks of the fake kernel at one moment.
type KernelView struct {
	// Opens and Closes count the node's opens and closes; Open is it open
	// now. Opened are the paths opened, in order.
	Opens, Closes int
	Open          bool
	Opened        []string
	// OpenAt is where each open's bytes begin in Given.
	OpenAt []int
	// Committed is the format the last HW_PARAMS committed, "" before one.
	Committed format.ALSAFormat
	// Appl and Consumed are the frames written and played since the last
	// PREPARE; Total the frames written across every open; GivenBytes the
	// bytes every write gave, across every open.
	Appl, Consumed, Total uint64
	GivenBytes            int
	// State is the stream's state as the kernel names it (RUNNING, PAUSED…).
	State string
	// Starved is a writer waiting on the DAC for time none was granted.
	Starved bool
	// Writes, Prepares, Pauses and Drains count those requests, and Refines
	// and HWParams HW_REFINE and HW_PARAMS.
	Writes, Prepares, Pauses, Drains int
	Refines, HWParams                int
	// Card is the card the node says it is.
	Card int
	// Asked is what each open of the node asked first, in order: the format
	// and the rate of its first HW_REFINE, the exact request an open makes;
	// none for an open that refined nothing.
	Asked []Ask
}

// Ask is one open's request: a format at a rate.
type Ask struct {
	Format format.ALSAFormat
	RateHz int
}

// formatOf is the format a code names among those this backend packs, PCM's
// and native DSD's, "" for none of them.
func formatOf(code uint32) format.ALSAFormat {
	for _, table := range []map[format.ALSAFormat]sampleFormat{sampleFormats, nativeFormats} {
		for name, sf := range table {
			if sf.code == code {
				return name
			}
		}
	}
	return ""
}

// view is the fake as a KernelView; k.mu is held.
func (k *fakeKernel) view() KernelView {
	v := KernelView{
		Opens: k.opens, Closes: k.closes, Open: k.isOpen, Opened: slices.Clone(k.opened), OpenAt: slices.Clone(k.openAt),
		Appl: k.appl, Consumed: k.consumed, Total: k.total, GivenBytes: len(k.played),
		State: State(k.state).String(), Starved: starved(k), Card: int(k.info.card),
	}
	if k.committed != nil {
		if f, ok := k.committed.maskOf(hwParamFormat).single(); ok {
			for name, sf := range sampleFormats {
				if sf.code == f {
					v.Committed = name
				}
			}
		}
	}
	for i, at := range k.openRefine {
		end := len(k.refines)
		if i+1 < len(k.openRefine) {
			end = k.openRefine[i+1]
		}
		if at >= end {
			continue
		}
		r := k.refines[at]
		f, _ := r.maskOf(hwParamFormat).single()
		rate, _ := r.intervalOf(hwParamRate).exact()
		v.Asked = append(v.Asked, Ask{Format: formatOf(f), RateHz: int(rate)})
	}
	for _, c := range k.calls {
		switch c {
		case ioctlWriteIFrames:
			v.Writes++
		case ioctlPrepare:
			v.Prepares++
		case ioctlDrain:
			v.Drains++
		case ioctlHWRefine:
			v.Refines++
		case ioctlHWParams:
			v.HWParams++
		}
	}
	v.Pauses = len(k.pauses)
	return v
}

// View is the fake now.
func (tk *FakeKernel) View() KernelView {
	var v KernelView
	tk.k.inspect(func(k *fakeKernel) { v = k.view() })
	return v
}

// When returns a channel closed once cond holds of the fake, asked after
// every call into it and every grant.
func (tk *FakeKernel) When(cond func(KernelView) bool) <-chan struct{} {
	return tk.k.when(func(k *fakeKernel) bool { return cond(k.view()) })
}

// Await waits for cond under the watchdog.
func (tk *FakeKernel) Await(t *testing.T, what string, cond func(KernelView) bool) {
	t.Helper()
	await(t, tk.When(cond), what)
}

// Renumber makes the node another card's, as a DAC unplugged and plugged in
// again comes back: INFO names card from now on, and its node is
// pcmC<card>D0p.
func (tk *FakeKernel) Renumber(card int) {
	tk.k.inspect(func(k *fakeKernel) { k.info.card = int32(card) })
}

// Probe runs the silent probe on the fake node, as Probe runs it on a real
// one: what the player's backend takes as its Config.Probe.
func (tk *FakeKernel) Probe(ep Endpoint, cfg ProbeConfig) (ProbeReport, error) {
	return probe(tk.k, ep, cfg)
}

// Exclusive makes an open of the node while it is open refused with EBUSY,
// as the kernel's exclusive open refuses a second open of a device with one
// substream.
func (tk *FakeKernel) Exclusive() { tk.k.inspect(func(k *fakeKernel) { k.exclusive = true }) }

// Busy makes every open refused with EBUSY, as while MPD holds the device,
// until it is called with false.
func (tk *FakeKernel) Busy(on bool) {
	tk.k.inspect(func(k *fakeKernel) {
		k.openErr = nil
		if on {
			k.openErr = errnoEBUSY
		}
	})
}

// Deny makes every open refused as a node this process may not open is,
// with EACCES, or EPERM with eperm set (the audio group owns the node, and
// the process is not in it), until it is called with on false.
func (tk *FakeKernel) Deny(on, eperm bool) {
	tk.k.inspect(func(k *fakeKernel) {
		k.openErr = nil
		switch {
		case on && eperm:
			k.openErr = errnoEPERM
		case on:
			k.openErr = errnoEACCES
		}
	})
}

// Unplug is the device going away: ENODEV to every call from now on.
func (tk *FakeKernel) Unplug() { tk.k.unplug() }

// XrunAt underruns the stream once frames frames have been written in all:
// the DAC ran dry.
func (tk *FakeKernel) XrunAt(frames uint64) {
	tk.k.inspect(func(k *fakeKernel) {
		k.at = append(k.at, fakeAt{frames: frames, do: func(k *fakeKernel) { k.state = stateXrun }})
	})
}

// FailStatusAt makes STATUS fail with an errno no state explains once frames
// frames have been written in all: a device error.
func (tk *FakeKernel) FailStatusAt(frames uint64) {
	tk.k.inspect(func(k *fakeKernel) {
		k.at = append(k.at, fakeAt{frames: frames, do: func(k *fakeKernel) { k.fail[ioctlStatus] = errno(5) }})
	})
}

// ParkNextWrite parks the next WRITEI_FRAMES inside the kernel call until
// release: never released, a kernel call that does not return.
func (tk *FakeKernel) ParkNextWrite() (parked <-chan struct{}, release func()) {
	return tk.k.parkNextWrite()
}

// ParkNextDrain parks the next DRAIN inside the kernel call until release,
// as ParkNextWrite parks a write.
func (tk *FakeKernel) ParkNextDrain() (parked <-chan struct{}, release func()) {
	return tk.k.parkNextDrain()
}

// ParkNextStatus parks the next STATUS inside the kernel call until release,
// as ParkNextWrite parks a write.
func (tk *FakeKernel) ParkNextStatus() (parked <-chan struct{}, release func()) {
	return tk.k.parkNextStatus()
}

// ParkNextPoll parks the next poll inside the kernel call until release,
// as ParkNextWrite parks a write: a sink's writer that the scheduler runs
// late, whose producer goes on handing it frames meanwhile.
func (tk *FakeKernel) ParkNextPoll() (parked <-chan struct{}, release func()) {
	return tk.k.parkNextPoll()
}

// ParkStatusAfterWritten parks the first STATUS after the kernel takes
// frames frames across its opens, before that STATUS reads the pointers.
func (tk *FakeKernel) ParkStatusAfterWritten(frames uint64) (parked <-chan struct{}, release func()) {
	gate, arrived := make(chan struct{}), make(chan struct{})
	tk.k.inspect(func(k *fakeKernel) {
		k.at = append(k.at, fakeAt{frames: frames, do: func(k *fakeKernel) {
			k.statusGate, k.statusParked = gate, arrived
		}})
	})
	var once sync.Once
	return arrived, func() { once.Do(func() { close(gate) }) }
}

// ParkStatusAfterPlayed holds the next STATUS once the kernel has played
// frames: parked closes when it is held, and release lets it answer.
func (tk *FakeKernel) ParkStatusAfterPlayed(frames uint64) (parked <-chan struct{}, release func()) {
	gate, arrived := make(chan struct{}), make(chan struct{})
	tk.k.inspect(func(k *fakeKernel) { k.statusPlayed = &fakeStatusAt{frames: frames, gate: gate, parked: arrived} })
	var once sync.Once
	return arrived, func() { once.Do(func() { close(gate) }) }
}

// AdvanceUnwatched lets the DAC play d while a kernel call is parked,
// before a wake-up reaches the writer, without waking a poll.
func (tk *FakeKernel) AdvanceUnwatched(d time.Duration) { tk.k.advanceUnwatched(d) }

// PanicAtNextClockRead makes the next read of the fake's clock panic with v:
// a sink's writer is the one goroutine that reads it, so the panic is the
// writer's.
func (tk *FakeKernel) PanicAtNextClockRead(v any) {
	tk.k.atNow(func() bool { return true }, func() { panic(v) })
}

// ParkClockReadAfter parks the first read of the fake's clock at or past d
// from the clock now until release, the read answering the clock as it was
// read: the sink's writer, the clock's one reader, held at that read with no
// sleep. A second may be armed while one holds the writer (B1227).
func (tk *FakeKernel) ParkClockReadAfter(d time.Duration) (parked <-chan struct{}, release func()) {
	var at time.Time
	tk.k.inspect(func(k *fakeKernel) { at = k.clock.Add(d) })
	arrived, gate := make(chan struct{}), make(chan struct{})
	ready := func() (ok bool) {
		tk.k.inspect(func(k *fakeKernel) { ok = !k.clock.Before(at) })
		return ok
	}
	tk.k.atNow(ready, func() { close(arrived); <-gate })
	var once sync.Once
	return arrived, func() { once.Do(func() { close(gate) }) }
}

// CheckClosedEach fails the test unless every open of the node was closed
// once and nothing reached it while closed.
func (tk *FakeKernel) CheckClosedEach(t *testing.T) { tk.k.checkClosedEach(t) }

// LogGoroutines records all stacks before a watchdog failure, while the
// stalled session still exists and before cleanup cancels it.
func LogGoroutines(t *testing.T) {
	t.Helper()
	var b bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&b, 2)
	t.Logf("goroutines at watchdog:\n%s", &b)
}

// HardwareFormats sets literal UAPI codes, without consulting either pack table.
func (tk *FakeKernel) HardwareFormats(codes ...uint32) {
	tk.k.inspect(func(k *fakeKernel) { k.hw.formats = append([]uint32(nil), codes...) })
}

// OpenNativeSink is the real native sink over the same simulated kernel.
func (tk *FakeKernel) OpenNativeSink(ctx context.Context, c DSDConfig) (*DSDSink, error) {
	tk.mu.Lock()
	lifeEnded, ending := tk.lifeEnded, tk.ending
	tk.lifeEnded, tk.ending = nil, nil
	tk.mu.Unlock()
	return openNativeBounded(ctx, c, nativeSeams{open: func(ep Endpoint, c Config) (*Device, error) { return openNative(tk.k, tk.k.now, ep, c) }, now: tk.k.now, at: tk.k.nativeAt, lifeEnded: lifeEnded, ending: ending})
}

// ParkNextEnding parks the next native sink's writer at its end, its node closed and its
// results recorded, before Done closes, until release (B1186).
func (tk *FakeKernel) ParkNextEnding() (parked <-chan struct{}, release func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	tk.mu.Lock()
	tk.ending = func() { close(entered); <-gate }
	tk.mu.Unlock()
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

// ParkNextLifeEnd parks the goroutine that revokes the next native sink
// OpenNativeSink opens, once that sink's life (the open's context) has
// ended and before it revokes the sink, until release: the moment a
// scheduler can leave between a life's end and its revocation, in which the
// sink's writer sees its life ended and no Immediate release begun (B765).
func (tk *FakeKernel) ParkNextLifeEnd() (parked <-chan struct{}, release func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	tk.mu.Lock()
	tk.lifeEnded = func() { close(entered); <-gate }
	tk.mu.Unlock()
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

// ParkNextOpen blocks the real opener below negotiation until released.
func (tk *FakeKernel) ParkNextOpen() (<-chan struct{}, func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	tk.k.inspect(func(k *fakeKernel) { k.openParked, k.openGate = entered, gate })
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

// ParkNextClose blocks the real native or PCM closer before its acknowledgement.
func (tk *FakeKernel) ParkNextClose() (<-chan struct{}, func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	tk.k.inspect(func(k *fakeKernel) { k.closeParked, k.closeGate = entered, gate })
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

// FailDrops makes every later DROP fail with EIO.
func (tk *FakeKernel) FailDrops() {
	tk.k.inspect(func(k *fakeKernel) { k.fail[ioctlDrop] = errno(5) })
}

// OpenNativeSinkWithCleanupError injects a teardown failure after a real open.
func (tk *FakeKernel) OpenNativeSinkWithCleanupError(ctx context.Context, c DSDConfig, where string) (*DSDSink, error) {
	a := &nativeAuditSys{sys: tk.k}
	s, e := openNativeBounded(ctx, c, nativeSeams{open: func(ep Endpoint, c Config) (*Device, error) { return openNative(a, tk.k.now, ep, c) }, now: tk.k.now, at: tk.k.nativeAt})
	if e != nil {
		return nil, e
	}
	switch where {
	case "drop":
		tk.k.inspect(func(k *fakeKernel) { k.fail[ioctlDrop] = errno(5) })
	case "hw_free":
		tk.k.inspect(func(k *fakeKernel) { k.fail[ioctlHWFree] = errno(5) })
	case "close":
		a.closeErr = errors.New("injected close failure")
	}
	return s, nil
}
