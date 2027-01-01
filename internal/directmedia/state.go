// Package directmedia is the bridge's half of direct media delivery (backlog
// B1004; the plan, ops/plan-b1004-direct-media-bridge.md): the tenant's state
// the control plane writes into a directory of its own (the migration
// marker, the policy and the library hold), read and trusted as the plan's
// §4 says and published as one immutable snapshot that a consumer takes
// without a lock (Reader, Facts); and the transport to the tenant's signer
// (signer.go). It imports neither internal/api nor internal/admin, so both
// surfaces share it. Serve starts a Reader only while directMedia.enabled,
// mirror.enabled or directMedia.hostedTenant is on, each off by default.
package directmedia

import (
	"context"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging"
)

// The state directory's files. The library hold's is read whenever the
// Reader runs, whatever the marker says; the policy's only where the marker
// reads direct_enabled and direct media is on.
const (
	MarkerFile = "migration.json"
	PolicyFile = "policy.json"
	HoldFile   = "libraryhold.json"
)

const (
	// PollInterval is the watcher's poll: it stats the three files and reads
	// one again only where its identity, size or mtime moved.
	PollInterval = 2 * time.Second
	// ConfirmBound is how long a poll's confirmation of the library hold
	// admits a write after it: two polls and a second (Hold.AdmitsAt).
	ConfirmBound = 5 * time.Second
	// maxIssuedAhead is how far a file's issuedAt may run ahead of the
	// bridge's clock; maxValidity is the longest validUntil after it.
	maxIssuedAhead = 30 * time.Second
	maxValidity    = time.Hour
	// The most of each file the bridge reads: past it, too_large.
	maxPolicyBytes = 8 << 20
	maxMarkerBytes = 64 << 10
	maxHoldBytes   = 64 << 10
)

// Migration is the tenant's migration state, the marker's (the plan's §4.2).
type Migration string

// The marker's migrations, and the state where its trust is refused.
const (
	MigrationLocal         Migration = "local"
	MigrationCopying       Migration = "copying"
	MigrationVerified      Migration = "verified"
	MigrationDirectEnabled Migration = "direct_enabled"
	// StateUntrusted is the marker's state where the way to it, the state
	// directory or the marker could have been written by the bridge's own
	// UID, or where the marker's trust could not be judged (the plan's
	// §4.4): its originals read as migrated, and no policy is taken at that
	// poll, the one taken before it staying in force.
	StateUntrusted Migration = "untrusted"
)

// The reasons a file is not taken or the state is not trusted, the plan's
// §6.2 vocabulary and the library hold's, each a word, never a value.
const (
	ReasonUnread           = "unread"
	ReasonMissing          = "missing"
	ReasonUnreadable       = "unreadable"
	ReasonTooLarge         = "too_large"
	ReasonNotJSON          = "not_json"
	ReasonSchemaUnknown    = "schema_unknown"
	ReasonFieldInvalid     = "field_invalid"
	ReasonVersionRegressed = "version_regressed"
	ReasonVersionReused    = "version_reused"
	ReasonWritable         = "writable"
	ReasonOwner            = "owner"
	ReasonLink             = "link"
	ReasonStateDir         = "state_dir"
	// ReasonUninspectable is a file whose trust could not be judged: its
	// path open failed, its absence aside, or its path descriptor's first
	// stat did, so neither its owner nor its writes were asked.
	ReasonUninspectable = "uninspectable"
	// The library hold's own.
	ReasonStateUnknown   = "state_unknown"
	ReasonEpochRegressed = "epoch_regressed"
	ReasonEpochReused    = "epoch_reused"
	ReasonLeftDeleting   = "left_deleting"
	ReasonStale          = "stale"
)

// The elements a refusal of trust is met at: a directory above the state
// directory, the directory itself, or one of its files.
const (
	ElementWay       = "way"
	ElementDirectory = "directory"
	ElementMarker    = "marker"
	ElementPolicy    = "policy"
	ElementHold      = "hold"
)

// PolicyState is the policy's state as a poll found it (the plan's §4.6).
type PolicyState string

