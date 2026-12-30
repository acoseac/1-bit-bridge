package directmedia

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The one resolver (the plan's §5.2 and §2, backlog B1004 PR 3c): POST
// /v1/media-url calls it after its own validation (§3.2), the console's
// resolver in PR 5. It classifies the request on the resolver's surface,
// asks the signer only for what direct delivery is for, and classifies
// again on any bridge answer and on a stat that moved, through the same
// classifier and facts the byte routes read, so a client it sends to the
// bridge is served and counted as the class it was answered with. A signer
// that gives no answer costs no song (backlog B2020): the resolve is the
// bridge's, SignerUnavailable, where /v1/read would serve the file to that
// client at that moment, and nowhere else.

// SignerUnavailable is the reason of a bridge answer given where the signer
// gave none: this bridge's own word, which no class has, so decodeMint
// refuses it from the signer.
const SignerUnavailable = "signer_unavailable"

// silenceLasts is how long after a mint went unanswered the signer is asked
// nothing about a file the byte route would serve: a signer that hangs costs
// the songs already waiting on it the exchange's bound, not every song.
const silenceLasts = 10 * time.Second

// Resolver is the one resolver. Safe for concurrent use.
type Resolver struct {
	g      *Guard
	signer *Signer // nil where a direct-media setting cannot run: nothing asks the signer
	host   string

	// What it remembers of a signer that gives no answer, all under mu.
	mu       sync.Mutex
	silentAt time.Time // when the last mint to go unanswered ended, on the guard's clock; zero for no silence
	seen     time.Time // the clock when the silence was last looked at
	began    Failure   // the failure an outage began with, until a mint is answered; "" for none
}

// NewResolver is a resolver over g's state, its facts g's own, asking signer
// (nil where a direct-media setting cannot run, which answers every resolve
// the signer would decide 503, asking nothing and recording nothing) of
// capabilities on host, directMedia.capabilityHost.
func NewResolver(g *Guard, signer *Signer, host string) *Resolver {
	return &Resolver{g: g, signer: signer, host: host}
}

// Ask is what the route resolved: the absolute path of its one resolution
// and that resolution's stat (§5.8), a routed track or a rendition, the
// bridge request's id, which the mint carries, and its X-Client-Version as
// sent, which decides only what /v1/read would serve where the signer gives
// no answer.
type Ask struct {
	Path              string
	Size, MTimeNs     int64
	Routed, Rendition bool
	RequestID         string
	ClientVersion     string
}

// Outcome is a resolve's closed answer, which the route maps to constant
// pairs of its own.
type Outcome int

// The outcomes.
const (
	OutcomeBridge         Outcome = iota + 1 // 200 bridge, with Reason
	OutcomeDirect                            // 200 direct, with Direct
	OutcomeRefused                           // Refusal: 403 library_held, else 503 policy_unavailable
	OutcomeUnavailable                       // 503 media_unavailable; RetryAfter as the signer held it, Err a caller gone
	OutcomeInvalidPath                       // the signer's 400 invalid_path
	OutcomeInvalidVariant                    // the signer's 400 invalid_variant
	OutcomeFairUse                           // the signer's 403 fair_use_refused
	OutcomeRateLimited                       // the signer's 429, RetryAfter held to 1 to 3600 s
	OutcomeInternal                          // the signer's 400 bad_request: the bridge sent what v1 does not take
)

// Resolution is one resolve's answer.
type Resolution struct {
	Outcome    Outcome
	Reason     string
	Refusal    Refusal
	Direct     Capability
	RetryAfter string
	// Err is the caller's own context's error where it ended before the
	// signer answered: the route answers a client gone 499.
	Err error

	// undecided marks an OutcomeUnavailable that refuses nothing: the signer
	// was silent, or said itself that it cannot decide now.
	undecided bool
}

// Resolve answers a: its first pass classifies it, and where the classifier
// gives it to the signer (Decision.Sign), the signer is asked (ask), a 200 is
// followed by a second stat of the file before its checks, and a bridge
// answer or a stat that moved is recorded as a fact (RecordPublication,
// RecordRollback) and classified again, on the stat it was recorded for; a
// direct answer that passed every check and whose file did not move clears
// that stat's fact and is relayed. Any other answer, and none, records
// nothing.
func (r *Resolver) Resolve(ctx context.Context, a Ask) Resolution {
	req := Request{Surface: SurfaceResolver, Routed: a.Routed, Rendition: a.Rendition, Path: a.Path, Size: a.Size, MTimeNs: a.MTimeNs}
	st := r.g.state(r.g.cfg.Facts.Snapshot(), r.g.cfg.Now())
	d := Classify(req, st)
	if !d.Sign {
		return answerOf(d)
	}
	rel, _ := mountPath(a.Path, st.LibraryRoot, st.Snapshot.CannotRun)
	switch {
	case r.signer == nil || rel == "":
		return Resolution{Outcome: OutcomeUnavailable}
	case !utf8.ValidString(rel):
		// JSON would send another name (§2.4): the signer cannot take it.
		return Resolution{Outcome: OutcomeInvalidPath}
	}
	// mountPath's prefix check, repeated on the value the stat and the open
	// below read: an input check the code scanner recognises. Where rel is set
	// it refuses nothing, a.Path being a clean absolute path.
	path := a.Path
	if !strings.HasPrefix(path, mountPrefix(st.LibraryRoot)) {
		return Resolution{Outcome: OutcomeUnavailable}
	}
	ans, res := r.ask(ctx, rel, path, a)
	if ans == nil {
		return res
	}
	fi, serr := os.Stat(path)
	m, check := decodeMint(ans.Body, a.Size, r.host, r.g.cfg.Now())
	switch {
	case check != "":
		pkgLog.Warn("direct media: the signer's answer failed a check, and nothing of it is relayed", "check", check)
		return Resolution{Outcome: OutcomeUnavailable}
	case serr != nil || !fi.Mode().IsRegular():
		pkgLog.Warn("direct media: the file a mint answered for could not be stated again as a file")
		return Resolution{Outcome: OutcomeUnavailable}
	case fi.Size() != a.Size || fi.ModTime().UnixNano() != a.MTimeNs:
		req.Size, req.MTimeNs = fi.Size(), fi.ModTime().UnixNano()
		r.record(func(l *Learned) { l.RecordPublication(rel, req.Size, req.MTimeNs) })
		return r.again(req)
	case m.direct:
		r.record(func(l *Learned) { l.ClearPublication(rel, a.Size, a.MTimeNs) })
		return Resolution{Outcome: OutcomeDirect, Direct: m.cap}
	case m.reason == string(ClassPublicationPending):
		r.record(func(l *Learned) { l.RecordPublication(rel, a.Size, a.MTimeNs) })
		return r.again(req)
	case m.reason == string(ClassOperatorRollback):
		r.record(func(l *Learned) { l.RecordRollback(m.version) })
		return r.again(req)
	}
	pkgLog.Warn("direct media: the signer answered a reason that contradicts the request", "reason", m.reason)
	return Resolution{Outcome: OutcomeUnavailable}
}

// ask puts a to the signer and answers its 200, or nil and what the resolve
// is in its place. Where the signer is silent, or says itself that it cannot
// decide now, that is bridge SignerUnavailable if the byte route would serve
// the file, and what it was otherwise; while a silence stands it is so
// without asking. A file it would not serve while a silence stands is put to
// the signer, and judged again where that decides nothing either: the state
// can have moved meanwhile. A caller gone is asked for nothing.
func (r *Resolver) ask(ctx context.Context, rel, path string, a Ask) (*Answer, Resolution) {
	if err := ctx.Err(); err != nil {
		return nil, Resolution{Outcome: OutcomeUnavailable, Err: err}
	}
	fallback := Resolution{Outcome: OutcomeBridge, Reason: SignerUnavailable}
	if r.silenceStands() && r.byteRouteServes(path, a) {
		return nil, fallback
	}
	ans, res := r.mint(ctx, rel, a)
	if res.undecided && r.byteRouteServes(path, a) {
		return nil, fallback
	}
	return ans, res
}

// mint is one request to the signer (§2.4), remembered as it ended: its 200,
// or nil and §2.7's row for any other answer and for none.
func (r *Resolver) mint(ctx context.Context, rel string, a Ask) (*Answer, Resolution) {
	body, _ := json.Marshal(mintRequest{Path: rel, Stat: mintStat{Size: a.Size, MTimeNs: a.MTimeNs}})
	header := http.Header{}
	if a.RequestID != "" {
		header.Set("X-Request-ID", a.RequestID)
	}
	ans, err := r.signer.Do(ctx, http.MethodPost, "/v1/mint", body, header)
	var failed *Error
	switch {
	case errors.As(err, &failed):
		r.unanswered(failed)
		return nil, Resolution{Outcome: OutcomeUnavailable, undecided: failed.silent()}
	case err != nil:
		return nil, Resolution{Outcome: OutcomeUnavailable, Err: err}
	}
	r.answered()
	if ans.Status == http.StatusOK {
		return ans, Resolution{}
	}
	out, level := refusalOf(ans), slog.LevelWarn
	if out.Outcome == OutcomeInternal {
		level = slog.LevelError
	}
	pkgLog.Log(ctx, level, "direct media: the signer refused a mint", "status", ans.Status, "code", knownCode(ans.Code))
	return nil, out
}

// byteRouteServes reports whether /v1/read would serve a's file to a's client
// now, by that route's own decision: the file opened again as the route opens
// it, the same as it was resolved, and classified on the byte routes' surface
// by the state, the facts and the clock as they stand. Whatever its class, a
// decision that admits serves.
func (r *Resolver) byteRouteServes(path string, a Ask) bool {
	f, fi, err := fsutil.OpenAsFile(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	if fi.Size() != a.Size || fi.ModTime().UnixNano() != a.MTimeNs {
		return false
	}
	req := Request{Surface: SurfaceV1, ClientVersion: a.ClientVersion, Path: path, Size: a.Size, MTimeNs: a.MTimeNs}
	return !Classify(req, r.g.state(r.g.cfg.Facts.Snapshot(), r.g.cfg.Now())).Refused()
}

// silenceStands reports whether a mint went unanswered within silenceLasts
// on the guard's clock, none answered since. A clock that went back ends the
// silence.
func (r *Resolver) silenceStands() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.g.cfg.Now()
	if now.Before(r.seen) || now.Sub(r.silentAt) >= silenceLasts {
		r.silentAt = time.Time{}
	}
	r.seen = now
	return !r.silentAt.IsZero()
}

// answered notes that a mint was answered, whatever its status: no silence
// stands, and an outage's end is said once, by the failure it began with.
func (r *Resolver) answered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.began != "" {
		pkgLog.Info("direct media: the signer answers mints again", "failure", string(r.began))
	}
	r.silentAt, r.began = time.Time{}, ""
}

