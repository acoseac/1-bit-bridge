// Package pairing implements the in-memory state machine for the
// admin-approval pairing flow.
//
// The flow:
//
//  1. iOS POSTs to /v1/pairing/requests with a deviceName + the SHA-256
//     hash (hex) of a 32-byte pollSecret it keeps in memory. The bridge
//     creates a Request in state Pending, stores the hash + the bridge's
//     current cert fingerprint, and returns {requestID, verificationCode,
//     ttlSeconds}.
//
//  2. The admin web console lists pending requests, shows the
//     verificationCode (which the operator reads off the iOS device's
//     waiting screen), and Approves/Declines. Approve calls the injected
//     MintFunc to create a real bearer token in the auth store; the raw
//     token is held against the request until the iOS device acknowledges
//     receipt.
//
//  3. iOS polls GET /v1/pairing/{id} with Authorization: Bearer
//     <pollSecret>. The Store SHA-256s the presented secret and
//     constant-time-compares against the stored hash. While Pending the
//     poll returns {status:"pending"}; once Approved the poll returns the
//     raw token on every authorized request — NOT read-once. iOS may
//     legitimately retry the same poll across a network blip, and the
//     pollSecret + cert pin gate the re-reads. The token is removed only
//     when iOS sends DELETE /v1/pairing/{id} (acknowledgment after
//     keychain persist) OR when TTL+grace elapses without acknowledgment,
//     in which case the Store revokes the minted token via the injected
//     RevokeFunc and deletes the row.
//
// State transitions are guarded by a single mutex and a per-request
// timer. Every transition explicitly Stops the prior timer to prevent
// goroutine accumulation under join-spam (only Pending counts toward the
// MaxPending cap; terminal-state rows linger for the grace window so a
// late poll sees the verdict instead of 404).
//
// The Store deliberately holds no persistence — pending requests are
// ephemeral by design. A bridge restart drops every in-flight request;
// iOS detects the restart via bridgeStartedAt mismatch and prompts the
// user to retry. This keeps the disk-leak surface for pollSecret /
// rawToken at zero.
package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var logger = logging.Component("pairing")

// Defaults match the values documented in the iOS-side join-flow plan.
const (
	// DefaultTTL is how long a Pending request stays alive without an
	// admin verdict. After expiry the row transitions to Expired and
	// holds for DefaultGrace before deletion. iOS sees expired requests
	// as terminal and re-taps Join to retry.
	DefaultTTL = 5 * time.Minute

	// DefaultGrace is how long a terminal-state request lingers before
	// deletion, so a poll fired concurrently with the transition still
	// gets a structured verdict instead of a 404.
	DefaultGrace = 60 * time.Second

	// DefaultMaxPending caps concurrent Pending requests bridge-wide.
	// No per-IP cap — under double-NAT/mesh routers every LAN device
	// presents the same router IP, so per-IP throttling produces false
	// positives. The admin UI's visible queue is the single bound;
	// a malicious flood is its own remediation prompt.
	DefaultMaxPending = 16

	// requestIDBytes is the random-byte length of a request ID; emitted
	// as 2x hex chars (12 hex chars total). 48 bits is plenty against
	// brute-force ID enumeration over the TTL window — the polling
	// endpoint authenticates by pollSecret (256-bit), not by ID.
	requestIDBytes = 6

	// maxRevokeAttempts caps the retry loop for Approved-but-undelivered
	// token revocation. After this many consecutive failures the row is
	// dropped and the operator must run `bridge token revoke <id>`
	// manually — the alternative (unbounded retry) would let a
	// permanently-failing auth.Store.Revoke pin the row in memory for
	// the bridge's process lifetime.
	maxRevokeAttempts = 3

	// maxIDCollisionRetries bounds the request-ID collision-retry loop
	// in CreateRequest. With 48-bit request IDs and `maxPending=64`,
	// the birthday-paradox probability of even one collision is ~1e-36,
	// so 10 retries covers every plausible scenario. The cap exists to
	// surface a degenerate `crypto/rand` failure (entropy exhaustion,
	// kernel CSPRNG returning a fixed value) as a typed error rather
	// than letting the request handler spin forever.
	maxIDCollisionRetries = 10
)

// revokeRetryBackoff returns the delay before the next revocation
// attempt for a row that's been around `attempts` times. Caps at
// 60 s so a long-running outage doesn't push the next retry past a
// reasonable operator-attention window.
func revokeRetryBackoff(attempts int) time.Duration {
	switch attempts {
	case 1:
		return 1 * time.Second
	case 2:
		return 10 * time.Second
	default:
		return 60 * time.Second
	}
}

// State enumerates the lifecycle of a pairing request. Pending is the
// only mutable state from outside the Store; everything else is set by
// transition methods and lingers for the grace window before deletion.
type State int

const (
	StatePending State = iota
	StateApproved
	StateDeclined
	StateExpired
	StateCertRotated
)

