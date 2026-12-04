package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// requireDirectorySync skips a test of a recheck's veto where no directory
// can be synced (Windows): no check over a VERIFIED is recorded there
// (TestBridgeBackupVerifySaysWhatARecheckFoundWhereItCannotBeRecorded).
func requireDirectorySync(t *testing.T) {
	t.Helper()
	if !fsutil.SyncsParentDir {
		t.Skip("no directory can be synced here, so no check over a VERIFIED is recorded")
	}
}

// flipBundleByte changes the last byte of the file name in the snapshot in
// dir.
func flipBundleByte(t *testing.T, dir, name string) {
	t.Helper()
	p := filepath.Join(dir, name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xFF
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// awaitHoldsLetGo waits until no hold given up in this process holds the
// backups folder at root, asked by that spelling (backup.StuckCheckHere,
// whose mark drops once all its hold held is let go), and until no snapshot
// there is owned, ending the run past a deadline (endTheRun): a test's
// cleanup that calls it runs before the cleanups that put back the seams the
// holder still running reads with no lock and remove its folders, and a
// t.Fatal would let those run (backlog B869).
func awaitHoldsLetGo(t *testing.T, root string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, held := backup.StuckCheckHere(root); !held {
			break
		}
		if time.Now().After(deadline) {
			endTheRun(t, "a hold given up was never let go")
		}
	}
	awaitVerificationsEnd(t, root)
}

// awaitMarked waits until a hold given up in this process holds the backups
// folder at root, and answers what it says.
func awaitMarked(t *testing.T, root string) backup.StuckCheck {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s, held := backup.StuckCheckHere(root); held {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatal("no hold given up holds the backups folder")
		}
	}
}

// parkChecks parks every verification's check on its thread from now on
// (the hook a check runs once its priority is lowered), with a deadline of
// 300 ms, so each is given up; the test's end lets them go and waits for
// every hold they left in the backups folder at root to end, before the
// seams are put back.
func parkChecks(t *testing.T, root string) func() {
	t.Helper()
	t.Cleanup(backup.SetVerifyDeadlineForTest(300 * time.Millisecond))
	out := make(chan struct{})
	t.Cleanup(backup.SetOnLowPriorityForTest(func() { <-out }))
	var once sync.Once
	release := func() { once.Do(func() { close(out) }) }
	t.Cleanup(func() {
		release()
		awaitHoldsLetGo(t, root)
	})
	return release
}

// TestBridgeBackupVerifySaysWhatARecheckFoundWhereItCannotBeRecorded checks
// that the CLI distinguishes the finding from the unchanged, vetoed record.
func TestBridgeBackupVerifySaysWhatARecheckFoundWhereItCannotBeRecorded(t *testing.T) {
	cfgPath, _, root := backupInstall(t)
	dir := verifiedInstallSnapshot(t, cfgPath)
	flipBundleByte(t, dir, backup.ManifestDBFileName)
	mpath := filepath.Join(dir, backup.ManifestFile)
	before, err := os.ReadFile(mpath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.SetSyncsParentDirForTest(false))
	t.Cleanup(func() { awaitHoldsLetGo(t, root) })
	var stdout, stderr bytes.Buffer
	code := backupCmd([]string{"--config", cfgPath, "--verify", dir}, &stdout, &stderr)
	out, errs := stdout.String(), stderr.String()
	if code != 1 {
		t.Errorf("bridge backup --verify = %d, want 1\n%s%s", code, out, errs)
	}
	found, record := strings.Index(out, "this check found:"), strings.Index(out, "its record reads now:")
	if found < 0 || record < found || !strings.Contains(out[found:record], "database: FAILED: hash-mismatch") ||
		!strings.Contains(out[record:], "database: INCOMPLETE: unsynced") {
		t.Errorf("the command did not say what its check found, and apart what the record reads:\n%s", out)
	}
	if !strings.Contains(errs, "what this check found was not recorded") || !strings.Contains(errs, "no directory can be synced") {
		t.Errorf("the command did not say the finding was not recorded, and why:\n%s", errs)
	}
	if after, err := os.ReadFile(mpath); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the record changed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, backup.VetoFileName)); err != nil {
		t.Errorf("the disproved record has no veto: %v", err)
	}
	entries, err := backup.List(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.DirName == filepath.Base(dir) && (e.Verdict.DatabaseState != backup.StateIncomplete || e.Verdict.FilesState != backup.StateIncomplete) {
			t.Errorf("a reader reads %s/%s, want the disproved record vetoed", e.Verdict.DatabaseState, e.Verdict.FilesState)
		}
	}
}

// TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads is backlog
// B653's fourth round's red for what bridge backup --verify says of a
// verification given up (the Claude API's Low on round 3, both reviews of the
// round's brief): never what the INCOMPLETE it was given up with would say,
// but how far its write went and what its record reads as read back, which
// every reader reads, and that its step still holds the snapshots. Given up
// over a PENDING, it wrote INCOMPLETE; over a FAILED, whose merge keeps the
// FAILED, its write found nothing to change and the record reads FAILED; and
// where its INCOMPLETE's write fails, its write failed, says why, and the
// record reads as before (the PENDING of a snapshot taken just now, with no
// owner to ask, which reads by its age). Its fifth round's red (Codex's P2 on
// round 4, the review of the round's brief): "it wrote nothing" only where no
// write began; a write whose rename landed before its sync did not answer did
// not finish, which says so, the record read back reading what it wrote; and
// a record not read back is said so, after how far the write went, and never
// printed, its read-back given up said as that since the sixth round. Red on
// the round before, which said "it wrote nothing" wherever what was found was
// not recorded.
//
// Once the check is given up, the write of its INCOMPLETE and the read of the
// record after it are each a step whose bound is a second from its start
// (laterBound), and windows-latest passed the write's: its rename was skipped,
// the command said its write did not finish, and the record read PENDING
// (backlog B910). So both steps are held at their gates (SetStepGateForTest),
// given up only where a case fires one, once its step has come where the case
// means it to be given up: the write once its rename has landed and the
// barrier after it does not answer, the read-back once it has parked on its
// own seam (SetReadBackFailureForTest), never by counting the manifest's
// reads. The command runs on a goroutine the test joins, each wait bounded,
// and an answer before the step a case holds fails the case, judged by what
// that goroutine noted of the step as the command returned (noteReached),
// never by the step's seam as it stands later; the check keeps its real
// deadline, so its record says deadline.
func TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wrote string
		reads backup.State
		why   backup.Reason
	}{
		{"over a PENDING", "it wrote its record, which reads:", backup.StateIncomplete, backup.ReasonDeadline},
		{"over a FAILED", "its write found nothing to change, and its record reads:", backup.StateFailed, backup.ReasonHash},
		{"whose INCOMPLETE is not written", "its write failed, and its record reads:", backup.StatePending, ""},
		{"whose write did not finish", "its write did not finish, and its record reads:", backup.StateIncomplete, backup.ReasonDeadline},
		{"whose record was not read back", "it wrote its record; its read-back was given up, so its record was not read", backup.StateIncomplete, backup.ReasonDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, _, root := backupInstall(t)
			cfg, resolved, err := loadCLIConfig(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			dir, err := backup.Snapshot(t.Context(), buildBackupSources(cfg, resolved))
			if err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "over a FAILED":
				// Both verdicts FAILED, so the record holds no VERIFIED.
				flipBundleByte(t, dir, backup.ManifestDBFileName)
				flipBundleByte(t, dir, "bridge.yaml")
				res, err := backup.VerifySnapshot(t.Context(), dir, backup.VerifyOptions{BackupsRoot: root})
				if err != nil || res.Record.DatabaseState != backup.StateFailed || res.Record.FilesState != backup.StateFailed {
					t.Fatalf("the check before: %v, %s/%s; want FAILED/FAILED recorded", err, res.Record.DatabaseState, res.Record.FilesState)
				}
			case "whose INCOMPLETE is not written":
				t.Cleanup(backup.SetVerdictWriteFailuresForTest(func(string) error { return errors.New("injected: the staging failed") }, nil, nil))
			}
			mpath := filepath.Join(dir, backup.ManifestFile)
			gate := gateGivenUpSteps(t, root, filepath.Base(dir))
			stalled := make(chan struct{})
			var letGo sync.Once
			// The barrier after the write's rename says the rename has landed;
			// in "whose write did not finish" it does not answer until the
			// test's end.
			landed := landedAt(t, func(path string) bool { return path == mpath }, tc.name == "whose write did not finish", stalled)
			// The read-back of "whose record was not read back" parks before
			// it reads anything, until the test's end.
			parked := make(chan struct{})
			if tc.name == "whose record was not read back" {
				var park sync.Once
				t.Cleanup(backup.SetReadBackFailureForTest(func(string) error {
					park.Do(func() { close(parked) })
					<-stalled
					return nil
				}))
			}
			parkChecks(t, root)
			// The step a case holds the verification at, its seam and its
			// gate, chosen before the command starts, so that its goroutine
			// notes that seam as the command returns; none where a case holds
			// no step.
			var (
				held               <-chan struct{}
				heldStep, heldWhat string
			)
			switch tc.name {
			case "whose write did not finish":
				held, heldStep, heldWhat = landed, stepOfIncomplete, "the write's rename"
			case "whose record was not read back":
				held, heldStep, heldWhat = parked, stepOfReadBack, "the read-back's park"
			}
			// Registered after parkChecks, so run before its wait for the
			// holds: the command is joined once the stalls and the gates are
			// let go, which runs first.
			ctx, cancel := context.WithCancel(context.Background())
			answered := make(chan struct{})
			drainLoopOnCleanup(t, cancel, answered, "bridge backup --verify")
			t.Cleanup(func() { letGo.Do(func() { close(stalled) }); gate.FireAll() })
			var stdout, stderr bytes.Buffer
			code := 0
			var heldAtAnswer atomic.Bool
			go func() {
				defer close(answered)
				defer noteReached(held, &heldAtAnswer)
				code = backupCmdContext(ctx, []string{"--config", cfgPath, "--verify", dir}, &stdout, &stderr)
			}()
			if held != nil {
				reachedBeforeTheAnswer(t, held, answered, &heldAtAnswer, "bridge backup --verify", heldWhat)
				gate.Fire(heldStep)
			}
			select {
			case <-answered:
			case <-time.After(time.Minute):
				t.Fatal("bridge backup --verify did not answer within a minute")
			}
			// Whichever the wait before the gate took, what the command's
			// goroutine noted as it answered says which came first.
			if held != nil && !heldAtAnswer.Load() {
				t.Fatalf("bridge backup --verify answered before %s, which came after it", heldWhat)
			}
			for _, step := range []string{stepOfReadRecord, stepOfIncomplete, stepOfReadBack} {
				select {
				case <-gate.Entered(step):
				default:
					t.Errorf("no gate held %s: it kept its own bound", step)
				}
			}
			out, errs := stdout.String(), stderr.String()
			if (tc.name == "over a PENDING" || tc.name == "whose record was not read back") && strings.Contains(out+errs, "cache stamp was skipped") {
				t.Errorf("the live recovery step skipped its cache stamp:\n%s%s", out, errs)
			}
			if code != 1 || !strings.Contains(errs, "the verification was given up, and its step still holds the snapshots until it ends") ||
				!strings.Contains(errs, backup.ErrCheckGivenUp.Error()) {
				t.Fatalf("bridge backup --verify = %d, want 1 and its verification given up\n%s%s", code, out, errs)
			}
			var whys []backup.Reason
			if tc.why != "" {
				whys = []backup.Reason{tc.why}
			}
			reads := "database: " + backup.StateWords(tc.reads, whys)
			at := strings.Index(out, tc.wrote)
			switch {
			case tc.name == "whose record was not read back":
				if at < 0 || strings.Contains(out, "database:") {
					t.Errorf("the command did not say %q alone, with no record printed:\n%s", tc.wrote, out)
				}
			case at < 0 || !strings.Contains(out[at:], reads):
				t.Errorf("the command did not say %q, then %q:\n%s", tc.wrote, reads, out)
			}
			if strings.Contains(out, "it wrote nothing") {
				t.Errorf("the command said it wrote nothing of a write that began:\n%s", out)
			}
			for _, never := range []string{"this check found", "was not recorded"} {
				if strings.Contains(out+errs, never) {
					t.Errorf("the command said %q of a verification given up:\n%s%s", never, out, errs)
				}
			}
			if tc.name == "whose INCOMPLETE is not written" && !strings.Contains(errs, "injected: the staging failed") {
				t.Errorf("the command did not say its write failed:\n%s", errs)
			}
			// What it says the record reads is what a reader reads, once the
			// rename of the record it says it wrote has landed: before the
			// answer, which follows the write's step, so nothing is waited for
			// here, the stalls and the checks' park still held.
			if tc.reads == backup.StateIncomplete {
				select {
				case <-landed:
				default:
					t.Fatalf("bridge backup --verify answered with no rename of its record landed:\n%s%s", out, errs)
				}
			}
			entries, err := backup.List(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.DirName != filepath.Base(dir) {
					continue
				}
				if got := backup.StateWords(e.Verdict.DatabaseState, e.Verdict.DatabaseReasons); got != backup.StateWords(tc.reads, whys) {
					t.Errorf("a reader reads database %s, want %s", got, backup.StateWords(tc.reads, whys))
				}
			}
		})
	}
}