// The policy's states.
const (
	// PolicyCurrent: a policy was taken, the poll was before its validUntil,
	// and every direct-media setting can run.
	PolicyCurrent PolicyState = "current"
	// PolicyStale: a policy was taken and the poll was at or past its
	// validUntil.
	PolicyStale PolicyState = "stale"
	// PolicyUnvouched: a policy was taken and the poll was before its
	// validUntil, beside a configuration that cannot run or a metrics
	// socket that does not serve (Snapshot.CannotRun), which cannot vouch
	// that the bridge runs as the control plane set it (the plan's §4.9,
	// §6.1): it is never current, and its values decide as a stale
	// policy's do (§4.6).
	PolicyUnvouched PolicyState = "unvouched"
	// PolicyNone: no policy was taken in this process, or the marker leaves
	// the file unopened.
	PolicyNone PolicyState = "none"
	// PolicyInvalid: the newest file was not taken; the last one taken, if
	// any, stays in force (PolicyReading.Taken).
	PolicyInvalid PolicyState = "invalid"
)

// DeliveryMode is the policy's deliveryMode.
type DeliveryMode string

// The policy's delivery modes: bridge while an operator rollback is in force.
const (
	DeliveryDirect DeliveryMode = "direct"
	DeliveryBridge DeliveryMode = "bridge"
)

// Policy is a policy the bridge took (the plan's §4.3), immutable once
// published: a consumer never changes it or its slices.
type Policy struct {
	Version             int64
	IssuedAt            time.Time
	ValidUntil          time.Time
	InventoryGeneration int64
	DeliveryMode        DeliveryMode
	// LegacyCutoff is nil where none is set.
	LegacyCutoff *Cutoff
	// PublicationPending is the representations whose publication is
	// pending, in the file's order.
	PublicationPending []Representation
}

// CurrentAt reports whether p was taken and now is before its validUntil:
// the policy's own half of currency. A consumer asks
// Snapshot.PolicyCurrentAt, which adds the configuration's (the plan's §4.6).
func (p *Policy) CurrentAt(now time.Time) bool {
	return p != nil && now.Before(p.ValidUntil)
}

// Cutoff is the policy's legacyCutoff.
type Cutoff struct {
	Since            time.Time
	MinClientVersion string
}

// Representation is one entry of publicationPending: a path below the
// media host's mount, and nil for the original or a rendition's id.
type Representation struct {
	Path    string
	Variant *string
}

// MarkerReading is the marker as a poll read it.
type MarkerReading struct {
	// State is the migration, or StateUntrusted. A marker that is there and
	// is not taken reads as MigrationDirectEnabled with its Reason; one
	// missing from a trusted directory reads as MigrationLocal, Reason
	// missing.
	State Migration
	// Reason is "" where the marker was taken.
	Reason string
	// Element is where a refusal of trust was met, "" otherwise.
	Element string
	// Since is the taken marker's, zero otherwise.
	Since time.Time
}

// Migrated reports whether an original is a migrated tenant's: the marker
// reads direct_enabled (taken so or not taken) or the state is untrusted.
func (m MarkerReading) Migrated() bool {
	return m.State == MigrationDirectEnabled || m.State == StateUntrusted
}

// PolicyReading is the policy as a poll found it.
type PolicyReading struct {
	State PolicyState
	// Reason is why the newest file was not taken; for an untrusted state,
	// the marker's refusal; "" where the file was taken or left unopened.
	Reason string
	// Element is where a refusal of trust was met: the marker's for an
	// untrusted state, else policy.
	Element string
	// Taken is the last policy taken in this process, which decides while
	// the marker reads direct_enabled or untrusted, whatever its age: nil
	// for none, and where the marker leaves the file unopened.
	Taken *Policy
}

// HoldState is the library hold's state.
type HoldState string

// The library hold's states. Unknown fails closed: the byte routes refuse
// it with 503 policy_unavailable (Classify), as B1's copy route is to,
// never with the held message.
const (
	HoldActive   HoldState = "active"
	HoldHeld     HoldState = "held"
	HoldDeleting HoldState = "deleting"
	HoldUnknown  HoldState = "unknown"
)

