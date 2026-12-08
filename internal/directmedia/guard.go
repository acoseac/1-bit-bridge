package directmedia

import (
	"net/http"
	"time"
)

// The byte routes' guard: the one place a byte route asks the classifier,
// counts what it serves and holds a body to the library hold (the plan's
// §5, §6.3, and the library hold's contract). Serve makes one, only while
// directMedia.enabled or directMedia.hostedTenant is on at its start, and
// hands it to both surfaces.

// WriteDeadline is one response's write deadline on its transport.
type WriteDeadline interface {
	// Set bounds the response's writes, and its flushes, to at.
	Set(at time.Time) error
	// Clear lifts it.
	Clear() error
	// Flush hands the transport what the response's writer still holds.
	Flush() error
}

// ResponseDeadline is production's WriteDeadline for w: its
// http.ResponseController's, at on the Reader's clock, the wall clock;
// where no transport is reached (a writer that unwraps to none), Set
// answers http.ErrNotSupported, which refuses the body.
func ResponseDeadline(w http.ResponseWriter) WriteDeadline {
	return responseDeadline{rc: http.NewResponseController(w)}
}

type responseDeadline struct{ rc *http.ResponseController }

func (d responseDeadline) Set(at time.Time) error { return d.rc.SetWriteDeadline(at) }

func (d responseDeadline) Clear() error { return d.rc.SetWriteDeadline(time.Time{}) }

func (d responseDeadline) Flush() error { return d.rc.Flush() }

// GuardConfig is a Guard's.
type GuardConfig struct {
	// Facts is the Reader serve runs.
	Facts Facts
	// Polls tells an eligible body's renewer of each poll: the Reader's
	// PollSignal.
	Polls Polls
	// Now is the Reader's clock; nil for time.Now.
	Now func() time.Time
	// Learned is the facts learned from the signer; nil for none.
	Learned *Learned
	// Counters is the counts the metrics socket serves.
	Counters *Counters
	// LibraryRoot is directMedia.libraryRoot, as the config's path
	// resolution writes it.
	LibraryRoot string
	// Deadline is the seam a test hands a writer's deadline through; nil
	// for ResponseDeadline.
	Deadline func(http.ResponseWriter) WriteDeadline
	// Hosted is directMedia.hostedTenant (B1004 PR 3h): the library hold
	// covers every request but a routed track's. HoldOnly is the guard serve
	// makes under it with direct media off, which keeps no counters, classes
	// what it admits not_migrated or local_variant, and leaves the console's
	// rendition ids as they were (DirectMedia).
	Hosted, HoldOnly bool
}

// Guard is the byte routes' guard. Safe for concurrent use.
type Guard struct {
	cfg GuardConfig
}

// DirectMedia reports whether g is direct media's guard: false for none and
// for a hold-only one.
func (g *Guard) DirectMedia() bool { return g != nil && !g.cfg.HoldOnly }

// Hosted reports whether g holds a hosted tenant's whole library.
func (g *Guard) Hosted() bool { return g != nil && g.cfg.Hosted }

// NewGuard is a guard over cfg.
func NewGuard(cfg GuardConfig) *Guard {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Deadline == nil {
		cfg.Deadline = ResponseDeadline
	}
	return &Guard{cfg: cfg}
}

// Admit decides req, after the route's open and before any header, from
// the snapshot the Reader holds now, its X-Client-Version read from r.
// Where it refuses, it counts the refusal and answers no writer: the route
// writes the refusal and returns. Where it admits, body is the writer the
// route serves the body through, which counts it in its class, and end,
// which the route defers, joins what the body started; a held body (an
// eligible original's, or under the hosted switch any but a routed track's)
// is admitted by its rule, playback at the library hold's epoch and an
// export on the hold trail's run, its write deadline set from the hold's
// confirmation and extended at each poll its rule confirms, and each of its
// writes asked of its rule, a body the rule stops admitting cut at once:
// onCut, where set, is told just before the handler is aborted. A held body
// whose write deadline cannot be set is refused, before its first byte.
func (g *Guard) Admit(w http.ResponseWriter, r *http.Request, req Request, onCut func()) (d Decision, body http.ResponseWriter, end func()) {
	next := g.cfg.Polls.Next()
	s := g.cfg.Facts.Snapshot()
	now := g.cfg.Now()
	req.ClientVersion = r.Header.Get("X-Client-Version")
	d = Classify(req, g.state(s, now))
	if d.Refused() {
		g.cfg.Counters.refuse(d.Refusal)
		return d, nil, func() {}
	}
	cw := &countingWriter{ResponseWriter: w, counter: g.cfg.Counters.counter(d.Class), get: r.Method == http.MethodGet,
		head: r.Method == http.MethodHead}
	if d.Epoch == 0 && d.Since == 0 {
		return d, cw, func() {}
	}
	h := &bodyHold{g: g, cw: cw, epoch: d.Epoch, since: d.Since, class: d.Class, dl: g.cfg.Deadline(w), surface: req.Surface,
		onCut: onCut, stop: make(chan struct{}), done: make(chan struct{})}
	if err := h.dl.Set(holdDeadline(s.Hold)); err != nil {
		g.cfg.Counters.refuse(RefusalPolicyUnavailable)
		pkgLog.Warn("direct media: a held body was refused, its write deadline cannot be set", "class", string(d.Class),
			"surface", req.Surface.String())
		return Decision{Refusal: RefusalPolicyUnavailable}, nil, func() {}
	}
	cw.hold = h
	go h.renew(next)
	return d, cw, h.end
}

