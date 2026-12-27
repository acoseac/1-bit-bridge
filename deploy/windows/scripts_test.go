// Package windowsscripts tests the scripts beside it that set up and update
// the bridge on a Windows host and rotate its certificate. The real scripts
// run under PowerShell 7 in a throwaway install folder, both ways
// deploy/README.md gives to run one: from a file, and read through a pipe.
// Stand-ins for git, go and bridge.exe (this test binary under those names)
// and for the commands that touch a scheduled task or a process note each
// call in order, so a case can also say what must not run after a step that
// failed. No real task, process or repository is reached.
package windowsscripts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/standintest"
)

const (
	setupScript  = "setup-bridge-windows.ps1"
	updateScript = "update-bridge-windows.ps1"
	rotateScript = "rotate-cert-windows.ps1"

	asFile      = "as a file"
	throughPipe = "through a pipe"
	cutOff      = "cut off in a pipe"

	version    = "v9.8.7-3-gabc1234" // what git says it checked out
	oldProgram = "the program from before\n"
	newProgram = "the program just built\n"

	// pairAgain is in the one note that asks for every device again.
	pairAgain = "re-pair every iOS device"
)

// prelude defines the commands that would reach a scheduled task or a
// process, as functions that note their call instead. They are a module's, as
// the real scheduled-task commands are, and a function comes before a command
// of the same name. The start notes a new program that is not in place yet. A
// case whose move must fail has the new program gone by then, or, on Windows,
// the old one held as a process that has not ended holds it.
const prelude = `
New-Module -Name StandIns -ScriptBlock {
  $running = $true
  $held = $null

  function Write-Step([string]$step) {
    Add-Content -LiteralPath (Join-Path $env:SCRIPTTEST_NOTES 'calls') -Value $step
  }

  function Test-Fails([string]$step) { ",$env:SCRIPTTEST_FAIL" -like "*,$step=*" }

  function Stop-ScheduledTask {
    [CmdletBinding()] param([string]$TaskName)
    Write-Step 'Stop-ScheduledTask'
    $exe = Join-Path $env:BRIDGE_ROOT 'bin' 'bridge.exe'
    if ((Test-Fails 'move') -and $IsWindows) {
      $script:held = [System.IO.File]::Open($exe, 'Open', 'Read', 'None')
    } elseif (Test-Fails 'move') {
      Remove-Item -LiteralPath "$exe.new" -ErrorAction SilentlyContinue
    }
  }

  function Start-ScheduledTask {
    [CmdletBinding()] param([string]$TaskName)
    $early = Test-Path (Join-Path $env:BRIDGE_ROOT 'bin' 'bridge.exe.new')
    Write-Step ('Start-ScheduledTask' + $(if ($early) { ' before the move' }))
    if ($script:held) { $script:held.Dispose() }
    $script:running = -not (Test-Fails 'bridge')
    if (Test-Fails 'Start-ScheduledTask') { Write-Error 'The system cannot find the file specified.' }
  }

  function Get-ScheduledTaskInfo {
    [CmdletBinding()] param([string]$TaskName)
    [pscustomobject]@{ LastRunTime = Get-Date; LastTaskResult = 1 }
  }

  function Get-Process {
    [CmdletBinding()] param([string]$Name)
    Write-Step 'Get-Process'
    if ($script:running) { [pscustomobject]@{ Id = 4242; ProcessName = $Name; StartTime = Get-Date } }
  }

  function Stop-Process {
    [CmdletBinding()] param([Parameter(ValueFromPipeline)]$InputObject, [switch]$Force)
    process {
      Write-Step 'Stop-Process'
      $script:running = $false
    }
  }

  function Start-Sleep { [CmdletBinding()] param([int]$Seconds) }
} | Import-Module

`

// shared is the folder of what the cases share: the stand-ins, the bridge
// built for the settings check, and PowerShell's caches.
var shared string