// The steps of a verification given up, in the backup package's words, that
// TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads and
// TestTheTickerSaysWhatAGivenUpVerificationsRecordReads hold at their gates
// (gateGivenUpSteps), and that
// TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer holds, its
// verdict's write among them.
const (
	stepOfReadRecord = "its read of the snapshot's record"
	stepOfIncomplete = "its write of INCOMPLETE"
	stepOfReadBack   = "its read of the record after it"
	stepOfWrite      = "its verdict's write"
)

// gateGivenUpSteps holds at their gates (backup.SetStepGateForTest), on every
// hold on the backups folder at root of the snapshot named, or of any where
// snapshot is "", the steps a verification given up still runs: the read of
// its record before its check, whose bound, the deadline and half of
// StopWriteBound from the lock, leaves no check to give up once passed, and
// the write of its INCOMPLETE and the read of the record after it, a second
// each from its start (laterBound), which windows-latest passed (backlog B910,
// B1001). Each ends when it answers, given up only where a case fires its
// gate. The seam is put back at the test's end, after parkChecks' wait for
// the holds, which is registered after it.
func gateGivenUpSteps(t *testing.T, root, snapshot string) *backup.StepGate {
	t.Helper()
	gate, restore := backup.SetStepGateForTest(root, snapshot, stepOfReadRecord, stepOfIncomplete, stepOfReadBack)
	t.Cleanup(restore)
	return gate
}