// String returns the lowercase wire form. Stable — iOS decodes by exact match.
func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateApproved:
		return "approved"
	case StateDeclined:
		return "declined"
	case StateExpired:
		return "expired"
	case StateCertRotated:
		return "cert_rotated"
	default:
		return "unknown"
	}
}

// Request is the in-memory record for a single pairing attempt.
// Fields are exported so the admin handler can render the snapshot
// returned by Store.List(); the live row inside the Store is held by
// pointer and never escapes Store methods directly.
type Request struct {
	ID               string
	DeviceName       string
	ClientVersion    string
	VerificationCode string
	// PollHash is the raw bytes of sha256(pollSecret), decoded once at
	// CreateRequest time so every Poll comparison runs against an
	// already-canonical [32]byte (no hex casing pitfall in the compare
	// path).
	PollHash [32]byte
	// CertFingerprint is the bridge's cert SHA-256 fingerprint at the
	// moment of request creation. Compared against the live fingerprint
	// at Approve time — mismatch transitions to CertRotated instead of
	// Approved, defending against a cert rotation between the iOS user
	// initiating Join and the admin clicking Approve.
	CertFingerprint string
	// SourceIP is the request's RemoteAddr host. Display-only — the
	// admin UI shows it so the operator can spot LAN spam patterns.
	SourceIP string
	// DeviceToken is the iOS client's durable, device-local recovery
	// token (the Keychain identity that survives app reinstall). Optional
	// — empty for pre-feature clients. Carried through so the admin
	// approve path can bind/refresh the device_registrations row (with a
	// real device name) the instant a pairing is approved, rather than
	// waiting for the first authed request's X-Device-Token header.
	//
	// SECRET: this is the client's own recovery token. It is preserved by
	// snapshot() (the admin approve handler needs it to rebind) but MUST
	// NOT be serialized into any wire DTO — the pairing poll / SSE event
	// (PairingStateEvent) and the admin pending-pairing row deliberately
	// omit it.
	DeviceToken string
	State       State
	TokenID     string // populated on Approve; tied to auth.Store.Mint return
	RawToken    string // populated on Approve; returned on every authorized poll until DELETE
	CreatedAt   time.Time
	DecidedAt   time.Time

	// expiryTimer is the per-request deadline. Reused across transitions:
	// Pending → fires at TTL → Expired; Approved → fires at TTL+grace
	// from creation → revoke + delete; terminal states → fires at grace
	// → delete. Always Stop()-ed before being replaced or row deletion.
	expiryTimer *time.Timer

	// timerGen is incremented every time scheduleTimer arms a fresh
	// timer for this request. The AfterFunc closure captures the
	// generation by value; onTimer compares the captured value against
	// the live `timerGen` and no-ops on mismatch.
	//
	// Reason: `time.Timer.Stop()` returns false when the timer's
	// callback is already in flight (queued on the timer goroutine,
	// past the point where Stop can recall it). Without the
	// generation guard, a stale Pending-phase callback can run AFTER
	// Approve has rescheduled — onTimer would then see State ==
	// Approved and incorrectly treat the post-grace deadline as
	// reached, deleting the row + revoking the freshly minted token
	// before iOS has a chance to consume it. (Qodo on PR #103.)
	timerGen uint64

	// revokeAttempts counts how many times onTimer has tried (and
	// failed) to call `s.revoke` for an Approved-but-undelivered
	// request. Bounded by `maxRevokeAttempts` so a permanently-failing
	// revoke can't pin the row in memory forever. (CodeRabbit on
	// PR #103, second-pass.)
	revokeAttempts int

	// delivered records whether RawToken has been returned to the client
	// via at least one authorized Poll (set in Poll under s.mu). Additive
	// to the read-many delivery contract — it does NOT change what Poll
	// returns; it only lets Delete tell a genuine acknowledgment (polled →
	// persisted → DELETEd) apart from a client that DELETEs WITHOUT ever
	// polling (which orphans the minted token). Gates the B4 orphan-token
	// log so the normal happy-path ack stays silent. Internal-only; never
	// serialized to the wire.
	delivered bool
}

// Options configures a Store. Zero values fall through to package defaults.
type Options struct {
	TTL        time.Duration
	Grace      time.Duration
	MaxPending int

	// Now is the clock source. nil defaults to time.Now. Tests inject a
	// controllable clock; production passes nil.
	Now func() time.Time

	// RevokeToken is invoked when an Approved request hits TTL+grace
	// without iOS acknowledging receipt via DELETE — defends against
	// orphaned tokens after a network blip kills the iOS poll between
	// mint and consume. nil means "never revoke" (test mode); production
	// wires this to auth.Store.Revoke.
	RevokeToken func(tokenID string) error

	// OnStateChange is invoked AFTER every observable state transition
	// (Pending→Approved via Approve, Pending→Declined via Decline,
	// Pending→Expired via the timer sweep). The snapshot is the
	// post-transition state; nil-safe (no-op when not wired).
	//
	// cmd/bridge wires this to publish a `pairing.<requestID>` event
	// to the SSE broker so iOS clients see push-delivered approval/
	// decline/expiry updates instead of polling. Production: paired
	// with broker.Publish; tests: paired with a stubOnStateChange
	// recorder.
	//
	// **Invoked OUTSIDE the pairing mutex** to mirror the RevokeToken
	// pattern — the broker has its own mutex and we don't want
	// cross-mutex coupling stalling concurrent CreateRequest calls.
	// Same callback contract: keep handlers lightweight, hop to a
	// goroutine for heavy work.
	OnStateChange func(snapshot Request)
}

