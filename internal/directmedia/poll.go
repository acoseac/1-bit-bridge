package directmedia

import "sync"

// PollSignal tells whoever waits on it that a poll of the Reader published a
// snapshot: the Reader fires it inside Poll, once the snapshot is stored,
// and every eligible body's renewer waits on it to extend its write deadline
// at each confirming poll (Guard). A broadcast that never blocks the poll:
// each firing closes the channel every waiter holds and opens the next, so
// one slow transfer never stalls a confirmation. The zero value is ready.
type PollSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

// NewPollSignal is a signal nothing has fired yet.
func NewPollSignal() *PollSignal { return &PollSignal{} }

// Next is a channel closed at the first publication after this call. A
// waiter takes it before it reads the snapshot it will compare, so no poll
// between the two is missed.
func (p *PollSignal) Next() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ch == nil {
		p.ch = make(chan struct{})
	}
	return p.ch
}

// fire wakes every waiter and opens the next channel.
func (p *PollSignal) fire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ch != nil {
		close(p.ch)
	}
	p.ch = make(chan struct{})
}

// Polls is what tells a renewer that a poll published a snapshot; the
// Reader's PollSignal is production's.
type Polls interface {
	Next() <-chan struct{}
}

var _ Polls = (*PollSignal)(nil)