// landedAt puts in place the barrier a verdict's write runs once its rename
// has landed (backup.SetSyncVerdictForTest), put back at the test's end, and
// answers a channel closed as a write of a record ours names first reaches
// it; where stall is set, that barrier then answers only once stalled closes.
func landedAt(t *testing.T, ours func(path string) bool, stall bool, stalled <-chan struct{}) <-chan struct{} {
	t.Helper()
	landed := make(chan struct{})
	var land sync.Once
	t.Cleanup(backup.SetSyncVerdictForTest(func(path string) error {
		if ours(path) {
			land.Do(func() { close(landed) })
			if stall {
				<-stalled
			}
		}
		return fsutil.SyncParentDir(path)
	}))
	return landed
}

// reachedBeforeTheAnswer waits until reached closes, the step a case holds a
// verification at reached, or the command answers, and fails the test where
// the command answered before that step, or where neither comes within a
// minute. Where the step comes with no answer it returns at once: the command
// answers only once the case fires the step's gate, after this returns.
// Wherever the command has answered as it looks, whichever it saw first, it
// reads what the command's goroutine noted as the command returned
// (reachedAtAnswer, by noteReached), never reached as it stands then: a step
// that a worker the verification abandoned reaches after the answer reads as
// reached to a look that comes later, and with both closed a select takes
// either. who names the command that answered, in the failure's words:
// bridge backup --verify.
func reachedBeforeTheAnswer(t testing.TB, reached, answered <-chan struct{}, reachedAtAnswer *atomic.Bool, who, what string) {
	t.Helper()
	select {
	case <-reached:
	case <-answered:
	case <-time.After(time.Minute):
		t.Fatalf("%s did not come within a minute", what)
	}
	if closedNow(answered) && !reachedAtAnswer.Load() {
		t.Fatalf("%s answered before %s", who, what)
	}
}

// noteReached records in reachedAtAnswer whether reached has closed. The
// command's goroutine defers it after the close of its answer, so it runs as
// backupCmdContext returns, before the answer closes, and
// reachedBeforeTheAnswer reads what it noted once the answer is in; the
// ticker's stderr runs it before its answer's line reaches the buffer.
func noteReached(reached <-chan struct{}, reachedAtAnswer *atomic.Bool) {
	reachedAtAnswer.Store(closedNow(reached))
}

