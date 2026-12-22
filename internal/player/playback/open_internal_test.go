package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/decode"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// probed counts the reads of its byte 0: each a decoder's open.
type probed struct {
	io.ReaderAt
	probes atomic.Int32
}

func (p *probed) ReadAt(b []byte, off int64) (int, error) {
	if off == 0 {
		p.probes.Add(1)
	}
	return p.ReaderAt.ReadAt(b, off)
}

// TestARewindUnderAnEndedContextReopensNothing pins readAtZero on a context
// that ended after the open's check (B1009): the decoder's Seek to frame 0
// fails, and the cancellation is answered with that decoder kept.
func TestARewindUnderAnEndedContextReopensNothing(t *testing.T) {
	// One silent stereo 16-bit frame at 44.1 kHz.
	b := []byte("RIFF\x28\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x02\x00\x44\xac\x00\x00\x10\xb1\x02\x00\x04\x00\x10\x00data\x04\x00\x00\x00\x00\x00\x00\x00")
	c := &probed{ReaderAt: bytes.NewReader(b)}
	src, err := decode.Open(io.NewSectionReader(c, 0, int64(len(b))))
	if err != nil {
		t.Fatal(err)
	}
	d, opened := src.(decode.Decoder), c.probes.Load()
	o := &occ{dec: d, content: Content{Data: c, Size: int64(len(b))}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := readAtZero(ctx, o, make([]int32, chunkFrames*2))
	if n != 0 || !errors.Is(err, context.Canceled) || o.dec != d || c.probes.Load() != opened || o.refused != nil {
		t.Errorf("readAtZero on an ended context: %d frames, %v, its decoder kept %v, %d reads of byte 0 after its open, refused %v; want 0, the cancellation, kept, none, none",
			n, err, o.dec == d, c.probes.Load()-opened, o.refused)
	}
	_ = o.dec.Close()
}

// cancelledAtTarget is content whose read holding byte target ends the open's
// context, that read's bytes still returned, and whose reads of byte 0 after
// it, decoder opens, are counted; its closer counts its closes.
type cancelledAtTarget struct {
	b      []byte
	target int64
	cancel context.CancelFunc
	ended  atomic.Bool
	probes atomic.Int32
	closer closeCount
}

func (c *cancelledAtTarget) Open(context.Context, engine.Reference) (Content, error) {
	return Content{Data: c, Size: int64(len(c.b)), Closer: &c.closer}, nil
}

func (c *cancelledAtTarget) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 && c.ended.Load() {
		c.probes.Add(1)
	}
	if off <= c.target && c.target < off+int64(len(p)) && c.ended.CompareAndSwap(false, true) {
		c.cancel()
	}
	return bytes.NewReader(c.b).ReadAt(p, off)
}

