package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// owner is the state the owner goroutine alone reads and writes, and New
// before it starts.
type owner struct {
	gen          uint64
	genDirty     bool // a controller-visible change since the last publish
	dirty        bool // any change since the last publish
	persistDirty bool // a change of what the queue file holds

	q        *queue
	token    uint32
	selected uint32
	repeat   bool
	shuffle  bool
	res      reservation

	state    State
	then     Intent
	starting bool
	// seek is a seek's target while no session plays it: during the release
	// the seek made, and while the transport is paused at it with no session
	// (seek.go). The session started at the target takes it.
	seek        *seekTarget
	at          *startAt               // a play's position no session plays yet (PlayIDAt, seek.go)
	sess        *session               // the session starting, live or releasing
	sessions    map[SessionID]*session // every session whose release is not yet acknowledged
	unconfirmed *ReleaseInfo
	audible     Audible
	track       *Track // the occurrence heard (hear): replaced, never written to, once published
	tracks      uint64 // the occurrences heard
	detailsN    uint64 // the changes of what is known of the content heard
	pos         Position
	join        *Join
	resumed     ResumeResult
	resumeErr   string
	lastStop    StopInfo
	attempt     Attempt         // the last play attempt (attempted)
	skips       map[uint32]Skip // replaced, never written to, once published
	pass        map[uint32]bool // the entries refused since the last start or queue change
	faults      []Fault         // replaced, never written to, once published
	output      OutputState
	maint       *maintHold
	persist     PersistState
	// configs are the configuration reservations held, by lease
	// (ReserveConfiguration): while one is, nothing starts.
	configs map[ConfigLease]struct{}

	waiters []waiter
	outbox  []answered
	notes   []note
	parked  []*command
	// decisions are the step's decisions for WithCommandDecision's readers,
	// handed over once it has published (flushDecisions).
	decisions []decision
	// drainAt is where drainParked took the command it runs from, so a
	// command parked again keeps its place in its lane; -1 otherwise.
	drainAt  int
	calls    map[uint64]*call
	nextCall uint64
	nextSess uint64
	nextOcc  uint64

	closing    bool
	phase      shutdownPhase
	writerDone bool
	graceOver  bool
	finished   bool
	grace      timer
}

// waiter is a command answered when the transport settles: no start and no
// release under way. play is a command that asked for playback, and its
// answer is the first outcome recorded for that playback, whatever later
// commands do: decided is set by that outcome, and err is it, nil once the
// playback began, the session started for it heard (playBegan), and
// otherwise why it did not happen (playFailed): a later command that
// replaced the session started for it before it was heard (replaced)
// among them. So a later Play that plays never answers for an earlier one,
// and nothing that stops a playback after it began is the answer of the
// command that asked for it.
//
// sess is the session started for a play command (startSession), and 0
// while it waits behind a release or a pending intent: the session that
// starts once the release is acknowledged is started for it, and for every
// other command waiting so. Only sess's Audible decides it, and the settle
// answers it nil only while sess is the session playing. The engine's own
// move past an entry refused at its start hands it on to the session that
// follows (carry), and carried marks it until that session starts: a Next,
// Previous, PlayID or PlayIndex sent meanwhile that moves the pending target
// replaces the playback the engine was moving on to, and supersedes it
// (replacedCarry), where the commands that set the pending intent
// themselves, and one that names the entry already pending, share the
// session after the release.
type waiter struct {
	c       *command
	play    bool
	sess    SessionID
	carried bool
	decided bool
	err     error
	at      Reason // the reason its session decided a play at a position with (B1009)
	atSet   bool   // whether its session decided it
}

// shutdownPhase is how far shutdown has got.
type shutdownPhase int

const (
	phaseRunning shutdownPhase = iota
	// phaseReleasing waits for the session's release to settle and for a
	// reservation write under way.
	phaseReleasing
	// phaseFlushing waits for the writer to write the newest revision and
	// exit.
	phaseFlushing
	// phaseJoining waits shutdownGrace for backend calls still under way.
	phaseJoining
)

