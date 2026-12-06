package enrich

import (
	"context"
	"time"
)

// Backlog B761's red-first commit: the seams and names its tests use, with
// main's behaviour. The fix replaces this file.

// SetClockForTest is not read yet.
func (e *Enricher) SetClockForTest(now func() time.Time) {}

// SetOnIdleForTest makes fn hear Run begin each wait between its turns.
func (e *Enricher) SetOnIdleForTest(fn func()) { e.onIdle = fn }

// SetOnWakeForTest keeps fn; nothing wakes Run yet.
func (e *Enricher) SetOnWakeForTest(fn func()) { e.onWake = fn }

// WithWake is not read yet.
func (e *Enricher) WithWake(f func() <-chan struct{}) *Enricher { return e }

// turn is one of Run's turns: a batch.
func (e *Enricher) turn(ctx context.Context) time.Duration { return e.runBatch(ctx) }