// Store holds the live set of pairing requests. Safe for concurrent use
// by HTTP handlers (CreateRequest / Poll / Delete) and the admin
// (List / Approve / Decline). Internally a single mutex serializes every
// state transition; the auth.Store mutex (taken by RevokeToken inside
// the sweeper) is never held while the pairing mutex is held — the
// timer callback releases the pairing mutex before invoking revoke.
type Store struct {
	mu   sync.Mutex
	byID map[string]*Request

	// closed is set by Close() (under mu). onTimer no-ops when it's set so a
	// callback that had already fired before Close() stopped its timer
	// (Stop returned false) can't re-arm a fresh grace timer that would
	// outlive Close. Monotonic false->true; mirrors transcode.Pool's closed.
	closed bool

	ttl        time.Duration
	grace      time.Duration
	maxPending int
	now        func() time.Time
	revoke     func(tokenID string) error

	// onStateChange callbacks live behind their own RWMutex so a
	// post-construction SetOnStateChange (cmd/bridge wiring after the
	// SSE broker starts) can install the hook without racing the
	// Approve / Decline / onTimer fire paths. Tests construct via
	// Options.OnStateChange; production wires via SetOnStateChange
	// post-broker-start to avoid the chicken-and-egg with apiSrv.
	stateChangeMu sync.RWMutex
	onStateChange func(snapshot Request)
}

