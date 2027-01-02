package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// What serve adds to the sign-in to 1-bit Cloud (internal/cloudcopy, backlog
// B2023): when there is one at all, the lock it shares, and the places its two
// secrets must not turn up in. Every sign-in here is one that an earlier run
// left on the disk. The account service's address is a constant, so no test of
// this package presses a button on a sign-in that runs, and none leaves one
// where its next step would be a request, but for the two that count them, each in
// a process whose requests all go to a proxy of its own (countCloudRequests).

const (
	cloudCopyOn  = "cloudCopy:\n  enabled: true\n"
	cloudCopyOff = "cloudCopy:\n  enabled: false\n"
	cloudVar     = "BRIDGE_CLOUD_COPY_ENABLED"
)

// noCloudVariable takes this process's own variable for the switch away.
func noCloudVariable(t *testing.T) {
	t.Helper()
	t.Setenv(cloudVar, "")
	os.Unsetenv(cloudVar)
}

// The sign-in's file at four of its steps, and what in it is a secret or the
// permission's id.
const (
	cloudSecret = "device-secret-of-the-serve-tests"
	cloudToken  = "upload-token-of-the-serve-tests"
	cloudGrant  = "grant-of-the-serve-tests"

	signInHead    = `{"version":1,"grantId":"` + cloudGrant + `","deviceSecret":"` + cloudSecret + `",`
	signInCode    = `"userCode":"ABCD-2345","expiresAt":"2999-01-01T00:00:00Z","pollSeconds":5`
	signInLibrary = `"libraryURL":"https://library.example","libraryName":"Attic","uploadToken":"` + cloudToken + `"`

	signInWaiting = signInHead + `"step":"waiting",` + signInCode + `}`
	signInIssued  = signInHead + `"step":"issued",` + signInCode + `,` + signInLibrary + `,"issue":1}`
	signInActive  = signInHead + `"step":"active",` + signInLibrary + `}`
	signInEnding  = signInHead + `"step":"ending"}`
)

// cloudBridge is an install with a sign-in's file, and serve once it runs there.
type cloudBridge struct {
	servedBridge
	cfg, data, file string
	console         string   // the console's address, as bridge.yaml has it
	said            []string // every answer of the console so far
}

// newCloudBridge is an install whose bridge.yaml has settings too, and whose
// sign-in's file is body, or not there where body is "". It asks nobody for a
// release, a cover or a lyric.
func newCloudBridge(t *testing.T, settings, body string) *cloudBridge {
	t.Helper()
	b := &cloudBridge{console: closedAdminAddr(t)}
	b.cfg, b.data, _ = seedRestorableInstall(t, b.console)
	b.file = filepath.Join(b.data, cloudcopy.FileName)
	appendToConfigFile(t, b.cfg, asksNobody+settings)
	if body != "" {
		writeTokenFile(t, b.file, body)
	}
	return b
}

// serve runs serve on the install, until the test stops it or ends. Its console
// has a port that is held from here on, and none answers at the one before, which
// a restore would take for a running bridge.
func (b *cloudBridge) serve(t *testing.T, change ...func(*serveOpts)) {
	t.Helper()
	console := holdLoopback(t)
	writeTokenFile(t, b.cfg, strings.Replace(string(readFileT(t, b.cfg)), b.console, console.addr, 1))
	b.console = console.addr
	opts := serveOpts{configPath: b.cfg, adminListener: console.ln, tailscaleCLI: noTailscaleCLI()}
	for _, c := range change {
		c(&opts)
	}
	b.servedBridge = launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	waitForAdminReady(t, b.console, b.done, b.stderr)
}

// get is the console's answer to path.
func (b *cloudBridge) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://" + b.console + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	b.said = append(b.said, fmt.Sprintf("%s: %v %s", path, resp.Header, body))
	return resp.StatusCode, string(body)
}

// until asks the console for path until its answer holds want, for as long as a
// serve test waits.
func (b *cloudBridge) until(t *testing.T, path, want string) {
	t.Helper()
	for giveUp := serveGiveUpTime(t); ; time.Sleep(20 * time.Millisecond) {
		_, body := b.get(t, path)
		if strings.Contains(body, want) {
			return
		}
		if !giveUp.IsZero() && time.Now().After(giveUp) {
			t.Fatalf("%s never said %q; the last answer: %s", path, want, body)
		}
	}
}