// TestMain answers as git, go or bridge.exe where this binary was started
// under one of those names, and runs the tests otherwise.
func TestMain(m *testing.M) {
	switch tool := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe"); tool {
	case "git", "go", "bridge":
		os.Exit(standIn(tool, os.Args[1:]))
	}
	dir, err := os.MkdirTemp("", "windows-scripts-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	shared = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// standIn notes the step a script asked tool for, leaves what that step
// leaves, and ends with the exit code the case gives it. A step told to fail
// leaves a believable result too, so nothing but a look at its exit code can
// stop the script.
func standIn(tool string, args []string) int {
	if args[0] == "-C" {
		args = args[2:]
	}
	step := tool + " " + args[0]
	if step == "bridge cert" {
		step += " " + args[1]
	}
	notes := os.Getenv("SCRIPTTEST_NOTES")
	err := note(filepath.Join(notes, "calls"), step+"\n")
	code := failure(step)
	switch step {
	case "git clone":
		err = errors.Join(err, os.MkdirAll(filepath.Join(args[len(args)-1], ".git"), 0o755))
	case "git rev-parse", "git describe":
		fmt.Println(version)
	case "go build":
		if program := os.Getenv("SCRIPTTEST_PROGRAM"); program != "" {
			err = errors.Join(err, place(program, flagValue(args, "-o")))
		}
	case "bridge init":
		dir := flagValue(args, "-dir")
		text := configText(flagValue(args, "-library"), dir) + "libraryName: home-pc\n"
		err = errors.Join(err, os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "bridge.yaml"), []byte(text), 0o600))
	case "bridge serve":
		path := flagValue(args, "--config")
		text, readErr := os.ReadFile(path)
		err = errors.Join(err, readErr, note(filepath.Join(notes, "asked"), path+"\n"+string(text)))
		if checker := os.Getenv("SCRIPTTEST_CHECKER"); checker != "" && code == 0 {
			cmd := exec.Command(checker, args...)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			_ = cmd.Run()
			code = cmd.ProcessState.ExitCode()
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "stand-in:", err)
		return 99
	}
	if code != 0 {
		fmt.Fprintln(os.Stderr, standInReason)
	}
	return code
}

// standInReason is what a step told to fail says of itself. It names no step:
// that is the script's to do.
const standInReason = "the stand-in was told to fail"

// failure is the exit code the case gives step, 0 where the step works.
func failure(step string) int {
	for _, f := range strings.Split(os.Getenv("SCRIPTTEST_FAIL"), ",") {
		if name, code, ok := strings.Cut(f, "="); ok && name == step {
			n, _ := strconv.Atoi(code)
			return n
		}
	}
	return 0
}

// flagValue is the argument after name, "" where there is none.
func flagValue(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// note adds text to the file at path.
func note(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

// place puts the program at src where dst names, over what is there. It is a
// link where it can be; Windows keeps every link of a program that runs, so
// there it is a copy.
func place(src, dst string) error {
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if runtime.GOOS != "windows" && os.Link(src, dst) == nil {
		return nil
	}
	text, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	syscall.ForkLock.RLock() // no child may inherit the file while it is open for writing
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(dst, text, 0o755)
}

// configText is the start of bridge.yaml as `bridge init` and the bridge
// itself write it, four spaces a level. A case adds the rest.
func configText(library, dir string) string {
	return "libraryRoots:\n    - " + library + "\nlistenAddress: :7788\nadminAddress: 127.0.0.1:7789\ndataDir: " +
		filepath.Join(dir, "data") + "\nscanIntervalSec: 21600\n"
}

// box is one throwaway install.
type box struct {
	t       *testing.T
	root    string   // BRIDGE_ROOT
	library string   // the music folder
	notes   string   // what the stand-ins note
	env     []string // what the case sets
}

// newBox makes the folders of an install with nothing in it yet.
func newBox(t *testing.T) *box {
	t.Helper()
	base := t.TempDir()
	b := &box{t: t, root: filepath.Join(base, "root"), library: filepath.Join(base, "library"), notes: filepath.Join(base, "notes")}
	for _, dir := range []string{b.root, b.library, b.notes} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// installed is a box with an install in it: a clone, the program from before
// and a config whose own part is tail.
func installed(t *testing.T, tail string) *box {
	t.Helper()
	b := newBox(t)
	b.write(filepath.Join(b.root, "src", ".git", "HEAD"), "ref: refs/heads/main\n")
	b.write(b.program(), oldProgram)
	b.write(b.config(), b.text(tail))
	return b
}

func (b *box) program() string { return filepath.Join(b.root, "bin", "bridge.exe") }
func (b *box) config() string  { return filepath.Join(b.root, "data", "bridge.yaml") }

// text is a whole config of this box that ends in tail.
func (b *box) text(tail string) string {
	return configText(b.library, filepath.Join(b.root, "data")) + tail
}

func (b *box) write(path, text string) {
	b.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) read(path string) string {
	b.t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	return string(text)
}

// set adds KEY=value pairs to what the script and the stand-ins see.
func (b *box) set(env ...string) { b.env = append(b.env, env...) }

// checked has the settings check answered by a real bridge.
func (b *box) checked() *box {
	b.t.Helper()
	path, err := realBridge()
	if err != nil {
		b.t.Fatal(err)
	}
	b.set("SCRIPTTEST_CHECKER=" + path)
	return b
}

// realBridge builds the bridge these scripts would build, once, with the
// tests' own race setting so that both share the compiled packages.
var realBridge = sync.OnceValues(func() (string, error) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		return "", err
	}
	path := filepath.Join(shared, "checker"+exeSuffix())
	args := []string{"build", "-buildvcs=false", "-tags", "ts_omit_webclient,ts_omit_debugeventbus", "-o", path}
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		args = append(args, "-race")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, goTool, append(args, "github.com/acoseac/1-bit-bridge/cmd/bridge")...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("building the bridge that answers the settings check: %w\n%s", err, out)
	}
	return path, nil
})

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

