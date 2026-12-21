package playback

import (
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// heardLocked appends o's history sample (B1041) to evs when the content of
// its own heard rose, measured through posOf only then: Played past its
// start, never its from, at most what it gave the sink but while its Write is
// under way, where Played alone bounds it (B903); a high-water from zero on
// each sink it played in. With the engine's history off (SessionOptions'
// History) it measures and sends nothing. s.mu is held.
func (s *session) heardLocked(evs []func(), o *occ, posOf func(*output) alsapcm.Position) []func() {
	he, ok := s.ev.(engine.HistoryEvents)
	if !ok || !s.opts.History || o.binding.Path == "" {
		return evs
	}
	p := posOf(o.out)
	played := max(p.Played-o.start, 0)
	if !s.inWrite || s.writing != o {
		played = min(played, o.written)
	}
	if o.hwOut != o.out {
		o.hwBase, o.hw, o.hwOut = o.hwBase+o.hw, 0, o.out
	}
	if played <= o.hw {
		return evs
	}
	o.hw = played
	id, h := s.id, engine.Heard{Occurrence: o.id, Frames: o.hwBase + played, RateHz: o.out.logicalRate(), Measured: p.Measured, Binding: o.binding}
	return append(evs, func() { he.Heard(id, h) })
}

// finalHistory sends the last of each PCM or converted occurrence's history
// (B1041) from one measurement of each sink after its cleanup, before the
// release is acknowledged; a native or DoP occurrence's ends at the reporter's
// last sample: the prefix a native release would carry the rest in is not
// built. A panic is the session's fault, and ends nothing else.
func (s *session) finalHistory() {
	defer func() {
		if r := recover(); r != nil {
			s.b.logPanic("the history's last report", r)
			s.faulted("the history's last report")
		}
	}()
	var evs []func()
	positions := map[*output]alsapcm.Position{}
	posOf := func(out *output) alsapcm.Position {
		if _, ok := positions[out]; !ok {
			positions[out] = out.position()
		}
		return positions[out]
	}
	l := s.hold()
	defer l.release()
	l.lock()
	for _, o := range s.chain {
		if !o.dropped && o.out != nil && o.plan == nil {
			evs = s.heardLocked(evs, o, posOf)
		}
	}
	l.unlock()
	for _, e := range evs {
		e()
	}
}
