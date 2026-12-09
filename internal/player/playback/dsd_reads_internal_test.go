package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/format"
)

// secretValue is what dsdReads' tests' panics carry, which no error may show.
const secretValue = "a value the panic carries: /srv/music/Secret/Track.dsf"

// errReported is the error the tests' report answers for a panic.
var errReported = errors.New("player backend: a test's goroutine panicked; the bridge's log has why")

// eventLog is the order the source and the content closed in and a release ran.
type eventLog struct {
	mu  sync.Mutex
	evs []string
}

func (l *eventLog) add(e string) { l.mu.Lock(); l.evs = append(l.evs, e); l.mu.Unlock() }

func (l *eventLog) get() []string { l.mu.Lock(); defer l.mu.Unlock(); return slices.Clone(l.evs) }

// gatedAnswer is what a gatedSource's read answers: planes' bytes, error or panic.
type gatedAnswer struct {
	p0, p1 string
	err    error
	panic  any
}

// gatedSource is a DSD source whose reads wait for the answer the test sends, as
// a file's on a mount that hangs wait, began taking one value as each begins.
type gatedSource struct {
	log         *eventLog
	reads       atomic.Int32
	began       chan struct{}
	answer      chan gatedAnswer
	closePanics bool
}

func (g *gatedSource) ReadDSD(_ context.Context, dst [][]byte) (int, error) {
	g.reads.Add(1)
	g.began <- struct{}{}
	a := <-g.answer
	if a.panic != nil {
		panic(a.panic)
	}
	n := copy(dst[0], a.p0)
	copy(dst[1][:n], a.p1)
	return n, a.err
}

func (g *gatedSource) Close() error {
	g.log.add("source")
	if g.closePanics {
		panic(secretValue)
	}
	return nil
}

func (g *gatedSource) Seek(context.Context, int64) error { return nil }

func (g *gatedSource) Format() format.NativeDSD { return format.NativeDSD{} }

// loggedCloser is a content's logged closer; with in set it closes in, then waits for gate.
type loggedCloser struct {
	log      *eventLog
	in, gate chan struct{}
}

func (c *loggedCloser) Close() error {
	if c.in != nil {
		close(c.in)
		<-c.gate
	}
	c.log.add("content")
	return nil
}

// readsRig is a dsdReads over a gatedSource and maybe a loggedCloser: exits
// takes a value as each reader goroutine returns, and reports keeps each panic.
type readsRig struct {
	*dsdReads
	src     *gatedSource
	content *loggedCloser
	log     *eventLog
	exits   chan struct{}
	reports eventLog
}

func newReadsRig(withContent bool) *readsRig {
	l := &eventLog{}
	r := &readsRig{src: &gatedSource{log: l, began: make(chan struct{}, 8), answer: make(chan gatedAnswer)}, log: l, exits: make(chan struct{}, 8)}
	var closer io.Closer
	if withContent {
		r.content = &loggedCloser{log: l}
		closer = r.content
	}
	r.dsdReads = &dsdReads{DSDDecoder: r.src, closer: closer, life: context.Background(),
		spawn:  func(f func()) { go func() { defer func() { r.exits <- struct{}{} }(); f() }() },
		report: func(where string, p any) error { r.reports.add(fmt.Sprint(where, ": ", p)); return errReported }}
	return r
}

// readResult is one ReadDSD's answer and its planes.
type readResult struct {
	n   int
	err error
	p   [][]byte
}

// readAsync calls ReadDSD for n bytes a plane on a goroutine of its own.
func (r *readsRig) readAsync(ctx context.Context, n int) <-chan readResult {
	ch := make(chan readResult, 1)
	go func() {
		p := [][]byte{make([]byte, n), make([]byte, n)}
		m, err := r.ReadDSD(ctx, p)
		ch <- readResult{m, err, p}
	}()
	return ch
}

// abandoned starts a read of n bytes a plane and ends its wait once the source's
// read has begun: the call answers (0, context.Canceled), that read unanswered.
func (r *readsRig) abandoned(t *testing.T, n int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	got := r.readAsync(ctx, n)
	waitFor(t, r.src.began, "the source's read to begin")
	cancel()
	if res := recv(t, got, "the abandoned call's answer"); res.n != 0 || res.err != context.Canceled {
		t.Fatalf("the abandoned call answered %d bytes, %v; want 0 and its context's error", res.n, res.err)
	}
}

// recv receives from ch, 30 s at most.
func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("waited 30 s for %s", what)
	}
	var zero T
	return zero
}