// TestReachedBeforeTheAnswerJudgesTheStepAsItStoodAtTheAnswer pins the order
// reachedBeforeTheAnswer judges by what the command's goroutine noted as it
// answered (noteReached): an answer before the step fails the case even where
// the step has come since, as one a worker the verification abandoned reaches
// after the answer, and so does an answer with no step; a step before the
// answer passes, and a step with no answer, the command held at that step's
// gate, returns at once, waiting for no answer, which comes only once the case
// fires the gate. Each case makes its events in turn before the helper looks,
// the answer as the command's goroutine makes it. Red on the helper that read
// the step again once the answer was in, which passed an answer before a step
// that had come by its look.
func TestReachedBeforeTheAnswerJudgesTheStepAsItStoodAtTheAnswer(t *testing.T) {
	const answeredFirst = "bridge backup --verify answered before the step"
	for _, tc := range []struct {
		name string
		// events are made in turn: "step" closes the step's seam, and
		// "answer" notes it and closes the answer, as the command's goroutine
		// does.
		events []string
		fatal  string
	}{
		{"the step, then the answer", []string{"step", "answer"}, ""},
		{"the step, with no answer", []string{"step"}, ""},
		{"the answer, then the step", []string{"answer", "step"}, answeredFirst},
		{"the answer, with no step", []string{"answer"}, answeredFirst},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached, answered := make(chan struct{}), make(chan struct{})
			var reachedAtAnswer atomic.Bool
			for _, event := range tc.events {
				switch event {
				case "step":
					close(reached)
				case "answer":
					noteReached(reached, &reachedAtAnswer)
					close(answered)
				}
			}
			rec := &fatalRecorder{TB: t}
			ended := make(chan struct{})
			go func() { // rec's Fatalf ends the goroutine calling it
				defer close(ended)
				reachedBeforeTheAnswer(rec, reached, answered, &reachedAtAnswer, "bridge backup --verify", "the step")
			}()
			// Nothing holds it: it ends by itself, at rec's Goexit or its return.
			drainLoopOnCleanup(t, func() {}, ended, "reachedBeforeTheAnswer")
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				t.Fatal("reachedBeforeTheAnswer did not return within 10s")
			}
			if rec.fatal != tc.fatal {
				t.Errorf("reachedBeforeTheAnswer failed the case with %q, want %q", rec.fatal, tc.fatal)
			}
		})
	}
}