var installOnce sync.Once

// standInBridge is the stand-in a script runs as bridge.exe, and the folder
// that comes first on PATH, with git and go in it.
func standInBridge(t *testing.T) (program, path string) {
	t.Helper()
	path, programs := filepath.Join(shared, "path"), filepath.Join(shared, "programs")
	installOnce.Do(func() {
		if err := errors.Join(os.Mkdir(path, 0o755), os.Mkdir(programs, 0o755)); err != nil {
			t.Fatal(err)
		}
		standintest.Install(t, path, "git", "go")
		standintest.Install(t, programs, "bridge")
	})
	return filepath.Join(programs, "bridge"+exeSuffix()), path
}

// powerShell is PowerShell 7. A host without it skips the case; a CI runner
// must have it.
func powerShell(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("pwsh")
	if err == nil {
		return path
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("no PowerShell 7 on this runner, so the Windows scripts would go untested: %v", err)
	}
	t.Skipf("the Windows scripts need PowerShell 7 to run: %v", err)
	return ""
}

// outcome is what a script did.
type outcome struct {
	exit           int
	stdout, stderr string
	errors         string   // the lines of stderr that are the script's own errors
	calls          []string // each step, in order
}

// run runs the script beside this file in the box, how one of asFile,
// throughPipe and cutOff, which loses the script from the end of its last block
// on.
func (b *box) run(script, how string) outcome {
	b.t.Helper()
	pwsh := powerShell(b.t)
	program, path := standInBridge(b.t)
	text := prelude + b.read(script)
	if how == cutOff {
		text = text[:strings.LastIndex(text, "}")]
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	if how != asFile {
		cmd = exec.CommandContext(ctx, pwsh, "-NoProfile", "-Command", "-")
		cmd.Stdin = strings.NewReader(text)
	} else {
		file := filepath.Join(b.notes, script)
		b.write(file, text)
		cmd = exec.CommandContext(ctx, pwsh, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", file)
	}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "BRIDGE_") { // the scripts' settings and the bridge's
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env,
		"PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BRIDGE_ROOT="+b.root,
		"BRIDGE_LIBRARY="+b.library,
		"SCRIPTTEST_NOTES="+b.notes,
		"SCRIPTTEST_PROGRAM="+program,
		"GORACE=atexit_sleep_ms=0",
		"POWERSHELL_TELEMETRY_OPTOUT=1",
		"POWERSHELL_UPDATECHECK=Off",
		"XDG_CACHE_HOME="+shared, "XDG_CONFIG_HOME="+shared, "XDG_DATA_HOME="+shared,
		"NO_COLOR=1")
	cmd.Env = append(cmd.Env, b.env...)
	cmd.Dir = b.notes
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		b.t.Fatalf("starting PowerShell: %v", err)
	}
	if ctx.Err() != nil {
		b.t.Fatalf("%s did not end: %v\nstdout:\n%s\nstderr:\n%s", script, ctx.Err(), &stdout, &stderr)
	}
	o := outcome{exit: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	for line := range strings.Lines(o.stderr) {
		if strings.HasPrefix(line, "ERROR: ") {
			o.errors += line
		}
	}
	if calls, err := os.ReadFile(filepath.Join(b.notes, "calls")); err == nil {
		o.calls = strings.Split(strings.TrimSpace(strings.ReplaceAll(string(calls), "\r\n", "\n")), "\n")
	}
	b.t.Cleanup(func() {
		if b.t.Failed() {
			b.t.Logf("%s %s: exit code %d\ncalls: %q\nstdout:\n%s\nstderr:\n%s", script, how, o.exit, o.calls, o.stdout, o.stderr)
		}
	})
	return o
}

// wantError checks what every failure has in common: exit code 1, an error
// that says each of says, and the calls the case expects, no other.
func (b *box) wantError(o outcome, calls []string, says ...string) {
	b.t.Helper()
	if o.exit != 1 {
		b.t.Errorf("exit code %d, want 1", o.exit)
	}
	for _, s := range says {
		if !strings.Contains(o.errors, s) {
			b.t.Errorf("the error does not say %q: %q", s, o.errors)
		}
	}
	b.wantCalls(o, calls)
}

func (b *box) wantCalls(o outcome, calls []string) {
	b.t.Helper()
	if !slices.Equal(o.calls, calls) {
		b.t.Errorf("calls %q\nwant  %q", o.calls, calls)
	}
}

// wantDone checks that setup ran to its end.
func (b *box) wantDone(o outcome) {
	b.t.Helper()
	if o.exit != 0 || o.errors != "" || !strings.Contains(o.stdout, "Done.") {
		b.t.Errorf("exit code %d, error %q: want setup done", o.exit, o.errors)
	}
}

// wantFile checks a file's bytes.
func (b *box) wantFile(path, want string) {
	b.t.Helper()
	if got := b.read(path); got != want {
		b.t.Errorf("%s holds\n%q\nwant\n%q", filepath.Base(path), got, want)
	}
}

// wantText checks a config's lines, whichever way they end: a YAML reader
// takes both.
func (b *box) wantText(path, want string) {
	b.t.Helper()
	lines := func(text string) string { return strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n") }
	if got := b.read(path); lines(got) != lines(want) {
		b.t.Errorf("%s holds\n%q\nwant\n%q", filepath.Base(path), got, want)
	}
}

// wantAlone checks that path has nothing beside it.
func (b *box) wantAlone(path string) {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		b.t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(path) {
			b.t.Errorf("%s was left beside %s", e.Name(), filepath.Base(path))
		}
	}
}

// wantFolder checks that a real bridge loads the config and that a YAML
// reader finds exactly folder in upscale.variantsDir.
func (b *box) wantFolder(folder string) {
	b.t.Helper()
	path, err := realBridge()
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "serve", "--validate-config", "--config", b.config())
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "BRIDGE_") })
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Errorf("the bridge does not load the config: %v\n%s", err, out)
	}
	var config struct {
		Upscale struct {
			VariantsDir string `yaml:"variantsDir"`
		}
	}
	if err := yaml.Unmarshal([]byte(b.read(b.config())), &config); err != nil {
		b.t.Errorf("the config is no YAML: %v", err)
	} else if config.Upscale.VariantsDir != folder {
		b.t.Errorf("upscale.variantsDir is %q, want %q", config.Upscale.VariantsDir, folder)
	}
}

