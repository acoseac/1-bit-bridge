package main

// The trial of the copy to 1-bit Cloud (backlog B2087): two bridges built from
// this tree, each a process of its own on loopback, and between them the one
// line that there is, a proxy inside the test, which is the bad network too.
//
//   - Home is an ordinary bridge. The trial presses its console's own routes, as
//     the page /cloud does.
//   - Library takes music from other bridges (upload.receiver).
//   - The account service is the test's (cloud_copy_trial_line_linux_test.go).
//   - What came of a run is judged by code that shares nothing with the feature
//     and reads the disks (cloud_copy_trial_check_linux_test.go).
//
// A plain run takes the short form. The long forms take 40 minutes and run alone:
//
//	go test ./cmd/bridge -run '^TestCloudCopyTrialLong$' -cloudtrial=long -count=1 -v -timeout 6h
//
// and one of them by its name, as in -run '^TestCloudCopyTrialLong$/^many_files$'.
// To see that the trial can fail, break a copy of a file outside the tree, name
// it in an overlay as go build takes one, and run the short form with
// -cloudoverlay=<that file>, by its whole path.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
)

var (
	cloudTrialForm    = flag.String("cloudtrial", "", "long: run the long forms of the trial of the copy to 1-bit Cloud")
	cloudTrialOverlay = flag.String("cloudoverlay", "", "a go build overlay file for the two bridges of that trial")
)

const (
	trialWait  = 2 * time.Minute       // for what comes in seconds, on a busy machine
	trialLook  = 20 * time.Millisecond // between two looks at a state
	trialWatch = 25 * time.Millisecond // between two looks at a bridge's sockets
)

// trialQuiet switches off whatever a bridge does by itself beyond its own
// folders, and has it listen on loopback alone, on ports that the system picks.
const trialQuiet = `listenAddress: '127.0.0.1:0'
adminAddress: '127.0.0.1:0'
disableHttp3: true
mdns:
  enabled: false
tailscale:
  mode: disabled
enrich:
  enabled: false
  deezerEnabled: false
update:
  checkEnabled: false
  autoInstall: false
dlna:
  enabled: false
  discovery:
    enabled: false
upnpUpstream:
  enabled: false
output:
  mpd: 'off'
atlas:
  enabled: false
  harvestEnabled: false
  lyricsEnabled: false
fingerprint:
  enabled: false
analysis:
  enabled: false
upscale:
  enabled: false
backup:
  intervalHours: 0
`

// trialFolder is a folder of this test's on a disk that a bridge keeps its
// records on: the test's own, or, where that is refused (a tmpfs), one under
// /var/tmp. Either is gone when the test is over, however it ends.
func trialFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if m, err := atomicwrite.InspectMedium(dir); err == nil && m.Err == nil {
		return dir
	}
	dir, err := os.MkdirTemp("/var/tmp", "bridge-cloud-trial-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A trial may have left a folder that nobody can read.
		_ = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if e != nil && e.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("the trial's folder stays behind: %v", err)
		}
	})
	if m, err := atomicwrite.InspectMedium(dir); err != nil || m.Err != nil {
		t.Fatalf("no folder on a disk that a bridge takes: %v, %v", err, m.Err)
	}
	return dir
}

// trialProgram builds the bridge of this tree into dir, with the race detector
// where the test has it, and through the overlay that -cloudoverlay names.
func trialProgram(t *testing.T, dir string) string {
	t.Helper()
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go command to build the bridge with: %v", err)
	}
	program := filepath.Join(dir, "bridge")
	args := []string{"build", "-buildvcs=false", "-tags", "ts_omit_webclient,ts_omit_debugeventbus", "-o", program}
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		args = append(args, "-race")
	}
	if *cloudTrialOverlay != "" {
		args = append(args, "-overlay", *cloudTrialOverlay)
		t.Logf("the bridges are built with the overlay %s", filepath.Base(*cloudTrialOverlay))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, tool, append(args, "github.com/acoseac/1-bit-bridge/cmd/bridge")...).CombinedOutput(); err != nil {
		t.Fatalf("the bridge does not build: %v\n%s", err, out)
	}
	return program
}