// signIn is what the console says of the sign-in, whose state must be state.
func (b *cloudBridge) signIn(t *testing.T, state string) cloudcopy.Status {
	t.Helper()
	code, body := b.get(t, "/api/cloud-copy/status")
	var st cloudcopy.Status
	if err := json.Unmarshal([]byte(body), &st); err != nil || code != http.StatusOK || st.State != state {
		t.Fatalf("the sign-in's status is %d %s (%v), want %q; stderr=%s", code, body, err, state, b.stderr.String())
	}
	return st
}

// answers fails the test unless the rest of the console answers, as it does
// whatever the sign-in's file holds.
func (b *cloudBridge) answers(t *testing.T) {
	t.Helper()
	if code, body := b.get(t, "/api/stats"); code != http.StatusOK {
		t.Errorf("the console's counters answer %d %s, want 200", code, body)
	}
}

// keeps fails the test unless the sign-in's file is body to the byte, or, for
// "", not there.
func (b *cloudBridge) keeps(t *testing.T, body string) {
	t.Helper()
	got, err := os.ReadFile(b.file)
	if gone := errors.Is(err, fs.ErrNotExist); gone != (body == "") || !gone && err != nil || string(got) != body {
		t.Errorf("the sign-in's file holds %q (%v), want %q", got, err, body)
	}
}

// filesHolding names every file under dir that holds mark, by its path from
// there. A lock's file is left out: it holds nothing, and Windows may refuse to
// read it.
func filesHolding(t *testing.T, dir, mark string) (names []string) {
	t.Helper()
	read := 0
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || strings.HasSuffix(p, ".lock") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		read++
		if strings.Contains(string(data), mark) {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil || read == 0 {
		t.Fatalf("read %d files under %s: %v", read, dir, err)
	}
	return names
}

// ownLog has serve's console offer a log file of the test's own, as an installed
// bridge's does its service's, and this process write it. It answers the path.
func ownLog(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "XDG_STATE_HOME"} {
		t.Setenv(name, home)
	}
	path := adminLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	loggingtest.SetDefault(t, slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return path
}

// anyCopy is the body of a press on a copy that no bridge here has.
const anyCopy = `{"plan": "any", "startedAt": "2000-01-01T00:00:00Z"}`

// What the console asks about 1-bit Cloud, below /api/cloud-copy/, and each of its
// presses with a body that its route takes.
var (
	cloudReads   = []string{"status", "plan", "plan/files?plan=any&group=to-send", "copy", "copy/files?plan=any&outcome=copied"}
	cloudPresses = map[string]string{"sign-in": "{}", "sign-out": "{}", "stands": "{}", "plan": `{"sources": ["Music"]}`, "plan/cancel": `{"plan": "any"}`,
		"copy": `{"plan": "any"}`, "copy/pause": anyCopy, "copy/resume": anyCopy, "copy/cancel": anyCopy}
)

// refuses fails the test unless every route about 1-bit Cloud answers code with the
// error is, in words that hold says. A read that is not refused ends the test there: the
// sign-in runs, and a press on it would ask the real account service.
func (b *cloudBridge) refuses(t *testing.T, code int, is, says string) {
	t.Helper()
	for _, read := range cloudReads {
		got, body := b.get(t, "/api/cloud-copy/"+read)
		if got != code || !strings.Contains(body, is) {
			t.Fatalf("GET %s is %d %s, want %d for %s", read, got, body, code, is)
		}
		if !strings.Contains(body, says) {
			t.Errorf("GET %s says %s, want %q", read, body, says)
		}
	}
	for press, with := range cloudPresses {
		got, body, err := postAdminJSON(t.Context(), "http://"+b.console+"/api/cloud-copy/"+press, with)
		if err != nil || got != code || !strings.Contains(body, is) || !strings.Contains(body, says) {
			t.Errorf("POST %s is %d %s (%v), want %d for %s with %q", press, got, body, err, code, is, says)
		}
	}
}

// TestServeOffersTheCloudSignInOnlyWhereItsSwitchIsOn: with cloudCopy.enabled
// off, in the file or as the environment has it over a file that says on, the
// console answers 404 and an earlier sign-in's file is left alone. With it on, as
// it is by default, and nobody signed in, the console says so, and serve writes
// nothing before a press. Stopped, serve leaves its data directory's lock free
// each time.
func TestServeOffersTheCloudSignInOnlyWhereItsSwitchIsOn(t *testing.T) {
	for _, tc := range []struct{ name, settings, variable, file string }{
		{"on, as it is by default", "", "", ""},
		{"on in the file", cloudCopyOn, "", ""},
		{"off in the file", cloudCopyOff, "", signInActive},
		{"off in the environment, on in the file", cloudCopyOn, "false", signInActive},
		{"a word in the environment that is neither", "", "maybe", signInActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noCloudVariable(t)
			if tc.variable != "" {
				t.Setenv(cloudVar, tc.variable)
			}
			b := newCloudBridge(t, tc.settings, tc.file)
			b.serve(t)
			if tc.file == "" {
				b.signIn(t, cloudcopy.StateSignedOut)
				for _, path := range []string{"/api/cloud-copy/plan", "/api/cloud-copy/copy"} {
					if code, body := b.get(t, path); code != http.StatusOK || !strings.Contains(body, `"state":"none"`) {
						t.Errorf("%s is %d %s, want none", path, code, body)
					}
				}
			} else {
				b.refuses(t, http.StatusNotFound, "cloud_copy_disabled", "Copying to 1-bit Cloud is turned off on this bridge")
			}
			b.answers(t)
			stopServed(t, b.servedBridge)
			b.keeps(t, tc.file)
			b.lockIsFree(t)
		})
	}
}