// fatalRecorder is a testing.TB whose Fatalf records the message and ends the
// goroutine calling it, as FailNow would, without failing the test that holds
// it.
type fatalRecorder struct {
	testing.TB
	fatal string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// TestTheTickerSaysWhatAGivenUpVerificationsRecordReads: the ticker's report
// of a verification given up (backlog B653's fourth round, as bridge
// backup's) says how far its write went and what its record reads as read
// back, and that its step still holds the snapshots: over the PENDING of the
// snapshot its pass took, it wrote INCOMPLETE; where that write fails, its
// write failed, says why, and the record reads PENDING, its owner, the pass's
// own capture, holding it still; and where its rename landed before its sync
// did not answer, its write did not finish, and the record reads what it
// wrote (the fifth round). A record over a FAILED is not one a pass
// verifies. Red on the round before, which said "it wrote nothing" wherever
// what was found was not recorded.
//
// Its steps after the check's give-up, and the read of the record before the
// check, are held at their gates as bridge backup --verify's case holds its
// own (gateGivenUpSteps): windows-latest failed this case twice (backlog
// B1001), the second time with its write given up by its bound, its rename
// skipped and the record read PENDING. The write's gate is fired only where
// "whose write did not finish" means it given up, once its rename has landed
// on the record of the snapshot the pass makes under root and the barrier
// after it stalls; and an answer before that fails the case, judged last,
// once every gate is checked, by what the ticker's stderr noted as the pass
// wrote its line of the verification given up (verdictWriter), never at the
// ticker's end, which comes later.
func TestTheTickerSaysWhatAGivenUpVerificationsRecordReads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wrote string
	}{
		{"over a PENDING", "it wrote its record, which reads database INCOMPLETE: deadline, files INCOMPLETE: deadline"},
		{"whose INCOMPLETE is not written", "its write failed, and its record reads database PENDING, files PENDING"},
		{"whose write did not finish", "its write did not finish, and its record reads database INCOMPLETE: deadline, files INCOMPLETE: deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dataDir, root := backupInstall(t)
			src := backup.Sources{DataDir: dataDir, ManifestDB: manifest.DefaultDBPath(dataDir)}
			if tc.name == "whose INCOMPLETE is not written" {
				t.Cleanup(backup.SetVerdictWriteFailuresForTest(func(string) error { return errors.New("injected: the staging failed") }, nil, nil))
			}
			// The pass makes the only snapshot, so the gates hold any.
			gate := gateGivenUpSteps(t, root, "")
			stalled := make(chan struct{})
			var letGo sync.Once
			landed := landedAt(t, func(path string) bool {
				return filepath.Base(path) == backup.ManifestFile && filepath.Dir(filepath.Dir(path)) == root
			}, tc.name == "whose write did not finish", stalled)
			releaseChecks := parkChecks(t, root)
			// Registered after parkChecks, so run before its wait for the holds.
			t.Cleanup(func() { letGo.Do(func() { close(stalled) }) })
			var held <-chan struct{}
			if tc.name == "whose write did not finish" {
				held = landed
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			// Every gate fires before the ticker is joined, on a failure too.
			drainLoopOnCleanup(t, func() { letGo.Do(func() { close(stalled) }); gate.FireAll(); releaseChecks(); cancel() }, done, "the backup ticker")
			var stdout safeBuffer
			stderr := &verdictWriter{held: held, answered: make(chan struct{})}
			go func() {
				defer close(done)
				runBackupTicker(ctx, src, func() int { return 7 }, staticInterval(24*time.Hour), nil, &stdout, stderr, &sweepStatus[struct{}]{})
			}()
			if held != nil {
				// Whichever comes first: the barrier fires the write's gate. The
				// arm taken judges nothing: the order is judged last, by what was
				// noted at the verdict, once the gates are checked.
				select {
				case <-held:
					gate.Fire(stepOfIncomplete)
				case <-stderr.answered:
				case <-time.After(time.Minute):
					t.Fatalf("the write's rename did not come within a minute\nstdout %s\nstderr %s", stdout.String(), stderr.String())
				}
			}
			select {
			case <-stderr.answered:
			case <-time.After(time.Minute):
				t.Fatalf("the pass never said its verification was given up\nstdout %s\nstderr %s", stdout.String(), stderr.String())
			}
			for _, step := range []string{stepOfReadRecord, stepOfIncomplete, stepOfReadBack} {
				select {
				case <-gate.Entered(step):
				default:
					t.Errorf("no gate held %s: it kept its own bound", step)
				}
			}
			if held != nil && !stderr.heldAtAnswer.Load() {
				t.Fatalf("the backup ticker answered before the write's rename:\n%s", stderr.String())
			}
			errs := stderr.String()
			if !strings.Contains(errs, "its step still holds the snapshots until it ends; "+tc.wrote) {
				t.Errorf("the pass did not say %q:\n%s", tc.wrote, errs)
			}
			if tc.name == "over a PENDING" && strings.Contains(errs, "cache stamp was skipped") {
				t.Errorf("the live recovery step skipped its cache stamp:\n%s", errs)
			}
			if tc.name == "whose INCOMPLETE is not written" && !strings.Contains(errs, "injected: the staging failed") {
				t.Errorf("the pass did not say its write failed:\n%s", errs)
			}
		})
	}
}

// verdictWriter is the ticker's stderr in
// TestTheTickerSaysWhatAGivenUpVerificationsRecordReads: the first write of
// the pass's line of a verification given up notes whether held, the step
// its case holds the pass at, has come (noteReached), before the line reaches
// the buffer, then closes answered, so the case judges the order at the
// verdict, never at the ticker's end, which a write the pass abandoned can
// reach the barrier before.
type verdictWriter struct {
	safeBuffer
	held         <-chan struct{}
	heldAtAnswer atomic.Bool
	answered     chan struct{}
	once         sync.Once
}

