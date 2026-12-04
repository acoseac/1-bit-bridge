package directmedia

import (
	"container/list"
	"sync"
	"time"
)

// What the bridge learns from the signer (the plan's §5.4): the signer can
// know what the policy the bridge took does not say yet, that an object is
// not published at the bridge's stat, or that a rollback began, and the
// bridge keeps each such answer as a fact the classifier reads beside the
// policy. PR 3c's resolver records them; the byte routes read them. The
// interface is pinned in the rules file.

const (
	// FactLifetime is how long a fact stands after it was recorded: a
	// capability's lifetime.
	FactLifetime = 600 * time.Second
	// MaxPublicationFacts bounds the publication facts, the oldest dropped
	// first; at the signer's mint limit no more than 1,200 are ever alive.
	MaxPublicationFacts = 10000
)

// Learned is the facts learned from the signer: the publication facts, each
// a representation at a stat that is not published, and the rollback fact,
// the highest policy version a rollback answer named. Each stands
// FactLifetime from its recording, on the clock it was made with; a restart
// forgets them. Safe for concurrent use.
type Learned struct {
	now func() time.Time

	mu    sync.Mutex
	pubs  map[publicationKey]*list.Element
	order *list.List // of *publicationFact, the oldest recording first

	rollback   int64
	rollbackAt time.Time
}

// publicationKey is a publication fact's identity: the path below the
// media host's mount (§2.4) and the stat it was recorded for.
type publicationKey struct {
	path          string
	size, mtimeNs int64
}

type publicationFact struct {
	key publicationKey
	at  time.Time
}

// NewLearned is an empty store on clock now, nil for time.Now: the Reader's.
func NewLearned(now func() time.Time) *Learned {
	if now == nil {
		now = time.Now
	}
	return &Learned{now: now, pubs: map[publicationKey]*list.Element{}, order: list.New()}
}

// RecordPublication records that the representation at path, at size and
// mtimeNs, is not published: the signer's bridge publication_pending for
// that stat, or the bridge's own second stat that moved (§2.6). A fact
// recorded again stands FactLifetime from now; past MaxPublicationFacts the
// oldest is dropped.
func (l *Learned) RecordPublication(path string, size, mtimeNs int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	k := publicationKey{path: path, size: size, mtimeNs: mtimeNs}
	if e, ok := l.pubs[k]; ok {
		e.Value.(*publicationFact).at = now
		l.order.MoveToBack(e)
	} else {
		l.pubs[k] = l.order.PushBack(&publicationFact{key: k, at: now})
	}
	for l.order.Len() > MaxPublicationFacts {
		l.dropLocked(l.order.Front())
	}
	l.pruneLocked(now)
}

// ClearPublication drops the fact for that identity: the signer's direct
// answer for it.
func (l *Learned) ClearPublication(path string, size, mtimeNs int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.pubs[publicationKey{path: path, size: size, mtimeNs: mtimeNs}]; ok {
		l.dropLocked(e)
	}
}

// RecordRollback records the signer's bridge operator_rollback naming
// policyVersion: the fact stands at the highest version named, recorded
// again at that version from now, and a lower one leaves it as it was.
func (l *Learned) RecordRollback(policyVersion int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.rollbackAliveLocked(now) && policyVersion < l.rollback {
		return
	}
	l.rollback, l.rollbackAt = policyVersion, now
}

// PublicationPending reports whether a publication fact stands for path at
// that stat.
func (l *Learned) PublicationPending(path string, size, mtimeNs int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.pubs[publicationKey{path: path, size: size, mtimeNs: mtimeNs}]
	return ok && alive(e.Value.(*publicationFact).at, l.now())
}

// Rollback is the policy version the rollback fact names while it stands.
// A policy taken at or above it supersedes it; the classifier compares.
func (l *Learned) Rollback() (int64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.rollbackAliveLocked(l.now()) {
		return 0, false
	}
	return l.rollback, true
}

// Publications is how many publication facts stand.
func (l *Learned) Publications() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(l.now())
	return l.order.Len()
}

func (l *Learned) rollbackAliveLocked(now time.Time) bool {
	return l.rollback > 0 && alive(l.rollbackAt, now)
}

// pruneLocked drops the facts past their lifetime from the oldest on.
func (l *Learned) pruneLocked(now time.Time) {
	for e := l.order.Front(); e != nil && !alive(e.Value.(*publicationFact).at, now); e = l.order.Front() {
		l.dropLocked(e)
	}
}

func (l *Learned) dropLocked(e *list.Element) {
	delete(l.pubs, e.Value.(*publicationFact).key)
	l.order.Remove(e)
}

// alive reports whether a fact recorded at is still within FactLifetime at
// now.
func alive(at, now time.Time) bool { return now.Sub(at) < FactLifetime }

var _ LearnedFacts = (*Learned)(nil)
