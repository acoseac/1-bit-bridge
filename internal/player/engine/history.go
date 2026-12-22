package engine

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Binding is the file an occurrence opened, for the local history (B1041):
// the path the library index stores, empty where untrusted, and its stat.
type Binding struct {
	Path string
	File os.FileInfo
}

// Same reports whether o is b's file by path, identity, size and mtime, never
// by path alone; an unknown file is the same as none, itself included.
func (b Binding) Same(o Binding) bool {
	return b.Path != "" && b.Path == o.Path && os.SameFile(b.File, o.File) &&
		b.File.Size() == o.File.Size() && b.File.ModTime().Equal(o.File.ModTime())
}

// Heard is a history sample (B1041): Frames of the occurrence's own content
// heard in its session, a high-water from zero that leaves its From out, at
// RateHz, as measured at Measured, and the file its open bound.
type Heard struct {
	Occurrence OccurrenceID
	Frames     int64
	RateHz     int
	Measured   time.Time
	Binding    Binding
}

// HistoryEvents is an Events that takes history samples (B1041), an addition
// as DetailsEvents is: in play order, an occurrence's before the next one's
// Audible and its session's release acknowledgement. Most follow their
// occurrence's Audible, but a first Write the sink holds can give a positive
// sample before it, and the release's teardown, one measurement of each sink
// once the reporter has ended, can give an occurrence's first positive sample
// with no Audible at all, and a sample after its session's fault.
type HistoryEvents interface {
	Heard(s SessionID, h Heard)
}

// HistorySink writes the local history's sealed plays (B1041), one at a time
// on the engine's worker: nil is written, ErrHistoryRefused retires the play
// and stops capture, and any other error or a panic is unknown, tried again.
type HistorySink interface {
	Write(ctx context.Context, p Play) error
}

// ErrHistoryRefused is a HistorySink's permanent refusal (B1041).
var ErrHistoryRefused = errors.New("player: the local history refused a play")

// Play is one sealed play of the local history (B1041): its event ID, when it
// was first heard (Unix nanoseconds, UTC), the player that heard it, the
// source, the file its open bound and the frames of its own content heard, at
// RateHz.
type Play struct {
	EventID  string
	HeardAt  int64
	Producer string
	Source   string
	Binding  Binding
	Frames   int64
	RateHz   int
}

// HistoryDrain bounds the shutdown's wait for the worker (B1041), historyCap
// the plays held, each with its ID, and backoff doubles from historyBackoff.
const (
	HistoryDrain   = 5 * time.Second
	historyCap     = 64
	historyBackoff = 100 * time.Millisecond
)

// history is the engine's local history (B1041): plays, held, waits and closed
// are the owner's, the sink the worker's; ids, made ahead, and finals pass
// between. held is the sealed plays, in order, that wait for the open play
// waits, which a seek carried, to seal first, however long that takes: a
// pause, then the rest of that play, unless a dropped seek, the release, a
// stop or the shutdown seals it sooner. That keeps the order, and the held
// plays are lost if the process dies first.
type history struct {
	sink    HistorySink
	clk     clock
	ids     chan string
	finals  chan Play
	plays   map[OccurrenceID]*play
	held    []Play
	waits   OccurrenceID
	closed  bool
	stopped atomic.Bool  // a refusal stopped capture
	refused atomic.Int64 // plays not captured
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
}

// play is an occurrence's open play: seg is the session whose samples add to
// it, 0 while a seek carries it to the next, and last what that session's
// samples reached; none is a play capture refused, which writes nothing.
type play struct {
	Play
	seg  SessionID
	last int64
	none bool
}

// newHistory is cfg's history with its IDs made, or nil with no sink.
func newHistory(cfg Config, clk clock) *history {
	if cfg.History == nil {
		return nil
	}
	n := cmp.Or(cfg.seams.historyCap, historyCap)
	hs := &history{sink: cfg.History, clk: cmp.Or(cfg.seams.historyClock, clk), ids: make(chan string, n),
		finals: make(chan Play, n), plays: map[OccurrenceID]*play{}, done: make(chan struct{})}
	hs.ctx, hs.cancel = context.WithCancel(context.Background())
	for range n {
		hs.ids <- uuid.NewString()
	}
	return hs
}

