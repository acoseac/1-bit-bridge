package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// The bridge's questions in this process, on every platform (backlog B1867):
// stand-ins for the signals, the exit and the wait put a signal at each point
// where atPrompt has to find it. What a signal does to a bridge that asks is
// prompt_signals_unix_test.go's.

// askedQuestions stands in for promptSignals and is what the questions print
// to, so that it keeps in one order when each registered its channel, what it
// printed and when it gave the channel back.
type askedQuestions struct {
	registered chan chan<- os.Signal  // each question's channel
	exited     chan os.Signal         // what the exit was called with
	waited     chan struct{}          // an entry each time the wait was asked for
	wait       time.Duration          // its answer
	onStop     func(chan<- os.Signal) // called once a question gave its channel back

	mu     sync.Mutex
	open   chan<- os.Signal // the channel of the question being asked, or nil
	text   []byte           // what was printed since it registered
	texts  []string         // each question's text, once it gave its channel back
	faults []string
}

// question is one question of the bridge, its answer as text.
type question func(in *bufio.Reader, out io.Writer) string

// standInForSignals puts an askedQuestions in the place of promptSignals for
// the test. Its exit never returns, as the real one does not: it parks until
// the test's cleanup and then ends its goroutine, and the question that waited
// for that ends its own as it gives its channel back. The cleanup fails the
// test for each fault it recorded.
func standInForSignals(t *testing.T) *askedQuestions {
	t.Helper()
	q := &askedQuestions{registered: make(chan chan<- os.Signal, 16), exited: make(chan os.Signal, 16),
		waited: make(chan struct{}, 16)}
	orig, testOver := promptSignals, make(chan struct{})
	t.Cleanup(func() {
		q.mu.Lock()
		for _, fault := range q.faults {
			t.Error(fault)
		}
		q.mu.Unlock()
		promptSignals = orig
		close(testOver)
	})
	promptSignals.notify = func(c chan<- os.Signal) {
		q.mu.Lock()
		if q.open != nil {
			q.faults = append(q.faults, "a question registered a channel before the last one was given back")
		}
		q.open, q.text = c, nil
		q.mu.Unlock()
		q.registered <- c
	}
	promptSignals.stop = func(c chan<- os.Signal) {
		select {
		case <-testOver:
			runtime.Goexit()
		default:
		}
		q.mu.Lock()
		if q.open != c {
			q.faults = append(q.faults, "a question gave back a channel that it had not registered")
		}
		q.open, q.texts = nil, append(q.texts, string(q.text))
		q.mu.Unlock()
		if q.onStop != nil {
			q.onStop(c)
		}
	}
	promptSignals.exit = func(s os.Signal) {
		q.exited <- s
		<-testOver
		runtime.Goexit()
	}
	promptSignals.wait = func() time.Duration {
		q.waited <- struct{}{}
		return q.wait
	}
	return q
}

// Write keeps what is printed while a question is asked, and drops the rest:
// the lines that explain one come before it registers.
func (q *askedQuestions) Write(p []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.open != nil {
		q.text = append(q.text, p...)
	}
	return len(p), nil
}

// start asks on a goroutine of its own, with what typed holds as its input:
// a question whose signal was taken never returns, and stays there until the
// test's cleanup.
func (q *askedQuestions) start(ask question, typed io.Reader) (answered <-chan string) {
	answers := make(chan string, 1)
	go func() {
		answer := ask(bufio.NewReader(typed), q)
		q.mu.Lock()
		if q.open != nil {
			q.faults = append(q.faults, "a question returned with its channel still registered")
		}
		q.mu.Unlock()
		answers <- answer
	}()
	return answers
}

// answer waits for the answer of the question under way.
func (q *askedQuestions) answer(t *testing.T, answered <-chan string) string {
	t.Helper()
	select {
	case a := <-answered:
		return a
	case s := <-q.exited:
		t.Fatalf("the question ended the process on %v, want its answer", s)
	case <-time.After(withinTheTest):
		t.Fatalf("no answer within %s", withinTheTest)
	}
	return ""
}

// beforeTheAnswer waits for what a question sends on events before it
// answers, and fails at once where the answer comes instead.
func beforeTheAnswer[T any](t *testing.T, events <-chan T, answered <-chan string, what string) (event T) {
	t.Helper()
	select {
	case event = <-events:
	case a := <-answered:
		t.Fatalf("the question answered %s, want %s", a, what)
	case <-time.After(withinTheTest):
		t.Fatalf("not within %s: %s", withinTheTest, what)
	}
	return event
}

// deliver puts sig in a question's channel as the signal package does, which
// drops a signal its receiver has no room for.
func deliver(t *testing.T, c chan<- os.Signal, sig os.Signal) {
	t.Helper()
	select {
	case c <- sig:
	default:
		t.Fatalf("the question's channel has no room for %v", sig)
	}
}

// goOn is a question whose default is yes, as init's last one, whose yes
// starts the bridge.
func goOn(in *bufio.Reader, out io.Writer) string {
	return fmt.Sprint(confirm(in, out, "Go on?", true))
}