// What setup calls up to the settings, on an install there is and on a fresh
// one.
var (
	setupCalls = []string{"git fetch", "git reset", "git rev-parse", "go build"}
	freshCalls = []string{"git clone", "git rev-parse", "go build", "bridge init"}
)

func join(parts ...[]string) []string { return slices.Concat(parts...) }

// TestSetupKeepsASavedFolder is S1.
func TestSetupKeepsASavedFolder(t *testing.T) {
	const saved = "upscale:\n    enabled: true\n    variantsDir: D:\\converted\nlibraryName: home-pc\n"
	for _, c := range []struct{ name, saved, variants string }{
		{"BRIDGE_VARIANTS is not set", saved, ""},
		{"BRIDGE_VARIANTS names another", saved, `E:\other`},
		{"the settings are on one line", "upscale: {enabled: true, variantsDir: D:\\converted}\nlibraryName: home-pc\n", `E:\other`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := installed(t, c.saved)
			b.set("BRIDGE_VARIANTS=" + c.variants)
			o := b.run(setupScript, asFile)
			b.wantDone(o)
			b.wantFile(b.config(), b.text(c.saved))
			b.wantFolder(`D:\converted`)
			if !strings.Contains(o.stdout, `D:\converted`) || !strings.Contains(o.stdout, "console") {
				t.Error("nothing says which folder was kept and where to change it")
			}
			b.wantCalls(o, join(setupCalls, []string{"bridge cert info"}))
		})
	}
}