// onHeard takes a history sample (B1041), received at at, its reading of the
// clock under the sender lock (Heard). One received at or past its session's
// release deadline is refused before anything else; what closes a history on
// that deadline is sent under the same lock, so the owner takes one received
// before it first, however late, and it counts. A play's own
// session alone adds to it, what its samples rose by, and another session's
// sample nothing, but the first of the session a seek's target starts: it
// continues the play on the same file at the same rate, or seals it and is
// taken for a new one. A new play needs positive frames on a trusted path of
// an occurrence its session, unclosed, may count (histEligible), and a place,
// taken with its ID: with none, or capture stopped, it is refused and admits
// nothing later.
func (e *Engine) onHeard(id SessionID, smp Heard, at time.Time) {
	hs := e.hist
	if hs == nil {
		return
	}
	s := e.o.sessions[id]
	if s != nil && s.releaseCall != nil && !at.Before(s.releaseCall.deadline) {
		return
	}
	p := hs.plays[smp.Occurrence]
	if p != nil && p.seg != id {
		if p.seg != 0 || s == nil || s.histClosed {
			return
		}
		if p.RateHz == smp.RateHz && p.Binding.Same(smp.Binding) {
			p.seg, p.last = id, 0
		} else {
			hs.seal(smp.Occurrence)
			p = nil
		}
	}
	if p == nil {
		if s == nil || s.histClosed || smp.Frames <= 0 || smp.Binding.Path == "" || !e.histEligible(s, smp.Occurrence) {
			return
		}
		at := smp.Measured
		if at.IsZero() {
			at = e.clk.Now()
		}
		p = &play{seg: id, Play: Play{HeardAt: at.UnixNano(), Producer: e.cfg.PlayerUUID, Source: e.cfg.HistorySource,
			Binding: smp.Binding, RateHz: smp.RateHz}}
		if !hs.stopped.Load() {
			select {
			case p.EventID = <-hs.ids:
			default:
			}
		}
		if p.none = p.EventID == ""; p.none {
			hs.refused.Add(1)
		}
		hs.plays[smp.Occurrence] = p
	}
	if d := smp.Frames - p.last; d > 0 {
		p.Frames += d
		p.last = smp.Frames
	}
}

// histEligible reports whether s may count occurrence oid's first evidence
// (B1041): one whose crossing s accepted, whatever edits followed, or a
// hand-off it holds, of an entry the queue holds, with no edit or replan
// against it or what it crossed, as onAudible asks of a crossing.
func (e *Engine) histEligible(s *session, oid OccurrenceID) bool {
	i := s.index(oid)
	if i >= 0 && s.chain[i].stage == stageAudible {
		return true
	}
	if i < 0 || !e.o.q.has(s.chain[i].entry) {
		return false
	}
	for _, c := range s.chain[1 : i+1] {
		if c.unwanted != "" || c.replan != "" {
			return false
		}
	}
	return true
}

// closeHistory closes s's history (B1041) once, at the first of its release's
// acknowledgement, its deadline and the shutdown's end: each play its samples
// add to, or a seek carries for no session, is sealed, but the one the seek
// still pending carries on, to which no session adds until the next one's.
func (e *Engine) closeHistory(s *session) {
	hs := e.hist
	if hs == nil || s.histClosed {
		return
	}
	s.histClosed = true
	for _, occ := range slices.Sorted(maps.Keys(hs.plays)) {
		if p := hs.plays[occ]; p.seg == s.id || p.seg == 0 {
			if sk := e.o.seek; sk != nil && sk.occ == occ {
				p.seg = 0
			} else {
				hs.seal(occ)
			}
		}
	}
}