// enterOnceLetGo is a standard input at which Enter is pressed once let is
// closed.
type enterOnceLetGo struct{ let chan struct{} }

func (e enterOnceLetGo) Read(p []byte) (int, error) {
	<-e.let
	return copy(p, "\n"), nil
}

// TestAQuestionThatTookASignalNeverAnswers: with the exit under way, the
// Enter that follows must not hand the caller a default, on which it would
// write a file or start a bridge.
func TestAQuestionThatTookASignalNeverAnswers(t *testing.T) {
	for _, c := range []struct {
		name string
		ask  question
	}{
		{"confirm with a default of yes", goOn},
		{"ask with a default", func(in *bufio.Reader, out io.Writer) string { return ask(in, out, "Name", "Home") }},
		{"promptLaunchMode", func(in *bufio.Reader, out io.Writer) string { return fmt.Sprintf("%+v", promptLaunchMode(in, out)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := standInForSignals(t)
			let := make(chan struct{})
			answered := q.start(c.ask, enterOnceLetGo{let})
			deliver(t, beforeTheAnswer(t, q.registered, answered, "its signals registered"), syscall.SIGINT)
			if s := beforeTheAnswer(t, q.exited, answered, "the exit on SIGINT"); s != syscall.SIGINT {
				t.Fatalf("the exit was on %v, want SIGINT", s)
			}
			close(let)
			select {
			case a := <-answered:
				t.Fatalf("the question answered %s while the exit was under way", a)
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

// TestASignalAsTheQuestionGivesItsChannelBackEndsTheProcess: one that comes
// between the end of the read and signal.Stop finds no goroutine to take it,
// and only the last look in the channel sees it.
func TestASignalAsTheQuestionGivesItsChannelBackEndsTheProcess(t *testing.T) {
	q := standInForSignals(t)
	q.onStop = func(c chan<- os.Signal) { c <- syscall.SIGTERM }
	answered := q.start(goOn, strings.NewReader("\n"))
	if s := beforeTheAnswer(t, q.exited, answered, "the exit on SIGTERM"); s != syscall.SIGTERM {
		t.Fatalf("the exit was on %v, want SIGTERM", s)
	}
}

// TestEveryQuestionIsAskedWithItsOwnSignals: each question of the menu and of
// init registers a channel before it prints, gives it back before it returns
// or the next one registers, and takes a line, an end of the input and a line
// cut by that end as it did before.
func TestEveryQuestionIsAskedWithItsOwnSignals(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	resetColorState(t)
	cfgPath := filepath.Join(t.TempDir(), "bridge.yaml")
	if err := os.WriteFile(cfgPath, []byte("libraryRoots: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := menuState{initialized: true, cfgPath: cfgPath, kind: packaging.KindNone, isAdmin: true}
	origState, origServe, origUninstall := menuStateNow, runServeForMenu, uninstallService
	t.Cleanup(func() { menuStateNow, runServeForMenu, uninstallService = origState, origServe, origUninstall })
	menuStateNow = func() menuState { return set }
	runServeForMenu = func(context.Context, serveOpts, io.Writer, io.Writer) int { return 0 }
	uninstallService = func() (string, error) {
		t.Error("the service was uninstalled on an answer that is no yes")
		return "", nil
	}
	standInForServiceChecks(t, &serviceCheck{}) // none is installed, so the wipe is offered
	action := func(act func(context.Context, *bufio.Reader, io.Writer, io.Writer, menuState) int, change func(*menuState)) question {
		s := set
		change(&s)
		return func(in *bufio.Reader, out io.Writer) string {
			return fmt.Sprint(act(context.Background(), in, out, io.Discard, s))
		}
	}

	for _, c := range []struct {
		name    string
		ask     question
		texts   []string          // what is printed, a question each
		answers map[string]string // by the input: "" is one that has ended
	}{
		{"ask with a default", func(in *bufio.Reader, out io.Writer) string { return ask(in, out, "Name", "Home") },
			[]string{"Name [Home]: "}, map[string]string{"Office\n": "Office", "\n": "Home", "": "Home", "Office": "Home"}},
		{"ask without one", func(in *bufio.Reader, out io.Writer) string { return ask(in, out, "Name", "") },
			[]string{"Name: "}, map[string]string{"Office\n": "Office", "": ""}},
		{"confirm with a default of yes", goOn,
			[]string{"Go on? [Y/n]: "}, map[string]string{"n\n": "false", "\n": "true", "": "true", "n": "true"}},
		{"confirm with a default of no", func(in *bufio.Reader, out io.Writer) string {
			return fmt.Sprint(confirm(in, out, "Go on?", false))
		}, []string{"Go on? [y/N]: "}, map[string]string{"Yes\n": "true", "\n": "false", "": "false", "y": "false"}},
		{"askLine", func(in *bufio.Reader, out io.Writer) string {
			line, err := askLine(in, out, "Folder")
			return fmt.Sprintf("%q %v", line, err)
		}, []string{"Folder: "}, map[string]string{" a \n": `"a" <nil>`, "": `"" EOF`, "a": `"a" EOF`}},
		{"promptLaunchMode", func(in *bufio.Reader, out io.Writer) string { return fmt.Sprintf("%+v", promptLaunchMode(in, out)) },
			[]string{"Choose [1]: ", "Choose [1]: "}, map[string]string{"x\n3\n": "{skipService:true useService:false spawnNow:false}"}},
		{"the menu's choice", func(in *bufio.Reader, out io.Writer) string {
			return fmt.Sprintf("%q", readMenuChoice(in, out, optionsFor(set)))
		}, []string{"\n  > "}, map[string]string{"q\n": "'Q'", "1\n": "'1'", "\n": `'\x00'`, "\x1b[A\n": `'\x00'`, "": "'Q'", "1": "'1'"}},
		{"the menu, back from an action", func(in *bufio.Reader, out io.Writer) string {
			return fmt.Sprint(menuLoop(context.Background(), in, out, io.Discard))
		}, []string{"\n  > ", "\n  Press Enter to return to the menu...", "\n  > "}, map[string]string{"1\n\nq\n": "0", "1\n": "0"}},
		{"an install as root", action(actInstallService, func(s *menuState) { s.isRoot = true }),
			[]string{"  > "}, map[string]string{"yes\n": "-1", "": "-1"}},
		{"the device's name", action(actPair, func(*menuState) {}),
			[]string{"  Device name (e.g. \"iPhone 15 Pro\"): "}, map[string]string{"\n": "-1", "": "-1"}},
		{"the service's uninstall", action(actUninstall, func(s *menuState) { s.kind = packaging.KindWindowsSCM }),
			[]string{"  Uninstall the background service (SCM)? [y/N] "}, map[string]string{"n\n": "1", "": "1"}},
		{"the wipe", action(actUninstall, func(*menuState) {}),
			[]string{"  Type WIPE to confirm: "}, map[string]string{"wipe\n": "-1", "": "-1"}},
	} {
		for typed, want := range c.answers {
			t.Run(fmt.Sprintf("%s, %q", c.name, typed), func(t *testing.T) {
				q := standInForSignals(t)
				if got := q.answer(t, q.start(c.ask, strings.NewReader(typed))); got != want {
					t.Errorf("answered %s, want %s", got, want)
				}
				if !slices.Equal(q.texts, c.texts) {
					t.Errorf("asked %q with its signals registered, want %q", q.texts, c.texts)
				}
			})
		}
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Errorf("the config after answers that wipe nothing: %v", err)
	}
}

// TestAQuestionWaitsForTheSignalThatEndedItsRead: a Ctrl-C at a Windows
// console can end the read with nothing in it before the signal comes. Then,
// and only then, a question waits for it.
func TestAQuestionWaitsForTheSignalThatEndedItsRead(t *testing.T) {
	t.Run("a signal within the wait ends the process", func(t *testing.T) {
		q := standInForSignals(t)
		q.wait = withinTheTest
		answered := q.start(goOn, strings.NewReader(""))
		sigs := beforeTheAnswer(t, q.registered, answered, "its signals registered")
		beforeTheAnswer(t, q.waited, answered, "its wait for a late signal")
		time.Sleep(50 * time.Millisecond)
		deliver(t, sigs, syscall.SIGINT)
		if s := beforeTheAnswer(t, q.exited, answered, "the exit on SIGINT"); s != syscall.SIGINT {
			t.Fatalf("the exit was on %v, want SIGINT", s)
		}
	})
	t.Run("without a wait it answers at once", func(t *testing.T) {
		q := standInForSignals(t)
		if got := q.answer(t, q.start(goOn, strings.NewReader(""))); got != "true" {
			t.Errorf("answered %s, want its default, true", got)
		}
	})
	t.Run("with no signal it answers after the wait", func(t *testing.T) {
		q := standInForSignals(t)
		q.wait = 50 * time.Millisecond
		asked := time.Now()
		if got := q.answer(t, q.start(goOn, strings.NewReader(""))); got != "true" {
			t.Errorf("answered %s, want its default, true", got)
		}
		if took := time.Since(asked); took < q.wait {
			t.Errorf("answered after %s, want the wait of %s first", took, q.wait)
		}
	})
	for typed, want := range map[string]string{"n\n": "false", "n": "true"} {
		t.Run(fmt.Sprintf("it does not wait once it has read %q", typed), func(t *testing.T) {
			q := standInForSignals(t)
			q.wait = time.Hour
			if got := q.answer(t, q.start(goOn, strings.NewReader(typed))); got != want {
				t.Errorf("answered %s, want %s", got, want)
			}
		})
	}
	for _, c := range []struct {
		goos     string
		terminal bool
		want     time.Duration
	}{{"windows", true, time.Second}, {"windows", false, 0}, {"linux", true, 0}, {"darwin", true, 0}} {
		if got := lateSignalWait(c.goos, c.terminal); got != c.want {
			t.Errorf("the wait on %s, with a terminal %t: %s, want %s", c.goos, c.terminal, got, c.want)
		}
	}
}