// TestSetupLeavesUpscaleAloneWhenNoFolderIsAskedFor is S2. The byte-order
// mark is there because a rewrite of the same text would drop it.
func TestSetupLeavesUpscaleAloneWhenNoFolderIsAskedFor(t *testing.T) {
	for _, c := range []struct{ name, tail string }{
		{"other settings", "upscale:\n    enabled: true\n    workers: 2\nlibraryName: home-pc\n"},
		{"no block", "libraryName: home-pc\n"},
		{"an empty folder", "upscale:\n    variantsDir: \"\"\n    enabled: true\nlibraryName: home-pc\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := installed(t, c.tail)
			text := "\ufeff" + b.text(c.tail)
			b.write(b.config(), text)
			o := b.run(setupScript, asFile)
			b.wantDone(o)
			b.wantFile(b.config(), text)
			b.wantFolder("")
			b.wantCalls(o, join(setupCalls, []string{"bridge cert info"}))
		})
	}
}

// TestSetupWritesTheFolderAskedFor is S3 on an install there is.
func TestSetupWritesTheFolderAskedFor(t *testing.T) {
	for _, c := range []struct{ name, folder, before, after string }{
		{
			"beside settings at four spaces", `E:\new`,
			"upscale:\n    enabled: true\nlibraryName: home-pc\n",
			"upscale:\n    variantsDir: 'E:\\new'\n    enabled: true\nlibraryName: home-pc\n",
		},
		{
			"past a comment and a blank line", `E:\new`,
			"upscale:\n  # a note\n\n# another\n    enabled: true\nlibraryName: home-pc\n",
			"upscale:\n    variantsDir: 'E:\\new'\n  # a note\n\n# another\n    enabled: true\nlibraryName: home-pc\n",
		},
		{
			"a name of quotes and dollars", `E:\it's $1 $$ $& $cache`,
			"upscale:\n  enabled: true\nlibraryName: home-pc\n",
			"upscale:\n  variantsDir: 'E:\\it''s $1 $$ $& $cache'\n  enabled: true\nlibraryName: home-pc\n",
		},
		{
			"an empty block on one line", `E:\new`,
			"upscale: {} # nothing yet\nlibraryName: home-pc\n",
			"upscale: # nothing yet\n  variantsDir: 'E:\\new'\nlibraryName: home-pc\n",
		},
		{
			"a variantsDir deeper in another block", `E:\new`,
			"upscale:\n    enabled: true\noutput:\n    player:\n        variantsDir: D:\\elsewhere\nlibraryName: home-pc\n",
			"upscale:\n    variantsDir: 'E:\\new'\n    enabled: true\noutput:\n    player:\n        variantsDir: D:\\elsewhere\nlibraryName: home-pc\n",
		},
		{
			"a variantsDir line of the block after", `E:\new`,
			"upscale:\n    enabled: true\nlibraryName: |-\n    variantsDir: elsewhere\n",
			"upscale:\n    variantsDir: 'E:\\new'\n    enabled: true\nlibraryName: |-\n    variantsDir: elsewhere\n",
		},
		{
			"lines that end as Windows ends them", `E:\new`,
			"upscale:\r\n    enabled: true\r\nlibraryName: home-pc\r\n",
			"upscale:\r\n    variantsDir: 'E:\\new'\r\n    enabled: true\r\nlibraryName: home-pc\r\n",
		},
		{
			"a block with no setting", `E:\new`,
			"upscale:\nlibraryName: home-pc\n",
			"upscale:\n  variantsDir: 'E:\\new'\nlibraryName: home-pc\n",
		},
		{
			"over an empty folder", `E:\new`,
			"upscale:\n    enabled: true\n    variantsDir: \"\"\nlibraryName: home-pc\n",
			"upscale:\n    enabled: true\n    variantsDir: 'E:\\new'\nlibraryName: home-pc\n",
		},
		{
			"no block", `E:\new`,
			"libraryName: home-pc\n",
			"libraryName: home-pc\n\nupscale:\n  variantsDir: 'E:\\new'\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := installed(t, c.before).checked()
			b.set("BRIDGE_VARIANTS=" + c.folder)
			o := b.run(setupScript, asFile)
			b.wantDone(o)
			b.wantText(b.config(), b.text(c.after))
			b.wantFolder(c.folder)
			b.wantAlone(b.config())
		})
	}
}

