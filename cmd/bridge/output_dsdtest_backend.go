package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsactl"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/qualification"
)

// lifecycleLocator resolves the loopback config's binding afresh at every
// locate, as resolveNativeTest does, and admits only a node both its
// resolution's check and the harness's reference check (check) take.
type lifecycleLocator struct {
	resolve func(context.Context, string) (nativeEndpoint, func(alsapcm.NodeInfo) error, error)
	config  string
	check   func(alsapcm.NodeInfo) error
}

func (l lifecycleLocator) Locate(ctx context.Context) (playback.Unit, error) {
	ep, check, err := l.resolve(ctx, l.config)
	if err != nil {
		return playback.Unit{}, err
	}
	return playback.Unit{Endpoint: ep.Endpoint, Subdevice: ep.Subdevice, Admit: func(n alsapcm.NodeInfo) error {
		if check != nil {
			if err := check(n); err != nil {
				return err
			}
		}
		return l.check(n)
	}}, nil
}

// lifecycleView is one turn of a backend scenario's loop as a test's
// observer (nativePlayerSeams.observe) sees it: the engine's snapshot the
// turn read, and the actions the evidence has counted, sorted.
type lifecycleView struct {
	Snapshot *engine.Snapshot
	Actions  []string
}

// approvedTransition is what the approved-native-dop-native scenario plays
// (B470 2d.2), read before anything opens: the owner-approved record
// --qualification names, its native policy --native-tuple-id names and its
// DoP policy the DoP flags' tuple names, and the DAC's identity and the
// kernel the record was read against, which the report records.
type approvedTransition struct {
	record      qualification.Approval
	native, dop qualification.ApprovedPolicy
	identity    qualification.Identity
	kernel      string
}

// errTransitionShape is a transition scenario whose fixtures are not three
// DSD fixtures, the native policy's rate, then the DoP policy's, then the
// native one's again.
var errTransitionShape = errors.New("approved-native-dop-native plays three DSD fixtures: native, DoP, native")

// readApprovedTransition reads the transition scenario's endpoints and
// refuses, each refusal a line of its own, an invocation the owner-approved
// record does not support, before anything is opened or the report written:
// the record must read as approved (qualification.ReadApproval, never a
// candidate) on the DAC's identity, have been approved on this manifest and
// environment, and hold a native policy of --native-tuple-id's ID and a DoP
// policy of the flags' tuple; the fixtures must be three DSD fixtures at
// those policies' rates, native, DoP, native; and the contact bundle must
// hold, for each policy's tuple, a receipt the DAC, its mixer and the
// manifest still match.
func readApprovedTransition(o nativeOptions, env outputDSDTestEnv, ep nativeEndpoint, fixtures map[string]qualification.Fixture, tuple qualification.Tuple, manifestHash string, attachment qualification.Attachment, controls alsactl.Snapshot) (approvedTransition, error) {
	var t approvedTransition
	if env.identity == nil || env.kernel == nil {
		return t, errors.New("approved-native-dop-native needs the DAC's identity and the kernel's release")
	}
	var err error
	if t.identity, err = env.identity(ep.Card, ep.Device, ep.Subdevice); err != nil {
		return t, err
	}
	if t.kernel, err = env.kernel(); err != nil {
		return t, err
	}
	if t.record, err = qualification.ReadApproval(filepath.Dir(o.qualification), filepath.Base(o.qualification), t.identity); err != nil {
		return t, fmt.Errorf("--qualification: %w", err)
	}
	if t.record.Body.ManifestHash != manifestHash || t.record.Body.Environment != nativeEnvironment(t.kernel) {
		return t, errors.New("--qualification was approved for another manifest or environment")
	}
	native, dop := false, false
	for _, p := range t.record.Body.Policies {
		if p.ID == o.nativeTupleID && p.Tuple.TransportName() == "native" {
			t.native, native = p, true
		}
		if p.Tuple == tuple {
			t.dop, dop = p, true
		}
	}
	if !native {
		return t, errors.New("--native-tuple-id names no approved native policy")
	}
	if !dop {
		return t, errors.New("--qualification approves no DoP policy for these flags")
	}
	if len(o.list) != 3 {
		return t, errTransitionShape
	}
	for i, id := range o.list {
		rate := t.native.Tuple.BitRate
		if i == 1 {
			rate = t.dop.Tuple.BitRate
		}
		f, ok := fixtures[id]
		if !ok || (f.Container != "DSF" && f.Container != "DFF") || f.Rate != rate {
			return t, errTransitionShape
		}
	}
	bundle, err := readContactBundle(o.contact)
	if err != nil {
		return t, fmt.Errorf("--contact-report: %w", err)
	}
	for _, p := range []qualification.ApprovedPolicy{t.native, t.dop} {
		i := slices.IndexFunc(bundle.Receipts, func(r contactReceipt) bool { return r.Contact.Tuple == p.Tuple })
		if i < 0 {
			return t, errors.New("--contact-report: contact for approved tuple missing")
		}
		if err = bundle.Receipts[i].Contact.Validate(p.Tuple, attachment, ep.Device, ep.Subdevice, controls.Hash(), manifestHash); err != nil {
			return t, fmt.Errorf("--contact-report: %w", err)
		}
	}
	return t, nil
}