// start loads what the files hold and publishes the first snapshot. It
// runs in New: the owner has not started, so it may wait on the files.
func (e *Engine) start() error {
	o := &e.o
	o.q = emptyQueue
	o.sessions = map[SessionID]*session{}
	o.configs = map[ConfigLease]struct{}{}
	o.calls = map[uint64]*call{}
	o.gen = 1
	o.drainAt = -1

	rf, err := e.loadReserve()
	if err != nil {
		return err
	}
	idsBase, tokBase := uint64(rf.IDs), uint64(rf.Tokens)
	if qf, entries := e.loadQueue(); qf != nil {
		o.q = newQueue(entries)
		o.selected, o.repeat = qf.Selected, qf.Repeat
		if qf.dangling != 0 {
			e.log.Warn("player: the queue file's selection is not in its queue; the queue loads with nothing selected",
				"path", e.cfg.QueuePath, "selected", qf.dangling)
		}
		idsBase = max(idsBase, qf.IDs.Reserved)
		if qf.IDs.Next > 0 {
			idsBase = max(idsBase, qf.IDs.Next-1)
		}
		tokBase = max(tokBase, qf.Tokens.Reserved, uint64(qf.Tokens.Current))
		for _, en := range entries {
			idsBase = max(idsBase, uint64(en.id))
		}
	}
	o.res.ids, o.res.tokens = startCounter(idsBase), startCounter(tokBase)
	if o.res.ids.exhausted() || o.res.tokens.exhausted() {
		return refuse("start", ReasonIDsExhausted, "the player's ID or token space is exhausted; no value can be handed out without reuse; with the service stopped, run bridge reset-player --discard-floor")
	}
	ids, tokens := o.res.ids.target(), o.res.tokens.target()
	if err := e.reserve(ids, tokens); err != nil {
		o.res.failed = err
		e.log.Warn("player: the reservation of this run could not be written; inserts and the other edits that advance the token are refused until one is", "path", e.cfg.ReservePath, "err", err)
	} else {
		o.res.ids.durable, o.res.tokens.durable = ids, tokens
	}

	// The run's token is published only once a durable reservation covers
	// it: after a reservation write that failed there is none (0) until an
	// edit's reservation lands,
	// so two such starts never publish one token twice.
	if !o.res.tokens.exhausted() && !o.res.tokens.needs() {
		o.token = o.res.tokens.take()
	}
	if o.res.stuckQueue != "" {
		e.w.off = true
	}
	o.state = Stopped
	o.dirty = true
	e.publishIfDirty()
	return nil
}

// loadReserve refuses an unknown floor. Queue recovery must never reset it.
func (e *Engine) loadReserve() (reserveFile, error) {
	path := e.cfg.ReservePath
	data, err := e.sm.readFile(path, maxReserveFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			for _, name := range []string{"player-uuid", "player-initialized"} {
				if _, err := os.Lstat(filepath.Join(e.cfg.DataDir, name)); !errors.Is(err, os.ErrNotExist) {
					return reserveFile{}, fmt.Errorf("player floor is missing; run bridge reset-player --discard-floor")
				}
			}
			return reserveFile{}, nil
		}
	}
	var f reserveFile
	if err == nil {
		f, err = decodeReserve(data)
	}
	if err != nil {
		if kind := fsutil.NotAFileKind(err); kind != "" {
			return f, fmt.Errorf("%s is a %s, not a file: move it aside and restore the original floor, or run bridge reset-player --discard-floor: %w", path, kind, err)
		}
		return f, fmt.Errorf("read player reservation: %w; restore read access or use a newer bridge for a newer version; for a lost floor run bridge reset-player --discard-floor", err)
	}
	return f, nil
}

// loadQueue reads the queue file: none is an empty queue, and a bad one is
// moved aside and the queue starts empty.
func (e *Engine) loadQueue() (*queueFile, []entry) {
	path := e.cfg.QueuePath
	data, err := e.readBounded(path, maxQueueFileBytes)
	if err == nil && data == nil {
		return nil, nil
	}
	var f *queueFile
	var entries []entry
	if err == nil {
		f, entries, err = decodeQueue(data)
		// Version 1 was written only on development boxes; its entries
		// belong to the running identity. Version 2 names its writer.
		if err == nil && f.Version == 2 && f.UUID != e.cfg.PlayerUUID {
			err = refuse("load queue", ReasonQueueIdentity, "the queue belongs to another player identity")
		}
	}
	if err != nil {
		if !e.moveAside("queue file", path, err) {
			e.o.res.stuckQueue = path
		}
		return nil, nil
	}
	return f, entries
}

