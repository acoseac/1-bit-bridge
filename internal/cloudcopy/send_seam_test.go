package cloudcopy

import (
	"context"
	"crypto/tls"
	"io/fs"
	"time"
)

// Tested is the batch with the tests' own limits: the certificates to trust,
// and what gives a request its time, nil for production's.
func (b Batch) Tested(trust *tls.Config, within func(context.Context, time.Duration) (context.Context, context.CancelFunc)) Batch {
	b.limits = limits{trust: trust, within: within}
	return b
}

// ChangeTime is changeTime.
func ChangeTime(info fs.FileInfo) int64 { return changeTime(info) }