// Hold is the library hold as the bridge last read it (libraryhold.json),
// one immutable value: a consumer reads it from a Snapshot and never
// changes it or its Reasons.
type Hold struct {
	State HoldState
	// Reason is why the hold is unknown, or why the newest file was refused
	// while the snapshot kept what it said (version_regressed,
	// left_deleting); "" otherwise. A refusal that keeps an unknown hold
	// makes it unknown for that refusal's reason, its element cleared.
	Reason string
	// Element is where a refusal of trust was met, "" for any other reason.
	Element string
	// Reasons are the hold's own codes, known or not, a set: sorted, none
	// repeated, so the file's order means nothing. Non-empty exactly while
	// State is held; nil while unknown.
	Reasons []string
	// Epoch and Since are the file's, 0 and zero while unknown.
	Epoch int64
	Since time.Time
	// CheckedAt is the instant, on the Reader's clock, of the last poll that
	// confirmed this hold; zero while unknown.
	CheckedAt time.Time
	// Generation increments when State, the set of Reasons, Epoch or Since
	// change, and never for a rewrite that moves only issuedAt or validUntil
	// (the control plane's heartbeat) or the reasons' order.
	Generation uint64
	// Version and ValidUntil are the taken file's.
	Version    int64
	ValidUntil time.Time
}

// AdmitsAt is the writer's rule (backlog B1004 PR 3a, pinned): a body
// admitted at epoch is written at now only while the hold is active at that
// epoch, a poll confirmed it within ConfirmBound before now, and now is
// before the taken file's validUntil. A stopped watcher therefore fails
// closed within the bound, and a file the control plane stopped rewriting
// at its validUntil; so does a clock that ran back past the confirmation.
func (h Hold) AdmitsAt(epoch int64, now time.Time) bool {
	return h.State == HoldActive && epoch > 0 && h.Epoch == epoch && h.confirmedAt(now)
}

// ExportAdmitsAt is the export rule's half of the hold (B1004 PR 3h): an
// export body is written at now only while the hold is active or held for a
// lapse alone, confirmed as AdmitsAt asks; its other half is the trail's run
// (HoldTrail), which a placement and a release no poll saw breaks.
func (h Hold) ExportAdmitsAt(now time.Time) bool {
	return (h.State == HoldActive || h.LapsedAlone()) && h.confirmedAt(now)
}

// LapsedAlone reports whether h is held with its reasons exactly lapsed.
func (h Hold) LapsedAlone() bool {
	return h.State == HoldHeld && len(h.Reasons) == 1 && h.Reasons[0] == "lapsed"
}

// confirmedAt reports whether a poll confirmed h within ConfirmBound before
// now, and now is before its file's validUntil.
func (h Hold) confirmedAt(now time.Time) bool {
	return !h.CheckedAt.IsZero() && !now.Before(h.CheckedAt) && now.Sub(h.CheckedAt) <= ConfirmBound && now.Before(h.ValidUntil)
}

// HoldTrail is the library hold's watermark (B1004 PR 3h), published with
// the hold it judges: Seq counts the polls that published, and Since is the
// Seq of the poll that began the current unbroken run of holds an export may
// be written under, 0 while the run is broken (readHold's rules).
type HoldTrail struct {
	Seq, Since uint64
}

// PolicyCurrentAt reports whether s's policy is current at now: taken,
// before its validUntil, and beside a configuration every setting of which
// can run and a metrics socket that serves (the plan's §4.6, §4.9, §6.1):
// a socket that does not serve is named in CannotRun at the poll
// (Config.MetricsServing).
func (s *Snapshot) PolicyCurrentAt(now time.Time) bool {
	return len(s.CannotRun) == 0 && s.Policy.Taken.CurrentAt(now)
}

