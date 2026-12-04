package directmedia

import (
	"io"
	"os"
	"slices"
	"time"
)

// The library hold (libraryhold.json): its rules over the hold the bridge
// last took, the snapshot's generation, and the helpers the three files'
// reads share.

// The kinds of a file's problem: not there, refused for trust, or not read.
const (
	problemMissing = iota + 1
	problemTrust
	problemRead
)

// problem is why an entry of the state directory was not read.
type problem struct {
	kind            int
	reason, element string
}

func trustProblem(reason, element string) *problem {
	return &problem{kind: problemTrust, reason: reason, element: element}
}

// judge is the trust check's inputs for one poll.
type judge struct {
	trust  Trust
	owners []int
}

// fileID is what tells one version of a file from another without reading
// it: a file renamed over the last has another inode, and a size or a time.
type fileID struct {
	dev, ino               uint64
	size, mtimeNs, ctimeNs int64
}

// cache is the last decode of a file, by its identity.
type cache[T any] struct {
	id  fileID
	ok  bool
	val T
}

type markerDecoded struct {
	migration Migration
	since     time.Time
	reason    string
}

type policyDecoded struct {
	policy *Policy
	reason string
}

type holdDecoded struct {
	file   holdFile
	reason string
}

// readCached opens name in the trusted directory dir as element, judged for
// trust, and decodes it: again only where its identity moved since the
// decode c holds, or every time where c is nil (the marker's and the hold's,
// small files read whole at every poll).
func readCached[T any](dir *stateDir, j judge, name, element string, limit int, c *cache[T], decode func([]byte) T) (T, *problem) {
	var zero T
	f, id, p := dir.entry(j, name, element)
	if p != nil {
		if c != nil {
			*c = cache[T]{}
		}
		return zero, p
	}
	defer f.Close()
	if c != nil && c.ok && c.id == id {
		return c.val, nil
	}
	raw, reason := readBounded(f, limit)
	if reason != "" {
		if c != nil {
			*c = cache[T]{}
		}
		return zero, &problem{kind: problemRead, reason: reason}
	}
	v := decode(raw)
	if c != nil {
		*c = cache[T]{id: id, ok: true, val: v}
	}
	return v, nil
}

// readBounded reads f whole, up to limit bytes: unreadable for a read that
// fails, too_large for a file longer than limit, which is not read past it.
func readBounded(f *os.File, limit int) ([]byte, string) {
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	switch {
	case err != nil:
		return nil, ReasonUnreadable
	case len(raw) > limit:
		return nil, ReasonTooLarge
	}
	return raw, ""
}

// readHold reads the library hold and publishes it with its generation,
// which moves only where the state, the reasons, the epoch or since moved,
// and keeps its trail (HoldTrail, B1004 PR 3h): every poll moves Seq on; a
// hold an export may not be written under (unknown, deleting, held for any
// reasons but exactly lapsed) breaks the run; a file taken begins a new run
// where the run was broken, where its epoch is more than one above the last
// file taken's (a placement and a release no poll saw), or where the last
// confirmation had expired before this one, at the poll's start or at the
// clock read again once the file is read, which judges nothing else (the
// file is confirmed at the poll's start); a snapshot kept as it was
// (version_regressed, left_deleting) leaves the run and that epoch as they are.
func (r *Reader) readHold(dir *stateDir, j judge, dirProblem *problem, now time.Time) Hold {
	prev, taken := r.holdSnap, r.holdTaken
	next := r.nextHold(dir, j, dirProblem, now, prev)
	after := r.cfg.Now()
	next.Generation = prev.Generation
	if holdChanged(prev, next) {
		next.Generation++
	}
	r.holdSnap = next
	r.trail.Seq++
	took := r.holdTaken != taken
	switch {
	case next.State != HoldActive && !next.LapsedAlone():
		r.trail.Since = 0
	case took && (r.trail.Since == 0 || r.holdTaken.Epoch > r.trailEpoch+1 || !prev.confirmedAt(now) || !prev.confirmedAt(after)):
		r.trail.Since = r.trail.Seq
	}
	if took {
		r.trailEpoch = r.holdTaken.Epoch
	}
	return next
}