// TestAnAbandonedSourceReadIsDeliveredWholeAndClosedOnce (backlog B768): a
// converted occurrence's source (dsdReads) answers a call whose context ends at
// once and leaves its read in flight, which the next calls hand on whole and in
// order, starting no other; it closes the decoder and then the content once,
// never under a read, a panic on its reader reported; and a release handed over
// while its close waits for a read runs once, after that close.
func TestAnAbandonedSourceReadIsDeliveredWholeAndClosedOnce(t *testing.T) {
	data := gatedAnswer{p0: "0123456789", p1: "abcdefghij"}
	planes := func(res readResult) string { return string(res.p[0][:res.n]) + "|" + string(res.p[1][:res.n]) }
	t.Run("a cancelled wait returns at once and starts no second read", func(t *testing.T) {
		r := newReadsRig(true)
		r.abandoned(t, 10)
		got := r.readAsync(context.Background(), 10)
		r.src.answer <- data
		res := recv(t, got, "the next call's answer")
		if got := planes(res); got != "0123456789|abcdefghij" || res.err != nil || r.src.reads.Load() != 1 {
			t.Fatalf("the next call: %q, %v after %d reads; want the read in flight's bytes, one read", got, res.err, r.src.reads.Load())
		}
	})
	t.Run("the read is handed on across smaller reads, its error after its bytes", func(t *testing.T) {
		r := newReadsRig(true)
		r.abandoned(t, 10)
		r.src.answer <- gatedAnswer{p0: data.p0, p1: data.p1, err: io.EOF}
		waitFor(t, r.exits, "the reader to leave its result")
		for i, want := range []string{"0123|abcd", "4567|efgh", "89|ij"} {
			res := recv(t, r.readAsync(context.Background(), 4), "a smaller call's answer")
			if got := planes(res); got != want || (res.err == io.EOF) != (i == 2) || res.err != nil && res.err != io.EOF {
				t.Fatalf("call %d: %q, %v; want %q, io.EOF with the last bytes alone", i+2, got, res.err, want)
			}
		}
		got := r.readAsync(context.Background(), 4)
		waitFor(t, r.src.began, "a read of its own once the result was handed on")
		r.src.answer <- gatedAnswer{err: io.EOF}
		if res := recv(t, got, "the next read's answer"); res.n != 0 || res.err != io.EOF || r.src.reads.Load() != 2 {
			t.Fatalf("after the result: %d bytes, %v after %d reads; want its own read's error alone", res.n, res.err, r.src.reads.Load())
		}
	})
	t.Run("a close under a read closes the source and the content once, after the read", func(t *testing.T) {
		for _, panics := range []bool{false, true} {
			r := newReadsRig(true)
			r.src.closePanics = panics
			r.abandoned(t, 10)
			if err1, err2 := r.Close(), r.Close(); err1 != nil || err2 != nil || len(r.log.get()) != 0 {
				t.Fatalf("Close under a read: %v, %v, closed %v; want nil and nothing closed", err1, err2, r.log.get())
			}
			r.src.answer <- data
			waitFor(t, r.exits, "the reader to close and leave")
			reports := r.reports.get()
			if evs := r.log.get(); !slices.Equal(evs, []string{"source", "content"}) || (len(reports) == 1) != panics || panics && !strings.Contains(reports[0], secretValue) {
				t.Fatalf("source's close panics %v: closed %v, reported %q; want the source then the content, once, a panic reported", panics, evs, reports)
			}
		}
	})
	t.Run("a panic in the read is reported and the report's error is the read's", func(t *testing.T) {
		r := newReadsRig(true)
		got := r.readAsync(context.Background(), 10)
		waitFor(t, r.src.began, "the read to begin")
		r.src.answer <- gatedAnswer{panic: secretValue}
		res := recv(t, got, "the read's answer")
		if reports := r.reports.get(); res.n != 0 || res.err != errReported || len(reports) != 1 || !strings.Contains(reports[0], secretValue) {
			t.Fatalf("a read that panicked answered %d bytes, %v, reported %q; want the report's error", res.n, res.err, reports)
		}
	})
	t.Run("a close after an abandoned read finished unclaimed closes both once", func(t *testing.T) {
		for _, content := range []bool{true, false} {
			r := newReadsRig(content)
			r.abandoned(t, 10)
			r.src.answer <- data
			waitFor(t, r.exits, "the reader to leave its result")
			_, _ = r.Close(), r.Close()
			want := []string{"source"}
			if content {
				want = append(want, "content")
			}
			n, err := r.ReadDSD(context.Background(), [][]byte{make([]byte, 4), make([]byte, 4)})
			if evs := r.log.get(); !slices.Equal(evs, want) || n != 0 || err == nil || r.src.reads.Load() != 1 {
				t.Fatalf("with content %v: closed %v, a read after answered %d, %v after %d reads; want %v and an error, no read", content, evs, n, err, r.src.reads.Load(), want)
			}
		}
	})
	t.Run("a release handed over runs once, after the close", func(t *testing.T) {
		release := func(r *readsRig) func() { return func() { r.log.add("release") } }
		closedThenReleased := []string{"source", "content", "release"}
		for _, sourcePanics := range []bool{false, true} {
			r := newReadsRig(true)
			r.src.closePanics = sourcePanics
			r.abandoned(t, 10)
			_ = r.Close()
			if r.keep(release(r)) || len(r.log.get()) != 0 {
				t.Fatalf("handed over with the close pending: told to release now, or %v done", r.log.get())
			}
			r.src.answer <- data
			waitFor(t, r.exits, "the reader to close and release")
			if evs := r.log.get(); !slices.Equal(evs, closedThenReleased) {
				t.Fatalf("source's close panics %v: %v; want %v", sourcePanics, evs, closedThenReleased)
			}
		}
		// The content's close under way, the read returned: the hand-over is
		// kept and returns at once.
		r := newReadsRig(true)
		r.content.in, r.content.gate = make(chan struct{}), make(chan struct{})
		r.abandoned(t, 10)
		_ = r.Close()
		r.src.answer <- data
		waitFor(t, r.content.in, "the reader in the content's close")
		kept := make(chan bool, 1)
		go func() { kept <- r.keep(release(r)) }()
		if recv(t, kept, "the hand-over during the close") {
			t.Fatal("handed over during the close: told to release now")
		}
		close(r.content.gate)
		waitFor(t, r.exits, "the reader to release")
		if evs := r.log.get(); !slices.Equal(evs, closedThenReleased) {
			t.Fatalf("handed over during the close: %v; want %v", evs, closedThenReleased)
		}
		// Never closed, or closed with no read in flight: release now.
		r = newReadsRig(true)
		before := r.keep(release(r))
		_ = r.Close()
		if after := r.keep(release(r)); !before || !after || !slices.Equal(r.log.get(), []string{"source", "content"}) {
			t.Fatalf("never closed: release now %v; closed: %v, %v; want both now, the wrapper releasing nothing", before, after, r.log.get())
		}
	})
}