// trialOptions is how a rig differs from the plain one.
type trialOptions struct {
	homeFolders int    // Home's library folders, 0 for one
	home        string // more of Home's settings
	library     string // more of Library's, below its upload block
	upload      string // more of that block, each line indented by two spaces
	pace        trialPace
}

// trialRig is one Home and one Library, the line between them, and the account
// service that Home asks.
type trialRig struct {
	t       *testing.T
	dir     string
	line    *trialLine
	account *trialAccount
	home    *trialBridge
	library *trialBridge
	app     string // a paired app's token at Library, for its list of songs

	mu    sync.Mutex
	wrong []string // what no run may have, found beside the test's goroutine
}

// newTrialRig makes the folders and the line, and starts neither bridge: first
// the trial puts its music in place.
func newTrialRig(t *testing.T, program string, o trialOptions) *trialRig {
	t.Helper()
	r := &trialRig{t: t, dir: trialFolder(t)}
	r.line = newTrialLine(r, o.pace)
	r.account = newTrialAccount(r)
	r.home, r.library = r.bridge(program, "home"), r.bridge(program, "library")
	folders := []string{"Music", "Attic", "Cellar"}[:max(o.homeFolders, 1)]
	r.home.env = append(r.home.env, "HTTPS_PROXY=http://"+r.line.address, "SSL_CERT_FILE="+r.line.authority, "SSL_CERT_DIR="+r.home.empty)
	r.home.settle(folders, "libraryName: Home\n"+o.home)
	// The checker asks for the list of songs more often than an app does.
	r.library.settle([]string{"Library"}, "libraryName: Library\nlimits:\n  manifest:\n    requestsPerMinute: 0\n"+
		"upload:\n  receiver: true\n  minFreeBytes: 1\n"+o.upload+o.library)
	store, err := auth.OpenStore(filepath.Join(r.library.data, tokensFileName))
	if err != nil {
		t.Fatal(err)
	}
	if r.app, _, err = store.Mint("The app"); err != nil {
		t.Fatal(err)
	}
	return r
}

// finds notes something that no run may have, from any goroutine.
func (r *trialRig) finds(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if said := fmt.Sprintf(format, args...); len(r.wrong) < 50 && !slices.Contains(r.wrong, said) {
		r.wrong = append(r.wrong, said)
	}
}

func (r *trialRig) found() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.wrong)
}

// start starts both bridges and returns once each listens and has scanned what
// it has.
func (r *trialRig) start() {
	r.t.Helper()
	r.library.start()
	r.home.start()
	r.home.scanned()
	r.library.scanned()
}

// until looks again and again until ok, and ends the trial where that does not
// come in time.
func (r *trialRig) until(what string, ok func() bool) {
	r.t.Helper()
	r.untilWithin(trialWait, what, ok)
}

func (r *trialRig) untilWithin(most time.Duration, what string, ok func() bool) {
	r.t.Helper()
	end := time.Now().Add(most)
	if last := serveGiveUpTime(r.t); !last.IsZero() && last.Before(end) {
		end = last
	}
	for !ok() {
		if time.Now().After(end) {
			r.t.Fatalf("%s: it did not come in time\n%s", what, r.story())
		}
		time.Sleep(trialLook)
	}
}