// Snapshot is one poll's reading of the state directory, immutable once
// published.
type Snapshot struct {
	// PolledAt is the poll's instant, on the Reader's clock.
	PolledAt time.Time
	// CannotRun is the yaml path of each direct-media setting that cannot
	// run (config.DirectMediaCannotRun), and directMedia.metricsSocket
	// where the metrics socket does not serve at this poll
	// (Config.MetricsServing): a policy is never current beside one.
	CannotRun []string
	// Owners is the UIDs the state's trust took as its owners.
	Owners []int
	Marker MarkerReading
	Policy PolicyReading
	Hold   Hold
	// HoldTrail is the hold's watermark at this poll (B1004 PR 3h).
	HoldTrail HoldTrail
}

// HoldNotAsked reports whether s's library hold is missing and no new
// request asks it, so its absence is nobody's fault to report: neither the
// mirror nor the hosted-tenant hold is on (byCutoffAlone,
// Config.HoldByCutoffAlone), and a policy is taken that has no legacy
// cutoff, one that starts later counting as one. Everything else counts as
// asked: no policy taken, which leaves nobody able to tell, and a hold that
// is there and is not taken, whatever the policy. It says nothing of a body
// admitted under an earlier policy's cutoff, which asks the hold to its end,
// and decides no request (Classify).
func (s *Snapshot) HoldNotAsked(byCutoffAlone bool) bool {
	p := s.Policy.Taken
	return byCutoffAlone && s.Hold.State == HoldUnknown && s.Hold.Reason == ReasonMissing &&
		p != nil && p.LegacyCutoff == nil
}

// Facts is the pinned fact interface (backlog B1004 PR 3a) that the byte
// routes' classifier and writers (PR 3b), the resolver (PR 3c) and the copy
// route (B1) consume; none of them changes it without a new review. Every
// call is lock-free: the snapshot is an atomic pointer, published whole by
// each poll. The library hold is in every snapshot, whatever the marker
// says, so a consumer of a tenant that is not direct_enabled reads it too.
type Facts interface {
	// Snapshot is the last poll's reading, never nil.
	Snapshot() *Snapshot
	// HoldAdmits is Snapshot().Hold.AdmitsAt(epoch, now) on the Reader's
	// own clock: the check a writer makes before each bounded write of a
	// body it admitted at epoch.
	HoldAdmits(epoch int64) bool
}

// Trust is who the trust check judges for and where its way begins: the
// bridge's effective UID and the filesystem's root in production. A test
// sets both, so that a state its own UID wrote is judged as another's and
// the way above its temporary directory is not walked.
type Trust struct {
	// BridgeUID is the UID the bridge runs as; nil for the process's own.
	BridgeUID *int
	// Root is the way's first element; "" for "/".
	Root string
	// OwnerFor, a test's alone, is the owner the check reads for an element
	// (ElementMarker, ElementHold and the rest) in place of the one its
	// descriptor's stat reports: a test's UID owns every entry it makes, and
	// the check's order is asked of one element so.
	OwnerFor map[string]int
	// AccessErr, a test's alone, is the answer the write probe gives for an
	// element in place of the kernel's (faccessat2).
	AccessErr map[string]error
	// OpenErr, a test's alone, is the error the path open of a file gives
	// for its element (ElementMarker, ElementPolicy, ElementHold) in place
	// of the kernel's answer: a fault no test can make the kernel give.
	OpenErr map[string]error
	// StatErr, a test's alone, is the error the first stat of a file's path
	// descriptor gives for its element in place of the kernel's answer.
	StatErr map[string]error
}

func (t Trust) uid() int {
	if t.BridgeUID != nil {
		return *t.BridgeUID
	}
	return os.Geteuid()
}

func (t Trust) root() string {
	if t.Root != "" {
		return t.Root
	}
	return "/"
}

