package playback

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/decode"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdconv"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
)

// The reasons the backend refuses an occurrence before any of its content
// played, beside the decoders' own (decode.Reason, passed on as they are:
// float_pcm_refused, unknown_container, lossy_refused, unsupported_bit_depth
// and the rest) and engine.ReasonMissing for content the resolver could not
// open.
const (
	// ReasonDSD is DSD content a backend plays no way: one built with no
	// DSD admission (no Config.DSD and no harness Authorization). A rate the
	// effective policy converts to PCM plays converted since B728's B11; the
	// effective set's refusals name why (internal/player/policy's words), and
	// the harness's approval its own.
	ReasonDSD engine.Reason = "dsd_not_in_this_release"
	// ReasonRate is a rate the ALSA backend does not open
	// (alsapcm.MinRateHz to MaxRateHz), which the decoders take from 1 Hz,
	// and a DSD rate no transport here carries (DSD512): the effective
	// policy's word for it too, policy.ReasonRateNotSupported, one word
	// (TestEveryDSDRefusalWordIsInTheProtocol holds the two together).
	ReasonRate engine.Reason = "rate_not_supported"
	// ReasonDACUnread is DSD refused while no effective set can be computed
	// (B728 B7): the box's reading of the DAC is stale, a stale snapshot
	// being no ground for a set (the design's section 3.1), the binding names
	// no unit now, the unit's identity or its PCM device's stream did not
	// read, or the set has not been computed yet. PCM plays.
	ReasonDACUnread engine.Reason = "dsd_dac_unread"
	// ReasonTransport is content the DAC takes in none of the packings its
	// depth has, at its rate (packings): the DAC does not play it as it is.
	ReasonTransport engine.Reason = "transport_not_supported"
	// ReasonEmpty is content with no audio frames.
	ReasonEmpty engine.Reason = "no_audio_frames"
	// ReasonUnreadable is content that could not be read at its open for a
	// reason the decoders do not type (an I/O error).
	ReasonUnreadable engine.Reason = "unreadable"
	// ReasonFailed is a fault the backend itself caused, never the device or
	// the content: a goroutine of the backend's panicked, or a sink's writer
	// did (alsapcm.ReasonPanicked). The panic was recovered and logged, and
	// the session plays no more.
	ReasonFailed engine.Reason = "backend_failed"
)

// chunkFrames is the frames the producer decodes and hands the sink at a
// time.
const chunkFrames = 4096

// occ is one occurrence the engine handed the session, in play order.
type occ struct {
	owner      *session // immutable; nil only for isolated admission fixtures
	admitting  bool     // under owner.mu, before the policy read can fail
	permission *permission
	// dsdRefusal is the session's DSD refusal while its approval did not
	// read: DSD content of the occurrence is refused with it.
	dsdRefusal *engine.Unplayable
	// admitted and policyPlan are the effective DSD set a DSD occurrence was
	// admitted under and its plan there (B728 B7; B11 for a converted one):
	// the policy's ownership of it, apart from its transport, which plan
	// below holds for native and DoP alone. They are what the check after
	// open compares the opened node with, what its activation and
	// reconciliation judge it by; nil for PCM and for the harness's
	// admission. Initial publication and each reconciliation repoint are
	// under the owning session's lock, as are containment's reads. leading is
	// a session's first occurrence, whose admission reads the policy afresh; stale is one
	// reconciliation is handing off again, which the producer holds back from
	// the sink; and observed is one whose streaming_observed was recorded.
	admitted   *dsdSet
	policyPlan policy.Plan
	leading    bool
	stale      bool
	observed   bool
	claimed    bool
	conversion
	reservation *engine.OccurrenceReservation
	id          engine.OccurrenceID
	entry       uint32
	ref         engine.Reference
	pos         int // its place in the session's chain

	// The open. done is closed once the open has a decoder or a refusal;
	// until then the opener owns what it opened. cancel ends the open.
	done   chan struct{}
	cancel context.CancelFunc
	// Set by the open, read once done is closed.
	content      Content
	binding      engine.Binding // content's, kept past its close (B1041)
	dec          decode.Decoder
	dsd          decode.DSDDecoder
	nativeFormat format.NativeDSD
	plan         *engine.NativePlan
	nativeFirst  [][]byte
	decodedBits  int64
	pcm          format.PCM
	refused      *engine.Unplayable
	// first is the first chunk, decoded at the open so content that cannot
	// give a frame is refused before any of it plays; firstErr is an error
	// that came with it, which applies after it (decode.Decoder's n > 0
	// with an error).
	first    []int32
	firstErr error
	// from is the content frame a session's first occurrence starts at
	// (engine.StartRequest.From: a seek's target, B674), set before its open,
	// and fromErr why the open could not position the content there, which
	// fails the Start without refusing the occurrence.
	from    int64
	seek    engine.SeekMark // what from counts in (StartRequest.Seek, B1275)
	fromErr error
	// fromSeconds is a play's position (StartRequest.FromSeconds, B1009).
	fromSeconds int64

	// Under the session's lock from here.
	transport alsapcm.Transport // what it plays as
	join      engine.Join       // how it follows the occurrence before it
	out       *output           // the sink its frames went to
	start     int64             // its first frame's index in that sink's content frames
	written   int64             // its frames the sink took
	eof       bool              // every frame of it is in its sink
	dropped   bool              // cut, replaced or refused: never to be written again
	crossed   bool              // the played content has crossed its first frame
	closed    bool              // its decoder and content are closed
	// Its history's high-water on hwOut and the frames heard before (B1041).
	hw, hwBase int64
	hwOut      *output

	// checked is the identity the node of an output detached from it last
	// passed as (detach), a copy reconciliation reads while it has no output
	// (B782); nil for none.
	checked *policy.Identity

	// What the reporter has reported of it; repDetails also a session's first
	// occurrence's Details, which its Start reports.
	repPrepared, repRefused, repSubmitted, repAudible, repDetails bool
}

