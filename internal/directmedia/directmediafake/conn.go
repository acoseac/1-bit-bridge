package directmediafake

import (
	"bytes"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// Conn is a fake transport for one response, on a Facts clock: a
// ResponseWriter whose body the test reads, and the response's write
// deadline (directmedia.WriteDeadline), which a Guard's Deadline seam hands
// out through ConnDeadline. While the test holds its writes each blocks
// until the test lets it go, or until the deadline has passed on the clock
// when the test pokes it, which ends it short (Partial bytes taken) with
// the error a transport's deadline gives; a write that finds the deadline
// passed takes nothing. Safe for concurrent use.
type Conn struct {
	facts *Facts
	hdr   http.Header

	// Partial is how many bytes a write the deadline ends takes.
	Partial int

	mu        sync.Mutex
	status    int
	body      bytes.Buffer
	writes    int
	held      bool
	flushHeld bool
	flushErr  error
	flushN    int
	deadline  time.Time
	cleared   int

	entered  chan int
	release  chan struct{}
	letFlush chan struct{}
	flushes  chan int
	poke     chan struct{}
	sets     chan time.Time
	looks    chan time.Time
}

// NewConn is a transport on f's clock whose writes go through at once.
func NewConn(f *Facts) *Conn {
	return &Conn{facts: f, hdr: http.Header{}, entered: make(chan int, 4096),
		release: make(chan struct{}), letFlush: make(chan struct{}), flushes: make(chan int, 4096),
		poke: make(chan struct{}, 1), sets: make(chan time.Time, 4096), looks: make(chan time.Time, 4096)}
}

// HoldFlush makes every flush from now hold what the writes took in the
// transport until the test lets it go (LetFlush), or until a poke finds the
// deadline passed on the clock, which ends it with the deadline's error.
func (c *Conn) HoldFlush() {
	c.mu.Lock()
	c.flushHeld = true
	c.mu.Unlock()
}

// FailFlush makes every flush from now answer err, as a transport whose
// client went away does.
func (c *Conn) FailFlush(err error) {
	c.mu.Lock()
	c.flushErr = err
	c.mu.Unlock()
}

// LetFlush lets the flush held now go, within d, reporting whether one took
// it.
func (c *Conn) LetFlush(d time.Duration) bool {
	select {
	case c.letFlush <- struct{}{}:
		return true
	case <-time.After(d):
		return false
	}
}

// Flushes is each flush's index as it begins.
func (c *Conn) Flushes() <-chan int { return c.flushes }

// Flush hands on what the writes took; see HoldFlush and FailFlush. A
// flush that finds the deadline passed answers the deadline's error.
func (c *Conn) Flush() error {
	c.mu.Lock()
	held, err, i := c.flushHeld, c.flushErr, c.flushN
	c.flushN++
	c.mu.Unlock()
	c.flushes <- i
	for held {
		select {
		case <-c.letFlush:
			return err
		case <-c.poke:
			now, expired := c.facts.Now(), c.expired()
			c.looks <- now
			if expired {
				return os.ErrDeadlineExceeded
			}
		}
	}
	if c.expired() {
		return os.ErrDeadlineExceeded
	}
	return err
}

// Header is the response's header.
func (c *Conn) Header() http.Header { return c.hdr }

// WriteHeader records the first status.
func (c *Conn) WriteHeader(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status == 0 {
		c.status = code
	}
}

// Write takes p, at once or once the test lets it go; see Conn.
func (c *Conn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.status == 0 {
		c.status = http.StatusOK
	}
	i := c.writes
	c.writes++
	held := c.held
	c.mu.Unlock()
	c.entered <- i
	if held {
		for {
			select {
			case <-c.release:
			case <-c.poke:
				now, expired := c.facts.Now(), c.expired()
				c.looks <- now
				if expired {
					n := min(c.Partial, len(p))
					c.take(p[:n])
					return n, os.ErrDeadlineExceeded
				}
				continue
			}
			break
		}
	}
	if c.expired() {
		return 0, os.ErrDeadlineExceeded
	}
	c.take(p)
	return len(p), nil
}

func (c *Conn) take(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.body.Write(p)
}

// expired reports whether a deadline is set and has passed on the clock.
func (c *Conn) expired() bool {
	c.mu.Lock()
	d := c.deadline
	c.mu.Unlock()
	return !d.IsZero() && !c.facts.Now().Before(d)
}

// Hold makes every write from now block until it is let go.
func (c *Conn) Hold() {
	c.mu.Lock()
	c.held = true
	c.mu.Unlock()
}

// Unhold makes the writes after the one held go through at once.
func (c *Conn) Unhold() {
	c.mu.Lock()
	c.held = false
	c.mu.Unlock()
}

// Let lets the write held now go, within d, reporting whether one took it.
func (c *Conn) Let(d time.Duration) bool {
	select {
	case c.release <- struct{}{}:
		return true
	case <-time.After(d):
		return false
	}
}

// Poke has a held write look at its deadline again, the clock moved.
func (c *Conn) Poke() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// Entered is each write's index as it begins.
func (c *Conn) Entered() <-chan int { return c.entered }

// Sets is each deadline Set made, as a time on the clock.
func (c *Conn) Sets() <-chan time.Time { return c.sets }

// Looks is the clock's time at each look a held write took at its deadline
// on a poke, before it ended or went on waiting.
func (c *Conn) Looks() <-chan time.Time { return c.looks }

// Status is the first status written, 0 for none.
func (c *Conn) Status() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Body is the bytes the writes took.
func (c *Conn) Body() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.body.Bytes()...)
}