// Config is a Reader's: the boot snapshot's direct-media settings (serve
// reads them once, as it starts) and its seams.
type Config struct {
	// StateDir is directMedia.stateDir, as resolvePaths writes it.
	StateDir string
	// DirectMedia is directMedia.enabled: the policy is read only with it.
	DirectMedia bool
	// Owners is config.DirectMediaOwners(): root's, and signerUID's where it
	// can run.
	Owners []int
	// CannotRun is config.DirectMediaCannotRun().
	CannotRun []string
	// Now is the clock; nil for time.Now.
	Now func() time.Time
	// Ticks is the watcher's poll; nil for a ticker every PollInterval.
	Ticks <-chan time.Time
	// Trust is the trust check's seam; zero for the process's own.
	Trust Trust
	// OnPoll, set by a test alone, is told each snapshot a poll of Run
	// publishes.
	OnPoll func(*Snapshot)
	// Quiet says nothing of the states in the log: bridge doctor's one
	// reading, whose line says what it found.
	Quiet bool
	// HoldByCutoffAlone says that neither mirror.enabled nor
	// directMedia.hostedTenant is on, so that a policy's legacy cutoff alone
	// makes a new request ask the library hold: the log then says a hold no
	// new request asks at Info (Snapshot.HoldNotAsked). False warns of every
	// hold that is missing, whatever the policy says.
	HoldByCutoffAlone bool
	// MetricsServing, where set, is asked at each poll whether the metrics
	// socket serves (PR 3b): where it does not, the snapshot's CannotRun
	// names directMedia.metricsSocket, so no policy is current beside it
	// (the plan's §4.6, §6.1) for the classifier, the doctors and the
	// metrics document alike. Nil asks nothing: a mirror-only tenant, and
	// bridge doctor's reading of its own process.
	MetricsServing func() bool
	// Polls, where set, is fired inside each Poll once its snapshot is
	// stored (PR 3b): the signal every held body's renewer waits on.
	Polls *PollSignal
}

// cannotRunMetricsSocket is metricsSocket's yaml path in CannotRun: the
// socket does not serve, whatever the reason.
const cannotRunMetricsSocket = "directMedia.metricsSocket"

// Reader reads the state directory, a poll at a time, and publishes each
// poll's Snapshot. It implements Facts.
type Reader struct {
	cfg  Config
	snap atomic.Pointer[Snapshot]
	log  *slog.Logger

	// The poll's own state, under mu: one poll at a time.
	mu          sync.Mutex
	policy      cache[policyDecoded]
	policyTaken *Policy
	holdTaken   *holdFile
	holdSnap    Hold
	trail       HoldTrail
	trailEpoch  int64 // the epoch of the last hold file taken
	said        map[string]string
	panicked    atomic.Bool
}

var _ Facts = (*Reader)(nil)

// pkgLog is the package's logger.
var pkgLog = logging.Component("directmedia")

// New is a Reader for cfg, which has read nothing yet: its snapshot says so
// (the marker untrusted and the hold unknown, both unread) until its first
// Poll, which serve makes before any listener accepts.
func New(cfg Config) *Reader {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Owners = slices.Clone(cfg.Owners)
	cfg.CannotRun = slices.Clone(cfg.CannotRun)
	r := &Reader{cfg: cfg, log: pkgLog, said: map[string]string{}}
	r.holdSnap = Hold{State: HoldUnknown, Reason: ReasonUnread}
	r.snap.Store(&Snapshot{
		CannotRun: slices.Clone(cfg.CannotRun),
		Owners:    slices.Clone(cfg.Owners),
		Marker:    MarkerReading{State: StateUntrusted, Reason: ReasonUnread},
		Policy:    PolicyReading{State: PolicyNone},
		Hold:      r.holdSnap,
	})
	return r
}

// Snapshot is the last published reading, never nil.
func (r *Reader) Snapshot() *Snapshot { return r.snap.Load() }

// HoldAdmits is the writer's rule on the Reader's own clock (Hold.AdmitsAt).
func (r *Reader) HoldAdmits(epoch int64) bool {
	return r.Snapshot().Hold.AdmitsAt(epoch, r.cfg.Now())
}

// Run polls at each of the watcher's ticks until ctx ends: serve runs it on
// a goroutine of its own and joins it in its teardown. A poll that panics is
// said once, by the runtime's own words alone, and publishes nothing, so the
// hold's confirmation ages and every writer stops within ConfirmBound.
func (r *Reader) Run(ctx context.Context) {
	ticks := r.cfg.Ticks
	if ticks == nil {
		t := time.NewTicker(PollInterval)
		defer t.Stop()
		ticks = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		if s, ok := r.pollRecovered(); ok && r.cfg.OnPoll != nil {
			r.cfg.OnPoll(s)
		}
	}
}