func (w *verdictWriter) Write(p []byte) (int, error) {
	verdict := false
	if bytes.Contains(p, []byte("was given up, and its step still holds the snapshots until it ends")) {
		w.once.Do(func() { verdict = true; noteReached(w.held, &w.heldAtAnswer) })
	}
	n, err := w.safeBuffer.Write(p)
	if verdict {
		close(w.answered)
	}
	return n, err
}

// TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer is backlog
// B653's fourth round's case for the doctor beside a step that hangs under
// the backups folder's lock (Claude's Medium on round 3, both reviews of the
// round's brief): a verification whose verdict's write hangs is given up and
// marks the folder, and with every read of the folder stalled too (its
// listing, the resolution of its links, the lock's probe), the doctor's
// backups lines, which both doctors take, answer within their bound:
// backup-check names the snapshot and its step from this process's mark,
// which asks no filesystem, and backup-newest says the folder did not answer.
// Red on the round before, whose doctor listed the folder first, with no
// bound, beside a write that was never given up.
//
// Backlog B1148: CI's test (macos-latest) job gave this verification up at
// its check, not at its verdict's write: on a loaded runner the check, on
// its thread of the lowest priority, outlasted its grace, and the INCOMPLETE
// written after it reached the write's stall in its place. The check's grace
// now lasts until the case's end, and the read of the record, the write and
// the read-back are held at their gates, so that the write alone can be given
// up, fired at its gate once it has reached its staging.
func TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer(t *testing.T) {
	cfgPath, dataDir, root := backupInstall(t)
	cfg, _, err := loadCLIConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := backup.CaptureSnapshot(t.Context(), backup.Sources{DataDir: dataDir, ManifestDB: manifest.DefaultDBPath(dataDir)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.SetVerifyDeadlineForTest(300 * time.Millisecond))
	entered, out := make(chan struct{}), make(chan struct{})
	var enter, letGo sync.Once
	t.Cleanup(backup.SetVerdictWriteFailuresForTest(func(d string) error {
		if d == c.Dir {
			enter.Do(func() { close(entered) })
			<-out
		}
		return nil
	}, nil, nil))
	// Put back after the drain's join: the write is given up at its gate
	// alone, and the check's grace lasts until the release (backlog B1148).
	gate, restoreGate := backup.SetStepGateForTest(root, filepath.Base(c.Dir), stepOfReadRecord, stepOfWrite, stepOfReadBack)
	t.Cleanup(restoreGate)
	checked := make(chan struct{})
	t.Cleanup(backup.SetCheckGraceForTest(func(d string) <-chan struct{} {
		if d != c.Dir {
			return nil
		}
		return checked
	}))
	callerDone := make(chan struct{})
	release := func() {
		letGo.Do(func() { close(out); close(checked); gate.FireAll() })
		waitClosed(t, callerDone, "finish capture")
		awaitHoldsLetGo(t, root)
	}
	drainLoopOnCleanup(t, release, callerDone, "finish capture")
	done := make(chan backup.Result, 1)
	var atAnswer atomic.Bool
	go func() {
		defer close(callerDone)
		res := backup.FinishCapture(context.Background(), c, nil, backup.VerifyOptions{})
		noteReached(entered, &atAnswer)
		done <- res
	}()
	select {
	case <-entered:
	case <-callerDone:
	case <-time.After(time.Minute):
		t.Fatal("the verdict's write never reached its staging")
	}
	if closedNow(callerDone) && !atAnswer.Load() {
		t.Fatalf("the verification answered %v before its verdict's write was held", (<-done).VerifyErr)
	}
	for _, step := range []string{stepOfReadRecord, stepOfWrite} {
		select {
		case <-gate.Entered(step):
		default:
			t.Errorf("no gate held %s: it kept its own bound", step)
		}
	}
	gate.Fire(stepOfWrite)
	select {
	case res := <-done:
		if !atAnswer.Load() {
			t.Fatalf("the verification answered %v before its verdict's write was held, which came after it", res.VerifyErr)
		}
		if !errors.Is(res.VerifyErr, backup.ErrCheckGivenUp) || !strings.Contains(res.VerifyErr.Error(), "its verdict's write") {
			t.Fatalf("the verification answered %v, want it given up at its verdict's write", res.VerifyErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the verification whose write hangs was never given up")
	}
	select {
	case <-gate.Entered(stepOfReadBack):
	default:
		t.Errorf("no gate held %s: it kept its own bound", stepOfReadBack)
	}
	awaitMarked(t, root)
	// The folder stops answering: every read of it waits until the test's end.
	stalled := make(chan struct{})
	stall := func() error { <-stalled; return errors.New("stalled") }
	t.Cleanup(backup.SetReadDirForTest(func(string) ([]os.DirEntry, error) { return nil, stall() }))
	t.Cleanup(backup.SetMetadataForTest(func(string) (string, error) { return "", stall() }, func(string) (os.FileInfo, error) { return nil, stall() }))
	t.Cleanup(backup.SetOpenProbeForTest(func(string) (*os.File, error) { return nil, stall() }))
	prevBound, prevEnd := doctorBackupsBound, onDoctorBackupsReadEnd
	readEnded := make(chan struct{})
	doctorBackupsBound, onDoctorBackupsReadEnd = 300*time.Millisecond, func() { close(readEnded) }
	t.Cleanup(func() { doctorBackupsBound, onDoctorBackupsReadEnd = prevBound, prevEnd })
	doctorDone := make(chan struct{})
	// Registered last, so run first: the folder answers again, the doctor's
	// read left on it ends, and the write is let go and its hold has ended,
	// before a stand-in is put back.
	t.Cleanup(func() {
		close(stalled)
		waitClosed(t, doctorDone, "backup doctor")
		select {
		case <-readEnded:
		case <-time.After(30 * time.Second):
			t.Error("the doctor's read of the backups folder never ended")
		}
		release()
	})
	asked := time.Now()
	answered := make(chan []doctor.Check, 1)
	go func() { defer close(doctorDone); answered <- doctorBackups(cfg)(context.Background()) }()
	var lines []doctor.Check
	select {
	case lines = <-answered:
	case <-time.After(doctorBackupsBound + 10*time.Second):
		t.Fatal("the doctor's backups lines did not answer while the folder did not")
	}
	if took := time.Since(asked); took > doctorBackupsBound+2*time.Second {
		t.Errorf("the doctor's backups lines took %v; their bound is %v", took, doctorBackupsBound)
	}
	var check, newest doctor.Check
	for _, l := range lines {
		switch l.Name {
		case "backup-check":
			check = l
		case "backup-newest":
			newest = l
		}
	}
	if check.Status != doctor.Warn || !strings.Contains(check.Summary, filepath.Base(c.Dir)) || !strings.Contains(check.Summary, "its verdict's write") {
		t.Errorf("backup-check = %+v; want a warn naming %s and its step", check, filepath.Base(c.Dir))
	}
	if !strings.Contains(newest.Summary, "did not answer") {
		t.Errorf("backup-newest = %+v; want it saying the folder did not answer", newest)
	}
}

// TestTheReportersKeepARecordedRecoveryAndItsCacheWarning separates the
// durable record from the console's possibly stale cached reading.
func TestTheReportersKeepARecordedRecoveryAndItsCacheWarning(t *testing.T) {
	v := backup.VerifyResult{
		Write: backup.WriteRecorded, Recorded: true, RecordRead: true,
		Record: backup.Verification{
			DatabaseState: backup.StateIncomplete, DatabaseReasons: []backup.Reason{backup.ReasonDeadline},
			FilesState: backup.StateIncomplete, FilesReasons: []backup.Reason{backup.ReasonDeadline},
		},
	}
	warning := "the cache stamp was skipped after give-up; the console may retain its cached reading until its cache expires or the backups folder changes"
	err := errors.Join(backup.ErrCheckGivenUp, errors.New(warning))
	var out, errs bytes.Buffer
	if reportVerdict(&out, &errs, "", v, err) {
		t.Error("a given-up recovery passed")
	}
	cli := out.String() + errs.String()
	out.Reset()
	errs.Reset()
	reportTickerVerdict(context.Background(), &out, &errs, "startup", backup.Result{Dir: "snapshot", Verify: v, VerifyErr: err})
	for _, words := range []string{cli, out.String() + errs.String()} {
		if !strings.Contains(words, "it wrote its record") || !strings.Contains(words, warning) ||
			strings.Contains(words, "not known to survive a crash") || strings.Contains(words, "not recorded") {
			t.Errorf("recorded recovery or cache warning lost: %s", words)
		}
	}
}