// story is how things stand, for a trial that failed.
func (r *trialRig) story() string {
	var b strings.Builder
	var s trialStatus
	var p trialPlan
	var c trialCopy
	for name, into := range map[string]any{"status": &s, "plan": &p, "copy": &c} {
		if _, body, err := r.home.fetch(http.MethodGet, "/api/cloud-copy/"+name, nil); err != nil || json.Unmarshal(body, into) != nil {
			fmt.Fprintf(&b, "Home's %s: %v %s\n", name, err, body)
		}
	}
	fmt.Fprintf(&b, "the sign-in: %s %s: %s\n", s.State, s.Reason, s.Message)
	fmt.Fprintf(&b, "the plan: %s %s %v: %s\n", p.State, p.Reason, trialCounts(p.Groups), p.Message)
	fmt.Fprintf(&b, "the copy: %s %s %v, left %+v: %s\n", c.State, c.Reason, trialCounts(c.Outcomes), c.Left, c.Message)
	for _, w := range r.found() {
		fmt.Fprintf(&b, "found: %s\n", w)
	}
	fmt.Fprintf(&b, "the last requests:\n%s", r.line.tail(25))
	for _, one := range []*trialBridge{r.home, r.library} {
		fmt.Fprintf(&b, "the last lines of %s:\n%s", one.name, one.tail(15))
	}
	return b.String()
}

// trialBridge is one of the two bridges: its folders, its settings, and the
// process while there is one.
type trialBridge struct {
	r       *trialRig
	name    string
	program string
	dir     string // everything of this bridge
	data    string
	empty   string   // a folder with nothing in it
	roots   []string // its library folders
	env     []string // the whole of its environment
	base    string   // its settings but those that a trial changes
	console *http.Client

	mu      sync.Mutex
	run     *trialRun
	outputs []*trialOutput
	most    int64 // the most memory that a look at one of its processes found, in bytes
}

// trialRun is one process of a bridge.
type trialRun struct {
	cmd     *exec.Cmd
	began   time.Time
	out     *trialOutput
	api     string // the address that it serves the app and other bridges on
	admin   string // its console's
	over    chan struct{}
	watched chan struct{}
	asked   bool // the trial ended it
}