// transitionPlans are the CLI-only admission of the transition scenario's
// three occurrences: each fixture's policy, native, DoP, native, and the two
// edges between them under test, admitted here and nowhere else.
func transitionPlans(t *approvedTransition) playback.TransitionPlans {
	native, dop := qualification.NativeKey(t.native), qualification.NativeKey(t.dop)
	return playback.TransitionPlans{
		Policies: map[string]string{"file:1": t.native.ID, "file:2": t.dop.ID, "file:3": t.native.ID},
		Edges:    []engine.TransitionEdge{{From: native, To: dop}, {From: dop, To: native}},
	}
}

// errLifecycleFault ends the lifecycle where a snapshot holds a fault or a
// skip: its loop's, or the final one past a command not admitted (B1352).
var errLifecycleFault = errors.New("backend lifecycle fault or refusal")

func executeBackendLifecycle(ctx context.Context, o nativeOptions, env outputDSDTestEnv, ep alsapcm.Endpoint, check func(alsapcm.NodeInfo) error, fixtures map[string]qualification.Fixture, console *nativeConsole, out io.Writer, report *nativeReport, approved *approvedTransition) (result error) {
	if returned := env.player.lifecycleReturned; returned != nil {
		// Deferred first, so it runs last: once the engine's teardown has run.
		defer func() { returned(result) }()
	}
	keys := console.keys
	evidence := &lifecycleEvidence{tuple: report.Tuple, entries: map[engine.OccurrenceID]int{}, lengths: map[engine.OccurrenceID]int64{}, complete: make([]bool, len(o.list)), actions: map[string]bool{}}
	// A DoP lifecycle's candidate plays under dsdMode dop, which plays DoP
	// alone; the transition's admission is its plans', whatever the mode.
	authorization := &playback.Authorization{Mode: "native", Record: filepath.Base(o.provisional), StateDir: filepath.Dir(o.provisional), Sysfs: env.player.sysfs, Controls: env.player.controls}
	if report.Tuple.Transport == "dop" {
		authorization.Mode, authorization.AllowDoP = "dop", true
	}
	if approved != nil {
		authorization.Mode, authorization.Record, authorization.StateDir = "auto", filepath.Base(o.qualification), filepath.Dir(o.qualification)
		evidence.transition = &transitionEvidence{native: approved.native.Tuple, endpoints: map[string]bool{qualification.NativeKey(approved.native): true, qualification.NativeKey(approved.dop): true}}
		for _, e := range transitionPlans(approved).Edges {
			evidence.transition.cross = append(evidence.transition.cross, qualification.Edge{From: e.From, To: e.To})
		}
	} else {
		candidate, err := qualification.ReadCandidate(filepath.Dir(o.provisional), filepath.Base(o.provisional), report.Identity)
		if err != nil {
			return err
		}
		if len(candidate.Body.Policies) != 1 || candidate.Body.Policies[0].Tuple != report.Tuple || candidate.Body.ManifestHash != report.ManifestHash || candidate.Body.Environment != report.Environment {
			return errors.New("candidate does not match explicit invocation")
		}
	}
	var files []string
	var approvedFiles []qualification.Fixture
	for _, id := range o.list {
		files = append(files, filepath.Join(o.fixtures, fixtures[id].Path))
		approvedFiles = append(approvedFiles, fixtures[id])
	}
	state, err := os.MkdirTemp(filepath.Dir(o.report), "lifecycle-state-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(state)
	defer evidence.copy(report)
	cfg := playback.Config{Installed: evidence.note, Notify: evidence.note, Resolver: lifecycleFiles{root: o.fixtures, fixtures: approvedFiles}, Locator: lifecycleLocator{env.resolve, o.config, check},
		OpenSink: env.player.openSink, OpenNative: env.player.openNative, Authorization: authorization, Seams: env.player.backend}
	var b *playback.Backend
	if approved != nil {
		b, err = playback.NewTransitionQualificationBackend(cfg, transitionPlans(approved))
	} else {
		b, err = playback.NewQualificationBackend(cfg)
	}
	if err != nil {
		return err
	}
	eng, err := engine.New(engine.Config{Backend: lifecycleBackend{b, evidence}, PlayerUUID: "0f8fad5b-d9cb-469f-a165-70867728950e", DataDir: state, QueuePath: filepath.Join(state, "queue.json"), DSD: authorization.Mode, Seams: env.player.engine})
	if err != nil {
		return err
	}
	if f := env.player.built; f != nil {
		f(eng)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = eng.Run(runCtx) }()
	// decided reads the decision of the last command whose context ended
	// once the engine had admitted it (command), for the teardown.
	var decided func() error
	defer func() {
		cancel()
		// A handled stop's shutdown answer is set aside here, and joined back
		// below unless that stop proves clean (B1352 round 3).
		var answer error
		if answeredByStop(ctx, result) {
			answer, result = result, nil
		}
		bound, stop := context.WithTimeout(context.Background(), engine.ReleaseTimeout+5*time.Second)
		defer stop()
		engineDone := false
		select {
		case <-done:
			engineDone = true
		case <-bound.Done():
			result = errors.Join(result, bound.Err())
		}
		doneFirst := engineDone
		// A backend refusal the engine decided while that command's context
		// was live, which a handled stop's cancellation won the wait for, is
		// kept as it was decided, once (B1352).
		// So is one the stop's shutdown answer won it for; the decision is
		// read once, for the drop below too (round 3).
		var stopped *nativeStop
		var decision error
		backend := false
		if decided != nil && errors.As(context.Cause(ctx), &stopped) {
			decision = decided()
			if e, ok := decision.(*engine.Error); ok && e.Reason == engine.ReasonBackend {
				result = errors.Join(result, e)
				backend = true
			}
		}
		waitErr := b.Wait(bound)
		result = errors.Join(result, waitErr)
		if !engineDone {
			select {
			case <-done:
				engineDone = true
			default:
			}
		}
		// The release the ended engine left unconfirmed, read from its final
		// state alone, whatever else was joined (B1352).
		clean := false
		if engineDone {
			sn := eng.Snapshot()
			// A command not admitted returned before the loop read this fault or skip.
			if errors.Is(result, engine.ErrNotAdmitted) && (len(sn.Faults()) > 0 || len(sn.Skips()) > 0) {
				result = errors.Join(result, errLifecycleFault)
			}
			u, unconfirmed := sn.ReleaseUnconfirmed()
			if unconfirmed {
				result = errors.Join(result, fmt.Errorf("%w: the release of session %d was never confirmed: the device may still be held", alsapcm.ErrReleaseUnconfirmed, u.Session))
			}
			// No skip, and no fault but beside that release, which is
			// reported on its own (round 3).
			clean = len(sn.Skips()) == 0 && (unconfirmed || len(sn.Faults()) == 0)
		}
		// The answer is dropped only where the stop proves clean: the reader
		// kept, the engine done within the bound, the backend's Wait nil,
		// the decision none or a backend refusal and the final state clean.
		// Otherwise it is kept, first, as before (round 3).
		if answer != nil && !(stopped != nil && doneFirst && waitErr == nil && (decision == nil || backend) && clean) {
			result = errors.Join(answer, result)
		}
	}()
	// command runs one of the lifecycle's engine commands on a context of its
	// own that asks for its decision (engine.WithCommandDecision), tells the
	// test its operation and raw result as its call returns (commandReturned),
	// and keeps the decision's reader only where that result is an admitted
	// cancellation or a handled stop's shutdown answer (answeredByStop), every
	// lifecycle op alike, dropping the one kept before.
	command := func(op string, call func(context.Context, ...engine.Cond) error) error {
		cctx, read := engine.WithCommandDecision(ctx)
		err := call(cctx)
		if f := env.player.commandReturned; f != nil {
			f(op, err)
		}
		decided = nil
		if engine.ReasonOf(err) == engine.ReasonCancelled && errors.Is(err, context.Canceled) && !errors.Is(err, engine.ErrNotAdmitted) || answeredByStop(ctx, err) {
			decided = read
		}
		return err
	}
	var after uint32
	for i := range files {
		ref, _ := engine.NewReference(fmt.Sprintf("file:%d", i+1))
		err = command("insert", func(c context.Context, _ ...engine.Cond) (e error) {
			after, e = eng.InsertAfter(c, after, ref, nil)
			return e
		})
		if err != nil {
			return err
		}
	}
	if err = command("report output", func(c context.Context, _ ...engine.Cond) error {
		return eng.ReportOutput(c, engine.OutputReport{Generation: 1, Available: true})
	}); err != nil {
		return err
	}
	if err = command("play", eng.Play); err != nil {
		return err
	}
	if approved != nil {
		fmt.Fprintln(out, "Real engine/backend, approved native, DoP, native: n next, p previous, x Stop, space play; finish each fixture naturally. The run ends once every fixture played to its end, after a natural change of transport, next, previous and Stop.")
	} else {
		fmt.Fprintln(out, "Real engine/backend: space play/pause/resume, n next, p previous, x Stop; finish each listed fixture naturally. Stop ends the run without approval.")
	}
	report.Completed = make([]bool, len(files))

	var pending *lifecycleAction
	for {
		changed := eng.Changed()
		snap := eng.Snapshot()
		if len(snap.Faults()) > 0 || len(snap.Skips()) > 0 {
			return errLifecycleFault
		}
		if pending != nil && evidence.settleAction(pending, snap) {
			pending = nil
		}
		complete := evidence.copy(report)
		if env.player.observe != nil {
			env.player.observe(lifecycleView{Snapshot: snap, Actions: slices.Clone(report.LifecycleActions)})
		}
		if complete && snap.State() == engine.Stopped {
			report.End = "complete"
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		case key, ok := <-keys:
			if !ok {
				keys = nil
				continue
			}
			var e error
			action := ""
			before, heard := snap.Track()
			running := snap.State() == engine.Playing || snap.State() == engine.Paused
			switch key {
			case 'x':
				e = command("stop", eng.Stop)
				action = "stop"
			case ' ':
				if snap.State() != engine.Playing {
					e = command("play", eng.Play)
					action = "resume"
				} else {
					e = command("pause", eng.Pause)
					action = "pause"
				}
			case 'n':
				e = command("next", eng.Next)
				action = "next"
			case 'p':
				e = command("previous", eng.Previous)
				action = "previous"
			}
			if e != nil {
				return e
			}
			if heard && running && action != "" {
				pending = &lifecycleAction{name: action, from: before.Occurrence}
			}
		}
	}
}

// answeredByStop reports whether err is the engine's shutdown answer to a
// waiter (engine.ErrShutdownAnswer) once a handled stop (a *nativeStop cause)
// has ended ctx (B1352 round 3). No other ReasonClosed carries the marker: a
// parked command's, one dispatched as the engine closes, or do's once the
// owner has gone; and a signal or the --seconds deadline is no handled stop.
func answeredByStop(ctx context.Context, err error) bool {
	var stopped *nativeStop
	return errors.Is(err, engine.ErrShutdownAnswer) && errors.As(context.Cause(ctx), &stopped)
}

// lifecycleEvidence is what a backend scenario's report records, from the
// backend's notes and the engine's events: the occurrences of the qualified
// tuple (native, as its name says, for a DoP tuple too: they are the ones
// the evidence is about), heard to their ends, the actions observed on
// them, the edges passed and the sinks opened.
type lifecycleEvidence struct {
	mu       sync.Mutex
	entries  map[engine.OccurrenceID]int
	lengths  map[engine.OccurrenceID]int64
	complete []bool
	actions  map[string]bool
	// opened are the opens of the qualified tuple's transport, and
	// edgeOpened every other: a PCM edge's, or a transition's native
	// endpoint's.
	opened, edgeOpened []alsapcm.Params
	lastEdge           string
	tuple              qualification.Tuple
	current            engine.OccurrenceID
	native             map[engine.OccurrenceID]bool
	nativeDone         map[engine.OccurrenceID]bool
	edges              []qualification.Edge
	// transition, when set, is the transition scenario's (tuple is then its
	// DoP endpoint's).
	transition *transitionEvidence
}

// transitionEvidence is what the transition scenario's evidence adds: the
// edge keys of its two endpoint policies, whose occurrences it qualifies,
// the native endpoint's tuple, and the two edges between them it must pass.
type transitionEvidence struct {
	endpoints map[string]bool
	native    qualification.Tuple
	cross     []qualification.Edge
}

// lifecycleActions and transitionActions are the actions a backend-lifecycle
// and a transition report must have observed on the qualified occurrences.
var (
	lifecycleActions  = []string{"natural", "next", "previous", "pause", "resume", "released", "reopened", "stop"}
	transitionActions = []string{"natural", "next", "previous", "stop"}
)

// qualifiedTransport reports whether t is the qualified tuple's transport:
// its kind, ALSA format and logical rate.
func (v *lifecycleEvidence) qualifiedTransport(t alsapcm.Transport) bool {
	kind := format.KindNativeDSD
	if v.tuple.Transport == "dop" {
		kind = format.KindDoP
	}
	return t.Kind == kind && t.LogicalRate == v.tuple.BitRate && string(t.Format) == v.tuple.Format
}

func (v *lifecycleEvidence) action(name string) {
	v.mu.Lock()
	if v.native[v.current] {
		v.actions[name] = true
	}
	v.mu.Unlock()
}
func (v *lifecycleEvidence) occurrence(o engine.Occurrence) {
	n, e := strconv.Atoi(strings.TrimPrefix(o.Ref.String(), "file:"))
	if e != nil {
		return
	}
	v.mu.Lock()
	v.entries[o.ID] = n - 1
	v.mu.Unlock()
}
func (v *lifecycleEvidence) position(p engine.Position) {
	v.mu.Lock()
	defer v.mu.Unlock()
	n, ok := v.entries[p.Occurrence]
	if ok && n >= 0 && n < len(v.complete) && v.lengths[p.Occurrence] > 0 && p.Frames >= v.lengths[p.Occurrence] {
		v.complete[n] = true
		if v.native[p.Occurrence] {
			if v.nativeDone == nil {
				v.nativeDone = map[engine.OccurrenceID]bool{}
			}
			v.nativeDone[p.Occurrence] = true
			v.actions["natural"] = true
		}
	}
}
func (v *lifecycleEvidence) details(id engine.OccurrenceID, d engine.Details) {
	v.mu.Lock()
	v.lengths[id] = d.Frames
	v.mu.Unlock()
}

// copy writes the evidence into report, and answers whether it is complete:
// a qualified occurrence and every listed fixture heard to its end, every
// action the scenario requires observed, and for the transition both edges
// between its endpoints passed.
func (v *lifecycleEvidence) copy(report *nativeReport) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	report.NativeTuple = v.tuple
	required := lifecycleActions
	if v.transition != nil {
		report.NativeTuple = v.transition.native
		required = transitionActions
	}
	report.NativeCompleted = len(v.nativeDone)
	report.PassedEdges = slices.Clone(v.edges)
	report.Completed = slices.Clone(v.complete)
	report.Opened = slices.Clone(v.opened)
	report.EdgeOpened = slices.Clone(v.edgeOpened)
	report.LifecycleActions = nil
	for a := range v.actions {
		report.LifecycleActions = append(report.LifecycleActions, a)
	}
	slices.Sort(report.LifecycleActions)
	if report.NativeCompleted == 0 {
		return false
	}
	for _, done := range v.complete {
		if !done {
			return false
		}
	}
	for _, a := range required {
		if !v.actions[a] {
			return false
		}
	}
	if v.transition != nil {
		for _, e := range v.transition.cross {
			if !slices.Contains(v.edges, e) {
				return false
			}
		}
	}
	return true
}