// opened reports whether the open has finished.
func (o *occ) opened() bool {
	select {
	case <-o.done:
		return true
	default:
		return false
	}
}

// markWords is a seek mark's kind in a fromErr's words.
var markWords = map[engine.ContentKind]string{engine.KindPCM: "PCM", engine.KindDSD: "DSD", engine.KindConvertedDSD: "DSD converted to PCM"}

// open opens o's content and its decoder and decodes its first chunk, or
// refuses it: everything that is not stereo integer PCM at a rate the ALSA
// backend opens, with its kind's reason, before any of it plays. A first
// occurrence a session starts at a frame (o.from, a seek's target) has its
// decoder positioned there before that chunk, with the decoder's exact Seek,
// on the goroutine that opens it: no producer reads it yet. Content that
// cannot be positioned there (DSD but at a whole byte, From/8; a frame its
// decoder does not reach, or reaches with nothing after it), and content
// whose kind or rate differs from its seek's mark (o.seek, B1275) at any
// From, 0 included, PCM's mark checked before its rate, is fromErr, not a
// refusal. A play at a position (o.fromSeconds, B1009) positions PCM so, at
// engine.StartFrame of its Details, and starts anything else from its start;
// content that frame alone does not take is read at frame 0 (readAtZero), and
// refused as a play from its start would refuse it where it gives nothing
// there too, a fromErr where it does (B1009 round 2). It owns what it opens
// until it returns, and leaves it on o, but for the decoder (o.dec) of a
// positioned play, PCM at the frame StartFrame gave, refused for its
// cancellation, which refusePositioned closes. One not positioned, DSD
// (native, DoP or converted: its decoder on o.dsd) or PCM StartFrame gave no
// frame (o.dec), reads as a play from its start and keeps its decoder on o as
// that play does. An ended context reads no frame 0 again.
func (b *Backend) open(ctx context.Context, o *occ) {
	refuse := func(reason engine.Reason, detail string) {
		o.refused = &engine.Unplayable{Reason: reason, Detail: detail}
	}
	c, err := b.cfg.Resolver.Open(ctx, o.ref)
	if err != nil {
		var u *engine.Unplayable
		if errors.As(err, &u) {
			o.refused = &engine.Unplayable{Reason: u.Reason, Detail: u.Detail}
			return
		}
		refuse(engine.ReasonMissing, err.Error())
		return
	}
	o.content, o.binding = c, c.Binding
	if c.Data == nil || c.Size <= 0 {
		refuse(ReasonEmpty, fmt.Sprintf("the content is %d bytes", c.Size))
		return
	}
	src, err := decode.Open(io.NewSectionReader(c.Data, 0, c.Size))
	if err != nil {
		refuseDecode(o, err)
		return
	}
	if d, ok := src.(decode.DSDDecoder); ok {
		o.dsd = d
		if f := d.Format(); o.seek.Kind != 0 || o.from != 0 {
			if o.seek != (engine.SeekMark{Kind: engine.KindDSD, RateHz: f.BitRateHz}) || o.from < 0 || o.from%8 != 0 || o.from >= f.Frames {
				o.fromErr = fmt.Errorf("DSD at %d Hz starts at a whole byte before its end, for a seek of it alone: bit %d asked", f.BitRateHz, o.from)
			} else if o.from != 0 {
				o.fromErr, o.decodedBits = d.Seek(ctx, o.from/8), o.from
			}
			if o.fromErr != nil {
				return
			}
		}
		b.openNativeContent(ctx, o, d)
		return
	}
	// Content of a container Plays does not take (PlayedContainers, what GET
	// /v1/outputs lists the player plays): DSD comes as a DSDDecoder, above.
	d, ok := src.(decode.Decoder)
	if !ok || !Plays(d.Format().Container) {
		_ = src.Close()
		refuse(ReasonDSD, "the player plays no content of this container")
		return
	}
	o.dec = d
	pcm := d.Format()
	if o.seek.Kind != 0 && o.seek != (engine.SeekMark{Kind: engine.KindPCM, RateHz: pcm.RateHz}) {
		o.fromErr = fmt.Errorf("the content is PCM at %d Hz, and the seek counted %s at %d Hz: frame %d asked", pcm.RateHz, markWords[o.seek.Kind], o.seek.RateHz, o.from)
		return
	}
	o.pcm = pcm
	switch {
	case pcm.Validate() != nil:
		refuse(engine.ReasonRefusedContent, pcm.Validate().Error())
		return
	case pcm.RateHz < alsapcm.MinRateHz || pcm.RateHz > alsapcm.MaxRateHz:
		refuse(ReasonRate, fmt.Sprintf("%d Hz is outside the %d to %d Hz the ALSA backend opens", pcm.RateHz, alsapcm.MinRateHz, alsapcm.MaxRateHz))
		return
	case len(packings[pcm.ValidBits]) == 0:
		refuse(engine.ReasonRefusedContent, fmt.Sprintf("%d valid bits has no packing", pcm.ValidBits))
		return
	}
	positioned := false
	if o.from == 0 && o.seek == (engine.SeekMark{}) && o.fromSeconds > 0 {
		// A play at a position (B1009): the frame the engine decides on the
		// Details reported of this content, or its start.
		if frame, why := engine.StartFrame(o.fromSeconds, detailsOf(pcm)); why == "" {
			o.from, positioned = frame, true
		}
	}
	buf := make([]int32, chunkFrames*pcm.Channels)
	n := 0
	if o.from == 0 {
		n, err = d.ReadFrames(ctx, buf)
	} else if err = d.Seek(ctx, o.from); err != nil {
		o.fromErr = fmt.Errorf("the decoder could not be positioned at frame %d: %w", o.from, err)
	} else if n, err = d.ReadFrames(ctx, buf); n == 0 {
		o.fromErr = fmt.Errorf("nothing of the content follows frame %d (%v)", o.from, err)
	}
	if o.fromErr != nil {
		if !positioned {
			return
		}
		if ctx.Err() == nil {
			if n, err = readAtZero(ctx, o, buf); n > 0 {
				return
			}
		}
		if o.from, o.fromErr = 0, nil; o.refused == nil {
			refusePositioned(ctx, o, err)
		}
		return
	}
	switch {
	case n > 0:
		o.first = buf[:n]
		if err != nil && !errors.Is(err, io.EOF) {
			o.firstErr = err
		} else if errors.Is(err, io.EOF) {
			o.firstErr = io.EOF
		}
	case errors.Is(err, io.EOF):
		refuse(ReasonEmpty, "the decoder found no audio frames")
	case err != nil && ctx.Err() != nil:
		refuse(engine.ReasonMissing, "the open was cancelled: "+err.Error())
	case err != nil:
		refuseDecode(o, err)
	default:
		refuse(ReasonEmpty, "the decoder gave no frames and no error")
	}
}