// seal ends occ's play (B1041), the one operation every path that ends a play
// takes: a positive one goes to the worker once, its place keeping room for
// it, in order, so one sealed while an earlier play a seek carries is open is
// held, with those sealed after it, until that play seals, and then follows
// it; a refused one writes nothing, so nothing waits for it.
func (hs *history) seal(occ OccurrenceID) {
	if hs == nil || hs.plays[occ] == nil {
		return
	}
	p := hs.plays[occ]
	delete(hs.plays, occ)
	switch {
	case p.none:
	case occ == hs.waits:
		hs.held = append([]Play{p.Play}, hs.held...)
	default:
		hs.held = append(hs.held, p.Play)
	}
	if occ == hs.waits || hs.waits == 0 {
		hs.waits = 0
		for o, c := range hs.plays {
			if c.seg == 0 && !c.none && o < occ && o > hs.waits && len(hs.held) > 0 {
				hs.waits = o
			}
		}
	}
	if hs.waits == 0 && !hs.closed {
		for _, h := range hs.held {
			hs.finals <- h
		}
		hs.held = nil
	}
}

// sealCarried seals occ's play while a seek carries it (B1041), its seek
// dropped or its session not started.
func (hs *history) sealCarried(occ OccurrenceID) {
	if hs != nil && hs.plays[occ] != nil && hs.plays[occ].seg == 0 {
		hs.seal(occ)
	}
}

// work writes each final in turn (B1041), the same one again after an error or
// a panic, past a jittered backoff doubling to a minute; a refusal retires it and
// stops capture, its context's end abandons the rest; each done refills an ID
// until that end, which comes only once admission has closed for good.
func (hs *history) work(e *Engine) {
	defer close(hs.done)
	var wrote, retried, refused, abandoned int
	for p := range hs.finals {
		for wait := historyBackoff; ; wait = min(2*wait, time.Minute) {
			if hs.ctx.Err() != nil {
				abandoned++
				break
			}
			err := hs.write(e, p)
			if err == nil {
				wrote++
				break
			}
			if errors.Is(err, ErrHistoryRefused) {
				refused++
				hs.stopped.Store(true)
				e.log.Warn("player: the local history refused a play; capture stops", "class", "refused")
				break
			}
			retried++
			woke := make(chan struct{})
			t := hs.clk.AfterFunc(wait/2+rand.N(wait/2), func() { close(woke) })
			select {
			case <-woke:
			case <-hs.ctx.Done():
				t.Stop()
			}
		}
		if hs.ctx.Err() == nil {
			hs.ids <- uuid.NewString()
		}
		if e.sm.historyDone != nil {
			e.sm.historyDone()
		}
	}
	e.log.Info("player: the local history's worker ended", "written", wrote, "retried", retried, "refused", refused,
		"abandoned", abandoned, "notCaptured", hs.refused.Load())
}

// write is one attempt at p; a panic is an attempt whose outcome is unknown.
func (hs *history) write(e *Engine, p Play) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e.logPanic("the local history's write", r)
			err = errors.New("player: a local history write panicked")
		}
	}()
	return hs.sink.Write(hs.ctx, p)
}

// drainHistory seals the rest, closes admission and waits HistoryDrain at most
// for the worker, then ends its context and warns: a write under way outlives Run.
func (e *Engine) drainHistory() {
	hs := e.hist
	if hs == nil || hs.closed {
		return
	}
	for _, occ := range slices.Sorted(maps.Keys(hs.plays)) {
		hs.seal(occ)
	}
	hs.stop()
	over := make(chan struct{})
	t := hs.clk.AfterFunc(HistoryDrain, func() { close(over) })
	defer t.Stop()
	select {
	case <-hs.done:
	case <-over:
		hs.cancel()
		e.log.Warn("player: the local history did not drain in time; what it had not written is abandoned", "timeout", HistoryDrain)
	}
}

// stop closes the history's admission, once.
func (hs *history) stop() {
	if !hs.closed {
		hs.closed = true
		close(hs.finals)
	}
}
