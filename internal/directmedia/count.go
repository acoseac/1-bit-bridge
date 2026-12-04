package directmedia

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

// The counters and the counting writer (the plan's §6.3): a counted byte is
// a body byte of a 200 or 206 to a GET that the response writer accepted,
// its Write having returned it, in the class the route decided, one atomic
// counter a class, under a boot ID; a refused request counts one in its
// refusal's. Nothing is persisted: a restart starts at zero under a new
// boot ID, which the collector reads as a gap (§6.4).

// MaxBoundedWrite is the most one write of an eligible body hands the
// transport: a larger write is split, and the library hold is asked before
// each piece.
const MaxBoundedWrite = 256 << 10

// Counters are the byte routes' counts since the process started.
type Counters struct {
	bootID    string
	startedAt time.Time
	bytes     [len(classes)]atomic.Uint64
	refused   [len(refusals)]atomic.Uint64
}

// NewCounters is every counter at zero, under 128 random bits of boot ID
// drawn now (crypto/rand, which never fails but by ending the process),
// started at startedAt.
func NewCounters(startedAt time.Time) *Counters {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return &Counters{bootID: hex.EncodeToString(b[:]), startedAt: startedAt}
}

// BootID is the counters' boot ID, in hex.
func (c *Counters) BootID() string { return c.bootID }

// StartedAt is when the counters started.
func (c *Counters) StartedAt() time.Time { return c.startedAt }

// Bytes is the body bytes counted for cl.
func (c *Counters) Bytes(cl Class) uint64 {
	if i := cl.index(); i >= 0 {
		return c.bytes[i].Load()
	}
	return 0
}

// Refused is the requests refused with r.
func (c *Counters) Refused(r Refusal) uint64 {
	if i := r.index(); i >= 0 {
		return c.refused[i].Load()
	}
	return 0
}

// counter is cl's counter, nil for none kept.
func (c *Counters) counter(cl Class) *atomic.Uint64 {
	if i := cl.index(); c != nil && i >= 0 {
		return &c.bytes[i]
	}
	return nil
}

// refuse counts one request refused with r.
func (c *Counters) refuse(r Refusal) {
	if i := r.index(); c != nil && i >= 0 {
		c.refused[i].Add(1)
	}
}

// countingWriter is the writer a byte route serves an admitted body
// through: it records the status, a first Write before any being a 200 as
// net/http has it, and counts what each Write returned where the request is
// a GET and that status is 200 or 206, so a HEAD, a 304, a 412, a 416 and
// any error body count nothing. It implements Unwrap and Flush and no
// ReadFrom, so every byte passes its Write. An eligible body's writer holds
// it to the library hold too (bodyHold), a body that reaches the wire alone.
type countingWriter struct {
	http.ResponseWriter
	counter   *atomic.Uint64
	get, head bool
	status    int
	written   int64
	hold      *bodyHold
}

// bodied reports whether the response's body reaches the wire: never a
// HEAD's, nor that of a status the transport sends no body for.
func (w *countingWriter) bodied() bool {
	return !w.head && w.status >= 200 && w.status != http.StatusNoContent && w.status != http.StatusNotModified
}

func (w *countingWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write hands p on, an eligible body's in pieces of at most
// MaxBoundedWrite, each asked of the library hold first; a piece the hold
// no longer admits, or one the hold's write deadline ended, cuts the body
// (bodyHold.cut), counted to the byte the transport took.
func (w *countingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	counting := w.counter != nil && w.get && (w.status == http.StatusOK || w.status == http.StatusPartialContent)
	total := 0
	for len(p) > 0 {
		piece := p
		if w.hold != nil && w.bodied() {
			if len(piece) > MaxBoundedWrite {
				piece = piece[:MaxBoundedWrite]
			}
			if !w.hold.admits() {
				w.hold.cut(w.written)
			}
		}
		n, err := w.ResponseWriter.Write(piece)
		if n > 0 {
			if counting {
				w.counter.Add(uint64(n))
			}
			w.written += int64(n)
			total += n
		}
		if err == nil && n < len(piece) {
			err = io.ErrShortWrite
		}
		if err != nil {
			// http.ServeContent drops its copy's error, so a write the hold's
			// deadline ended is cut here, on the handler's goroutine: by its
			// timeout, or, where a transport says it otherwise (HTTP/2 resets
			// the stream), by the hold that no longer admits the body.
			if w.hold != nil && w.bodied() && (isDeadline(err) || !w.hold.admits()) {
				w.hold.cut(w.written)
			}
			return total, err
		}
		p = p[n:]
	}
	return total, nil
}

// Flush flushes what the transport holds of the body.
func (w *countingWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap is the writer this one wraps, for http.ResponseController.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// isDeadline reports whether err is a write deadline's: the only deadline
// the byte routes' writes carry is the library hold's.
func isDeadline(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
