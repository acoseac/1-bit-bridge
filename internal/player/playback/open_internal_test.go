package playback

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/player/decode"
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