// interruptedCopy is the database of a copy that was under way as the bridge stopped,
// written as internal/cloudcopy does, with no more of it than a copy of no files needs. Its
// plan is of a library folder that no bridge here has: a copy looks at that first, and
// stops for it before it asks anybody anything.
const interruptedCopy = `
	CREATE TABLE plans (id INTEGER PRIMARY KEY AUTOINCREMENT, head TEXT NOT NULL);
	CREATE TABLE files (id INTEGER PRIMARY KEY, plan INTEGER NOT NULL, outcome TEXT, reason TEXT, digest TEXT, said INTEGER, tries INTEGER);
	CREATE TABLE copy (id INTEGER PRIMARY KEY, plan INTEGER NOT NULL, head TEXT NOT NULL, batch TEXT NOT NULL, record TEXT NOT NULL);
	INSERT INTO plans VALUES (1, '{"id":"A-PLAN-OF-THE-SERVE-TESTS","state":"ready","made":"2000-01-01T00:00:00Z","kind":"sources",
		"ids":["Elsewhere"],"names":["Elsewhere"],"library":"https://library.example","grant":"` + cloudGrant + `",
		"roots":[{"name":"Elsewhere","path":"/elsewhere"}],"groups":{"to-send":{"count":1,"bytes":1}}}');
	INSERT INTO copy VALUES (1, 1, '{"state":"running","began":"2000-01-01T00:00:00Z","moved":"2000-01-01T00:00:00Z",
		"left":{"to-send":{"count":1,"bytes":1}},"outcomes":{}}', 'null', '');
	PRAGMA user_version = 2;`