type lifecycleBackend struct {
	*playback.Backend
	evidence *lifecycleEvidence
}

func (b lifecycleBackend) Start(ctx context.Context, r engine.StartRequest) error {
	b.evidence.occurrence(r.First)
	r.Events = lifecycleEvents{r.Events, b.evidence}
	return b.Backend.Start(ctx, r)
}
func (b lifecycleBackend) Prepare(ctx context.Context, s engine.SessionID, a engine.OccurrenceID, n *engine.Occurrence) error {
	if n != nil {
		b.evidence.occurrence(*n)
	}
	return b.Backend.Prepare(ctx, s, a, n)
}

type lifecycleEvents struct {
	engine.Events
	evidence *lifecycleEvidence
}

func (v lifecycleEvents) Details(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	v.evidence.details(o, d)
	v.Events.(engine.DetailsEvents).Details(s, o, d)
}
func (v lifecycleEvents) Position(s engine.SessionID, p engine.Position) {
	v.evidence.position(p)
	v.Events.Position(s, p)
}
func (v lifecycleEvents) Finished(s engine.SessionID) {
	v.evidence.action("natural")
	v.Events.Finished(s)
}
func (v lifecycleEvents) NativePlan(s engine.SessionID, o engine.OccurrenceID, p engine.NativePlan) {
	v.Events.(engine.NativePlanEvents).NativePlan(s, o, p)
}
func (v lifecycleEvents) CurrentOccurrence(s engine.SessionID, o engine.OccurrenceID, p *engine.NativePlan) {
	v.Events.(engine.CurrentOccurrenceEvents).CurrentOccurrence(s, o, p)
}

