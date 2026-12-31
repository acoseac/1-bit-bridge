package uploadhttp

import (
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var logger = logging.Component("upload")

const (
	// StallWindow is how long an upload may make ZERO progress before the
	// connection is torn down. It is not a cap on the transfer — the deadline
	// is pushed forward as bytes arrive — so a slow-but-alive link survives
	// arbitrarily long while a genuinely stalled one still dies, which is the
	// Slowloris protection ReadTimeout was added for (PR #75).
	StallWindow = 60 * time.Second

	// extendAfter is how much of the window may elapse before the next
	// successful read pushes the deadline forward.
	//
	// This is deliberately TIME-based rather than byte-based. A byte threshold
	// (the first shape here was 256 KiB) starves exactly the client it is
	// meant to protect: at 4 KiB/s a client sends 240 KiB in a 60s window,
	// never reaches the threshold, and is torn down while actively
	// transferring. Extending on elapsed time instead means ANY progress keeps
	// the connection alive, at a bounded ~2 syscalls per window.
	extendAfter = StallWindow / 2
)

// BodyReader wraps an upload request body and pushes the connection's read
// deadline forward as bytes arrive.
//
// It deliberately does NOT fail the request when the deadline cannot be set.
// SetReadDeadline returns ErrNotSupported only when the ResponseWriter has been
// wrapped without an Unwrap method — a programming error in middleware, not a
// runtime condition — and in that state the request may still complete inside
// the server's own ReadTimeout. So the miss is logged once, loudly, and the
// read proceeds: a degraded upload beats a refused one, and the log line is
// what leads a maintainer to the wrapper they added.
type BodyReader struct {
	src        io.Reader
	rc         *http.ResponseController
	window     time.Duration
	extendGap  time.Duration
	lastExtend time.Time
	warnOnce   sync.Once
}

// NewBodyReader arms the deadline immediately. The server's ReadTimeout starts
// counting when the request begins, not when the handler is entered, so
// deferring the first extension until after the first Read would leave a slow
// first chunk racing a clock that is already running.
func NewBodyReader(w http.ResponseWriter, body io.Reader) *BodyReader {
	return NewBodyReaderTuned(w, body, StallWindow, extendAfter)
}

// NewBodyReaderTuned is the constructor tests drive so a stall can be observed
// in milliseconds instead of a minute. The tuning lives on the INSTANCE rather
// than in package-level vars, matching transcode.Pool.jobTimeout — a package
// var would race across parallel tests.
func NewBodyReaderTuned(w http.ResponseWriter, body io.Reader, window, extendGap time.Duration) *BodyReader {
	if extendGap <= 0 || extendGap > window {
		extendGap = window / 2
	}
	u := &BodyReader{
		src:       body,
		rc:        http.NewResponseController(w),
		window:    window,
		extendGap: extendGap,
	}
	u.extend()
	return u
}

func (u *BodyReader) extend() {
	u.lastExtend = time.Now()
	err := u.rc.SetReadDeadline(u.lastExtend.Add(u.window))
	if err == nil {
		return
	}
	// ONLY ErrNotSupported means the ResponseWriter was wrapped without an
	// Unwrap method. Every other error here is ordinary connection lifecycle —
	// a client that hung up mid-upload returns "use of closed network
	// connection" — and logging the wrapper diagnosis for those is both
	// misleading and self-defeating: warnOnce means the first spurious one
	// SUPPRESSES the real diagnosis for the life of the process.
	if !errors.Is(err, http.ErrNotSupported) {
		return
	}
	u.warnOnce.Do(func() {
		logger.Error("upload read deadline not settable — uploads are capped by the server ReadTimeout; a ResponseWriter is being wrapped without Unwrap", "err", err)
	})
}

// Read reads the body and, where half the window has passed since the deadline
// was last set, sets it anew. Not after the read that ends the body: net/http
// has taken the deadline off then, and waits for the next request on the
// connection, whose context a new one would end.
func (u *BodyReader) Read(p []byte) (int, error) {
	n, err := u.src.Read(p)
	if n > 0 && err == nil && time.Since(u.lastExtend) >= u.extendGap {
		u.extend()
	}
	return n, err
}