// interrupt puts the database of interruptedCopy on the install's disk and answers its path.
func (b *cloudBridge) interrupt(t *testing.T) string {
	t.Helper()
	at := filepath.Join(b.data, cloudcopy.PlanFileName)
	db, err := sql.Open("sqlite", dsn.File(at, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(interruptedCopy); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return at
}

// cloudNever is every bridge that must not copy its library to 1-bit Cloud, whatever its
// file and the variable say: one that somebody else runs may be a library there itself, which
// would be copied into itself, and so may one that hands out direct media, is a copy of
// another bridge or takes music from others; a demo bridge's console is shown to strangers.
var cloudNever = []struct {
	name, settings string
	variable       string // the one that says it, where the setting is the environment's alone
	log            string // the setting that decides it, which the log names
	says           string // the console's one sentence
}{
	{"a demo bridge", "demo:\n  enabled: true\n", "", "demo.enabled", "This is a demo bridge, and it copies no music to 1-bit Cloud."},
	{"its restarts are a control plane's", "deployment:\n  managedControls: [restart]\n", "", "deployment.managedControls", cloudHosted},
	{"any other control is", "deployment:\n  managedControls: [backups]\n", "", "deployment.managedControls", cloudHosted},
	{"a control of a later release", "deployment:\n  managedControls: [a-later-control]\n", "", "deployment.managedControls", cloudHosted},
	{"the setting itself is, by its name", "deployment:\n  managedSettings: [cloudCopyEnabled]\n", "", "deployment.managedSettings", cloudHosted},
	{"a hosted tenant", "", "BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "directMedia.hostedTenant", cloudHosted},
	{"direct media", "", "BRIDGE_DIRECT_MEDIA_ENABLED", "directMedia.enabled", cloudHosted},
	{"a mirror", "", "BRIDGE_MIRROR_ENABLED", "mirror.enabled", "This bridge's library is a copy of another bridge's, and it copies no music to 1-bit Cloud."},
	{"a receiver", "upload:\n  receiver: true\n  minFreeBytes: 1\n", "", "upload.receiver", "This bridge takes music from other bridges, and it copies no music to 1-bit Cloud."},
}

const cloudHosted = "The service that runs this bridge decides this, and it copies no music to 1-bit Cloud."

// TestAHostedBridgeStartsNoCopyToOneBitCloud, nor does any other of cloudNever, where the file
// and the variable both turn it on: a start and the one after it begin nothing of the sign-in
// and the copy that are on the disk, say so in one line of the log, and leave both files as
// they are. Every route answers as it does where the feature is turned off, the menu has no
// entry for its page, and the page says why and offers nothing.
func TestAHostedBridgeStartsNoCopyToOneBitCloud(t *testing.T) {
	for n, never := range cloudNever {
		t.Run(never.name, func(t *testing.T) {
			unsetDirectMediaVars(t)
			t.Setenv(cloudVar, "true")
			if never.variable != "" {
				t.Setenv(never.variable, "true")
			}
			log := loggingtest.Record(t)
			b := newCloudBridge(t, never.settings+cloudCopyOn, signInActive)
			at := b.interrupt(t)
			before := readFileT(t, at)
			for start := 1; start <= 2; start++ {
				b.serve(t)
				b.refuses(t, http.StatusNotFound, "cloud_copy_disabled", never.says)
				says := html.EscapeString(never.says)
				if code, page := b.get(t, "/cloud"); code != http.StatusOK || !strings.Contains(page, says) || strings.Contains(page, `id="cloud"`) {
					t.Errorf("the page answers %d, says why: %t, offers it: %t", code, strings.Contains(page, says), strings.Contains(page, `id="cloud"`))
				}
				if code, page := b.get(t, "/"); code != http.StatusOK || strings.Contains(page, `href="/cloud"`) {
					t.Errorf("the dashboard answers %d, its menu lists the page: %t", code, strings.Contains(page, `href="/cloud"`))
				}
				b.answers(t)
				stopServed(t, b.servedBridge)
				if lines := log.Lines(cloudNotStarted); len(lines) != start || !strings.Contains(strings.Join(lines, ""), never.log) {
					t.Errorf("after start %d the log says %q, want one line for each, which names %s", start, lines, never.log)
				}
				b.keeps(t, signInActive)
				beside, err := filepath.Glob(at + "*")
				if err != nil || !slices.Equal(beside, []string{at}) || !bytes.Equal(readFileT(t, at), before) {
					t.Errorf("after start %d the copy's database is not as it was: %q (%v)", start, beside, err)
				}
				b.lockIsFree(t)
				if n > 0 {
					break // one start of each of the others
				}
			}
		})
	}
}

// cloudNotStarted is the log's line where somebody turned the feature on and it does not run.
const cloudNotStarted = "cloud copy: off, though cloudCopy.enabled is on: no sign-in, plan or copy of an earlier run goes on, and its files stay as they are"

// cloudStates are what an earlier run can have left on the disk: each with the file of a write
// that was cut off, which the next start of the sign-in would sweep.
var cloudStates = []struct {
	name, signIn string
	copying      bool // and the database of a copy that the stop interrupted
}{
	{"a sign-in that waits for its code", signInWaiting, false},
	{"a sign-out that is not finished", signInEnding, false},
	{"a library that is signed in, with a copy under way", signInActive, true},
}

// TestWhereCloudCopyRuns: serve decides by the settings alone, before it does anything else
// about 1-bit Cloud. The feature runs unless something turns it off, and where another setting is
// a control plane's only once something turns it on. Where it runs, it is started once, on the
// data directory, and holds a share of its lock. Where it does not, whatever the file or the
// variable say on a bridge of cloudNever, it is not started, nothing holds the lock, and every
// file is there to the byte. The log has one line about that, which names the setting that
// decides, where somebody has turned the feature on, and none elsewhere.
func TestWhereCloudCopyRuns(t *testing.T) {
	type bridge struct {
		name, settings string
		variables      []string // each of them, and what it is set to, in turn
		runs           bool
		log            string // what the log's line names, "" where there is none
	}
	anothers := "deployment:\n  managedSettings: [libraryName]\n" // another setting is a control plane's
	bridges := []bridge{
		{name: "nothing written", runs: true},
		{name: "turned off", settings: cloudCopyOff},
		{name: "turned off by the variable", variables: []string{cloudVar, "false"}},
		{name: "a variable that is neither, turned on in the file", settings: cloudCopyOn, variables: []string{cloudVar, "maybe"}},
		{name: "turned on", settings: cloudCopyOn, runs: true},
		{name: "turned off in the file, on by the variable", settings: cloudCopyOff, variables: []string{cloudVar, "true"}, runs: true},
		{name: "with uploads in the console, nothing written", settings: "upload:\n  enabled: true\n", runs: true},
		{name: "with a console for the internet, nothing written", settings: "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\n" +
			"adminAddress: 127.0.0.1:7789\nautocert:\n  domain: bridge.example.com\n", runs: true},
		{name: "another setting is managed, nothing written", settings: anothers},
		{name: "another setting is managed, turned off", settings: anothers + cloudCopyOff},
		{name: "another setting is managed, turned on", settings: anothers + cloudCopyOn, runs: true},
		{name: "another setting is managed, turned on by the variable", settings: anothers, variables: []string{cloudVar, "true"}, runs: true},
	}
	for _, never := range cloudNever {
		for _, asked := range []struct {
			name           string
			file, variable bool
		}{{"turned on in both", true, true}, {"in the file", true, false}, {"by the variable", false, true}, {"nothing written", false, false}} {
			b := bridge{name: never.name + ", " + asked.name, settings: never.settings}
			if never.variable != "" {
				b.variables = []string{never.variable, "true"}
			}
			if asked.file {
				b.settings += cloudCopyOn
			}
			if asked.variable {
				b.variables = append(b.variables, cloudVar, "true")
			}
			if asked.file || asked.variable {
				b.log = never.log
			}
			bridges = append(bridges, b)
		}
	}
	for _, b := range bridges {
		t.Run(b.name, func(t *testing.T) {
			unsetDirectMediaVars(t)
			noCloudVariable(t)
			for i := 0; i < len(b.variables); i += 2 {
				t.Setenv(b.variables[i], b.variables[i+1])
			}
			for _, state := range cloudStates {
				dir := t.TempDir()
				in := &cloudBridge{cfg: filepath.Join(dir, "bridge.yaml"), data: filepath.Join(dir, "data")}
				in.file = filepath.Join(in.data, cloudcopy.FileName)
				if err := os.Mkdir(in.data, 0o700); err != nil {
					t.Fatal(err)
				}
				writeTokenFile(t, in.cfg, "libraryRoots:\n  - "+dir+"\ndataDir: "+in.data+"\n"+b.settings)
				writeTokenFile(t, in.file, state.signIn)
				writeTokenFile(t, filepath.Join(in.data, ".cloud-copy-123.tmp"), "half of a sign-in")
				if state.copying {
					in.interrupt(t)
				}
				cfg, err := config.Load(in.cfg)
				if err != nil {
					t.Fatal(err)
				}
				before, log := filesBelow(t, dir), loggingtest.Record(t)

				var started []string // the folders it was started on
				var ended func()
				phones := &auth.Store{} // no more than its address is looked at
				start := func(_ context.Context, on string, of *auth.Store, done func()) *cloudcopy.Job {
					started, ended = append(started, on), done
					if of != phones {
						t.Errorf("%s: it was handed another store of paired phones than serve's", state.name)
					}
					return cloudcopy.WithoutLock() // which asks nobody anything
				}
				free := false
				lock := newDataDirHold(func() { free = true })
				job, why, stop := startCloudCopy(t.Context(), cfg, phones, true, lock, start)
				stop()
				lock.done() // as serve itself lets go of it
				if (job != nil) != b.runs || (why == "") != b.runs || len(started) > 1 || slices.Equal(started, []string{in.data}) != b.runs {
					t.Errorf("%s: a job %t, for the reason %q, started on %q, want it to run %t", state.name, job != nil, why, started, b.runs)
				}
				if free == b.runs {
					t.Errorf("%s: the data directory's lock is free: %t, want %t", state.name, free, !b.runs)
				}
				if ended != nil {
					ended()
				}
				if !free {
					t.Errorf("%s: the lock is held after everything has ended", state.name)
				}
				if after := filesBelow(t, dir); !maps.Equal(after, before) {
					t.Errorf("%s: the files are %q, want them as they were: %q", state.name, after, before)
				}
				if lines := log.Lines(cloudNotStarted); len(lines) > 1 || (len(lines) == 1) != (b.log != "") || !strings.Contains(strings.Join(lines, ""), b.log) {
					t.Errorf("%s: the log says %q, want a line that names %q", state.name, lines, b.log)
				}

				// Serve without that lock reads none of the files, and the console says so, but
				// not where the feature does not run at all.
				started = nil
				if job, why, _ := startCloudCopy(t.Context(), cfg, phones, false, nil, start); (job != nil) != b.runs || (why == "") != b.runs || started != nil {
					t.Errorf("%s: without the lock, a job %t, for the reason %q, started on %q", state.name, job != nil, why, started)
				}
			}
		})
	}
}

// TestServeGoesOnWithACopyThatItsStopInterrupted by itself, once it serves: it hands the
// copy what one reads of this bridge, without which the copy would stand as under way for
// good and nothing would come of it.
func TestServeGoesOnWithACopyThatItsStopInterrupted(t *testing.T) {
	b := newCloudBridge(t, cloudCopyOn, signInActive)
	b.interrupt(t)
	b.serve(t)
	b.until(t, "/api/cloud-copy/copy", `"state":"stopped","reason":"other-folders"`)
	b.answers(t)
	stopServed(t, b.servedBridge)
	b.keeps(t, signInActive)
	b.lockIsFree(t)
}

// lockIsFree fails the test unless a next serve could take the data directory's
// lock.
func (b *cloudBridge) lockIsFree(t *testing.T) {
	t.Helper()
	release, err := lockServeDataDir(b.data)
	if err != nil {
		t.Errorf("after serve's stop its data directory's lock is still held: %v", err)
		return
	}
	release()
}

// TestServeWithoutItsLockKeepsTheCloudSignInOff: serve goes on where it can take
// no lock on its data directory, and another process may then be using the same
// file. The sign-in alone is off, and says why: nothing of the file is said or
// changed, and a press does nothing. The rest of the console answers.
func TestServeWithoutItsLockKeepsTheCloudSignInOff(t *testing.T) {
	b := newCloudBridge(t, cloudCopyOn, signInActive)
	b.serve(t, func(o *serveOpts) { o.dataDirTryLock = lockAnswer(errors.ErrUnsupported) })
	if s := b.stderr.String(); !strings.Contains(s, noLockLine) {
		t.Fatalf("serve took its lock, a premise of this test: %s", s)
	}
	st := b.signIn(t, cloudcopy.StateUnavailable) // or the test ends here, before it presses anything
	if st.Reason != "no-lock" || !strings.Contains(st.Message, "lock") || st.Next == "" || st.LibraryURL != "" {
		t.Errorf("without the lock the sign-in says %+v", st)
	}
	for press, with := range cloudPresses {
		code, body, err := postAdminJSON(t.Context(), "http://"+b.console+"/api/cloud-copy/"+press, with)
		if err != nil || code != http.StatusServiceUnavailable || !strings.Contains(body, "cloud_copy_unavailable") {
			t.Errorf("%s without the lock: %d %s (%v), want 503 for cloud_copy_unavailable", press, code, body, err)
		}
	}
	b.answers(t)
	stopServed(t, b.servedBridge)
	b.keeps(t, signInActive)
}

// TestServeStartsBesideASignInItCannotRead: a damaged file, and one this bridge
// may not read, are said on the console and in the log, by the file's name and
// with nothing of what it holds, and are left as they are. The bridge serves,
// and its stop leaves the data directory's lock free.
func TestServeStartsBesideASignInItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		mode       fs.FileMode
		reason     string
	}{
		{"damaged", strings.TrimSuffix(signInActive, `"}`), 0o600, "file-damaged"},
		{"unreadable", signInActive, 0, "file-unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode == 0 && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("mode 0 keeps neither Windows nor root from reading a file")
			}
			log := loggingtest.Record(t)
			b := newCloudBridge(t, cloudCopyOn, tc.body)
			if err := os.Chmod(b.file, tc.mode); err != nil {
				t.Fatal(err)
			}
			b.serve(t)
			if st := b.signIn(t, cloudcopy.StateUnavailable); st.Reason != tc.reason || !strings.Contains(st.Message, cloudcopy.FileName) || st.Next == "" {
				t.Errorf("the sign-in says %+v, want %q, the file's name and what to do", st, tc.reason)
			}
			b.answers(t)
			stopServed(t, b.servedBridge)
			if len(log.Carrying(cloudcopy.FileName)) == 0 {
				t.Error("no line of the log names the file")
			}
			for _, mark := range []string{cloudSecret, cloudToken, cloudGrant} {
				if lines := log.Carrying(mark); len(lines) > 0 || strings.Contains(strings.Join(b.said, "\n"), mark) {
					t.Errorf("%q is in an answer or in the log: %q", mark, lines)
				}
			}
			if info, err := os.Stat(b.file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != tc.mode {
				t.Errorf("the file's mode is %v (%v), want %v", info, err, tc.mode)
			}
			if err := os.Chmod(b.file, 0o600); err != nil {
				t.Fatal(err)
			}
			b.keeps(t, tc.body)
			b.lockIsFree(t)
		})
	}
}