// unanswered notes that a mint ended with failed: a silence stands from now,
// said only as an outage begins; any other failure is said each time and
// remembered as nothing.
func (r *Resolver) unanswered(failed *Error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if failed.silent() {
		r.silentAt = r.g.cfg.Now()
		r.seen = r.silentAt
		if r.began != "" {
			return
		}
		r.began = failed.Failure
	}
	pkgLog.Warn("direct media: the signer gave no answer to a mint", "failure", string(failed.Failure))
}

// again is the second pass, on req's stat: a class or a refusal as a byte
// route would give it, the signer's fact read; one the signer would answer
// again is the signer and the policy disagreeing.
func (r *Resolver) again(req Request) Resolution {
	req.SecondPass = true
	d := Classify(req, r.g.state(r.g.cfg.Facts.Snapshot(), r.g.cfg.Now()))
	if d.Sign {
		pkgLog.Warn("direct media: the signer's answer and the policy taken disagree; the resolve is answered media_unavailable")
		return Resolution{Outcome: OutcomeUnavailable}
	}
	return answerOf(d)
}

// record runs f on the facts' store, where there is one.
func (r *Resolver) record(f func(*Learned)) {
	if l := r.g.cfg.Learned; l != nil {
		f(l)
	}
}

// Health asks the signer's GET /v1/health for the doctors' line;
// FailCannotRun where no signer is asked.
func (r *Resolver) Health(ctx context.Context) error {
	if r == nil || r.signer == nil {
		return fail(FailCannotRun, nil)
	}
	return r.signer.Health(ctx)
}

// answerOf is d as a resolve's answer: its refusal, or a bridge answer with
// its class's reason; a class with none is no answer the bridge gives.
func answerOf(d Decision) Resolution {
	switch {
	case d.Refused():
		return Resolution{Outcome: OutcomeRefused, Refusal: d.Refusal}
	case d.Class.Reason() == "":
		return Resolution{Outcome: OutcomeUnavailable}
	}
	return Resolution{Outcome: OutcomeBridge, Reason: d.Class.Reason()}
}

// knownCode is a signer's error code as a log line may carry it: one of the
// codes §2.7 maps, or "other".
func knownCode(code string) string {
	switch code {
	case "invalid_path", "invalid_variant", "bad_request", "fair_use_refused", "library_held",
		"rate_limited", "media_unavailable", "policy_unavailable":
		return code
	}
	return "other"
}