// Writes is how many writes began.
func (c *Conn) Writes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

// Deadline is the write deadline set, zero for none.
func (c *Conn) Deadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline
}

// Cleared is how many times the deadline was lifted.
func (c *Conn) Cleared() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cleared
}

// Set bounds the writes to at on the clock.
func (c *Conn) Set(at time.Time) error {
	c.mu.Lock()
	c.deadline = at
	c.mu.Unlock()
	c.sets <- at
	return nil
}

// Clear lifts the deadline.
func (c *Conn) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = time.Time{}
	c.cleared++
	return nil
}

// ConnDeadline is a Guard's Deadline seam for a response written to a Conn,
// found through each writer's Unwrap: its Conn, or one whose Set refuses,
// as a writer that reaches no transport does.
func ConnDeadline(w http.ResponseWriter) directmedia.WriteDeadline {
	for {
		if c, ok := w.(*Conn); ok {
			return c
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return noDeadline{}
		}
		w = u.Unwrap()
	}
}

// AcceptDeadline is a Guard's Deadline seam that takes every deadline and
// enforces none: a test's writer, an httptest.ResponseRecorder among them,
// reaches no transport.
func AcceptDeadline(http.ResponseWriter) directmedia.WriteDeadline { return acceptDeadline{} }

type acceptDeadline struct{}

func (acceptDeadline) Set(time.Time) error { return nil }
func (acceptDeadline) Clear() error        { return nil }
func (acceptDeadline) Flush() error        { return nil }

// noDeadline is a writer that reaches no transport.
type noDeadline struct{}

func (noDeadline) Set(time.Time) error { return http.ErrNotSupported }
func (noDeadline) Clear() error        { return http.ErrNotSupported }
func (noDeadline) Flush() error        { return http.ErrNotSupported }

// WallDeadline is a Guard's Deadline seam over a real transport for a Guard
// on f's clock, where f is NewWallFacts': production's ResponseDeadline,
// each instant set at the wall time it stands for.
func (f *Facts) WallDeadline(w http.ResponseWriter) directmedia.WriteDeadline {
	return wallDeadline{WriteDeadline: directmedia.ResponseDeadline(w), f: f}
}

type wallDeadline struct {
	directmedia.WriteDeadline
	f *Facts
}

func (d wallDeadline) Set(at time.Time) error { return d.WriteDeadline.Set(d.f.Wall(at)) }

var _ directmedia.WriteDeadline = (*Conn)(nil)
