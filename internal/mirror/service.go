package mirror

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

var logger = logging.Component("mirror")

// Store is the index the copy keeps: *manifest.Store.
type Store interface {
	MirrorDedupe(ctx context.Context, admit func() error, bridgeID string, p manifest.MirrorPlacement, size int64, sha string) (bool, []manifest.MirrorObjectKey, error)
	MirrorPublish(ctx context.Context, admit func() error, bridgeID, objectID string, p manifest.MirrorPlacement, size int64, sha string) ([]manifest.MirrorObjectKey, error)
	MirrorRecord(ctx context.Context, r manifest.MirrorPublication) error
	MirrorStrand(ctx context.Context, r manifest.MirrorPublication) error
	MirrorPublications(ctx context.Context) ([]manifest.MirrorPublication, error)
	MirrorObjectOf(ctx context.Context, bridgeID, objectID string) (manifest.MirrorObject, bool, error)
	MirrorFileOf(ctx context.Context, bridgeID, root, path string) (manifest.MirrorEntry, bool, error)
	MirrorUsage(ctx context.Context, bridgeID string) ([]manifest.MirrorUsage, error)
}

// Links is the sync token store (auth.SyncStore): each bridge's active link.
type Links interface {
	LinkOf(bridgeID string) (tokenID string, generation int64, ok bool)
}

// Link is a request's link: its bridge, and the id and the writer generation
// of the sync token the gate admitted (no id for a recorded publication's).
type Link struct {
	BridgeID, TokenID string
	Generation        int64
}

// Service is the copy route's work, the API's handlers its callers: each
// method answers a value or a Failure, which the API writes as its
// refusal's one status and code.
type Service struct {
	// Facts is the state reader's (directmedia.Reader): the library hold.
	Facts directmedia.Facts
	// Signer is the transport to the tenant's signer.
	Signer Transport
	// Store is the copy's index.
	Store Store
	// Links is the sync token store: a link no longer active is refused.
	Links Links
	// CapabilityHost and UploadHost are the hosts a read and an upload
	// capability must name (directMedia.capabilityHost, mirror.uploadHost).
	CapabilityHost, UploadHost string
	// CannotRun is config.MirrorCannotRun(): every route refuses while it
	// names a setting.
	CannotRun []string
	// Now is the clock; nil for time.Now.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// CanRun reports whether every setting the copy needs can run.
func (s *Service) CanRun() bool { return len(s.CannotRun) == 0 }

// hold is the library hold's refusal at now, nil where it admits, and the
// epoch it admits at: held or deleting is library_held; unknown, or active
// and not confirmed within directmedia.ConfirmBound, past its file's
// validUntil, or at another epoch than epoch (where set: a write's
// admission), is policy_unavailable. Only an active hold confirmed in time
// goes on.
func (s *Service) hold(epoch int64) (int64, *Failure) {
	if s.Facts == nil {
		return 0, fail(RefusalPolicyUnavailable, errors.New("mirror: no state reader"))
	}
	h := s.Facts.Snapshot().Hold
	switch {
	case h.State == directmedia.HoldHeld || h.State == directmedia.HoldDeleting:
		return 0, &Failure{Refusal: RefusalLibraryHeld}
	case !h.AdmitsAt(cmp.Or(epoch, h.Epoch), s.now()):
		return 0, &Failure{Refusal: RefusalPolicyUnavailable}
	}
	return h.Epoch, nil
}

// HoldRefusal is the library hold's refusal now, nil where it admits: a
// redemption waits for an active hold, as every write does.
func (s *Service) HoldRefusal() *Failure {
	_, f := s.hold(0)
	return f
}

// linked refuses l where its bridge's link is no longer l's: unlinked, or
// linked again since (another token or generation).
func (s *Service) linked(l Link) *Failure {
	if s.Links != nil {
		if id, gen, ok := s.Links.LinkOf(l.BridgeID); ok && gen == l.Generation && (l.TokenID == "" || id == l.TokenID) {
			return nil
		}
	}
	return &Failure{Refusal: RefusalUnlinked}
}

// admits is a request's check: the hold, at epoch where set, then l's link;
// and the epoch the hold admits at.
func (s *Service) admits(l Link, epoch int64) (int64, *Failure) {
	epoch, f := s.hold(epoch)
	if f == nil {
		f = s.linked(l)
	}
	return epoch, f
}

// fenceError is the library hold's refusal met inside a write transaction:
// the transaction rolls back and nothing is published.
type fenceError struct{ f *Failure }

func (e *fenceError) Error() string { return "mirror: the library hold refused the write" }

// fence is the check a publishing transaction runs first: admits at the
// epoch its write was admitted at.
func (s *Service) fence(l Link, epoch int64) func() error {
	return func() error {
		if _, f := s.admits(l, epoch); f != nil {
			return &fenceError{f: f}
		}
		return nil
	}
}

// storeFailure maps a store error: the hold's fence as its refusal, the
// copy's own refusals, and any other as internal.
func storeFailure(err error) *Failure {
	var fe *fenceError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return fe.f
	case errors.Is(err, manifest.ErrMirrorSuperseded):
		return fail(RefusalObjectChanged, err)
	case errors.Is(err, manifest.ErrMirrorSizeMismatch):
		return fail(RefusalDigestMismatch, err)
	case errors.Is(err, manifest.ErrMirrorObjectConflict):
		return fail(RefusalObjectCommitted, err)
	case errors.Is(err, manifest.ErrMirrorObjectPending):
		return fail(RefusalReservationGone, err)
	}
	return fail(RefusalInternal, err)
}