// pollRecovered is one Poll with its panic recovered and said once.
func (r *Reader) pollRecovered() (s *Snapshot, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			ok = false
			if !r.panicked.Swap(true) {
				// The panic's value is said only where it is the runtime's
				// own error, which carries nothing the poll read.
				if err, isRuntime := v.(runtime.Error); isRuntime {
					r.log.Error("direct-media state poll panicked", "err", err, "stack", string(debug.Stack()))
				} else {
					r.log.Error("direct-media state poll panicked", "stack", string(debug.Stack()))
				}
			}
		}
	}()
	return r.Poll(), true
}

// Poll reads the state directory once and publishes what it found: the way
// there and the directory, then the marker, then the policy where the marker
// reads direct_enabled and direct media is on, then the library hold. A test
// calls it in place of a tick.
func (r *Reader) Poll() *Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.cfg.Now()
	s := &Snapshot{PolledAt: now, CannotRun: r.cannotRun(), Owners: slices.Clone(r.cfg.Owners)}
	j := judge{trust: r.cfg.Trust, owners: r.cfg.Owners}
	var dir *stateDir
	var dirProblem *problem
	if slices.Contains(r.cfg.CannotRun, "directMedia.stateDir") {
		dirProblem = trustProblem(ReasonStateDir, ElementDirectory)
	} else {
		dir, dirProblem = openStateDir(j, r.cfg.StateDir)
	}
	if dir != nil {
		defer dir.close()
	}
	if dirProblem != nil {
		s.Marker = MarkerReading{State: StateUntrusted, Reason: dirProblem.reason, Element: dirProblem.element}
	} else {
		s.Marker = r.readMarker(dir, j)
	}
	opened := r.cfg.DirectMedia && s.Marker.State == MigrationDirectEnabled
	var reason, element string
	if opened {
		reason, element = r.readPolicy(dir, j, now)
	}
	s.Policy = r.policyReading(opened, s.Marker, reason, element, s.CannotRun, now)
	s.Hold = r.readHold(dir, j, dirProblem, now)
	s.HoldTrail = r.trail
	r.say(s)
	r.snap.Store(s)
	if r.cfg.Polls != nil {
		r.cfg.Polls.fire()
	}
	return s
}

// cannotRun is the settings that cannot run at this poll: the config's,
// and the metrics socket where MetricsServing says it does not serve.
func (r *Reader) cannotRun() []string {
	out := slices.Clone(r.cfg.CannotRun)
	if r.cfg.MetricsServing != nil && !r.cfg.MetricsServing() && !slices.Contains(out, cannotRunMetricsSocket) {
		out = append(out, cannotRunMetricsSocket)
		slices.Sort(out)
	}
	return out
}

// readMarker reads the marker in the trusted directory dir.
func (r *Reader) readMarker(dir *stateDir, j judge) MarkerReading {
	d, p := readCached(dir, j, MarkerFile, ElementMarker, maxMarkerBytes, nil, func(raw []byte) markerDecoded {
		m, since, reason := decodeMarker(raw)
		return markerDecoded{migration: m, since: since, reason: reason}
	})
	switch {
	case p != nil && p.kind == problemMissing:
		return MarkerReading{State: MigrationLocal, Reason: ReasonMissing}
	case p != nil && p.kind == problemTrust:
		return MarkerReading{State: StateUntrusted, Reason: p.reason, Element: p.element}
	case p != nil:
		return MarkerReading{State: MigrationDirectEnabled, Reason: ReasonUnreadable}
	case d.reason != "":
		return MarkerReading{State: MigrationDirectEnabled, Reason: d.reason}
	}
	return MarkerReading{State: d.migration, Since: d.since}
}

