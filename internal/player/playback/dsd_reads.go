package playback

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/acoseac/1-bit-bridge/internal/player/decode"
)

var errReads = errors.New("player backend: the converted DSD source is closed, or a read of it is in flight")

// dsdReads is a converted occurrence's DSD source (B768): each read runs on a
// goroutine the session joins, under its life, so a call a cut ends answers at
// once, the read left for the next; decoder and closer close once, never under it.
type dsdReads struct {
	decode.DSDDecoder
	closer             io.Closer // the content's, or nil
	life               context.Context
	spawn              func(func())
	report             func(where string, r any) error // a panic recovered: logged, the session's fault
	mu                 sync.Mutex                      // held across no read, close, report or release
	planes, res        [2][]byte                       // the reader's until received; res what it left (left), with err
	done               chan struct{}                   // a read in flight, closed once it has returned
	err                error
	left, closed, shut bool   // shut: the decoder and the closer are closed
	release            func() // kept until shut (keep)
}

// ReadDSD hands on what the last read left, the read in flight's or a new one's.
func (r *dsdReads) ReadDSD(ctx context.Context, dst [][]byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for !r.left {
		if r.closed {
			return 0, errReads
		}
		if r.done == nil {
			if cap(r.planes[0]) < len(dst[0]) {
				r.planes = [2][]byte{make([]byte, len(dst[0])), make([]byte, len(dst[0]))}
			}
			done, planes := make(chan struct{}), [][]byte{r.planes[0][:len(dst[0])], r.planes[1][:len(dst[0])]}
			r.done = done
			r.spawn(func() { r.read(done, planes) })
		}
		done := r.done
		r.mu.Unlock()
		select {
		case <-done:
			r.mu.Lock()
		case <-ctx.Done():
			r.mu.Lock()
			return 0, ctx.Err()
		}
	}
	n := min(copy(dst[0], r.res[0]), copy(dst[1], r.res[1]))
	if r.res = [2][]byte{r.res[0][n:], r.res[1][n:]}; len(r.res[0]) > 0 {
		return n, nil
	}
	r.left = false
	return n, r.err
}

func (r *dsdReads) read(done chan struct{}, planes [][]byte) {
	n, err := func() (n int, err error) {
		defer r.recovered("a converted occurrence's DSD read", &err)
		return r.DSDDecoder.ReadDSD(r.life, planes)
	}()
	n = min(max(n, 0), len(planes[0]))
	r.mu.Lock()
	closed := r.closed
	r.done, r.res, r.err, r.left = nil, [2][]byte{planes[0][:n], planes[1][:n]}, err, !closed
	r.mu.Unlock()
	close(done)
	if closed {
		defer r.recovered("a converted occurrence's DSD source's close", new(error))
		_ = r.shutDown()
	}
}

func (r *dsdReads) recovered(where string, err *error) {
	if p := recover(); p != nil {
		*err = r.report(where, p)
	}
}

// Close closes now with no read in flight, a result left dropped; else the reader does.
func (r *dsdReads) Close() error {
	r.mu.Lock()
	now := !r.closed && r.done == nil
	r.closed, r.left = true, false
	r.mu.Unlock()
	if !now {
		return nil
	}
	return r.shutDown()
}

// shutDown closes the decoder, then the closer, then runs the release kept.
func (r *dsdReads) shutDown() error {
	defer func() {
		r.mu.Lock()
		r.shut = true // keep stores release only before this
		r.mu.Unlock()
		if r.release != nil {
			r.release()
		}
	}()
	if r.closer != nil {
		defer r.closer.Close()
	}
	return r.DSDDecoder.Close()
}

// keep keeps release while a close waits for a read, or answers true: release now.
func (r *dsdReads) keep(release func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed && !r.shut {
		r.release = release
	}
	return r.release == nil
}

// releaseBackend lets go of o's budget slot, or leaves it to keep (B768). s.mu is held.
func releaseBackend(o *occ) {
	if o.reads == nil || o.reads.keep(o.reservation.ReleaseBackend) {
		o.reservation.ReleaseBackend()
	}
}

func (r *dsdReads) Seek(ctx context.Context, pos int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.done != nil {
		return errReads
	}
	return r.DSDDecoder.Seek(ctx, pos)
}