// NewStore constructs a Store with the given options.
func NewStore(opts Options) *Store {
	if opts.TTL <= 0 {
		opts.TTL = DefaultTTL
	}
	if opts.Grace <= 0 {
		opts.Grace = DefaultGrace
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = DefaultMaxPending
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{
		byID:          make(map[string]*Request),
		ttl:           opts.TTL,
		grace:         opts.Grace,
		maxPending:    opts.MaxPending,
		now:           opts.Now,
		revoke:        opts.RevokeToken,
		onStateChange: opts.OnStateChange,
	}
}

// SetOnStateChange wires (or rewires) the callback fired AFTER every
// observable state transition (Approve, Decline, timer-driven Pending→
// Expired). nil disables notification. cmd/bridge sets this after the
// SSE broker starts — the chicken-and-egg with apiSrv means Options
// can't carry the broker reference at construction time.
func (s *Store) SetOnStateChange(fn func(snapshot Request)) {
	s.stateChangeMu.Lock()
	s.onStateChange = fn
	s.stateChangeMu.Unlock()
}

// stateChangeFn returns the current onStateChange callback under the
// stateChangeMu read lock so a concurrent SetOnStateChange can swap
// it without racing. Returns nil when not wired.
func (s *Store) stateChangeFn() func(Request) {
	s.stateChangeMu.RLock()
	defer s.stateChangeMu.RUnlock()
	return s.onStateChange
}

// Sentinel errors returned by Store methods. Callers should branch via
// errors.Is for HTTP status mapping.
var (
	ErrNotFound       = errors.New("pairing: request not found")
	ErrUnauthorized   = errors.New("pairing: poll secret mismatch")
	ErrQueueFull      = errors.New("pairing: pending queue full")
	ErrAlreadyDecided = errors.New("pairing: request already decided")
	ErrCertRotated    = errors.New("pairing: cert fingerprint changed since request created")
	ErrBadHash        = errors.New("pairing: malformed pollSecretHash (must be 64 hex chars)")
	// ErrIDCollisionCap signals the request-ID collision retry budget
	// was exhausted. Indicates a degenerate `crypto/rand` state
	// (entropy exhaustion, kernel CSPRNG returning a fixed value);
	// the handler should map it to 503 + retry-later. Branchable via
	// errors.Is so the HTTP layer can route it without string matching.
	ErrIDCollisionCap = errors.New("pairing: request ID collision retry limit exceeded")
	// ErrClosed signals the store has been Closed. Only CreateRequest
	// returns it: every other path either operates on a row that already
	// exists (and whose timer Close already stopped) or is a timer
	// callback, which no-ops via the same flag.
	ErrClosed = errors.New("pairing: store is closed")
)

// MintFunc is the Approve callback that creates the bearer token. The
// adapter at the call site wraps auth.Store.Mint(name) into this shape so
// the pairing package doesn't dictate the auth-store API.
type MintFunc func(name string) (rawToken, tokenID string, err error)

// CreateRequest stores a new Pending request and returns its snapshot
// (verification code + ID for the iOS POST response). Called from the
// /v1/pairing/requests handler.
func (s *Store) CreateRequest(deviceName, clientVersion, pollSecretHashHex, sourceIP, certFingerprint, deviceToken string) (Request, error) {
	if deviceName == "" {
		return Request{}, errors.New("pairing: deviceName must not be empty")
	}
	pollHash, err := decodeHashHex(pollSecretHashHex)
	if err != nil {
		return Request{}, err
	}
	id, err := randomHex(requestIDBytes)
	if err != nil {
		return Request{}, fmt.Errorf("random id: %w", err)
	}
	code, err := randomVerificationCode()
	if err != nil {
		return Request{}, fmt.Errorf("random code: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Refuse after Close, for the reason stated on the `closed` field:
	// nothing may arm a timer that outlives Close. onTimer and
	// scheduleTimer both gate on this already; CreateRequest is the one
	// path that arms a timer from scratch and did not, so a request
	// created during shutdown left an AfterFunc running against a store
	// whose other timers had just been stopped — a bounded leak, and a
	// callback firing into a store the process is finished with.
	//
	// Reachable because Close and the HTTP listener shut down
	// concurrently: a POST /v1/pairing/requests already past the
	// handler's entry can land here after Close has taken and released
	// the mutex.
	if s.closed {
		return Request{}, ErrClosed
	}

	pending := 0
	for _, r := range s.byID {
		if r.State == StatePending {
			pending++
		}
	}
	if pending >= s.maxPending {
		return Request{}, ErrQueueFull
	}

	// Avoid the (cosmically unlikely) ID collision so a fresh Create
	// can't replace a still-live request. Bounded by
	// `maxIDCollisionRetries` so a degenerate `crypto/rand` failure
	// mode (entropy exhaustion, kernel CSPRNG returning a fixed value)
	// can't pin the request handler in an infinite loop. See the
	// constant's doc for the probability math.
	collisionRetries := 0
	for _, exists := s.byID[id]; exists; _, exists = s.byID[id] {
		collisionRetries++
		// Off-by-one fix from CodeRabbit: `>=` so the cap really is 10
		// retries, not 11. With `>` the loop allowed `collisionRetries`
		// to reach 11 before returning. Wrapped via `%w` against
		// `ErrIDCollisionCap` so callers can branch via `errors.Is`
		// instead of string-matching the message.
		if collisionRetries >= maxIDCollisionRetries {
			return Request{}, fmt.Errorf("%w: %d consecutive collisions — random source may be compromised", ErrIDCollisionCap, collisionRetries)
		}
		id, err = randomHex(requestIDBytes)
		if err != nil {
			return Request{}, fmt.Errorf("random id (collision retry): %w", err)
		}
	}

	now := s.now()
	req := &Request{
		ID:               id,
		DeviceName:       deviceName,
		ClientVersion:    clientVersion,
		VerificationCode: code,
		PollHash:         pollHash,
		CertFingerprint:  certFingerprint,
		SourceIP:         sourceIP,
		DeviceToken:      deviceToken,
		State:            StatePending,
		CreatedAt:        now,
	}
	// Stamp the initial timer with the same generation guard scheduleTimer
	// uses on every reschedule. Generation 1 is the first armed timer
	// (0 is the zero-value sentinel — no timer ever scheduled).
	req.timerGen = 1
	idCopy := id
	gen := req.timerGen
	req.expiryTimer = time.AfterFunc(s.ttl, func() { s.onTimer(idCopy, gen) })
	s.byID[id] = req

	return snapshot(req), nil
}

// PollResult is the wire shape Poll returns.
type PollResult struct {
	State               State
	TTLSecondsRemaining int
	Token               string // empty unless State == StateApproved
	TokenID             string // empty unless State == StateApproved
	VerificationCode    string // echoed so iOS can re-display after a foreground resume
}

// Poll authenticates the caller via pollSecret (raw, base64url-ish bytes)
// and returns the current state. The token is included on every
// authorized poll while the state is Approved, NOT read-once — see the
// "Token delivery contract" in the package doc.
func (s *Store) Poll(id, pollSecret string) (PollResult, error) {
	if pollSecret == "" {
		return PollResult{}, ErrUnauthorized
	}
	presented := sha256.Sum256([]byte(pollSecret))

	s.mu.Lock()
	defer s.mu.Unlock()

	req, ok := s.byID[id]
	if !ok {
		return PollResult{}, ErrNotFound
	}
	if subtle.ConstantTimeCompare(presented[:], req.PollHash[:]) != 1 {
		return PollResult{}, ErrUnauthorized
	}

	res := PollResult{
		State:            req.State,
		VerificationCode: req.VerificationCode,
	}
	if req.State == StatePending {
		deadline := req.CreatedAt.Add(s.ttl)
		rem := deadline.Sub(s.now())
		if rem < 0 {
			rem = 0
		}
		res.TTLSecondsRemaining = int(rem / time.Second)
	}
	if req.State == StateApproved {
		res.Token = req.RawToken
		res.TokenID = req.TokenID
		// Record that the token reached the client at least once. Read-many
		// contract is unchanged (we still return it on every authorized poll);
		// this only feeds Delete's orphan-vs-ack gate below.
		req.delivered = true
	}
	return res, nil
}

// Delete removes a request after authenticating via pollSecret. Used by
// iOS for both user-cancel (Pending) and acknowledgment of token receipt
// (Approved). Idempotent at the HTTP layer — the handler maps ErrNotFound
// to 204 (already-deleted is success for an ack). The Store treats
// ErrNotFound as a real signal so callers can distinguish: nil means that
// this call removed the request, and on that alone the handler ends the
// request's event streams.
func (s *Store) Delete(id, pollSecret string) error {
	if pollSecret == "" {
		return ErrUnauthorized
	}
	presented := sha256.Sum256([]byte(pollSecret))

	s.mu.Lock()
	defer s.mu.Unlock()

	req, ok := s.byID[id]
	if !ok {
		return ErrNotFound
	}
	if subtle.ConstantTimeCompare(presented[:], req.PollHash[:]) != 1 {
		return ErrUnauthorized
	}
	// A row that has expired WITH a minted token is mid-revocation —
	// onTimer owns its lifecycle now, possibly across retry backoffs
	// (see the StateApproved→StateExpired transition in onTimer). Refuse
	// the delete: stopping the timer + dropping the row here would abort
	// the retry loop and orphan a still-live token in auth.Store that the
	// revoke never got to kill. iOS sees ErrNotFound (the request has
	// effectively expired), which the handler maps to 204 for an ack.
	if req.State == StateExpired && req.TokenID != "" {
		return ErrNotFound
	}
	// An Approved row holding a minted TokenID that was NEVER delivered via
	// Poll is being dropped by the client's DELETE — the token was minted but
	// the device never received it (a DELETE without any prior poll), so it's
	// an orphan: still valid in auth.Store yet held by no one. Log the TokenID
	// as an operator breadcrumb (reconcile via `bridge token revoke
	// <tokenID>`). We deliberately DO NOT revoke here — the TTL+grace sweep in
	// onTimer is the only sanctioned revoke path. The NORMAL acknowledgment
	// flow (poll → delivered → DELETE) is intentionally SILENT: `delivered`
	// gates this branch out, and revoking there would 401 the device whose
	// just-persisted token IS the minted one (TestDeleteAfterApprovePreventsRevoke).
	// (B4)
	if req.State == StateApproved && req.TokenID != "" && !req.delivered {
		logger.Info("approved pairing deleted before its token was ever polled; minted token orphaned",
			"id", id, "tokenID", req.TokenID)
	}
	if req.expiryTimer != nil {
		req.expiryTimer.Stop()
	}
	delete(s.byID, id)
	return nil
}

// List returns a snapshot of every request, for the admin Devices page.
// Sorted by CreatedAt ascending so the oldest pending shows first —
// admin tends to triage in arrival order, and the bounded list size
// (MaxPending = 16) makes the sort cost negligible.
func (s *Store) List() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, 0, len(s.byID))
	for _, req := range s.byID {
		out = append(out, snapshot(req))
	}
	slices.SortFunc(out, func(a, b Request) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	return out
}

// Approve transitions a Pending request to Approved, mints a bearer
// token via the injected MintFunc, and schedules the undelivered-revoke
// deadline. Returns the post-transition snapshot.
//
// `currentFingerprint` is the bridge's cert fingerprint at approve time.
// If the captured-at-create fingerprint differs, the request transitions
// to CertRotated (refusing to approve onto a new cert) and ErrCertRotated
// is returned. iOS sees a terminal cert_rotated state and prompts re-pair.
//
// MintFunc is called while Store.mu is held — callers must ensure mint
// can't deadlock by re-entering the pairing store. auth.Store.Mint
// satisfies this (separate mutex, no callbacks back into pairing).
func (s *Store) Approve(id, currentFingerprint string, mint MintFunc) (Request, error) {
	if mint == nil {
		return Request{}, errors.New("pairing: Approve requires a MintFunc")
	}
	// State-change snapshot fires AFTER the lock is released. Captured
	// here as a closure-shared local; only the success path populates it.
	// Mirrors the RevokeToken pattern — the broker has its own mutex and
	// we don't want cross-mutex coupling stalling a concurrent
	// CreateRequest behind a publish.
	var afterUnlock Request
	var fire bool
	defer func() {
		if fire {
			if cb := s.stateChangeFn(); cb != nil {
				cb(afterUnlock)
			}
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()

	req, ok := s.byID[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	if req.State != StatePending {
		return snapshot(req), ErrAlreadyDecided
	}
	// Capture the clock ONCE for this call so the wall-clock TTL guard,
	// DecidedAt, and the elapsed-since-create math below all read the same
	// instant. Previously each read a fresh s.now(); the divergence was
	// masked only by the 1s floor on the undelivered-revoke deadline. (Q5)
	now := s.now()

	// Wall-clock TTL guard. The Pending sweeper timer is the primary
	// expiry mechanism but is best-effort — Stop() returning false on
	// a fired-but-unprocessed timer means the queued onTimer hasn't
	// taken s.mu yet, OR the runtime hasn't dispatched it yet under
	// load. Without this check, a late admin tap (after wall-clock
	// CreatedAt+TTL but before onTimer takes the lock) would mint a
	// token for a request the user has likely abandoned. Transition
	// the row to Expired ourselves and surface ErrAlreadyDecided so
	// the admin handler 409s. (CodeRabbit on PR #103.)
	if !now.Before(req.CreatedAt.Add(s.ttl)) {
		req.State = StateExpired
		req.DecidedAt = now
		s.scheduleTimer(req, s.grace)
		afterUnlock = snapshotForEvent(req)
		fire = true
		return snapshot(req), ErrAlreadyDecided
	}
	// Cert-rotation guard. Fails closed — once `req.CertFingerprint`
	// was captured at CreateRequest time, ANY divergence at Approve
	// time (different value AND empty value) flips the state to
	// CertRotated and refuses the mint. The previous "skip when
	// currentFingerprint == ''" carve-out turned a fingerprint-
	// lookup failure or caller regression into a silent bypass of
	// the pin check (CodeRabbit on PR #103 third pass).
	//
	// `req.CertFingerprint == ""` (left as the test-mode escape
	// hatch) keeps the guard inert — production always populates it
	// via `s.fingerprint` in the api Server, so the only paths that
	// hit the empty-captured branch are tests that opt out of the
	// guard explicitly.
	if req.CertFingerprint != "" && req.CertFingerprint != currentFingerprint {
		req.State = StateCertRotated
		req.DecidedAt = now
		s.scheduleTimer(req, s.grace)
		afterUnlock = snapshotForEvent(req)
		fire = true
		return snapshot(req), ErrCertRotated
	}

	rawToken, tokenID, err := mint(req.DeviceName)
	if err != nil {
		return Request{}, fmt.Errorf("mint: %w", err)
	}
	req.State = StateApproved
	req.DecidedAt = now
	req.TokenID = tokenID
	req.RawToken = rawToken

	// Approved requests live until iOS DELETEs (acknowledgment) or the
	// undelivered-revoke deadline at CreatedAt + TTL + Grace. Compute
	// what's left from creation; floor at 1s so a request approved at
	// the very edge of TTL still gets a window for iOS to consume.
	elapsed := now.Sub(req.CreatedAt)
	remaining := s.ttl + s.grace - elapsed
	if remaining < time.Second {
		remaining = time.Second
	}
	s.scheduleTimer(req, remaining)
	// snapshotForEvent preserves RawToken so the SSE publisher can
	// populate the approved event payload. The function's return
	// value uses the original snapshot() (token-stripped) — admin
	// callers don't need it, the wire layer does.
	afterUnlock = snapshotForEvent(req)
	fire = true
	return snapshot(req), nil
}

// Decline transitions a Pending request to Declined and schedules the
// grace-window cleanup. Returns the post-transition snapshot.
func (s *Store) Decline(id string) (Request, error) {
	// State-change snapshot fires AFTER the lock is released — same
	// shape as Approve. Decline can also incidentally land an Expired
	// transition (the wall-clock TTL guard); both fire onStateChange.
	var afterUnlock Request
	var fire bool
	defer func() {
		if fire {
			if cb := s.stateChangeFn(); cb != nil {
				cb(afterUnlock)
			}
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()

	req, ok := s.byID[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	if req.State != StatePending {
		return snapshot(req), ErrAlreadyDecided
	}
	// Capture the clock ONCE so the wall-clock guard and DecidedAt read the
	// same instant (Q5).
	now := s.now()
	// Same wall-clock TTL guard as Approve — see the rationale there.
	// A Decline after expiry is a no-op from the user's perspective
	// (they've already given up); transitioning to Expired here
	// preserves the "exactly one terminal transition per request"
	// invariant.
	if !now.Before(req.CreatedAt.Add(s.ttl)) {
		req.State = StateExpired
		req.DecidedAt = now
		s.scheduleTimer(req, s.grace)
		afterUnlock = snapshotForEvent(req)
		fire = true
		return snapshot(req), ErrAlreadyDecided
	}
	req.State = StateDeclined
	req.DecidedAt = now
	s.scheduleTimer(req, s.grace)
	afterUnlock = snapshotForEvent(req)
	fire = true
	return snapshot(req), nil
}

// TTLSeconds returns the configured Pending TTL as whole seconds. Used
// by the iOS-facing handler so the POST response advertises the same
// window the Pending sweeper enforces. Floors at 1 for non-zero TTLs so
// a sub-second TTL (only used in tests) still surfaces a positive value.
func (s *Store) TTLSeconds() int {
	n := int(s.ttl / time.Second)
	if n == 0 && s.ttl > 0 {
		return 1
	}
	return n
}

// TTL returns the configured Pending TTL as a Duration. Used by the
// admin handler to compute per-row countdowns.
func (s *Store) TTL() time.Duration { return s.ttl }

// Close stops every per-request timer and marks the store closed so an
// already-fired callback (whose Stop() returned false) can't re-arm a fresh
// grace timer after we return. Call on clean shutdown so the timer
// goroutines drain promptly. Safe to call multiple times.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, req := range s.byID {
		if req.expiryTimer != nil {
			req.expiryTimer.Stop()
			req.expiryTimer = nil
		}
	}
}

// onTimer is invoked from time.AfterFunc when a request's current-phase
// deadline elapses. Branches on State:
//
//   - Pending  → transition to Expired, reschedule for grace cleanup.
//   - Approved → undelivered: revoke the minted token, delete the row.
//   - Declined / Expired / CertRotated → grace elapsed, delete the row.
//
// Revoke runs OUTSIDE the pairing mutex — auth.Store has its own mutex
// and we don't want a slow disk persist to block a concurrent CreateRequest.
//
// `gen` is the generation the timer was armed under (see Request.timerGen).
// A stale callback (Stop returned false because the callback was already
// queued past the recall window) reaches here AFTER the request has been
// rescheduled by Approve / Decline / a sweeper-driven Pending→Expired step.
// In that case `gen != req.timerGen` and we no-op — letting the live
// timer's eventual firing be the only authoritative deadline.
func (s *Store) onTimer(id string, gen uint64) {
	s.mu.Lock()
	if s.closed {
		// Close() stopped every timer and marked the store closed; a callback
		// that had already fired (Stop returned false) must NOT re-arm a fresh
		// grace timer here — that would outlive Close and contradict its
		// drain-promptly contract. Mirrors transcode.Pool's p.closed gate.
		s.mu.Unlock()
		return
	}
	var revokeID string
	// State-change snapshot for the Pending→Expired transition fires
	// AFTER the lock is released — same shape as Approve / Decline. The
	// StateApproved branch ALSO transitions to Expired (under the lock,
	// before the out-of-lock revoke) to close a token-leak window; that
	// transition surfaces on the admin SSE pairing tick (500 ms) so it
	// deliberately doesn't fire onStateChange.
	var afterUnlock Request
	var fire bool
	if req, ok := s.byID[id]; ok && req.timerGen == gen {
		// Capture the clock once for this callback so both terminal
		// transitions below stamp DecidedAt from the same instant (Q5).
		now := s.now()
		switch req.State {
		case StatePending:
			req.State = StateExpired
			req.DecidedAt = now
			s.scheduleTimer(req, s.grace)
			// Expired transition has no token to leak — but use
			// snapshotForEvent for symmetry with Approve / Decline
			// fire sites and to keep the wire-shape contract
			// consistent.
			afterUnlock = snapshotForEvent(req)
			fire = true
		case StateApproved:
			// Transition OUT of Approved under the lock BEFORE the
			// out-of-lock revoke. Poll gates token delivery on
			// State==StateApproved, so leaving the row Approved during
			// the revoke (and its backoff-retry windows) lets a
			// concurrent Poll hand iOS a token that the revoke then
			// destroys — a dead token that 401s every subsequent
			// request. The revoke bookkeeping survives on req.TokenID
			// (see the terminal branch); DON'T delete the row yet
			// because a failed revoke needs to retry, and a deleted
			// row has lost the only handle the Store has on the
			// to-be-revoked token. (CodeRabbit on PR #103 second
			// pass.) Finalisation happens below, outside the lock.
			req.State = StateExpired
			req.DecidedAt = now
			revokeID = req.TokenID
		case StateDeclined, StateExpired, StateCertRotated:
			// A row that reaches a terminal state WITH a minted
			// TokenID can only be a previously-Approved row now
			// mid-revoke-retry — Declined / CertRotated / the
			// Pending→Expired sweep never mint a token. Re-dispatch to
			// the revoke path; a bare delete here would orphan a
			// still-live token in auth.Store. Genuinely terminal rows
			// (no token) are cleaned up.
			if req.TokenID != "" {
				revokeID = req.TokenID
			} else {
				delete(s.byID, id)
			}
		}
	}
	s.mu.Unlock()
	if fire {
		if cb := s.stateChangeFn(); cb != nil {
			cb(afterUnlock)
		}
	}

	if revokeID == "" {
		return
	}
	// Revoke runs OUTSIDE the lock — auth.Store has its own mutex
	// and we don't want a slow disk persist to block a concurrent
	// CreateRequest. `s.revoke == nil` is the test-mode escape hatch
	// (no auth wiring); just drop the row in that case.
	if s.revoke == nil {
		s.mu.Lock()
		delete(s.byID, id)
		s.mu.Unlock()
		return
	}
	revokeErr := s.revoke(revokeID)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		// Close() ran DURING the out-of-lock revoke above: it set closed and
		// stopped every timer. Do NOT fall through to scheduleTimer on a
		// revoke failure — that would arm a fresh retry timer that outlives
		// Close, the exact leak the top-of-onTimer guard prevents for the
		// pre-revoke path (Gemini on PR #494). The in-memory row is discarded
		// on process exit and the revoke already ran, so nothing is left to do.
		return
	}
	req, ok := s.byID[id]
	if !ok {
		// Already cleaned up by Delete or a concurrent path —
		// either iOS DELETEd the row OR a redundant timer fired
		// and won the race. Either way the revoke result is moot.
		return
	}
	if revokeErr == nil {
		delete(s.byID, id)
		return
	}
	// Revoke failed — back off and retry. Bounded so a permanently-
	// failing auth.Store.Revoke can't pin the row in memory for the
	// process lifetime; after maxRevokeAttempts we drop the row and
	// log so the operator can recover via `bridge token revoke <id>`.
	req.revokeAttempts++
	logger.Error("revoke undelivered token (will retry)",
		"id", id, "tokenID", revokeID, "attempt", req.revokeAttempts, "err", revokeErr)
	if req.revokeAttempts >= maxRevokeAttempts {
		logger.Error("revoke giving up after max attempts; row dropped (operator must revoke manually)",
			"id", id, "tokenID", revokeID, "attempts", req.revokeAttempts)
		delete(s.byID, id)
		return
	}
	s.scheduleTimer(req, revokeRetryBackoff(req.revokeAttempts))
}

// scheduleTimer Stops the request's prior timer (if any), increments the
// generation, and arms a new one for d from now. Caller must hold s.mu.
//
// Generation increment is the source-of-truth for the staleness check in
// onTimer — Stop() can return false when the timer's callback is already
// queued past the recall window, so we must guard against the stale
// callback firing post-reschedule.
func (s *Store) scheduleTimer(req *Request, d time.Duration) {
	if req.expiryTimer != nil {
		req.expiryTimer.Stop()
	}
	req.timerGen++
	id := req.ID
	gen := req.timerGen
	req.expiryTimer = time.AfterFunc(d, func() { s.onTimer(id, gen) })
}

// snapshot returns a value copy of the request, scrubbed of internal-
// only state and bearer secrets. Callers can't mutate Store internals
// through the returned Request, AND a copy that lands in admin-side
// templates / JSON / debug logs can't leak `RawToken` (live bearer)
// or `PollHash` (the SHA-256 of the secret iOS pollSecret). Both are
// only ever needed by the in-store Poll path, which reads them
// directly from the live `*Request` and not via this helper.
// (CodeRabbit on PR #103 second pass.)
//
// The cleared fields:
//   - RawToken: would leak a live bearer through admin Devices page
//     until the iOS DELETE ack lands.
//   - PollHash: not strictly secret (it's a hash, not a credential),
//     but admin-side rendering of opaque [32]byte values is noise at
//     best and a signal to attackers about which slot holds the auth
//     binding at worst.
//   - expiryTimer: stripping the *time.Timer pointer prevents callers
//     from accidentally Stopping the live row's timer.
func snapshot(req *Request) Request {
	cp := *req
	cp.expiryTimer = nil
	cp.RawToken = ""
	cp.PollHash = [32]byte{}
	return cp
}

// snapshotForEvent is the snapshot variant the OnStateChange callback
// receives. **Preserves RawToken** so the SSE publisher in cmd/bridge
// can populate the `pairing.<id>` event payload with the minted token —
// iOS consumes it without a follow-up GET. The polling path
// (`pairingPollResponse` built in pairingPoll handler) reads RawToken
// the same way; both transports include it in the Approved state.
//
// Strips expiryTimer (lifecycle handle, not wire data) and PollHash
// (internal auth binding, not for downstream consumers).
//
// Coderabbit + Qodo on PR #136's first revision caught that the
// generic `snapshot()` was being passed to OnStateChange — the
// approved event landed with an empty Token field, defeating the
// push-delivery contract.
func snapshotForEvent(req *Request) Request {
	cp := *req
	cp.expiryTimer = nil
	cp.PollHash = [32]byte{}
	return cp
}

// decodeHashHex parses the hex form of a SHA-256 hash into [32]byte.
// Strict — wrong length or non-hex bytes both surface ErrBadHash.
func decodeHashHex(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 {
		return out, ErrBadHash
	}
	n, err := hex.Decode(out[:], []byte(s))
	if err != nil || n != 32 {
		return out, ErrBadHash
	}
	return out, nil
}

// randomHex returns 2*nBytes hex chars from crypto/rand.
func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// verifyCodeMax is the exclusive upper bound for the 6-digit verification
// code draw. Hoisted to package scope because rand.Int only READS its max
// (never mutates it), so a fresh big.Int allocation per CreateRequest was
// pure waste — a shared read-only bound is safe for concurrent draws. (Q4)
var verifyCodeMax = big.NewInt(1_000_000)

// randomVerificationCode returns a 6-digit decimal code from crypto/rand,
// formatted with leading zeros so "004123" survives string round-trips
// (vs "4123" if stored as int and re-formatted).
//
// rand.Int draws uniformly from [0, 1_000_000) with no modulo bias
// (rejection-sampled inside crypto/rand). The real security margin is the
// pollSecret bearer check on the poll endpoint plus the admin reading the
// code off the iPhone before approving; the uniform draw just keeps the
// distribution clean and off static-analysis radar.
func randomVerificationCode() (string, error) {
	n, err := rand.Int(rand.Reader, verifyCodeMax)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