// nextHold is the hold a poll finds: unknown for a state directory that is
// not trusted, a file missing, refused for trust or not taken, or one past
// its validUntil; the snapshot as it was for a file the rules ignore
// (version_regressed, left_deleting), its confirmation left to age; and
// otherwise the file's, confirmed at now.
func (r *Reader) nextHold(dir *stateDir, j judge, dirProblem *problem, now time.Time, prev Hold) Hold {
	if dirProblem != nil {
		return unknownHold(dirProblem.reason, dirProblem.element)
	}
	d, p := readCached(dir, j, HoldFile, ElementHold, maxHoldBytes, nil, func(raw []byte) holdDecoded {
		f, reason := decodeHold(raw)
		return holdDecoded{file: f, reason: reason}
	})
	switch {
	case p != nil && p.kind == problemTrust:
		return unknownHold(p.reason, p.element)
	case p != nil:
		return unknownHold(p.reason, "")
	case d.reason != "":
		return unknownHold(d.reason, "")
	case d.file.IssuedAt.After(now.Add(maxIssuedAhead)):
		return unknownHold(ReasonFieldInvalid, "")
	}
	verdict, reason := judgeHold(r.holdTaken, d.file)
	switch verdict {
	case holdTake:
		f := d.file
		r.holdTaken = &f
		return confirmedHold(f, now)
	case holdKeep:
		if prev.State == HoldUnknown {
			return unknownHold(reason, "")
		}
		if !now.Before(prev.ValidUntil) {
			return unknownHold(ReasonStale, "")
		}
		prev.Reason = reason
		return prev
	}
	return unknownHold(reason, "")
}

// The verdicts of the hold's rules on a file: take it, keep the snapshot as
// it is, or refuse it and make the hold unknown.
const (
	holdTake = iota
	holdKeep
	holdRefuse
)

// judgeHold is the library hold's rules for a file next, beside the last
// file taken, in the contract's order: a file never leaves deleting
// (left_deleting, the snapshot staying deleting); then, whatever the
// version, an epoch below the one taken (epoch_regressed) and a change of
// the state or of the set of reasons at an unchanged epoch (epoch_reused)
// are refused; then a lower version is ignored (version_regressed), and the
// same version is taken only where nothing but issuedAt and validUntil moved
// (version_reused otherwise).
func judgeHold(taken *holdFile, next holdFile) (int, string) {
	if taken == nil {
		return holdTake, ""
	}
	switch {
	case taken.State == HoldDeleting && next.State != HoldDeleting:
		return holdKeep, ReasonLeftDeleting
	case next.Epoch < taken.Epoch:
		return holdRefuse, ReasonEpochRegressed
	case next.Epoch == taken.Epoch && (next.State != taken.State || !slices.Equal(next.Reasons, taken.Reasons)):
		return holdRefuse, ReasonEpochReused
	case next.Version < taken.Version:
		return holdKeep, ReasonVersionRegressed
	case next.Version == taken.Version && !sameHoldButTimes(next, *taken):
		return holdRefuse, ReasonVersionReused
	}
	return holdTake, ""
}

// sameHoldButTimes reports whether a and b differ in issuedAt and validUntil
// alone.
func sameHoldButTimes(a, b holdFile) bool {
	return a.Version == b.Version && a.State == b.State && a.Epoch == b.Epoch && a.Since.Equal(b.Since) &&
		slices.Equal(a.Reasons, b.Reasons)
}

// confirmedHold is f's hold, confirmed at now, or unknown (stale) where now
// is at or past its validUntil.
func confirmedHold(f holdFile, now time.Time) Hold {
	if !now.Before(f.ValidUntil) {
		return unknownHold(ReasonStale, "")
	}
	return Hold{
		State: f.State, Reasons: slices.Clone(f.Reasons), Epoch: f.Epoch, Since: f.Since,
		CheckedAt: now, Version: f.Version, ValidUntil: f.ValidUntil,
	}
}

// unknownHold is the hold that fails closed, with its reason.
func unknownHold(reason, element string) Hold {
	return Hold{State: HoldUnknown, Reason: reason, Element: element}
}

// holdChanged reports whether the hold's generation moves from prev to next.
func holdChanged(prev, next Hold) bool {
	return prev.State != next.State || prev.Epoch != next.Epoch || !prev.Since.Equal(next.Since) ||
		!slices.Equal(prev.Reasons, next.Reasons)
}