func (r *trialRig) bridge(program, name string) *trialBridge {
	dir := filepath.Join(r.dir, name)
	b := &trialBridge{r: r, name: name, program: program, dir: dir, data: filepath.Join(dir, "data"), empty: filepath.Join(dir, "empty"),
		console: &http.Client{Timeout: time.Minute, Transport: &http.Transport{}}}
	for _, one := range []string{b.data, b.empty, filepath.Join(dir, "self"), filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(one, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	b.env = []string{"PATH=" + b.empty, "HOME=" + filepath.Join(dir, "self"), "TMPDIR=" + filepath.Join(dir, "tmp")}
	r.t.Cleanup(func() {
		b.kill()
		b.console.CloseIdleConnections()
	})
	return b
}

// settle makes the library folders by these names and writes the settings.
func (b *trialBridge) settle(folders []string, more string) {
	b.r.t.Helper()
	var s strings.Builder
	s.WriteString("libraryRoots:\n")
	for _, one := range folders {
		root := filepath.Join(b.dir, one)
		if err := os.MkdirAll(root, 0o755); err != nil {
			b.r.t.Fatal(err)
		}
		b.roots = append(b.roots, root)
		fmt.Fprintf(&s, "  - '%s'\n", root)
	}
	fmt.Fprintf(&s, "dataDir: '%s'\n%s", b.data, trialQuiet)
	b.base = s.String()
	b.set(more)
}

// set writes the settings that the next start reads. {dir} in them is the
// bridge's own folder.
func (b *trialBridge) set(more string) {
	b.r.t.Helper()
	if err := os.WriteFile(b.config(), []byte(b.base+strings.ReplaceAll(more, "{dir}", b.dir)), 0o600); err != nil {
		b.r.t.Fatal(err)
	}
}

func (b *trialBridge) config() string { return filepath.Join(b.dir, "bridge.yaml") }

// trialListens finds the address in what serve prints once it listens, and
// trialConsole the console's in its log, which names the port that it got.
var (
	trialListens = regexp.MustCompile(`listening on https://(127\.0\.0\.1:\d+)`)
	trialConsole = regexp.MustCompile(`console listening.*http://(127\.0\.0\.1:\d+)/`)
)

// start starts the bridge and returns once it listens, here and on its console.
func (b *trialBridge) start() {
	b.r.t.Helper()
	run := b.launch()
	b.r.until(b.name+" listens", func() bool {
		select {
		case <-run.over:
			b.r.t.Fatalf("%s ended at its start:\n%s", b.name, b.tail(30))
		default:
		}
		api, admin := run.out.find(trialListens), run.out.find(trialConsole)
		if api == "" || admin == "" {
			return false
		}
		b.mu.Lock()
		run.api, run.admin = api, admin
		b.mu.Unlock()
		return true
	})
	if b == b.r.library {
		b.r.line.leadsTo(run.api, filepath.Join(b.data, "server.crt"))
	}
}

// launch starts the process. The goroutine that starts it waits for it, and
// keeps its thread for that long: the kernel ends the bridge when the thread
// that started it is gone, and so with this test, however the test ends.
func (b *trialBridge) launch() *trialRun {
	b.r.t.Helper()
	run := &trialRun{began: time.Now(), out: &trialOutput{}, over: make(chan struct{}), watched: make(chan struct{})}
	run.cmd = exec.Command(b.program, "serve", "--config", b.config())
	run.cmd.Env, run.cmd.Dir, run.cmd.WaitDelay = b.env, b.empty, 10*time.Second
	run.cmd.Stdout, run.cmd.Stderr = run.out, run.out
	run.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := run.cmd.Start()
		started <- err
		if err != nil {
			close(run.watched)
			close(run.over)
			return
		}
		go func() {
			b.watch(run)
			close(run.watched)
		}()
		_ = run.cmd.Wait()
		close(run.over)
	}()
	if err := <-started; err != nil {
		b.r.t.Fatalf("%s does not start: %v", b.name, err)
	}
	b.mu.Lock()
	b.run, b.outputs = run, append(b.outputs, run.out)
	b.mu.Unlock()
	return run
}

// kill ends the process wherever it is, with nothing tidied up, and waits for its
// end. What it had written stays, which a power cut would not promise.
func (b *trialBridge) kill() { b.end((*os.Process).Kill) }

// stop ends it as a service manager does, which has to go in time.
func (b *trialBridge) stop() {
	b.r.t.Helper()
	code := b.end(func(p *os.Process) error { return p.Signal(syscall.SIGTERM) })
	if code != 0 {
		b.r.t.Fatalf("%s ended with %d when it was asked to stop:\n%s", b.name, code, b.tail(30))
	}
}

func (b *trialBridge) end(by func(*os.Process) error) int {
	b.mu.Lock()
	run := b.run
	b.run = nil
	if run != nil {
		run.asked = true
	}
	b.mu.Unlock()
	if run == nil {
		return 0
	}
	_ = by(run.cmd.Process)
	select {
	case <-run.over:
	case <-time.After(time.Minute):
		b.r.finds("%s did not end within a minute of being asked to", b.name)
		_ = run.cmd.Process.Kill()
		<-run.over
	}
	<-run.watched
	return run.cmd.ProcessState.ExitCode()
}

// running is the process, which the trial expects to be there.
func (b *trialBridge) running() (*trialRun, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run == nil {
		return nil, errors.New(b.name + " does not run")
	}
	return b.run, nil
}

// watch looks at the sockets of a process for as long as it runs. One that
// leads off this machine, or asks for a name, ends it at once. It samples: what
// opens and closes between two looks goes unseen.
func (b *trialBridge) watch(run *trialRun) {
	proc := "/proc/" + strconv.Itoa(run.cmd.Process.Pid)
	for {
		select {
		case <-run.over:
			b.mu.Lock()
			asked := run.asked
			b.mu.Unlock()
			if said := run.out.failures(); len(said) > 0 || !asked {
				b.r.finds("%s ended by itself, or says that it failed: %q\n%s", b.name, said, run.out.tail(20))
			}
			return
		case <-time.After(trialWatch):
		}
		for _, one := range trialSockets(proc) {
			b.r.finds("%s has a socket that leads away from this trial: %s", b.name, one)
			_ = run.cmd.Process.Kill()
		}
		if size := trialMemory(proc); size > 0 {
			b.mu.Lock()
			b.most = max(b.most, size)
			b.mu.Unlock()
		}
	}
}

// peak is the most memory that one of this bridge's processes had at any look.
func (b *trialBridge) peak() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.most
}