// refusePositioned refuses o, a play at a position that read nothing at its
// frame or, its context live, at frame 0 (open), err the last seek's or
// read's, as a play from its start is refused, but that a context ended by
// its first look takes the place of a nil or EOF error. Refused for the
// cancellation, o's decoder, the opener's alone (readAtZero's where it opened
// one), is closed there and let go (B1342), its content left to the teardown.
func refusePositioned(ctx context.Context, o *occ, err error) {
	if ctx.Err() != nil && (err == nil || errors.Is(err, io.EOF)) {
		err = ctx.Err() // the cancellation's refusal, below
	}
	switch {
	case errors.Is(err, io.EOF):
		o.refused = &engine.Unplayable{Reason: ReasonEmpty, Detail: "the decoder found no audio frames"}
	case err != nil && ctx.Err() != nil:
		o.refused = &engine.Unplayable{Reason: engine.ReasonMissing, Detail: "the open was cancelled: " + err.Error()}
		if d := o.dec; d != nil {
			o.dec = nil
			_ = d.Close()
		}
	case err != nil:
		refuseDecode(o, err)
	default:
		o.refused = &engine.Unplayable{Reason: ReasonEmpty, Detail: "the decoder gave no frames and no error"}
	}
}

// detailsOf is what the session reports of an occurrence's content as it is
// heard (engine.Details, B470 PR 5a3): the decoder's own length (its total
// frames, 0 when the container declares none) and format, never a tag's,
// and lossless, as everything this backend plays is but DSD it converts to
// PCM (B728 B11): a converted occurrence's format is its plan's, the plan's
// rate, valid bits and frames (dsdconv.Converter's Format), its codec DSD,
// and it is never lossless.
func detailsOf(p format.PCM) engine.Details {
	return engine.Details{Frames: p.Frames, RateHz: p.RateHz, Bits: p.ValidBits, Channels: p.Channels,
		Codec: codecName(p.Container), Lossless: p.Container != dsdconv.ContainerConverted}
}