// logReleased says each object a write marked pending deletion, by its
// bridge and id.
func logReleased(keys []manifest.MirrorObjectKey) {
	for _, k := range keys {
		logger.Info("mirror: an object no file points at is pending deletion", "bridge", k.BridgeID, "object", k.ObjectID)
	}
}

// UploadAnswer is an upload's answer: deduped, or a capability.
type UploadAnswer struct {
	Deduped    bool
	Capability UploadCapability
}

// Upload is POST /v1/mirror/upload for l, the sync token's link: the
// library hold and the link first; then, for a fresh upload, the bridge's live
// object of the declared digest if it has one (a row and a reference, no
// byte); else the signer's admission and an upload capability for a fresh
// object id, or, where the request names one, again for its reservation. A
// named id the bridge has published is refused: a published key is never
// writable, and a fresh reservation for a link ended meanwhile released.
func (s *Service) Upload(ctx context.Context, l Link, req UploadRequest, requestID string) (UploadAnswer, *Failure) {
	epoch, f := s.admits(l, 0)
	if f != nil {
		return UploadAnswer{}, f
	}
	if req.ObjectID != "" {
		if _, ok, err := s.Store.MirrorObjectOf(ctx, l.BridgeID, req.ObjectID); err != nil {
			return UploadAnswer{}, fail(RefusalInternal, err)
		} else if ok {
			return UploadAnswer{}, &Failure{Refusal: RefusalObjectCommitted}
		}
	} else {
		p := manifest.MirrorPlacement{Root: req.Root, Path: req.Path, Version: req.Version}
		deduped, released, err := s.Store.MirrorDedupe(ctx, s.fence(l, epoch), l.BridgeID, p, req.Size, req.SHA256)
		if err != nil {
			return UploadAnswer{}, storeFailure(err)
		}
		logReleased(released)
		if deduped {
			return UploadAnswer{Deduped: true}, nil
		}
	}
	c, f := admit(ctx, s.Signer, l.BridgeID, req.Size, req.SHA256, req.ObjectID, s.UploadHost, requestID, s.now)
	if f != nil {
		return UploadAnswer{}, f
	}
	// The signer's fresh object id is never one the bridge has published.
	if _, ok, err := s.Store.MirrorObjectOf(ctx, l.BridgeID, c.ObjectID); err != nil {
		return UploadAnswer{}, fail(RefusalInternal, err)
	} else if ok {
		return UploadAnswer{}, fail(RefusalMediaUnavailable, errors.New("mirror: the signer named a published object for an upload"))
	}
	if f := s.linked(l); f != nil {
		if req.ObjectID == "" {
			_ = release(ctx, s.Signer, l.BridgeID, c.ObjectID, requestID)
		}
		return UploadAnswer{}, f
	}
	return UploadAnswer{Capability: c}, nil
}

