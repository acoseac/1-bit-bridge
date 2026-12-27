package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/term"
)

// atPrompt asks one question of the launcher menu or of bridge init: ask prints
// it and reads its line, and atPrompt gives back that line and its error. While
// it asks, SIGINT (Ctrl-C) and SIGTERM (a plain kill) end the process with 128
// plus the signal's number, 130 or 143.
//
// main registers both signals for every command, since scan and others stop by
// its context, and a read of stdin knows nothing of that context: at a question
// neither signal did anything (backlog B1867). So each question registers them
// itself, before it prints, and for itself alone: a signal that came earlier,
// during init's work or to a bridge the menu ran, never ends a later question.
//
// Once a signal is taken it never returns: its caller would write a file or
// start a bridge while the exit is on its way. So when the read has ended it
// waits for its goroutine, which may have taken one, and looks in the channel
// once more after signal.Stop, since one can arrive between the two.
//
// On Windows a Ctrl-C can end the read of a console, with an error and no input,
// a moment before the signal arrives. After such a read, where stdin is a
// terminal, atPrompt waits there up to a second for the signal; one that comes
// later than that finds the question's default taken, as before. Elsewhere it
// does not wait.
func atPrompt(ask func() (string, error)) (string, error) {
	p := promptSignals // read once: a test puts it back beside a parked question
	sigs := make(chan os.Signal, 1)
	p.notify(sigs)
	read, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		select {
		case s := <-sigs:
			p.exit(s)
		case <-read:
		}
	}()
	line, err := ask()
	if err != nil && line == "" {
		time.Sleep(p.wait())
	}
	close(read)
	<-ended
	p.stop(sigs)
	select {
	case s := <-sigs:
		p.exit(s)
	default:
	}
	return line, err
}

// promptSignals is how atPrompt registers the two signals, unregisters them,
// ends the process on one and waits for a late one. A variable for tests alone.
var promptSignals = struct {
	notify, stop func(chan<- os.Signal)
	exit         func(os.Signal) // never returns
	wait         func() time.Duration
}{
	notify: func(c chan<- os.Signal) { signal.Notify(c, syscall.SIGINT, syscall.SIGTERM) },
	stop:   signal.Stop,
	exit: func(s os.Signal) {
		// To a terminal alone: a pipe nobody reads can be full, and would hold
		// the exit up.
		if term.IsTerminal(int(os.Stderr.Fd())) {
			fmt.Fprintln(os.Stderr)
		}
		os.Exit(128 + int(s.(syscall.Signal)))
	},
	wait: func() time.Duration {
		return lateSignalWait(runtime.GOOS, term.IsTerminal(int(os.Stdin.Fd())))
	},
}

// lateSignalWait is atPrompt's wait on goos, with stdin a terminal or not.
func lateSignalWait(goos string, terminal bool) time.Duration {
	if goos == "windows" && terminal {
		return time.Second
	}
	return 0
}
