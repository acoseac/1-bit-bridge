package tsnet

import (
	"regexp"
	"slices"
	"sync"
	"time"
)

const (
	// logAgainAfter is how long a line that was written is held back, so that
	// somebody who looks at the log a day later still finds it.
	logAgainAfter = time.Hour
	// maxKeptLines is how many written lines a logLimiter remembers.
	maxKeptLines = 64
)

// portLike is what two of the backend's lines may differ in and still be the
// same line: a run of four or more digits, as a port is. A status code and the
// numbers of an IPv4 address are shorter, so "401" and "500", or two such
// addresses, stay two lines.
var portLike = regexp.MustCompile(`[0-9]{4,}`)

// logLimiter holds back what a node that waits for days repeats (backlog
// B1982): a line is written when it is new, and again once logAgainAfter has
// passed since it was. It remembers maxKeptLines of them and forgets the one
// written longest ago first. A Server has one for the sign-in links and one for
// the backend's errors, so that neither makes it forget the other. The node
// prints from many goroutines: allow is safe for them, and its lock covers the
// look-up alone, never the logger's call.
type logLimiter struct {
	now func() time.Time // time.Now, but in this package's tests

	mu   sync.Mutex
	kept []keptLine // the one written longest ago first
}

// keptLine is a line that was written, and when.
type keptLine struct {
	text string
	at   time.Time
}

// allow reports whether text is to be written now, and notes it if so.
func (l *logLimiter) allow(text string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	i := slices.IndexFunc(l.kept, func(k keptLine) bool { return k.text == text })
	switch {
	case i >= 0 && now.Sub(l.kept[i].at) < logAgainAfter:
		return false
	case i < 0 && len(l.kept) == maxKeptLines:
		i = 0
	}
	if i >= 0 {
		l.kept = slices.Delete(l.kept, i, i+1)
	}
	l.kept = append(l.kept, keptLine{text, now})
	return true
}