// Commit is POST /v1/mirror/commit for l: the library hold and the link
// first; a commit of an object the bridge has published is a replay, which
// changes no row and holds while the file is at that version and digest;
// else the publication is recorded, durably, and settled.
func (s *Service) Commit(ctx context.Context, l Link, req CommitRequest, requestID string) *Failure {
	epoch, f := s.admits(l, 0)
	if f != nil {
		return f
	}
	r := manifest.MirrorPublication{BridgeID: l.BridgeID, ObjectID: req.ObjectID, Generation: l.Generation, Size: req.Size,
		SHA256: req.SHA256, Placement: manifest.MirrorPlacement{Root: req.Root, Path: req.Path, Version: req.Version}}
	if _, ok, err := s.Store.MirrorObjectOf(ctx, l.BridgeID, req.ObjectID); err != nil {
		return fail(RefusalInternal, err)
	} else if ok {
		return s.publish(ctx, l, epoch, r)
	}
	if err := s.Store.MirrorRecord(ctx, r); err != nil {
		return fail(RefusalInternal, err)
	}
	return s.settle(ctx, l, epoch, r, requestID)
}

// settle asks the signer to verify r's object, or where its reservation is
// gone (a reply lost, or a fence's refusal before) for its record of it, and
// publishes what it verified as r declares. An object of other bytes, or of
// which the signer keeps no record, is listed for deletion at once; a
// verification pending, and no answer, keep r recorded.
func (s *Service) settle(ctx context.Context, l Link, epoch int64, r manifest.MirrorPublication, requestID string) *Failure {
	v, f := verify(ctx, s.Signer, signerCommitPath, commitRequest{BridgeID: r.BridgeID, ObjectID: r.ObjectID, Size: r.Size, SHA256: r.SHA256}, requestID)
	if f != nil && f.Refusal == RefusalReservationGone {
		v, f = verify(ctx, s.Signer, signerOutcomePath, objectRequest{BridgeID: r.BridgeID, ObjectID: r.ObjectID}, requestID)
	}
	switch {
	case f != nil && f.Refusal != RefusalReservationGone:
		return f
	case f != nil:
		return s.strand(ctx, r, f)
	case v.state == Verifying:
		return &Failure{Refusal: RefusalVerificationPending, RetryAfter: v.retryAfter}
	case !verifiedAsDeclared(v, r):
		return s.strand(ctx, r, &Failure{Refusal: RefusalDigestMismatch})
	}
	return s.publish(ctx, l, epoch, r)
}

// verifiedAsDeclared reports whether the verifier found exactly the size and
// the digest the commit declares: only then is the object published.
func verifiedAsDeclared(v verificationAnswer, r manifest.MirrorPublication) bool {
	return v.state == Verified && v.size == r.Size && v.sha256 == r.SHA256
}

// publish publishes r behind l's fence at epoch. A hold held or unknown, and
// a fault, keep r recorded; any other refusal is for good (a deleting hold,
// an unlink, a later placement of the file or a drop, a replay refused) and
// lists its object for deletion where the bridge holds no row of it.
func (s *Service) publish(ctx context.Context, l Link, epoch int64, r manifest.MirrorPublication) *Failure {
	released, err := s.Store.MirrorPublish(ctx, s.fence(l, epoch), r.BridgeID, r.ObjectID, r.Placement, r.Size, r.SHA256)
	logReleased(released)
	f := storeFailure(err)
	if f == nil || f.Refusal == RefusalPolicyUnavailable || f.Refusal == RefusalInternal ||
		f.Refusal == RefusalLibraryHeld && s.Facts.Snapshot().Hold.State != directmedia.HoldDeleting {
		return f
	}
	return s.strand(ctx, r, f)
}

// strand lists r's object for deletion, as no file will point at it, and
// answers f.
func (s *Service) strand(ctx context.Context, r manifest.MirrorPublication, f *Failure) *Failure {
	if err := s.Store.MirrorStrand(ctx, r); err != nil {
		return fail(RefusalInternal, err)
	}
	logger.Info("mirror: an object no file will point at is pending deletion", "bridge", r.BridgeID, "object", r.ObjectID)
	return f
}

// Recover settles each publication recorded and not settled, as its commit
// would (serve runs it as it starts): one whose reply the bridge never took
// is published, or its object listed for deletion; while the hold is held
// or unknown each stays recorded, and while it is deleting each is listed.
func (s *Service) Recover(ctx context.Context) {
	recs, err := s.Store.MirrorPublications(ctx)
	if err != nil {
		logger.Warn("mirror: the recorded publications could not be read", "err", err)
	}
	for _, r := range recs {
		_, f := s.hold(0)
		switch {
		case f == nil:
			_ = s.settle(ctx, Link{BridgeID: r.BridgeID, Generation: r.Generation}, 0, r, "")
		case s.Facts != nil && s.Facts.Snapshot().Hold.State == directmedia.HoldDeleting:
			_ = s.strand(ctx, r, f)
		}
	}
}