// DeviceReleasedFrom passes a pause's release on with the Pause it answers and
// its source (engine.ReleaseOriginEvents), as the session's release alone to
// events that take no origin (B1174).
func (v lifecycleEvents) DeviceReleasedFrom(s engine.SessionID, origin uint64, source engine.OccurrenceID) {
	if re, ok := v.Events.(engine.ReleaseOriginEvents); ok {
		re.DeviceReleasedFrom(s, origin, source)
		return
	}
	v.Events.DeviceReleased(s)
}
func (v lifecycleEvents) Retiring(t engine.ReleaseToken, n engine.NativeEvent) {
	if n.Kind == "position" {
		v.evidence.position(n.Position)
	}
	v.Events.(engine.NativeReleaseEvents).Retiring(t, n)
}

// lifecycleFiles hashes the descriptor actually opened for each occurrence,
// including navigation/reopen, rather than trusting an earlier path check.
type lifecycleFiles struct {
	root     string
	fixtures []qualification.Fixture
}

func (f lifecycleFiles) Open(ctx context.Context, ref engine.Reference) (playback.Content, error) {
	if err := ctx.Err(); err != nil {
		return playback.Content{}, err
	}
	n, e := strconv.Atoi(strings.TrimPrefix(ref.String(), "file:"))
	if e != nil || n < 1 || n > len(f.fixtures) {
		return playback.Content{}, errors.New("fixture reference invalid")
	}
	source, file, e := nativeSource(f.root, f.fixtures[n-1])
	if e != nil {
		return playback.Content{}, e
	}
	if e = source.Close(); e != nil {
		file.Close()
		return playback.Content{}, e
	}
	st, e := file.Stat()
	if e != nil {
		file.Close()
		return playback.Content{}, e
	}
	return playback.Content{Data: file, Size: st.Size(), Closer: file}, nil
}