// loop is the owner: one command, message or shutdown step at a time,
// and a snapshot after each that changed anything. An owner that leaves by
// a panic abandons the engine on its way out.
func (e *Engine) loop(ctx context.Context) {
	finished := false
	defer func() {
		if !finished {
			e.abandon()
		}
	}()
	e.spawn(e.w.run)
	if hs := e.hist; hs != nil { // drainHistory waits for its done; wg alone counts it (giveBack)
		e.wg.Add(1)
		go func() { defer e.wg.Done(); hs.work(e) }()
	}
	stop := ctx.Done()
	for !e.o.finished {
		select {
		case c := <-e.cmds:
			e.admit(c)
		case m := <-e.msgs:
			e.handle(m)
		case <-stop:
			stop = nil
			e.beginShutdown()
		}
		e.advance()
	}
	e.finish()
	finished = true
}

// abandon is the owner leaving by a panic, which goes on to Run's caller:
// the shutdown never runs, so the engine ends what it would have, without
// the owner. Every backend call's context ends (a Start under way gives up);
// the queue file's writer writes the newest revision it was handed, a
// snapshot's that was whole, and exits; and done closes, so a command is
// answered closed and a backend's event, a timer or a write's report returns
// at once, where each would wait for an owner that is gone once its buffer
// filled. What the backend holds is not released here: the owner is the
// engine's only caller of the backend, and its caller has the backend
// release it (serve's player, Backend's ReleaseAll).
func (e *Engine) abandon() {
	e.lifeCancel()
	e.w.stopWriting()
	if hs := e.hist; hs != nil { // admission closed, the worker stopped (B1041)
		hs.stop()
		hs.cancel()
	}
	e.doneOnce.Do(func() { close(e.done) })
}

// advance does what the last step made possible: parked commands, a seek's
// target nothing is to play any more, waiters whose transport has settled,
// and the next steps of a shutdown.
func (e *Engine) advance() {
	e.drainParked()
	e.settleSeek()
	e.settleAt()
	e.settleWaiters()
	e.publishIfDirty()
	e.flushDecisions()
	if e.o.closing {
		for {
			phase := e.o.phase
			e.shutdownStep()
			if e.o.phase == phase || e.o.finished {
				break
			}
		}
		e.publishIfDirty()
		e.flushDecisions()
	}
	e.sendReplies()
}

// beginShutdown refuses every mutation from now on, answers every command
// still waiting, and releases the session.
func (e *Engine) beginShutdown() {
	o := &e.o
	o.closing = true
	o.phase = phaseReleasing
	e.touched()
	for _, c := range o.parked {
		e.answer(c, reply{err: closing(c)})
	}
	o.parked = nil
	// A waiter's answer and a backend call's waiter's carry ErrShutdownAnswer
	// (marked), which a parked command's does not (B1352 round 3).
	for _, w := range o.waiters {
		e.answer(w.c, reply{err: waited(marked(closing(w.c)))})
	}
	o.waiters = nil
	for _, c := range o.calls {
		if c.waiter != nil {
			e.answer(c.waiter, reply{err: marked(closing(c.waiter))})
			c.waiter = nil
		}
	}
	if o.maint != nil {
		if o.maint.waiter != nil {
			e.answer(o.maint.waiter, reply{err: closing(o.maint.waiter)})
		}
		if k := o.maint.check; k != nil {
			e.releaseStops(k, closing)
		}
		o.maint.timer.Stop()
		o.maint = nil
		e.visible()
	}
	o.then = IntentStop
	if s := o.sess; s != nil && (s.phase == sessStarting || s.phase == sessLive) {
		e.releaseSession(s, IntentStop, StopInfo{Reason: ReasonStopped, Detail: "the engine is shutting down"})
	}
}

// closing is c's refusal once shutdown has begun.
func closing(c *command) error {
	return refuse(c.op.String(), ReasonClosed, "the engine is shutting down")
}