// TestSetupWritesThroughALinkedConfig is S3 with a config that is a link.
func TestSetupWritesThroughALinkedConfig(t *testing.T) {
	t.Parallel()
	b := installed(t, "").checked()
	target := filepath.Join(b.library, "..", "settings", "actual.yaml")
	b.write(target, b.text("upscale:\n  enabled: true\nlibraryName: home-pc\n"))
	if err := errors.Join(os.Remove(b.config()), os.Symlink(target, b.config())); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("no right to make a link: %v", err)
		}
		t.Fatal(err)
	}
	b.set(`BRIDGE_VARIANTS=E:\new`)
	b.wantDone(b.run(setupScript, asFile))
	if info, err := os.Lstat(b.config()); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the config is no link any more: %v, %v", info, err)
	}
	b.wantText(target, b.text("upscale:\n  variantsDir: 'E:\\new'\n  enabled: true\nlibraryName: home-pc\n"))
	b.wantFolder(`E:\new`)
	b.wantAlone(target)
	b.wantAlone(b.config())
}

// TestSetupAddsWhatAFreshInstallLacks is S3 where this run makes the config.
func TestSetupAddsWhatAFreshInstallLacks(t *testing.T) {
	const wan = "\n# Operator-added: WAN endpoint reachable via the router's port-forward\n" +
		"# of 7788 -> this host. Magic-DNS *.ts.net is auto-advertised separately\n" +
		"# when Tailscale is running.\ncustomEndpoints:\n  - https://203.0.113.1:7788\n"
	for _, how := range []string{asFile, throughPipe} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			b := newBox(t).checked()
			b.set("BRIDGE_WAN_URL=https://203.0.113.1:7788")
			o := b.run(setupScript, how)
			b.wantDone(o)
			b.wantText(b.config(), b.text("libraryName: home-pc\n"+wan+"\nupscale:\n  variantsDir: 'E:\\temp'\n"))
			b.wantFolder(`E:\temp`)
		})
	}
}

// TestSetupWritesOnlySettingsTheBridgeLoads is S4.
func TestSetupWritesOnlySettingsTheBridgeLoads(t *testing.T) {
	const before = "upscale:\n  enabled: true\nlibraryName: home-pc\n"
	for _, c := range []struct{ name, fail, reason string }{
		{"refused by the bridge", "", "must not be under a library root"},
		{"not read", "bridge serve=1", standInReason},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := installed(t, before).checked()
			folder := filepath.Join(b.library, "converted")
			b.set("BRIDGE_VARIANTS="+folder, "SCRIPTTEST_FAIL="+c.fail)
			o := b.run(setupScript, asFile)
			b.wantError(o, join(setupCalls, []string{"bridge serve"}), "settings")
			if !strings.Contains(o.stderr, c.reason) {
				t.Errorf("the reason %q is not shown", c.reason)
			}
			if strings.Contains(o.stdout, "Done.") {
				t.Error("setup says it is done")
			}
			b.wantFile(b.config(), b.text(before))
			b.wantAlone(b.config())
			if slices.Contains(o.calls, "bridge serve") {
				path, text, _ := strings.Cut(b.read(filepath.Join(b.notes, "asked")), "\n")
				if want := b.text("upscale:\n  variantsDir: '" + folder + "'\n  enabled: true\nlibraryName: home-pc\n"); path == b.config() || text != want {
					t.Errorf("the bridge was asked about %s:\n%q\nwant the new text beside the config:\n%q", path, text, want)
				}
			}
		})
	}
}

// TestSetupStopsAtTheStepThatFailed is S5.
func TestSetupStopsAtTheStepThatFailed(t *testing.T) {
	const saved = "upscale:\n    variantsDir: D:\\converted\nlibraryName: home-pc\n"
	for _, c := range []struct {
		name, how, fail, says string
		calls                 []string
	}{
		{"clone", asFile, "git clone=128", "git clone", freshCalls[:1]},
		{"fetch", asFile, "git fetch=128", "git fetch", setupCalls[:1]},
		{"reset", asFile, "git reset=128", "git reset", setupCalls[:2]},
		{"rev-parse", asFile, "git rev-parse=128", "git rev-parse", setupCalls[:3]},
		{"build", asFile, "go build=2", "build of bridge.exe", setupCalls},
		{"build", throughPipe, "go build=2", "build of bridge.exe", setupCalls},
		{"a build that leaves no program", asFile, "no program", "bridge.exe", setupCalls},
		{"a build that leaves no program", throughPipe, "no program", "bridge.exe", setupCalls},
		{"init", asFile, "bridge init=1", "bridge init", freshCalls},
		{"cert info", asFile, "bridge cert info=1", "cert info", join(setupCalls, []string{"bridge cert info"})},
	} {
		t.Run(c.name+" "+c.how, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			if c.calls[0] != "git clone" {
				b = installed(t, saved)
			}
			b.set("SCRIPTTEST_FAIL=" + c.fail)
			if c.fail == "no program" {
				b.set("SCRIPTTEST_PROGRAM=")
				if err := os.Remove(b.program()); err != nil {
					t.Fatal(err)
				}
			}
			o := b.run(setupScript, c.how)
			b.wantError(o, c.calls, c.says)
			if strings.Contains(o.stdout, "Done.") {
				t.Error("setup says it is done")
			}
		})
	}
}