// readPolicy reads the policy and takes it where its checks and the
// version rules (the plan's §4.5) allow, answering why it did not.
func (r *Reader) readPolicy(dir *stateDir, j judge, now time.Time) (reason, element string) {
	d, p := readCached(dir, j, PolicyFile, ElementPolicy, maxPolicyBytes, &r.policy, func(raw []byte) policyDecoded {
		pol, reason := decodePolicy(raw)
		return policyDecoded{policy: pol, reason: reason}
	})
	switch {
	case p != nil:
		return p.reason, p.element
	case d.reason != "":
		return d.reason, ""
	case d.policy.IssuedAt.After(now.Add(maxIssuedAhead)):
		return ReasonFieldInvalid, ""
	}
	if t := r.policyTaken; t != nil {
		switch {
		case d.policy.Version < t.Version:
			return ReasonVersionRegressed, ""
		case d.policy.Version == t.Version && !samePolicyButTimes(d.policy, t):
			return ReasonVersionReused, ""
		}
	}
	r.policyTaken = d.policy
	return "", ""
}

// policyReading is the policy's state for a poll that opened its file or
// left it unopened, beside the settings that cannot run at that poll.
func (r *Reader) policyReading(opened bool, m MarkerReading, reason, element string, cannotRun []string, now time.Time) PolicyReading {
	taken := r.policyTaken
	state := PolicyNone
	switch {
	case taken == nil:
	case !taken.CurrentAt(now):
		state = PolicyStale
	case len(cannotRun) > 0:
		state = PolicyUnvouched
	default:
		state = PolicyCurrent
	}
	switch {
	case !opened && m.State == StateUntrusted:
		return PolicyReading{State: state, Reason: m.Reason, Element: m.Element, Taken: taken}
	case !opened:
		return PolicyReading{State: PolicyNone}
	case reason == "":
		return PolicyReading{State: state, Taken: taken}
	case reason == ReasonMissing:
		return PolicyReading{State: state, Reason: reason, Taken: taken}
	}
	return PolicyReading{State: PolicyInvalid, Reason: reason, Element: element, Taken: taken}
}

// samePolicyButTimes reports whether a and b differ in issuedAt and
// validUntil alone: a heartbeat at an unchanged version.
func samePolicyButTimes(a, b *Policy) bool {
	x, y := *a, *b
	x.IssuedAt, x.ValidUntil, y.IssuedAt, y.ValidUntil = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	if (x.LegacyCutoff == nil) != (y.LegacyCutoff == nil) {
		return false
	}
	if x.LegacyCutoff != nil && *x.LegacyCutoff != *y.LegacyCutoff {
		return false
	}
	if x.Version != y.Version || x.InventoryGeneration != y.InventoryGeneration || x.DeliveryMode != y.DeliveryMode {
		return false
	}
	return slices.EqualFunc(x.PublicationPending, y.PublicationPending, func(p, q Representation) bool {
		return p.Path == q.Path && (p.Variant == nil) == (q.Variant == nil) && (p.Variant == nil || *p.Variant == *q.Variant)
	})
}

// say logs each change of the marker's, the policy's and the hold's state
// once, by its state, reason, element and level, never a value: a missing
// hold is at Info while no new request asks it (Snapshot.HoldNotAsked), and
// is said again, as a warning, once one does.
func (r *Reader) say(s *Snapshot) {
	if r.cfg.Quiet {
		return
	}
	for _, l := range []struct{ what, state, reason, element string }{
		{"marker", string(s.Marker.State), s.Marker.Reason, s.Marker.Element},
		{"policy", string(s.Policy.State), s.Policy.Reason, s.Policy.Element},
		{"library hold", string(s.Hold.State), s.Hold.Reason, s.Hold.Element},
	} {
		level := slog.LevelInfo
		if l.reason != "" && l.reason != ReasonMissing || l.state == string(StateUntrusted) ||
			l.state == string(HoldUnknown) && !s.HoldNotAsked(r.cfg.HoldByCutoffAlone) {
			level = slog.LevelWarn
		}
		key := level.String() + "/" + l.state + "/" + l.reason + "/" + l.element
		if r.said[l.what] == key {
			continue
		}
		r.said[l.what] = key
		r.log.Log(context.Background(), level, "direct-media state", "file", l.what, "state", l.state, "reason", l.reason, "element", l.element)
	}
}