// shutdownStep moves shutdown on by one phase when the last one is done.
func (e *Engine) shutdownStep() {
	o := &e.o
	switch o.phase {
	case phaseReleasing:
		if (o.sess != nil && o.sess.phase == sessReleasing) || o.res.inflight {
			return
		}
		o.phase = phaseFlushing
		e.w.stopWriting()
	case phaseFlushing:
		if !o.writerDone {
			return
		}
		o.phase = phaseJoining
		e.lifeCancel()
		if len(o.calls) > 0 {
			o.grace = e.clk.AfterFunc(shutdownGrace, func() { e.post(msgGraceOver{}) })
		}
	case phaseJoining:
		if len(o.calls) > 0 && !o.graceOver {
			return
		}
		o.finished = true
	}
}

// finish abandons the backend calls still under way, logging each, and
// ends Run.
func (e *Engine) finish() {
	o := &e.o
	for _, c := range o.calls {
		var id SessionID
		if c.sess != nil {
			id = c.sess.id
		}
		e.log.Warn("player: abandoned a backend call that did not return; its goroutine outlives Run", "call", c.kind.String(), "session", uint64(id))
	}
	e.abandoned.Store(int64(len(o.calls)))
	if o.grace != nil {
		o.grace.Stop()
	}
	for _, s := range o.sessions {
		s.stopTimers()
		e.closeHistory(s)
	}
	if b := o.res.bound; b != nil {
		b.Stop()
	}
	e.lifeCancel()
	e.publishIfDirty()
	e.flushDecisions()
	e.sendReplies()
	e.drainHistory()
	e.doneOnce.Do(func() { close(e.done) })
}

// lane is which parked commands a command keeps its order among: a command
// waits behind the parked commands of its lane, never another lane's.
type lane int

const (
	// laneNone never waits: Stop, the output's reports, the maintenance
	// commands, the modes and the configuration reservation's two commands.
	laneNone lane = iota
	// laneValues is the edits that take new IDs or tokens: they wait for a
	// reservation write that has not landed, at most ReserveTimeout.
	laneValues
	// laneTransport is the transport commands but Stop: Play, Pause and the
	// seeks wait for a Pause or a Resume under way, and Pause and the seeks
	// for a start.
	laneTransport
	lanes
)

// lane is o's lane.
func (o op) lane() lane {
	switch o {
	case opInsert, opDelete, opDeleteAll:
		return laneValues
	case opPlay, opPause, opNext, opPrevious, opPlayID, opPlayIndex, opSeekAbsolute, opSeekRelative:
		return laneTransport
	}
	return laneNone
}

// admit takes c from its caller: a context that has ended, or a caller that
// abandoned c as its context ended (command.admission), means it does not
// run; blocked, or behind a parked command of its lane, it waits its turn.
func (e *Engine) admit(c *command) {
	if e.sm.admitted != nil {
		e.sm.admitted(c)
	}
	if err := c.ctx.Err(); err != nil {
		e.answer(c, reply{err: notAdmitted(c.op.String(), err)})
		return
	}
	if e.sm.checked != nil {
		e.sm.checked(c)
	}
	if !c.admission.CompareAndSwap(admissionPending, admissionAdmitted) {
		// Its caller abandoned it once its context ended, between the look
		// above and this one.
		e.answer(c, reply{err: notAdmitted(c.op.String(), c.ctx.Err())})
		return
	}
	noteAdmission(c)
	if g := c.grant; g != nil {
		// Its caller's bound counts from now (checkGrant).
		g.at = e.clk.Now()
		close(g.admitted)
	}
	if !e.o.closing && e.waits(c) {
		e.o.parked = append(e.o.parked, c)
		return
	}
	e.dispatch(c)
}

// waits reports whether c must wait its turn: blocked, or behind a parked
// command of its lane. A command of no lane never waits, and nothing waits
// while maintenance is held, which refuses it at once.
func (e *Engine) waits(c *command) bool {
	l := c.op.lane()
	if l == laneNone || e.o.maint != nil {
		return false
	}
	for _, p := range e.o.parked {
		if p.op.lane() == l {
			return true
		}
	}
	return e.blocked(c)
}