// updateCalls is what update calls when everything works. Everything up to
// the build comes before the task is touched.
var updateCalls = []string{"git fetch", "git reset", "git describe", "go build",
	"Stop-ScheduledTask", "Get-Process", "Stop-Process", "Start-ScheduledTask", "Get-Process"}

// updateBox is an install with a new program to come.
func updateBox(t *testing.T) *box {
	t.Helper()
	b := installed(t, "libraryName: home-pc\n")
	built := filepath.Join(b.notes, "built")
	b.write(built, newProgram)
	b.set("SCRIPTTEST_PROGRAM=" + built)
	return b
}

// TestUpdateTouchesNothingBeforeItHasANewProgram is U1.
func TestUpdateTouchesNothingBeforeItHasANewProgram(t *testing.T) {
	for _, c := range []struct {
		name, how, fail, says string
		calls                 []string
	}{
		{"fetch", asFile, "git fetch=128", "git fetch", updateCalls[:1]},
		{"reset", asFile, "git reset=128", "git reset", updateCalls[:2]},
		{"describe", asFile, "git describe=128", "git describe", updateCalls[:3]},
		{"build", asFile, "go build=2", "build of bridge.exe", updateCalls[:4]},
		{"build", throughPipe, "go build=2", "build of bridge.exe", updateCalls[:4]},
		{"a build that leaves no program", asFile, "no program", "bridge.exe", updateCalls[:4]},
		{"a build that leaves no program", throughPipe, "no program", "bridge.exe", updateCalls[:4]},
	} {
		t.Run(c.name+" "+c.how, func(t *testing.T) {
			t.Parallel()
			b := updateBox(t)
			b.set("SCRIPTTEST_FAIL=" + c.fail)
			if c.fail == "no program" { // and one an earlier run left, which is not this update
				b.set("SCRIPTTEST_PROGRAM=")
				b.write(b.program()+".new", "half a program\n")
			}
			o := b.run(updateScript, c.how)
			b.wantError(o, c.calls, c.says)
			if strings.Contains(o.stdout+o.stderr, "bridge running") {
				t.Error("a version is announced")
			}
			b.wantFile(b.program(), oldProgram)
			b.wantAlone(b.program())
		})
	}
}

// TestUpdateSaysWhenTheProgramWasNotReplaced is U2.
func TestUpdateSaysWhenTheProgramWasNotReplaced(t *testing.T) {
	for _, c := range []struct{ name, fail, says string }{
		{"a bridge runs afterwards", "move=1", "a bridge is running"},
		{"no bridge runs afterwards", "move=1,bridge=1", "no bridge is running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := updateBox(t)
			b.set("SCRIPTTEST_FAIL=" + c.fail)
			o := b.run(updateScript, asFile)
			b.wantError(o, updateCalls, "the update was NOT installed", c.says)
			if strings.Contains(o.stdout+o.stderr, "bridge running (") {
				t.Error("the new version is announced")
			}
			b.wantFile(b.program(), oldProgram)
			b.wantAlone(b.program())
		})
	}
}

// TestUpdateBuildsThenStopsMovesAndStarts is U3.
func TestUpdateBuildsThenStopsMovesAndStarts(t *testing.T) {
	for _, c := range []struct{ name, how, fail, says string }{
		{"a bridge runs", asFile, "", ""},
		{"a bridge runs", throughPipe, "", ""},
		{"no bridge runs", asFile, "bridge=1", "no bridge is running"},
		{"no bridge runs", throughPipe, "bridge=1", "no bridge is running"},
		{"the task does not start", asFile, "Start-ScheduledTask=1,bridge=1", "the scheduled task could not be started"},
	} {
		t.Run(c.name+" "+c.how, func(t *testing.T) {
			t.Parallel()
			b := updateBox(t)
			b.set("SCRIPTTEST_FAIL=" + c.fail)
			o := b.run(updateScript, c.how)
			if c.fail != "" {
				b.wantError(o, updateCalls, c.says)
			} else if o.exit != 0 || o.errors != "" || !strings.Contains(o.stdout, "bridge running ("+version+")") {
				t.Errorf("exit code %d, error %q: want the new version announced", o.exit, o.errors)
			}
			b.wantCalls(o, updateCalls)
			b.wantFile(b.program(), newProgram)
			b.wantAlone(b.program())
		})
	}
}