// trialMemory is the memory that the process at proc has resident now, less the
// pages of files, which the kernel takes back when it likes.
func trialMemory(proc string) int64 {
	raw, err := os.ReadFile(proc + "/status")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(raw)) {
		if rest, ok := strings.CutPrefix(line, "RssAnon:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// trialSockets reads the sockets of the process at proc and returns those that
// are not of this trial: a remote address off the loopback, a question for a
// name, which goes to port 53 of the loopback too, and any UDP socket, since
// one of those can send anywhere without saying so here.
func trialSockets(proc string) (away []string) {
	entries, err := os.ReadDir(proc + "/fd")
	if err != nil {
		return nil // it has ended
	}
	own := map[string]bool{}
	for _, e := range entries {
		if to, err := os.Readlink(proc + "/fd/" + e.Name()); err == nil && strings.HasPrefix(to, "socket:[") {
			own[strings.TrimSuffix(strings.TrimPrefix(to, "socket:["), "]")] = true
		}
	}
	for _, kind := range []string{"tcp", "tcp6", "udp", "udp6"} {
		raw, err := os.ReadFile(proc + "/net/" + kind)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(raw)) {
			f := strings.Fields(line)
			if len(f) < 10 || !own[f[9]] {
				continue
			}
			to, err := trialAddress(f[2])
			switch {
			case err != nil:
				away = append(away, kind+" "+f[2])
			case strings.HasPrefix(kind, "udp"), to.Port() == 53,
				to.Port() != 0 && !to.Addr().Unmap().IsLoopback():
				away = append(away, kind+" to "+to.String())
			}
		}
	}
	return away
}

// trialAddress reads an address as /proc/net writes it: each 32 bits of it in
// the processor's order, then the port.
func trialAddress(s string) (netip.AddrPort, error) {
	host, port, _ := strings.Cut(s, ":")
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil || len(host) != 8 && len(host) != 32 {
		return netip.AddrPort{}, fmt.Errorf("no address: %q", s)
	}
	raw := make([]byte, 0, 16)
	for i := 0; i < len(host); i += 8 {
		v, err := strconv.ParseUint(host[i:i+8], 16, 32)
		if err != nil {
			return netip.AddrPort{}, err
		}
		raw = append(raw, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	a, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(a, uint16(p)), nil
}

// trialOutput is what one process of a bridge printed, line by line.
type trialOutput struct {
	mu    sync.Mutex
	lines []string
	part  []byte
}

func (o *trialOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.part = append(o.part, p...)
	for {
		line, rest, ok := bytes.Cut(o.part, []byte("\n"))
		if !ok {
			return len(p), nil
		}
		o.lines, o.part = append(o.lines, string(line)), rest
	}
}

func (o *trialOutput) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	lines := slices.Clone(o.lines)
	if len(o.part) > 0 {
		lines = append(lines, string(o.part))
	}
	return lines
}

// find is the first group of the first line that fits.
func (o *trialOutput) find(what *regexp.Regexp) string {
	for _, line := range o.all() {
		if m := what.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

// failures are the lines of a program that broke.
func (o *trialOutput) failures() (said []string) {
	for _, line := range o.all() {
		if strings.Contains(line, "DATA RACE") || strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") {
			said = append(said, line)
		}
	}
	return said
}

func (o *trialOutput) tail(n int) string {
	lines := o.all()
	return strings.Join(lines[max(0, len(lines)-n):], "\n") + "\n"
}

// tail is the end of what the bridge's last process printed.
func (b *trialBridge) tail(n int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.outputs) == 0 {
		return ""
	}
	return b.outputs[len(b.outputs)-1].tail(n)
}

// printed is every line that the bridge's processes printed.
func (b *trialBridge) printed() (lines []string) {
	b.mu.Lock()
	outputs := slices.Clone(b.outputs)
	b.mu.Unlock()
	for _, o := range outputs {
		lines = append(lines, o.all()...)
	}
	return lines
}

// command runs another command of the program on this bridge's settings, as its
// operator does, and returns what it printed.
func (b *trialBridge) command(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), trialWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.program, append(args, "--config", b.config())...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = b.env, b.empty, 10*time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", b.name, strings.Join(args[:1], " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// fetch asks the console and returns the status and the body of its answer.
// Whatever Home answers under /api/cloud-copy/ is searched for what must not be
// there.
func (b *trialBridge) fetch(method, path string, body any) (int, []byte, error) {
	run, err := b.running()
	if err != nil {
		return 0, nil, err
	}
	var in io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://"+run.admin+path, in)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.console.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	if strings.HasPrefix(path, "/api/cloud-copy/") {
		b.r.screen(method+" "+path, string(raw))
	}
	return resp.StatusCode, raw, nil
}

// read asks the console for path and has its answer in into.
func (b *trialBridge) read(path string, into any) {
	b.r.t.Helper()
	status, raw, err := b.fetch(http.MethodGet, path, nil)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("status %d: %s", status, raw)
	}
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	if err != nil {
		b.r.t.Fatalf("GET %s of %s: %v\n%s", path, b.name, err, b.tail(15))
	}
}