// state is what the classifier decides from, the snapshot s at now, as the
// guard's own requests and the resolver's alike are decided.
func (g *Guard) state(s *Snapshot, now time.Time) State {
	st := State{Snapshot: s, LibraryRoot: g.cfg.LibraryRoot, Now: now, Hosted: g.cfg.Hosted, DirectMedia: !g.cfg.HoldOnly}
	if g.cfg.Learned != nil {
		st.Learned = g.cfg.Learned
	}
	return st
}

// holdDeadline is when a write admitted on h's confirmation must have
// ended: the earlier of its confirmation's bound and its file's validUntil.
func holdDeadline(h Hold) time.Time {
	d := h.CheckedAt.Add(ConfirmBound)
	if h.ValidUntil.Before(d) {
		return h.ValidUntil
	}
	return d
}

// bodyHold holds one body to the library hold by its rule, asked before
// each write: the playback rule (Hold.AdmitsAt at the epoch it was admitted
// at), or an export's under the hosted switch (Hold.ExportAdmitsAt, the
// trail on the run it was admitted on, B1004 PR 3h); and a renewer that
// extends the write deadline at each poll whose snapshot its rule admits,
// so a slow or paused reader under an admitting hold is never cut, and a
// write blocked past the hold's change ends within the confirmation's bound.
type bodyHold struct {
	g       *Guard
	cw      *countingWriter
	epoch   int64
	since   uint64
	class   Class
	dl      WriteDeadline
	surface Surface
	onCut   func()
	cutDone bool
	stop    chan struct{}
	done    chan struct{}
}

// admits is the body's rule now: a playback body's on the Reader's own
// clock (Facts.HoldAdmits), an export's on the guard's (passes).
func (h *bodyHold) admits() bool {
	if h.since == 0 {
		return h.g.cfg.Facts.HoldAdmits(h.epoch)
	}
	return h.passes(h.g.cfg.Facts.Snapshot(), h.g.cfg.Now())
}

// passes reports whether s admits the body at now by its rule: the
// playback rule at its epoch, or the export rule with s's trail still on
// the body's run.
func (h *bodyHold) passes(s *Snapshot, now time.Time) bool {
	if h.since == 0 {
		return s.Hold.AdmitsAt(h.epoch, now)
	}
	return s.HoldTrail.Since == h.since && s.Hold.ExportAdmitsAt(now)
}

// renew extends the deadline at each poll whose snapshot the body's rule
// admits, waiting on next and then on each poll's next, until end.
func (h *bodyHold) renew(next <-chan struct{}) {
	defer close(h.done)
	for {
		select {
		case <-h.stop:
			return
		case <-next:
		}
		next = h.g.cfg.Polls.Next()
		s := h.g.cfg.Facts.Snapshot()
		now := h.g.cfg.Now()
		if h.passes(s, now) {
			_ = h.dl.Set(holdDeadline(s.Hold))
		}
	}
}

// cut ends a body its rule no longer admits: said at Info with its class,
// its surface and the bytes it took, never a path; onCut told; then the
// handler aborted, which ends the response short of its length.
func (h *bodyHold) cut(written int64) {
	h.cutDone = true
	pkgLog.Info("direct media: the library hold cut a body it no longer admits",
		"class", string(h.class), "surface", h.surface.String(), "bytes", written)
	if h.onCut != nil {
		h.onCut()
	}
	panic(http.ErrAbortHandler)
}

// end flushes a body written and not cut under its deadline, its renewer
// running (flushed): a flush that answers has handed the body over, and the
// transport may still hold some of it for flow-control credit, no deadline
// of the library hold's on it (quic-go up to 1,452 bytes of a stream). A
// response no body of which reaches the wire (a HEAD's, one of a status sent
// with none, one no write gave a byte, as http.ServeContent's 412) is
// flushed with no hold asked and never cut. The renewer is joined whatever
// the flush does, a panic in it included; then the body is cut where its
// flush did not stand, or its deadline lifted. A panic under way only joins
// the renewer.
func (h *bodyHold) end() {
	p := recover()
	cut := false
	func() {
		defer func() { close(h.stop); <-h.done }()
		switch {
		case p != nil || h.cutDone || h.cw.status == 0:
		case !h.cw.bodied() || h.cw.written == 0:
			_ = h.dl.Flush()
		default:
			cut = !h.flushed()
		}
	}()
	switch {
	case p != nil:
		panic(p)
	case cut:
		h.cut(h.cw.written)
	case !h.cutDone:
		_ = h.dl.Clear()
	}
}

// flushed asks the hold, then flushes: false where the hold no longer
// admits the body, nothing handed on, or the flush fails on the deadline or
// once the hold no longer admits it; any other failure is a client gone.
func (h *bodyHold) flushed() bool {
	if !h.admits() {
		return false
	}
	err := h.dl.Flush()
	return err == nil || (!isDeadline(err) && h.admits())
}
