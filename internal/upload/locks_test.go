package upload

import (
	"testing"
	"time"
)

// TestAKeyIsGivenBackUncounted: who waited for a key has it only once the one before is
// no longer counted, so whoever gives a key back finds it free to take without a wait. A
// commit under a library limit waits so for the chunks of its own session and then takes
// their files (receiveAll, receiveOne); one still counted there is a file that is whole
// and called incomplete.
func TestAKeyIsGivenBackUncounted(t *testing.T) {
	k := newKeyedLocks()
	unlock := k.lock("a")
	got, back := make(chan func()), make(chan struct{})
	go func() { got <- k.lock("a") }()
	waitForWaiter(t, k, "a")

	k.mu.Lock() // the one before cannot count itself out
	go func() { unlock(); close(back) }()
	var release func()
	select {
	case release = <-got:
		t.Error("the key was handed on while the one before was still counted")
	case <-time.After(100 * time.Millisecond):
	}
	k.mu.Unlock()
	<-back
	if release == nil {
		release = <-got
	}
	release()

	if again := k.take("a", false); again == nil {
		t.Error("the key is not free")
	} else {
		again()
	}
	if n := k.size(); n != 0 {
		t.Errorf("%d keys are left", n)
	}
}
