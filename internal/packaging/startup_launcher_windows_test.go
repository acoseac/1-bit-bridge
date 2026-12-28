//go:build windows

package packaging

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestTheStartupLauncherStartsABridgeInAFolderBeyondASCII (backlog B1833) has
// cmd.exe run the launcher as a sign-in does, in a console on code page 437,
// for a program, a settings file and a log in a folder whose name holds letters
// that page has at other bytes and letters it does not have. The program, a
// copy of this test binary (TestMain), is started with the path of its settings
// byte for byte, and its log is opened in that folder. Without the launcher's
// second line cmd.exe misreads all three paths and starts nothing.
func TestTheStartupLauncherStartsABridgeInAFolderBeyondASCII(t *testing.T) {
	base := t.TempDir()
	home, launchers := filepath.Join(base, "Jürgen Ž 音"), filepath.Join(base, "startup")
	p := Params{
		BinaryPath: filepath.Join(home, "bridge.exe"),
		ConfigPath: filepath.Join(home, "bridge.yaml"),
		LogPath:    filepath.Join(home, "bridge.log"),
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := render("startup.cmd.tmpl", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		path string
		body []byte
	}{{p.BinaryPath, program}, {filepath.Join(launchers, "autostart-test.cmd"), launcher}} {
		if err := os.Mkdir(filepath.Dir(f.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, f.body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// cmd.exe writes to a file, not to a pipe, which the program it starts
	// would hold open.
	said, err := os.Create(filepath.Join(launchers, "said.txt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { said.Close() })

	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(launchers, "launched")
	cmd := exec.Command(filepath.Join(system, "cmd.exe"))
	cmd.Dir = launchers
	cmd.Stdout, cmd.Stderr = said, said
	// cmd.exe looks for a file given by its name alone in its own folder only
	// where this variable is not set.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(name, "NoDefaultCurrentDirectoryInExePath")
	}), launchedMarkerEnv+"="+marker)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// As it stands: Go's own quoting writes quotes cmd.exe does not read.
		CmdLine: `cmd.exe /d /c "chcp 437 >nul && call autostart-test.cmd"`,
		// A code page is a console's, and this process may have none.
		CreationFlags: windows.CREATE_NEW_CONSOLE,
		HideWindow:    true,
	}
	job := startInJob(t, cmd)

	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		// In this order: a run that has ended has written its marker.
		left := job.active(t)
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if left == 0 || time.Now().After(deadline) {
			words, _ := os.ReadFile(said.Name())
			log, _ := os.ReadFile(p.LogPath)
			t.Fatalf("the launcher started no program that wrote its marker, with %d processes left; cmd.exe said %q, and the log %q",
				left, words, log)
		}
	}
	if !job.emptyWithin(t, time.Minute) {
		t.Error("cmd.exe, or the program it started, still runs a minute after the program wrote its marker")
	}

	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if want := "serve\n--config\n" + p.ConfigPath; string(got) != want {
		t.Errorf("the launcher started the program with %q, want %q", got, want)
	}
	if info, err := os.Stat(p.LogPath); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the launcher opened no log at %s: %v", p.LogPath, err)
	}
}

// launcherJob is a Windows job object: the process put in it and every one
// that process starts, all of which end once the job is closed.
//
// The last two fields are what x/sys takes the address of as a number, which a
// goroutine's stack can move away from. A job is on the heap, since the test's
// cleanup holds it.
type launcherJob struct {
	handle     windows.Handle
	limits     windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	accounting struct { // JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, which x/sys does not have
		times                                 [4]int64
		pageFaults, total, active, terminated uint32
	}
}

// startInJob starts cmd in a job of its own, suspended until it is in the job,
// so that nothing it starts can be outside it. The job ends with the test,
// whatever came of it, and before the folders the test made earlier go.
func startInJob(t *testing.T, cmd *exec.Cmd) *launcherJob {
	t.Helper()
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("make a job: %v", err)
	}
	j := &launcherJob{handle: handle}
	t.Cleanup(func() { j.end(t, cmd) })
	j.limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(j.handle, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&j.limits)), uint32(unsafe.Sizeof(j.limits))); err != nil {
		t.Fatalf("have the job end its processes once it is closed: %v", err)
	}

	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		t.Fatalf("start cmd.exe: %v", err)
	}
	var refused error
	err = cmd.Process.WithHandle(func(process uintptr) {
		refused = windows.AssignProcessToJobObject(j.handle, windows.Handle(process))
	})
	if err = errors.Join(err, refused); err != nil {
		_ = cmd.Process.Kill() // in no job, so the job's end does not end it
		t.Fatalf("put cmd.exe in the job: %v", err)
	}
	if err := resumeProcess(uint32(cmd.Process.Pid)); err != nil {
		t.Fatalf("let cmd.exe run: %v", err)
	}
	return j
}

// active is how many processes of the job have not ended.
func (j *launcherJob) active(t *testing.T) uint32 {
	t.Helper()
	if err := windows.QueryInformationJobObject(j.handle, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&j.accounting)), uint32(unsafe.Sizeof(j.accounting)), nil); err != nil {
		t.Fatalf("ask the job for its processes: %v", err)
	}
	return j.accounting.active
}

// emptyWithin waits until every process of the job has ended, for bound at
// most, and reports whether they have.
func (j *launcherJob) emptyWithin(t *testing.T, bound time.Duration) bool {
	t.Helper()
	for deadline := time.Now().Add(bound); j.active(t) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// end ends what still runs of the job, waits until it has ended, so that no
// process holds a file of the test's folders, and closes the job. cmd is then
// waited for last: it has ended by now, or never started.
func (j *launcherJob) end(t *testing.T, cmd *exec.Cmd) {
	defer func() {
		if err := windows.CloseHandle(j.handle); err != nil {
			t.Errorf("close the job: %v", err)
		}
		if cmd.Process != nil {
			_ = cmd.Wait()
		}
	}()
	if err := windows.TerminateJobObject(j.handle, 1); err != nil {
		t.Errorf("end the job's processes: %v", err)
	}
	if !j.emptyWithin(t, time.Minute) {
		t.Error("a process of the job still runs a minute after it was ended")
	}
}

// resumeProcess lets a process started suspended run. Its threads are found by
// their owner: os/exec closes the handle of the first as it starts the process.
func resumeProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	resumed := false
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if err != nil {
			return err
		}
		resumed = true
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return err
	}
	if !resumed {
		return errors.New("the process has no thread")
	}
	return nil
}