// rotateCalls is what rotate calls, whatever fails.
var rotateCalls = []string{"Stop-ScheduledTask", "Get-Process", "Stop-Process",
	"bridge cert rotate", "bridge cert info", "Start-ScheduledTask", "Get-Process"}

// TestRotateAsksToPairAgainOnlyAfterARotation is R1 and R2.
func TestRotateAsksToPairAgainOnlyAfterARotation(t *testing.T) {
	for _, c := range []struct {
		name, how, fail string
		rotated         bool
		says            []string
	}{
		{"no rotation", asFile, "bridge cert rotate=1", false, []string{"cert rotate", "fingerprint"}},
		{"no rotation", throughPipe, "bridge cert rotate=1", false, []string{"cert rotate", "fingerprint"}},
		{"no rotation and no look at the certificate", asFile, "bridge cert rotate=1,bridge cert info=1", false, []string{"cert rotate", "fingerprint", "cert info"}},
		{"a rotation and no look at the certificate", asFile, "bridge cert info=1", true, []string{"cert info"}},
		{"a rotation and no bridge", asFile, "bridge=1", true, []string{"no bridge is running"}},
		{"a rotation and no bridge", throughPipe, "bridge=1", true, []string{"no bridge is running"}},
		{"a rotation and no start", asFile, "Start-ScheduledTask=1,bridge=1", true, []string{"the scheduled task could not be started"}},
		{"a rotation", asFile, "", true, nil},
		{"a rotation", throughPipe, "", true, nil},
	} {
		t.Run(c.name+" "+c.how, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			program, _ := standInBridge(t)
			if err := errors.Join(os.Mkdir(filepath.Dir(b.program()), 0o755), place(program, b.program())); err != nil {
				t.Fatal(err)
			}
			b.set("SCRIPTTEST_FAIL=" + c.fail)
			o := b.run(rotateScript, c.how)
			if c.says != nil {
				b.wantError(o, rotateCalls, c.says...)
			} else if o.exit != 0 || o.errors != "" || !strings.Contains(o.stdout, "bridge running") {
				t.Errorf("exit code %d, error %q: want the bridge running", o.exit, o.errors)
			}
			b.wantCalls(o, rotateCalls)
			if got := strings.Contains(o.stdout+o.stderr, pairAgain); got != c.rotated {
				t.Errorf("asked to pair every device again: %t, want %t", got, c.rotated)
			}
			if !c.rotated && strings.Contains(o.stdout+o.stderr, "changed") {
				t.Error("a rotation that failed says whether the fingerprint changed")
			}
		})
	}
}

// TestAScriptCutOffOnItsWayDoesNothing is why each script's steps stand in one
// function that its last line calls. PowerShell runs what a pipe brings
// statement by statement, so a connection lost halfway would otherwise leave
// the bridge stopped, with exit code 0 and not a word.
func TestAScriptCutOffOnItsWayDoesNothing(t *testing.T) {
	for _, script := range []string{setupScript, updateScript, rotateScript} {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			b := installed(t, "libraryName: home-pc\n")
			b.wantCalls(b.run(script, cutOff), nil)
		})
	}
}

// TestTheScriptsReadTheSameInEveryCodePage is for the pipe, which PowerShell
// reads in the console's code page. In Windows-1252 the bytes of a dash hold a
// character it takes for a quote, so a function with one in a string is no
// function, and the script does nothing at all. In a comment it does no harm.
func TestTheScriptsReadTheSameInEveryCodePage(t *testing.T) {
	for _, script := range []string{setupScript, updateScript, rotateScript, "restart-bridge-windows.ps1"} {
		text, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(text), "\n") {
			if !strings.HasPrefix(line, "#") && strings.ContainsFunc(line, func(r rune) bool { return r > 0x7e }) {
				t.Errorf("%s:%d is not ASCII: %s", script, i+1, line)
			}
		}
	}
}