// blocked reports a command that must wait now: an edit that takes new
// values while a reservation write is awaited, and Play, Pause and the seeks
// while a pause or a resume is under way (or, for Pause and the seeks, while
// the session is still starting: a seek then finds what the backend reported
// of the content as its Start answered).
func (e *Engine) blocked(c *command) bool {
	o := &e.o
	switch c.op.lane() {
	case laneValues:
		return o.res.awaiting
	case laneTransport:
		if s := o.sess; s != nil && (c.op == opPlay || c.op == opPause || c.op.seek()) {
			return s.transportCall != nil || ((c.op == opPause || c.op.seek()) && s.phase == sessStarting)
		}
	}
	return false
}

// park puts c back to wait: where drainParked took it from when it was
// being run from there, so it keeps its place in its lane.
func (e *Engine) park(c *command) {
	o := &e.o
	c.parked = true
	if i := o.drainAt; i >= 0 {
		o.parked = slices.Insert(o.parked, i, c)
		return
	}
	o.parked = append(o.parked, c)
}

// drainParked runs the parked commands that nothing blocks now, in order
// within each lane: a blocked command holds its lane, never another.
func (e *Engine) drainParked() {
	o := &e.o
	for {
		i := e.runnable()
		if i < 0 {
			break
		}
		c := o.parked[i]
		o.parked = slices.Delete(o.parked, i, i+1)
		o.drainAt = i
		e.dispatch(c)
		o.drainAt = -1
	}
	if !o.res.awaiting {
		o.res.refuseParked = false
	}
}

// runnable is the index of the first parked command that may run, nothing
// blocking it nor any command of its lane before it, or -1.
func (e *Engine) runnable() int {
	o := &e.o
	var stalled [lanes]bool
	for i, c := range o.parked {
		l := c.op.lane()
		if stalled[l] {
			continue
		}
		if !o.closing && e.blocked(c) {
			stalled[l] = true
			continue
		}
		return i
	}
	return -1
}

// supersedeParked answers the parked transport commands that a command
// run before them has overtaken (a Stop, the output going away): a Pause
// with nil, playback being stopped as it asked, and the rest with why
// (ReasonOvertaken, or the output's reason). None of them ran, so none
// changed anything.
func (e *Engine) supersedeParked(why func(c *command) error) {
	o := &e.o
	kept := o.parked[:0]
	for _, p := range o.parked {
		if p.op.lane() != laneTransport {
			kept = append(kept, p)
			continue
		}
		var err error
		if p.op != opPause {
			err = why(p)
		}
		e.answer(p, reply{err: err})
	}
	clear(o.parked[len(kept):])
	o.parked = kept
}

// dispatch runs c. A configuration reservation's release runs first, in
// every state, so its holder can always let it go.
func (e *Engine) dispatch(c *command) {
	o := &e.o
	c.parked = false
	name := c.op.String()
	switch {
	case c.op == opReleaseConfig:
		e.releaseConfiguration(c)
	case o.closing:
		e.answer(c, reply{err: closing(c)})
	case c.op == opOutput:
		e.reportOutput(c)
	case c.op == opEnterMaint:
		e.enterMaintenance(c)
	case c.op == opEnterCheck:
		e.enterCheck(c)
	case c.op == opRenewMaint:
		e.renewMaintenance(c)
	case c.op == opExitMaint:
		e.exitMaintenance(c)
	case o.maint != nil:
		if c.op == opStop && o.maint.check != nil {
			e.checkStop(c)
		} else if c.op == opStop {
			e.answer(c, reply{})
		} else {
			e.answer(c, reply{err: refuse(name, ReasonMaintenance, "maintenance is held: "+o.maint.reason)})
		}
	case !e.condsHold(c.conds):
		e.answer(c, reply{err: &Error{Reason: ReasonConflict, Op: name, Detail: "the state changed since the generation the command expected", Current: e.generation()}})
	default:
		switch c.op {
		case opInsert:
			e.insert(c)
		case opDelete:
			e.delete(c)
		case opDeleteAll:
			e.deleteAll(c)
		case opSetRepeat:
			e.setRepeat(c)
		case opSetShuffle:
			e.setShuffle(c)
		case opReserveConfig:
			e.reserveConfiguration(c)
		default:
			e.transport(c)
		}
	}
	if !c.parked && e.sm.applied != nil {
		e.o.notes = append(e.o.notes, note{what: name, applied: true})
	}
}