// scanned waits for the end of the scan that this start of the bridge began: the
// time of one from before outlives a restart.
func (b *trialBridge) scanned() {
	b.r.t.Helper()
	run, err := b.running()
	if err != nil {
		b.r.t.Fatal(err)
	}
	b.r.untilWithin(20*time.Minute, b.name+" has scanned its folders", func() bool {
		s := b.stats()
		return !s.IsScanning && s.LastFullScan.After(run.began)
	})
}

// trialStats is what a bridge's console says of its library.
type trialStats struct {
	TracksIndexed int
	IsScanning    bool
	LastFullScan  time.Time
}

func (b *trialBridge) stats() (s trialStats) {
	b.r.t.Helper()
	b.read("/api/stats", &s)
	return s
}

// songs is Library's list as the app gets it: title and album by path.
func (r *trialRig) songs() map[string]trialTags {
	r.t.Helper()
	run, err := r.library.running()
	if err != nil {
		r.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://"+run.api+"/v1/manifest", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.app)
	resp, err := (&http.Client{Timeout: 5 * time.Minute, Transport: r.line.up}).Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Tracks []struct{ Path, Title, Album string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
		r.t.Fatalf("Library's list of songs: %d, %v", resp.StatusCode, err)
	}
	songs := map[string]trialTags{}
	for _, one := range got.Tracks {
		songs[one.Path] = trialTags{title: one.Title, album: one.Album}
	}
	return songs
}

// The console's answers, as far as a trial reads them.
type (
	trialStatus struct {
		State, Code, LibraryName, LibraryURL, Reason, Message, Next string
		NotSaved, MayForget, Checking                               bool
	}
	trialCount struct {
		Group, Outcome string
		Count, Bytes   int64
		Message        string
	}
	trialPlan struct {
		State, Reason, Folder, Message, Next, ID string
		Progress                                 *struct{ Files, Asked int64 }
		Complete                                 *bool
		Groups                                   []trialCount
		MayNotBothFit                            *trialCount
		Room                                     *struct {
			AvailableBytes, NeededBytes int64
			Message                     string
		}
		Notes []string
	}
	trialCopy struct {
		State, Reason, Folder, Message, Next, Kind, Cause string
		ShortBytes                                        int64
		PlanID, StartedAt                                 string // the start as it came: a time would lose the end of it
		Outcomes                                          []trialCount
		Left, NotPartOfIt                                 *trialCount
	}
	trialListed struct {
		Path, Source, Song    string
		Bytes                 int64
		SHA256                string
		At                    time.Time
		Reason, LibraryReason string
	}
)

func (r *trialRig) status() (s trialStatus) {
	r.t.Helper()
	r.home.read("/api/cloud-copy/status", &s)
	return s
}

func (r *trialRig) plan() (p trialPlan) {
	r.t.Helper()
	r.home.read("/api/cloud-copy/plan", &p)
	return p
}

func (r *trialRig) copy() (c trialCopy) {
	r.t.Helper()
	r.home.read("/api/cloud-copy/copy", &c)
	return c
}

// press posts to a route of the feature and wants one of these answers.
func (r *trialRig) press(route string, body any, want ...int) []byte {
	r.t.Helper()
	status, raw, err := r.home.fetch(http.MethodPost, "/api/cloud-copy/"+route, body)
	if err != nil || !slices.Contains(want, status) {
		r.t.Fatalf("the press %s: %d %s %v, want %v\n%s", route, status, raw, err, want, r.story())
	}
	return raw
}

// signIn presses for a sign-in, approves the code that Home shows as its owner
// does in the app, and waits until the bridge is signed in.
func (r *trialRig) signIn() *trialGrant {
	r.t.Helper()
	r.press("sign-in", struct{}{}, http.StatusAccepted)
	var code string
	r.until("a code to approve", func() bool { code = r.status().Code; return code != "" })
	g := r.account.approve(code)
	r.until("the sign-in", func() bool { return r.status().State == "signed-in" })
	return g
}

// makePlan has Home look at everything it has, and returns the plan once it is
// ready.
func (r *trialRig) makePlan() trialPlan {
	r.t.Helper()
	r.press("plan", map[string]bool{"everything": true}, http.StatusAccepted)
	return r.planned()
}

func (r *trialRig) planned() (p trialPlan) {
	r.t.Helper()
	r.untilWithin(30*time.Minute, "the plan is made", func() bool { p = r.plan(); return p.State != "making" })
	if p.State != "ready" {
		r.t.Fatalf("the plan is %s: %s %s\n%s", p.State, p.Reason, p.Message, r.story())
	}
	return p
}

func (r *trialRig) startCopy(p trialPlan) trialCopy {
	r.t.Helper()
	r.press("copy", map[string]string{"plan": p.ID}, http.StatusAccepted)
	return r.copy()
}

// onCopy presses pause, resume or cancel for the copy that is there.
func (r *trialRig) onCopy(route string, want ...int) {
	r.t.Helper()
	c := r.copy()
	r.press("copy/"+route, map[string]string{"plan": c.PlanID, "startedAt": c.StartedAt}, want...)
}

// ends waits until the copy is in one of these states, for most at the longest.
func (r *trialRig) ends(most time.Duration, states ...string) (c trialCopy) {
	r.t.Helper()
	r.untilWithin(most, "the copy is "+strings.Join(states, " or "), func() bool { c = r.copy(); return slices.Contains(states, c.State) })
	return c
}

// listed reads a list of files whole, page by page.
func (r *trialRig) listed(route, plan, kind, of string) (files []trialListed) {
	r.t.Helper()
	for after := ""; ; {
		var page struct {
			Plan  string
			Files []trialListed
			Next  string
		}
		q := url.Values{"plan": {plan}, kind: {of}}
		if after != "" {
			q.Set("after", after)
		}
		r.home.read("/api/cloud-copy/"+route+"/files?"+q.Encode(), &page)
		if page.Plan != plan {
			r.t.Fatalf("a list of plan %s where %s was asked for", page.Plan, plan)
		}
		files = append(files, page.Files...)
		if page.Next == "" {
			return files
		}
		after = page.Next
	}
}

// trialCounts is a list of counts by what each is of, those that are none left
// out.
func trialCounts(all []trialCount) map[string]int64 {
	n := map[string]int64{}
	for _, one := range all {
		if one.Count != 0 {
			n[one.Group+one.Outcome] += one.Count
		}
	}
	return n
}

// trialLoopback listens on a port of the loopback that the system picks.
func trialLoopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}