// TestNoSecretOfTheCloudSignInLeavesItsFile: while the file holds both secrets,
// signed in and with a token whose save fails again and again, neither they nor
// the permission's id are in an answer of the console, the log as it stands, its
// downloads (the bug report among them), what serve prints, or, after a real
// `bridge backup`, in any other file of the data directory, the snapshot's
// included. The same searches find what is meant to be there.
func TestNoSecretOfTheCloudSignInLeavesItsFile(t *testing.T) {
	const line = "cloud copy: " // what every line of the sign-in's begins with
	for _, tc := range []struct {
		name, file, state string
		saveFails         bool
	}{
		{"signed in", signInActive, cloudcopy.StateSignedIn, false},
		{"its save failing", signInIssued, cloudcopy.StateFetching, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			persistentMedium(t)
			b := newCloudBridge(t, cloudCopyOn, tc.file)
			var failing atomic.Bool
			failing.Store(tc.saveFails)
			t.Cleanup(atomicwrite.SetSyncDirForTest(func(dir string) error {
				if failing.Load() && filepath.Base(dir) == filepath.Base(b.data) {
					return errors.New("this test's folder does not sync")
				}
				return nil
			}))
			log := ownLog(t)
			b.serve(t)
			b.until(t, "/api/logs/export", line)
			st := b.signIn(t, tc.state)
			if st.NotSaved != tc.saveFails || tc.saveFails == (st.LibraryURL != "") {
				t.Errorf("the sign-in says %+v", st)
			}
			for path, holds := range map[string]string{
				"/api/logs/status": `"available":true`,
				"/api/logs/export?level=all&since=all&redact=false": line,
				"/api/logs/export?level=all&since=all&redact=true":  line,
				"/api/logs/bundle": line,
				"/api/diagnostics": "sqlite",
				"/api/doctor":      "report",
				"/api/settings":    "libraryName",
				"/api/stats":       "libraryName",
			} {
				if code, body := b.get(t, path); code != http.StatusOK || !strings.Contains(body, holds) {
					t.Errorf("%s answers %d without %q, a premise of this test: %s", path, code, holds, body)
				}
			}
			stopServed(t, b.servedBridge)
			failing.Store(false)
			snap := runBackup(t, b.cfg)
			if got := filesHolding(t, snap, "cloudCopy"); !slices.Equal(got, []string{"bridge.yaml"}) || !strings.HasPrefix(snap, b.data) {
				t.Errorf("the switch is in %v of the snapshot %s, want bridge.yaml alone, in the data directory", got, snap)
			}
			if got := filesHolding(t, filepath.Dir(log), line); !slices.Equal(got, []string{filepath.Base(log)}) {
				t.Errorf("the sign-in's lines are in %v, want the log", got)
			}
			said := strings.Join(append(b.said, b.stdout.String(), b.stderr.String()), "\n")
			for _, mark := range []string{cloudSecret, cloudToken, cloudGrant} {
				if got := filesHolding(t, b.data, mark); !slices.Equal(got, []string{cloudcopy.FileName}) {
					t.Errorf("%q is in %v of the data directory, want %s alone", mark, got, cloudcopy.FileName)
				}
				if got := filesHolding(t, filepath.Dir(log), mark); got != nil {
					t.Errorf("%q is in the log", mark)
				}
				if i := strings.Index(said, mark); i >= 0 {
					t.Errorf("%q was said: … %s", mark, said[max(0, i-200):i])
				}
			}
		})
	}
}