// TestACancelledPositionKeepsNoDecoder pins the decoder's lifetime in a play
// at a position refused for its cancellation (B1342): a real open of a 4 s
// WAV at 2 s, its context ended in the read of its target's frames, is
// refused so, positions nothing, opens nothing again and holds no decoder as
// it returns (that the refusal closes it, once, is
// TestEachCancelledPositionsRefusalClosesItsDecoderOnce's count); its content
// stays the teardown's, which closes it once, though it runs again as the
// test's cleanup.
func TestACancelledPositionKeepsNoDecoder(t *testing.T) {
	// 4 s of silent stereo 16-bit frames at 44.1 kHz: 705,600 bytes of data.
	w := append([]byte("RIFF\x64\xc4\x0a\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x02\x00\x44\xac\x00\x00\x10\xb1\x02\x00\x04\x00\x10\x00data\x40\xc4\x0a\x00"), make([]byte, 4*44100*4)...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &cancelledAtTarget{b: w, target: 44 + 2*44100*4, cancel: cancel}
	b, err := New(Config{Resolver: c, Locator: noUnit{}})
	if err != nil {
		t.Fatal(err)
	}
	o := &occ{id: 1, entry: 1, done: make(chan struct{}), fromSeconds: 2}
	teardown := func() { (&session{b: b}).closeOcc(o) }
	t.Cleanup(func() {
		if n := c.closer.n; n != 1 {
			t.Errorf("after the teardown ran again as a cleanup, the content was closed %d times; want once", n)
		}
	})
	t.Cleanup(teardown)
	b.open(ctx, o)
	if u := o.refused; u == nil || u.Reason != engine.ReasonMissing || u.Detail != "the open was cancelled: context canceled" {
		t.Errorf("refused %+v; want %s, the open was cancelled: context canceled", u, engine.ReasonMissing)
	}
	if !c.ended.Load() || c.probes.Load() != 0 || o.from != 0 || o.fromErr != nil || o.first != nil {
		t.Errorf("the target read %v, %d reads of byte 0 after it, from %d, fromErr %v, a first chunk %v; want read, none, 0, nil, none",
			c.ended.Load(), c.probes.Load(), o.from, o.fromErr, o.first != nil)
	}
	if o.dec != nil {
		t.Error("the refused open still holds its decoder; want it let go")
	}
	if o.content.Closer != &c.closer || c.closer.n != 0 {
		t.Errorf("its content held %v, closed %d times; want held for the teardown, unclosed", o.content.Closer == &c.closer, c.closer.n)
	}
	teardown()
	if n := c.closer.n; n != 1 {
		t.Errorf("the teardown closed the content %d times; want once", n)
	}
}

// closeCount counts its closes.
type closeCount struct {
	decode.Decoder
	n int
}

func (c *closeCount) Close() error { c.n++; return nil }

// endsAtItsLook is a read's error whose first errors.Is ends its context.
type endsAtItsLook struct{ cancel context.CancelFunc }

func (e endsAtItsLook) Error() string { return "the read failed" }

func (e endsAtItsLook) Is(error) bool { e.cancel(); return false }

// TestEachCancelledPositionsRefusalClosesItsDecoderOnce pins refusePositioned
// (B1342): a context ended by its first look refuses a nil, EOF or wrapped
// EOF error for its own error, a deadline's as a cancellation's, and a
// distinct error keeps its words, under a context ended before it or between
// the two looks; each is refused for the cancellation, its decoder closed
// once there and let go, its content left to the teardown, which closes the
// decoder no second time.
func TestEachCancelledPositionsRefusalClosesItsDecoderOnce(t *testing.T) {
	for _, c := range []struct {
		name, ends, detail string
		err                error
	}{
		{"nil", "cancel", "context canceled", nil},
		{"EOF", "cancel", "context canceled", io.EOF},
		{"wrapped EOF", "cancel", "context canceled", fmt.Errorf("the read: %w", io.EOF)},
		{"a distinct error", "cancel", "the read failed", errors.New("the read failed")},
		{"nil past a deadline", "deadline", "context deadline exceeded", nil},
		{"a distinct error as the context ends", "look", "the read failed", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := c.err
			switch c.ends {
			case "cancel":
				cancel()
			case "deadline":
				var stop context.CancelFunc
				ctx, stop = context.WithDeadline(ctx, time.Unix(0, 0))
				defer stop()
			case "look":
				err = endsAtItsLook{cancel}
			}
			dec, content := &closeCount{}, &closeCount{}
			o := &occ{dec: dec, content: Content{Closer: content}}
			refusePositioned(ctx, o, err)
			if u := o.refused; u == nil || u.Reason != engine.ReasonMissing || u.Detail != "the open was cancelled: "+c.detail {
				t.Errorf("refused %+v; want %s, the open was cancelled: %s", u, engine.ReasonMissing, c.detail)
			}
			if dec.n != 1 || o.dec != nil {
				t.Errorf("its decoder closed %d times, still held %v; want once, let go", dec.n, o.dec != nil)
			}
			if content.n != 0 || o.content.Closer != content {
				t.Errorf("its content closed %d times, held %v; want unclosed, held", content.n, o.content.Closer == content)
			}
			new(session).closeOcc(o)
			if dec.n != 1 || content.n != 1 {
				t.Errorf("after the teardown its decoder closed %d times, its content %d; want once each", dec.n, content.n)
			}
		})
	}
}