// codecName names the decoder of a container content inspection chose, as
// OpenHome's Info:1 names a codec (CodecName): FLAC, WAV, AIFF (AIFF-C
// included) or ALAC, and DSD for DSD the player converts to PCM, whose
// decoder is the converter (dsdconv.ContainerConverted, B728 B11); "" for a
// container no session plays.
func codecName(c format.Container) string {
	switch c {
	case format.ContainerFLAC:
		return "FLAC"
	case format.ContainerWAV:
		return "WAV"
	case format.ContainerAIFF:
		return "AIFF"
	case format.ContainerALAC:
		return "ALAC"
	case dsdconv.ContainerConverted:
		return "DSD"
	}
	return ""
}

// readAtZero reads o's first chunk from frame 0 into buf: its decoder
// positioned there by its Seek, or, where that fails, closed and the content
// opened again as open opened it, o.dec the new decoder only once it opened;
// a reopen that fails refuses o as its open would have. A Seek that fails on
// an ended context is answered as it is, nothing closed or opened.
func readAtZero(ctx context.Context, o *occ, buf []int32) (int, error) {
	if err := o.dec.Seek(ctx, 0); err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		_ = o.dec.Close()
		o.dec = nil
		src, err := decode.Open(io.NewSectionReader(o.content.Data, 0, o.content.Size))
		if err != nil {
			refuseDecode(o, err)
			return 0, err
		}
		d, ok := src.(decode.Decoder)
		if !ok {
			_ = src.Close()
			o.refused = &engine.Unplayable{Reason: ReasonDSD, Detail: "the player plays no content of this container"}
			return 0, nil
		}
		o.dec = d
	}
	return o.dec.ReadFrames(ctx, buf)
}

// refuseDecode refuses o with a decoder's refusal, by its own reason, or an
// I/O error as unreadable.
func refuseDecode(o *occ, err error) {
	if r, ok := decode.AsRefusal(err); ok {
		o.refused = &engine.Unplayable{Reason: engine.Reason(r.Reason), Detail: r.Message}
		return
	}
	o.refused = &engine.Unplayable{Reason: ReasonUnreadable, Detail: err.Error()}
}

// closeOcc closes o's decoder and content, once, and lets go of them and of
// the buffers they hold. The caller owns them: the opener, the producer
// writing o, or a session that holds no other owner of them (an occurrence
// opened and not taken, the teardown); it holds the session's lock. A panic
// in either Close is recovered and logged once, and the other is closed all
// the same: the occurrence holds neither from then on, and the panic is the
// session's fault, recorded here under the lock its caller holds.
func (s *session) closeOcc(o *occ) {
	if o.closed {
		return
	}
	o.closed = true
	dec, closer := o.dec, o.content.Closer
	o.dec, o.content, o.first = nil, Content{}, nil
	const where = "the close of an occurrence's decoder and content"
	panicked := false
	closeOne := func(c io.Closer) {
		defer func() {
			if r := recover(); r != nil {
				s.b.logPanic(where, r)
				panicked = true
			}
		}()
		_ = c.Close()
	}
	if o.dsd != nil {
		closeOne(o.dsd)
		o.dsd = nil
		o.nativeFirst = nil
	}
	if dec != nil {
		closeOne(dec)
	}
	if closer != nil {
		closeOne(closer)
	}
	if panicked && s.fault == nil {
		s.fault = &engine.Fault{Reason: ReasonFailed, Detail: "player backend: " + where + " panicked; the bridge's log has why"}
		wake(s.wakeP)
		wake(s.wakeR)
	}
}
