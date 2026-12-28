package tsnet

import "time"

// logLimiter decides which of the node's lines are written.
type logLimiter struct {
	now func() time.Time
}

// allow reports whether text is to be written now.
func (l *logLimiter) allow(text string) bool { return true }