// TestARestoreBringsNoCloudSignInBack: a snapshot taken while the bridge was
// signed in, and restored, leaves a sign-in that stands as it is to the byte,
// and brings none back once a sign-out has removed the file: the next start is
// signed out. The plan of a copy, which belongs to that sign-in and to the
// library as it was, is in no snapshot either, and a restore leaves it where it
// is; both go by its files' names, so any bytes do for it here.
func TestARestoreBringsNoCloudSignInBack(t *testing.T) {
	const planned = "the plan of a copy"
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error { return nil }))
	persistentMedium(t)
	b := newCloudBridge(t, cloudCopyOn, signInActive)
	plan := []string{cloudcopy.PlanFileName, cloudcopy.PlanFileName + "-wal"}
	for _, name := range plan {
		writeTokenFile(t, filepath.Join(b.data, name), planned)
	}
	snap := runBackup(t, b.cfg)
	if got := filesHolding(t, snap, planned); got != nil {
		t.Errorf("the plan is in %v of the snapshot", got)
	}
	restore := func(left string) {
		t.Helper()
		if code, stdout, stderr := runRestoreYes(t, b.cfg, snap); code != 0 {
			t.Fatalf("restore exited %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		b.keeps(t, left)
		for _, name := range plan {
			if got := string(readFileT(t, filepath.Join(b.data, name))); got != planned {
				t.Errorf("after the restore %s holds %q", name, got)
			}
		}
	}
	restore(signInActive)
	if err := os.Remove(b.file); err != nil {
		t.Fatal(err)
	}
	restore("")
	b.serve(t)
	b.signIn(t, cloudcopy.StateSignedOut)
}

// TestTheHomeNetworkSocketSaysNothingOfTheCloudSignIn: serve's console on the
// home network, which asks for no password, answers a neighbour, but not about
// the sign-in, a plan or a copy; its loopback socket does. That the presses are
// refused there too is internal/admin's test, whose sign-in can ask nobody.
func TestTheHomeNetworkSocketSaysNothingOfTheCloudSignIn(t *testing.T) {
	adminLn := holdAdmin(t)
	cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "adminLANAddress: \""+serveLANAddr+"\"\n"+cloudCopyOn)
	s := startLANServe(t, cfg, adminLn, newServeBox(serveLANAddr+"/24"))
	defer s.stop(t)
	waitLANState(t, s, "listening", lanListening)
	neighbour := s.box.client(t, "192.168.88.5")
	for path, want := range map[string]struct {
		code int
		says string
	}{
		"/api/stats":             {http.StatusOK, "libraryName"},
		"/api/cloud-copy/status": {http.StatusForbidden, "cloud_copy_not_here"},
		"/api/cloud-copy/plan":   {http.StatusForbidden, "cloud_copy_not_here"},
		"/api/cloud-copy/plan/files?plan=any&group=to-send":  {http.StatusForbidden, "cloud_copy_not_here"},
		"/api/cloud-copy/copy":                               {http.StatusForbidden, "cloud_copy_not_here"},
		"/api/cloud-copy/copy/files?plan=any&outcome=copied": {http.StatusForbidden, "cloud_copy_not_here"},
	} {
		resp, err := neighbour.Get("http://" + serveLANAddr + ":" + lanPortOf(t, adminLn) + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != want.code || !strings.Contains(string(body), want.says) {
			t.Errorf("a neighbour asking for %s got %d %s (%v), want %d with %q", path, resp.StatusCode, body, err, want.code, want.says)
		}
	}
	var st cloudcopy.Status
	if err := fetchAdminJSON(t.Context(), s.admin, "/api/cloud-copy/status", &st); err != nil || st.State != cloudcopy.StateSignedOut {
		t.Errorf("the loopback socket says %+v (%v), want signed out", st, err)
	}
}

// TestACloudCopyWriteThatOutlivesTheStopKeepsTheLock: a write of the sign-in's
// file whose sync does not return holds up serve's stop for the shutdown's grace
// and no longer. The data directory's lock stays held past it, once serve itself
// has let go, until the write has ended, so that no next serve reads a file this
// one may still replace.
func TestACloudCopyWriteThatOutlivesTheStopKeepsTheLock(t *testing.T) {
	persistentMedium(t)
	log := loggingtest.Record(t)
	parked, letGo := make(chan struct{}), make(chan struct{})
	var park, free sync.Once
	release := func() { free.Do(func() { close(letGo) }) }
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error {
		park.Do(func() { close(parked) })
		<-letGo
		return nil
	}))
	dir := t.TempDir()
	writeTokenFile(t, filepath.Join(dir, cloudcopy.FileName), signInWaiting) // which a start writes once more
	released := make(chan struct{})
	lock := newDataDirHold(func() { close(released) })
	phones, err := auth.OpenStore(filepath.Join(dir, tokensFileName))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataDir: dir}
	job, _, stop := startCloudCopy(t.Context(), cfg, phones, true, lock, nil)
	t.Cleanup(func() {
		release()
		awaitRun(t, job.Done(), "the sign-in's goroutine, its write let go")
	})
	awaitRun(t, parked, "the write's sync")

	began := time.Now()
	stop()
	lock.done()
	if took := time.Since(began); took < shutdownGrace {
		t.Errorf("the stop took %v beside a write under way, want the grace of %v", took, shutdownGrace)
	}
	if lines := log.Carrying("keeps the data directory's lock"); len(lines) != 1 {
		t.Errorf("the log says %q of the write that outlived the stop, want one line", lines)
	}
	select {
	case <-released:
		t.Error("the data directory's lock is free while a write of the sign-in is under way")
	default:
	}
	release()
	awaitRun(t, job.Done(), "the sign-in's goroutine")
	awaitRun(t, released, "the lock's release")
}