// note records format by occurrence only at installation, never from a close
// of another sink or an output opened ahead of the occurrence being heard.
// An installed occurrence is keyed as the backend keys its edges
// (playback.EdgeKey): a plan's by its transport and policy, PCM's by its
// format, and a DSD occurrence with no plan not at all.
func (v *lifecycleEvidence) note(n playback.Note) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if n.Kind == playback.NoteInstalled {
		p := n.Plan
		key := ""
		switch {
		case p != nil:
			key = playback.EdgeKey(n.Transport, p)
		case n.Transport.LogicalRate == 0:
			key = playback.EdgeKey(n.Transport, nil)
		}
		v.current = n.Occurrence
		if v.native == nil {
			v.native = map[engine.OccurrenceID]bool{}
		}
		if v.transition != nil {
			v.native[n.Occurrence] = p != nil && v.transition.endpoints[key]
		} else {
			v.native[n.Occurrence] = p != nil && (qualification.Tuple{Transport: p.Tuple.Transport, Format: p.Tuple.Format, BitRate: p.Tuple.BitRate, Pause: p.Pause, TailMS: int(p.Tail.Milliseconds()), PrefillMS: int(p.Prefill.Milliseconds())}) == v.tuple
		}
		if v.lastEdge != "" && key != "" {
			edge := qualification.Edge{From: v.lastEdge, To: key}
			if !slices.Contains(v.edges, edge) {
				v.edges = append(v.edges, edge)
			}
		}
		v.lastEdge = key
	}
	if n.Kind == playback.NoteOpened || n.Kind == playback.NoteReopened {
		if v.qualifiedTransport(n.Transport) {
			v.opened = append(v.opened, n.Params)
		} else {
			v.edgeOpened = append(v.edgeOpened, n.Params)
		}
	}
	if v.qualifiedTransport(n.Transport) {
		if n.Kind == playback.NoteReleased {
			v.actions["released"] = true
		}
		if n.Kind == playback.NoteReopened {
			v.actions["reopened"] = true
		}
	}
}

type lifecycleAction struct {
	name string
	from engine.OccurrenceID
}

// settleAction counts observed native outcomes, never just an admitted command.
func (v *lifecycleEvidence) settleAction(a *lifecycleAction, s *engine.Snapshot) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.native[a.from] {
		return true
	}
	tr, heard := s.Track()
	done := false
	switch a.name {
	case "stop":
		done = s.State() == engine.Stopped
	case "pause":
		done = s.State() == engine.Paused && heard && tr.Occurrence == a.from
	case "resume":
		done = s.State() == engine.Playing && heard && tr.Occurrence == a.from
	case "next", "previous":
		done = s.State() == engine.Playing && heard && tr.Occurrence != a.from && v.native[tr.Occurrence]
	}
	if done {
		v.actions[a.name] = true
	}
	return done
}