// reserveConfiguration grants a configuration reservation in this one step
// when the transport is stopped with nothing under way (unsettled): no session
// starting, live, paused or releasing (o.sess), none whose release is not
// acknowledged (o.sessions), and no release unconfirmed; maintenance and the
// shutdown were dispatch's to refuse. A backend call of no session (a
// Discard) holds no device and refuses nothing. A refusal changes nothing; a
// grant moves no generation, since it changes nothing a controller reads, and
// draws a lease that is not zero and not held already.
func (e *Engine) reserveConfiguration(c *command) {
	o := &e.o
	if why := e.unsettled(); why != "" {
		e.answer(c, reply{err: refuse(c.op.String(), ReasonNotStopped, why+": a configuration is written only while the player is stopped with nothing under way")})
		return
	}
	var l ConfigLease
	for {
		e.sm.random(l.b[:])
		if _, held := o.configs[l]; l != (ConfigLease{}) && !held {
			break
		}
	}
	o.configs[l] = struct{}{}
	e.touched()
	e.answer(c, reply{config: l})
}

// releaseConfiguration lets go of the configuration reservation c's lease
// names, when it is held; a lease not held changes nothing and publishes
// nothing.
func (e *Engine) releaseConfiguration(c *command) {
	if _, held := e.o.configs[c.config]; held {
		delete(e.o.configs, c.config)
		e.touched()
	}
	e.answer(c, reply{})
}

// unsettled is why the transport is not stopped with nothing under way, the
// one predicate a configuration reservation, and a check's hold without
// interrupt, are granted by: a state but Stopped, a session (o.sess), one
// whose release is not acknowledged (o.sessions) or a release unconfirmed;
// "" when it is.
func (e *Engine) unsettled() string {
	o := &e.o
	switch u := o.unconfirmed; {
	case o.state == Stopped && o.sess == nil && len(o.sessions) == 0 && u == nil:
		return ""
	case u != nil:
		return fmt.Sprintf("session %d's release is not confirmed", u.Session)
	case o.state == Stopped:
		return "a session's release is not acknowledged yet"
	}
	return "the player is " + o.state.String()
}

// generation is the generation as published, with the changes of this step
// counted.
func (e *Engine) generation() Generation {
	n := e.o.gen
	if e.o.genDirty {
		n++
	}
	return Generation{run: e.run, n: n}
}

// condsHold reports whether every generation a condition carries is the
// one now; a kind's is the seek's (seekPoint).
func (e *Engine) condsHold(conds []Cond) bool {
	for _, c := range conds {
		if c.kind == 0 && c.gen != e.generation() {
			return false
		}
	}
	return true
}

// settleWaiters answers the waiters once no start and no release is under
// way. A play command with no outcome recorded answers nil only while the
// session started for it plays; a play at a position that answers nil gives
// the reason its session decided, or seek_unavailable where none did (B1009).
func (e *Engine) settleWaiters() {
	o := &e.o
	if len(o.waiters) == 0 || e.busy() {
		return
	}
	for _, w := range o.waiters {
		var err error
		if w.play {
			err = w.err
			if !w.decided && (o.state != Playing || o.sess == nil || o.sess.id != w.sess) {
				// Every path that ends without the playback records why
				// (playFailed, replaced); this keeps the answer from being nil
				// if one is ever missed.
				err = refuse(w.c.op.String(), ReasonSuperseded, "playback did not begin")
			}
		}
		r := reply{err: waited(err), at: w.at}
		if err == nil && w.c.op == opPlayID && w.c.seconds > 0 && !w.atSet {
			r.at = ReasonSeekUnavailable
		}
		e.answer(w.c, r)
	}
	o.waiters = nil
}

// busy reports a start or a release under way.
func (e *Engine) busy() bool {
	s := e.o.sess
	return s != nil && (s.phase == sessStarting || s.phase == sessReleasing)
}

// wait answers c when the transport settles, or as the engine closes or
// maintenance begins, a refusal then marked ErrAfterChange (waited): c's rule
// has run.
func (e *Engine) wait(c *command, play bool) {
	e.o.waiters = append(e.o.waiters, waiter{c: c, play: play})
}

