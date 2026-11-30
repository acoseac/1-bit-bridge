package mirror

import (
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
	MirrorObjectOf(ctx context.Context, bridgeID, objectID string) (manifest.MirrorObject, bool, error)
	MirrorFileOf(ctx context.Context, bridgeID, root, path string) (manifest.MirrorEntry, bool, error)
	MirrorUsage(ctx context.Context, bridgeID string) ([]manifest.MirrorUsage, error)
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

// holdFailure is the library hold's refusal at now, nil where it admits:
// held or deleting is library_held; unknown, or active and not confirmed
// within directmedia.ConfirmBound, or past its file's validUntil, is
// policy_unavailable. Only an active hold confirmed in time goes on.
func (s *Service) holdFailure() *Failure {
	if s.Facts == nil {
		return fail(RefusalPolicyUnavailable, errors.New("mirror: no state reader"))
	}
	h := s.Facts.Snapshot().Hold
	switch {
	case h.State == directmedia.HoldHeld || h.State == directmedia.HoldDeleting:
		return &Failure{Refusal: RefusalLibraryHeld}
	case !h.AdmitsAt(h.Epoch, s.now()):
		return &Failure{Refusal: RefusalPolicyUnavailable}
	}
	return nil
}

// fenceError is the library hold's refusal met inside a write transaction:
// the transaction rolls back and nothing is published.
type fenceError struct{ f *Failure }

func (e *fenceError) Error() string { return "mirror: the library hold refused the write" }

// admit is the fence a publishing transaction runs first.
func (s *Service) admit() error {
	if f := s.holdFailure(); f != nil {
		return &fenceError{f: f}
	}
	return nil
}

// storeFailure maps a store error: the hold's fence as its refusal, the
// copy's own refusals, and any other as internal.
func storeFailure(err error) *Failure {
	var fe *fenceError
	switch {
	case errors.As(err, &fe):
		return fe.f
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

// Upload is POST /v1/mirror/upload for bridgeID, the sync token's bridge:
// the library hold first; then, for a fresh upload, the bridge's live
// object of the declared digest if it has one (a row and a reference, no
// byte); else the signer's admission and an upload capability for a fresh
// object id, or, where the request names one, again for its reservation. A
// named id the bridge has published is refused: a published key is never
// writable.
func (s *Service) Upload(ctx context.Context, bridgeID string, req UploadRequest, requestID string) (UploadAnswer, *Failure) {
	if f := s.holdFailure(); f != nil {
		return UploadAnswer{}, f
	}
	if req.ObjectID != "" {
		if _, ok, err := s.Store.MirrorObjectOf(ctx, bridgeID, req.ObjectID); err != nil {
			return UploadAnswer{}, fail(RefusalInternal, err)
		} else if ok {
			return UploadAnswer{}, &Failure{Refusal: RefusalObjectCommitted}
		}
	} else {
		p := manifest.MirrorPlacement{Root: req.Root, Path: req.Path, Version: req.Version}
		deduped, released, err := s.Store.MirrorDedupe(ctx, s.admit, bridgeID, p, req.Size, req.SHA256)
		if err != nil {
			return UploadAnswer{}, storeFailure(err)
		}
		logReleased(released)
		if deduped {
			return UploadAnswer{Deduped: true}, nil
		}
	}
	c, f := admit(ctx, s.Signer, bridgeID, req.Size, req.SHA256, req.ObjectID, s.UploadHost, requestID, s.now())
	if f != nil {
		return UploadAnswer{}, f
	}
	// The signer's fresh object id is never one the bridge has published.
	if _, ok, err := s.Store.MirrorObjectOf(ctx, bridgeID, c.ObjectID); err != nil {
		return UploadAnswer{}, fail(RefusalInternal, err)
	} else if ok {
		return UploadAnswer{}, fail(RefusalMediaUnavailable, errors.New("mirror: the signer named a published object for an upload"))
	}
	return UploadAnswer{Capability: c}, nil
}

// Commit is POST /v1/mirror/commit for bridgeID: the library hold first; a
// commit of an object the bridge has published already points the file at
// it again (a replay changes no count); else the signer's verification
// decides: verified with the declared size and digest publishes it, fenced
// by the hold again inside the transaction (deleting refuses a commit
// already verified); verifying and a mismatch publish nothing, and the file's
// earlier copy stays as it was.
func (s *Service) Commit(ctx context.Context, bridgeID string, req CommitRequest, requestID string) *Failure {
	if f := s.holdFailure(); f != nil {
		return f
	}
	p := manifest.MirrorPlacement{Root: req.Root, Path: req.Path, Version: req.Version}
	o, ok, err := s.Store.MirrorObjectOf(ctx, bridgeID, req.ObjectID)
	if err != nil {
		return fail(RefusalInternal, err)
	}
	if !ok {
		v, f := verify(ctx, s.Signer, bridgeID, req.ObjectID, req.Size, req.SHA256, requestID)
		if f != nil {
			return f
		}
		switch v.state {
		case Verifying:
			return &Failure{Refusal: RefusalVerificationPending, RetryAfter: v.retryAfter}
		case Mismatched:
			return &Failure{Refusal: RefusalDigestMismatch}
		}
		if !verifiedAsDeclared(v, req) {
			return &Failure{Refusal: RefusalDigestMismatch}
		}
	} else if o.Size != req.Size || o.SHA256 != req.SHA256 {
		return &Failure{Refusal: RefusalObjectCommitted}
	}
	released, err := s.Store.MirrorPublish(ctx, s.admit, bridgeID, req.ObjectID, p, req.Size, req.SHA256)
	if err != nil {
		return storeFailure(err)
	}
	logReleased(released)
	return nil
}

// verifiedAsDeclared reports whether the verifier found exactly the size and
// the digest the commit declares: only then is the object published.
func verifiedAsDeclared(v verificationAnswer, req CommitRequest) bool {
	return v.state == Verified && v.size == req.Size && v.sha256 == req.SHA256
}

// Abort is POST /v1/mirror/abort for bridgeID: the library hold first; an
// object the bridge has published is no reservation; else the signer
// releases the reservation.
func (s *Service) Abort(ctx context.Context, bridgeID, objectID, requestID string) *Failure {
	if f := s.holdFailure(); f != nil {
		return f
	}
	if _, ok, err := s.Store.MirrorObjectOf(ctx, bridgeID, objectID); err != nil {
		return fail(RefusalInternal, err)
	} else if ok {
		return &Failure{Refusal: RefusalObjectCommitted}
	}
	return release(ctx, s.Signer, bridgeID, objectID, requestID)
}

// MediaURL is POST /v1/mirror/media-url: the library hold first, before
// the row; no copy of the file is not_found, another version than the app's
// object_changed; else the signer's read capability for exactly the row's
// object, held to the media host, an expiry in bounds and the object's size.
func (s *Service) MediaURL(ctx context.Context, req MediaURLRequest, requestID string) (ReadCapability, *Failure) {
	if f := s.holdFailure(); f != nil {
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
	c, f := read(ctx, s.Signer, req.BridgeID, e.Object.ObjectID, e.Object.Size, s.CapabilityHost, requestID, s.now())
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
}

// StatusAnswer is GET /v1/mirror/status's answer.
type StatusAnswer struct {
	Hold    HoldView
	Signer  SignerUsage
	Bridges []manifest.MirrorUsage
}

// Status is GET /v1/mirror/status: the library hold as the routes read it,
// which it never refuses for (a client learns a hold's release here); each
// bridge's copy, bridgeID's alone where it is set (a sync token's); and,
// while the hold admits, the signer's quota and reserved bytes.
func (s *Service) Status(ctx context.Context, bridgeID, requestID string) (StatusAnswer, *Failure) {
	var v HoldView
	admits := false
	if s.Facts != nil {
		h := s.Facts.Snapshot().Hold
		switch {
		case h.State == directmedia.HoldHeld || h.State == directmedia.HoldDeleting:
			v = HoldView{State: h.State, Reasons: append([]string{}, h.Reasons...), Since: h.Since}
		case h.AdmitsAt(h.Epoch, s.now()):
			v, admits = HoldView{State: directmedia.HoldActive, Reasons: []string{}, Since: h.Since}, true
		default:
			v = HoldView{State: directmedia.HoldUnknown, Reasons: []string{}}
		}
	} else {
		v = HoldView{State: directmedia.HoldUnknown, Reasons: []string{}}
	}
	bridges, err := s.Store.MirrorUsage(ctx, bridgeID)
	if err != nil {
		return StatusAnswer{}, fail(RefusalInternal, err)
	}
	a := StatusAnswer{Hold: v, Bridges: bridges}
	if admits {
		a.Signer = usage(ctx, s.Signer, requestID)
	}
	return a, nil
}