// Abort is POST /v1/mirror/abort for l: the library hold and the link
// first; an object the bridge has published is no reservation, nor one it
// lists for deletion (reservation_gone); else the signer releases it.
func (s *Service) Abort(ctx context.Context, l Link, objectID, requestID string) *Failure {
	if _, f := s.admits(l, 0); f != nil {
		return f
	}
	if o, ok, err := s.Store.MirrorObjectOf(ctx, l.BridgeID, objectID); err != nil {
		return fail(RefusalInternal, err)
	} else if ok && o.PendingSince != 0 {
		return &Failure{Refusal: RefusalReservationGone}
	} else if ok {
		return &Failure{Refusal: RefusalObjectCommitted}
	}
	return release(ctx, s.Signer, l.BridgeID, objectID, requestID)
}

// MediaURL is POST /v1/mirror/media-url: the library hold first, then the
// bridge's link, before the row; no copy of the file is not_found, another
// version than the app's object_changed; else the signer's read capability
// for exactly the row's object, held to the media host, an expiry in bounds
// and the object's size, and refused where the link ended meanwhile.
func (s *Service) MediaURL(ctx context.Context, req MediaURLRequest, requestID string) (ReadCapability, *Failure) {
	if _, f := s.hold(0); f != nil {
		return ReadCapability{}, f
	}
	l := Link{BridgeID: req.BridgeID}
	if s.Links != nil {
		l.TokenID, l.Generation, _ = s.Links.LinkOf(req.BridgeID)
	}
	if f := s.linked(l); f != nil {
		return ReadCapability{}, f
	}
	e, ok, err := s.Store.MirrorFileOf(ctx, req.BridgeID, req.Root, req.Path)
	switch {
	case err != nil:
		return ReadCapability{}, fail(RefusalInternal, err)
	case !ok:
		return ReadCapability{}, &Failure{Refusal: RefusalNotFound}
	case e.Version != req.Version:
		return ReadCapability{}, &Failure{Refusal: RefusalObjectChanged}
	}
	c, f := read(ctx, s.Signer, req.BridgeID, e.Object.ObjectID, e.Object.Size, s.CapabilityHost, requestID, s.now)
	if f == nil {
		f = s.linked(l)
	}
	if f != nil {
		return ReadCapability{}, f
	}
	c.SHA256 = e.Object.SHA256
	return c, nil
}

// HoldView is the library hold as the status shows it: held or deleting
// with its reasons; active only while the routes would admit; unknown
// otherwise.
type HoldView struct {
	State   directmedia.HoldState
	Reasons []string
	Since   time.Time
	// Epoch is the hold's, 0 while unknown.
	Epoch int64
}

// StatusAnswer is GET /v1/mirror/status's answer.
type StatusAnswer struct {
	Hold    HoldView
	Signer  SignerUsage
	Bridges []manifest.MirrorUsage
}

// Status is GET /v1/mirror/status: the library hold as the routes read it,
// which it never refuses for (a client learns a hold's release here), read
// once its other I/O is done; each bridge's copy, bridgeID's alone where it
// is set (a sync token's); and, while the hold admits, the signer's quota and
// reserved bytes.
func (s *Service) Status(ctx context.Context, bridgeID, requestID string) (StatusAnswer, *Failure) {
	bridges, err := s.Store.MirrorUsage(ctx, bridgeID)
	if err != nil {
		return StatusAnswer{}, fail(RefusalInternal, err)
	}
	a := StatusAnswer{Bridges: bridges}
	if _, f := s.hold(0); f == nil {
		a.Signer = usage(ctx, s.Signer, requestID)
	}
	var v HoldView
	admits := false
	if s.Facts != nil {
		h := s.Facts.Snapshot().Hold
		switch {
		case h.State == directmedia.HoldHeld || h.State == directmedia.HoldDeleting:
			v = HoldView{State: h.State, Reasons: append([]string{}, h.Reasons...), Since: h.Since, Epoch: h.Epoch}
		case h.AdmitsAt(h.Epoch, s.now()):
			v, admits = HoldView{State: directmedia.HoldActive, Reasons: []string{}, Since: h.Since, Epoch: h.Epoch}, true
		default:
			v = HoldView{State: directmedia.HoldUnknown, Reasons: []string{}}
		}
	} else {
		v = HoldView{State: directmedia.HoldUnknown, Reasons: []string{}}
	}
	if a.Hold = v; !admits {
		a.Signer = SignerUsage{}
	}
	return a, nil
}