// visible marks a controller-visible change: the generation advances.
func (e *Engine) visible() {
	e.o.genDirty = true
	e.o.dirty = true
}

// touched marks a change only the snapshot shows: the generation stays.
func (e *Engine) touched() { e.o.dirty = true }

// saved marks a visible change the queue file holds.
func (e *Engine) saved() {
	e.o.persistDirty = true
	e.visible()
}

// publishIfDirty publishes the step's changes: a new generation for a
// visible one, a revision for the writer when the queue file's content
// changed, and the snapshot.
func (e *Engine) publishIfDirty() {
	o := &e.o
	if !o.dirty {
		return
	}
	if o.genDirty {
		o.gen++
		o.genDirty = false
	}
	if o.persistDirty {
		o.persist.Revision++
		e.w.update(e.payload())
		o.persistDirty = false
	}
	o.dirty = false
	e.publish(e.snapshot())
}

// payload is the queue file's content now.
func (e *Engine) payload() *payload {
	o := &e.o
	return &payload{
		uuid:        e.cfg.PlayerUUID,
		rev:         o.persist.Revision,
		q:           o.q,
		idsNext:     o.res.ids.next,
		idsReserved: o.res.ids.durable,
		tokCurrent:  o.token,
		tokReserved: o.res.tokens.durable,
		repeat:      o.repeat,
		shuffle:     o.shuffle,
		selected:    o.selected,
	}
}

// snapshot is the state as a reader sees it.
func (e *Engine) snapshot() *Snapshot {
	o := &e.o
	sn := &Snapshot{
		gen:       Generation{run: e.run, n: o.gen},
		state:     o.state,
		starting:  o.starting,
		q:         o.q,
		token:     o.token,
		selected:  o.selected,
		audible:   o.audible,
		track:     o.track,
		tracks:    o.tracks,
		detailsN:  o.detailsN,
		pos:       o.pos,
		repeat:    o.repeat,
		shuffle:   o.shuffle,
		output:    o.output,
		resumed:   o.resumed,
		resumeErr: o.resumeErr,
		lastStop:  o.lastStop,
		attempt:   o.attempt,
		skips:     o.skips,
		faults:    o.faults,
		edits:     e.editState(),
		persist:   o.persist,
		closed:    o.closing,
	}
	if o.state == Releasing {
		sn.pending = o.then
	}
	if o.maint != nil {
		sn.maint = &MaintenanceInfo{Reason: o.maint.reason, Since: o.maint.since, Expires: o.maint.expires, ReleaseConfirmed: o.maint.confirmed}
	}
	sn.configured = len(o.configs) > 0
	if o.unconfirmed != nil {
		u := *o.unconfirmed
		sn.unconfirmed = &u
	}
	if s := o.sess; s != nil && s.phase == sessLive {
		sn.devReleased = s.devReleased
	}
	if o.join != nil {
		sn.join = &Join{Gapless: o.join.Gapless, Differs: slices.Clone(o.join.Differs)}
	}
	return sn
}

// editState is why inserts and the other token-advancing edits are
// refused now, or nothing.
func (e *Engine) editState() EditState {
	r := &e.o.res
	switch {
	case r.stuckQueue != "":
		return EditState{Refused: ReasonFileStuck, Detail: "the queue file " + r.stuckQueue + " is bad and could not be moved aside"}
	case r.ids.exhausted():
		return EditState{Refused: ReasonIDsExhausted, Detail: "every ID a uint32 holds has been handed out"}
	case r.tokens.exhausted():
		return EditState{Refused: ReasonIDsExhausted, Detail: "every token a uint32 holds has been handed out"}
	case r.failed != nil && (r.ids.needs() || r.tokens.needs()):
		return EditState{Refused: ReasonReservation, Detail: r.failed.Error()}
	}
	return EditState{}
}

// setSkips replaces the skip record with one changed by f.
func (e *Engine) setSkips(f func(m map[uint32]Skip)) {
	m := maps.Clone(e.o.skips)
	if m == nil {
		m = map[uint32]Skip{}
	}
	f(m)
	if len(m) == 0 {
		m = nil
	}
	e.o.skips = m
	e.touched()
}
