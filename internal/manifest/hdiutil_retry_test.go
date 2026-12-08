package manifest

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/testverdict"
)

// The macOS mount cases (nested_roots_mount_test.go, watcher_mount_test.go)
// attach and detach a disk image with hdiutil. Backlog B1046: on CI's macOS
// runner the forced detach returned exit status 16, hdiutil's "Resource
// busy", twice, each time on a tree that changed nothing near it, and each
// rerun passed; the holder is unknown. So the helpers run hdiutil's detach,
// and every attach but a case's first, again while it answers 16, five runs
// at most, and a failure says every run's status and output and who holds
// the volume or the image. The retry's parts are here, with no build tag, so
// every host the gate runs tests them; the helpers that run hdiutil are
// darwin's.

// hdiutilBusyStatus is the exit status hdiutil answers for "Resource busy"
// (EBUSY).
const hdiutilBusyStatus = 16

// hdiutilAttempts is how many times a helper runs an hdiutil command that
// answers busy.
const hdiutilAttempts = 5

// hdiutilBackoff is the wait before each run after the first: 3.75 s in all,
// so a detach and a later attach that both run out wait 7.5 s, inside the
// part of the test binary's deadline backoffWithin leaves them.
var hdiutilBackoff = [hdiutilAttempts - 1]time.Duration{
	250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
}

// hdiutilBusy reports whether err is hdiutil's busy answer: an
// *exec.ExitError whose process exited with hdiutilBusyStatus. Another
// status, a process a signal ended, an error that is no exit and nil are
// not.
func hdiutilBusy(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == hdiutilBusyStatus
}

// hdiutilGone reports a run failing as a gone device's detach: exit status 1, No such file or directory.
func hdiutilGone(a attempt) bool {
	var exit *exec.ExitError
	return errors.As(a.err, &exit) && exit.ExitCode() == 1 && bytes.Contains(a.out, []byte("No such file or directory"))
}

// attempt is one run of a command retryBusy made: what it printed and how it
// ended.
type attempt struct {
	out []byte
	err error
}

// retryBusy runs run until it succeeds, fails with an error busy does not
// match (at once, never again), or has run attempts times, attempts being one
// at least. Between two runs it calls wait with the index of the run that
// answered busy, 0 for the first, and stops where wait answers false; it
// never sleeps itself. It returns every run's output and error, in order: the
// last one's error is its outcome.
func retryBusy(attempts int, run func() ([]byte, error), busy func(error) bool, wait func(int) bool) []attempt {
	var tries []attempt
	for i := 0; i < attempts; i++ {
		out, err := run()
		tries = append(tries, attempt{out, err})
		if err == nil || !busy(err) || i == attempts-1 || !wait(i) {
			break
		}
	}
	return tries
}

// backoffWithin returns retryBusy's wait over hdiutilBackoff: after run i it
// sleeps hdiutilBackoff[i] through sleep, unless that sleep would end past
// the test binary's deadline less watchWaitReserve, or less half of what is
// left where that is less (watchGiveUp's rule): then it sleeps nothing and
// stops the retry, so the case fails with what its runs said while there is
// time to say it.
func backoffWithin(deadline func() (time.Time, bool), sleep func(time.Duration)) func(int) bool {
	return func(i int) bool {
		d := hdiutilBackoff[i]
		if end, ok := deadline(); ok {
			left := time.Until(end)
			if d > left-min(watchWaitReserve, left/2) {
				return false
			}
		}
		sleep(d)
		return true
	}
}

// boundWithin is bound, or half of what the test binary's deadline leaves if less.
func boundWithin(deadline func() (time.Time, bool), bound time.Duration) time.Duration {
	if end, ok := deadline(); ok {
		return min(bound, time.Until(end)/2)
	}
	return bound
}

// describeAttempts lists every run retryBusy made, one line each: how it
// ended and what it printed, so a failure says each answer hdiutil gave; first,
// what was taken right after the first run (its holders), follows that run's line.
func describeAttempts(tries []attempt, first string) string {
	var b strings.Builder
	for i, a := range tries {
		status := "exit status 0"
		if a.err != nil {
			status = a.err.Error()
		}
		fmt.Fprintf(&b, "run %d: %s, output %q\n", i+1, status, bytes.TrimSpace(a.out))
		if i == 0 {
			b.WriteString(first)
		}
	}
	return b.String()
}

// plistDevEntries returns every dev-entry an hdiutil -plist answer names, in
// its order: an attach's system-entities, or those of each image hdiutil info
// lists.
func plistDevEntries(plist []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(plist))
	var entries []string
	key := ""
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		var text string
		if start.Name.Local == "key" || start.Name.Local == "string" {
			if err := dec.DecodeElement(&text, &start); err != nil {
				return nil, err
			}
		}
		if start.Name.Local == "string" && key == "dev-entry" {
			entries = append(entries, text)
		}
		key = ""
		if start.Name.Local == "key" {
			key = text
		}
	}
}

// wholeDiskNode is a whole disk's device node, never a slice of one:
// /dev/disk4, not /dev/disk4s1.
var wholeDiskNode = regexp.MustCompile(`^/dev/disk[0-9]+$`)

// wholeDisk picks the whole disk an attach's plist names first: the image's
// own, which hdiutil lists ahead of its slices.
func wholeDisk(plist []byte) (string, error) {
	entries, err := plistDevEntries(plist)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if wholeDiskNode.MatchString(e) {
			return e, nil
		}
	}
	return "", fmt.Errorf("no whole disk among the dev-entries %q", entries)
}

// plistNode is an XML property list's element: name, text, children (a dict's keys and values).
type plistNode struct {
	XMLName xml.Name
	Text    string      `xml:",chardata"`
	Kids    []plistNode `xml:",any"`
}

// dict is the dict n's values by key: no text, a key (text alone) and its value in turn, no key twice.
func (n plistNode) dict() (map[string]plistNode, bool) {
	m, ok := map[string]plistNode{}, n.XMLName.Local == "dict" && strings.TrimSpace(n.Text) == "" && len(n.Kids)%2 == 0
	for i := 0; ok && i < len(n.Kids); i += 2 {
		ok, m[n.Kids[i].Text] = n.Kids[i].XMLName.Local == "key" && len(n.Kids[i].Kids) == 0, n.Kids[i+1]
	}
	return m, ok && len(m) == len(n.Kids)/2
}

// dicts is the array n's dicts (dict), where n is an array of dicts alone and no text.
func (n plistNode) dicts() (ds []map[string]plistNode, ok bool) {
	ok = n.XMLName.Local == "array" && strings.TrimSpace(n.Text) == ""
	for _, k := range n.Kids {
		d, dok := k.dict()
		ds, ok = append(ds, d), ok && dok
	}
	return ds, ok
}

// str is the string n's text, where n is a string with no child.
func (n plistNode) str() (string, bool) {
	return n.Text, n.XMLName.Local == "string" && len(n.Kids) == 0
}

// listedIn reads hdiutil info -plist: the devices of each image whose image-path (str) is self (listedAs), and whether
// one is; outside its grammar, a plist of one dict and no text amid whitespace and comments, none. At top level, the
// loop accepts processing instructions targeting `xml` and directives whose bytes start with `DOCTYPE` only before
// the root, in any count or relative order.
func listedIn(plist []byte, self string) (devices []string, named bool, err error) {
	dec, root, roots, ok := xml.NewDecoder(bytes.NewReader(plist)), plistNode{}, 0, true
	var tok xml.Token
	for tok, err = dec.Token(); err == nil; tok, err = dec.Token() {
		switch tk := tok.(type) {
		case xml.StartElement:
			roots, ok = roots+1, dec.DecodeElement(&root, &tk) == nil && ok
		case xml.CharData:
			ok = ok && len(bytes.TrimSpace(tk)) == 0
		case xml.ProcInst:
			ok = ok && tk.Target == "xml" && roots == 0
		case xml.Directive:
			ok = ok && bytes.HasPrefix(tk, []byte("DOCTYPE")) && roots == 0
		}
	}
	top, ok := map[string]plistNode(nil), ok && errors.Is(err, io.EOF) && roots == 1 && root.XMLName.Local == "plist" && strings.TrimSpace(root.Text) == "" && len(root.Kids) == 1
	if ok {
		top, ok = root.Kids[0].dict()
	}
	images, iok := top["images"].dicts()
	for _, img := range images {
		path, pok := img["image-path"].str()
		ents, eok := img["system-entities"].dicts()
		mine := pok && listedAs(path) == self
		named, ok = named || mine, ok && pok && eok
		for _, e := range ents {
			dev, dok := e["dev-entry"].str()
			if ok = ok && dok; mine {
				devices = append(devices, dev)
			}
		}
	}
	if !ok || !iok {
		return nil, false, fmt.Errorf("no inventory (%v): %q", err, plist)
	}
	return devices, named, nil
}

// listedAs is a path hdiutil info lists, its links resolved as the image's
// own path is: through its folder where its file is gone, else as written.
func listedAs(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	} else if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return filepath.Clean(p)
}

// hdiutilRole, the first operand after the flags, makes this test binary run
// again a stand-in for hdiutil, or for a process that exits as told
// (TestHdiutilHelperProcess); its mode follows, then, for a script, the state
// folder and hdiutil's own arguments. Nothing in the environment selects it.
const hdiutilRole = "hdiutil-helper"

// hdiutilHanging is what the helper in mode hang says before it waits.
const hdiutilHanging = "hdiutil helper: hanging"

// scriptedDevice is the whole disk the scripted hdiutil's attach names.
const scriptedDevice = "/dev/disk9"

// scriptedAttachPlist is the plist the scripted hdiutil's attach prints, in
// the shape of hdiutil attach -plist: the whole disk, then the slice mounted
// at %s.
const scriptedAttachPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>system-entities</key>
	<array>
		<dict>
			<key>content-hint</key>
			<string>GUID_partition_scheme</string>
			<key>dev-entry</key>
			<string>/dev/disk9</string>
			<key>potentially-mountable</key>
			<false/>
		</dict>
		<dict>
			<key>content-hint</key>
			<string>48465300-0000-11AA-AA11-00306543ECAC</string>
			<key>dev-entry</key>
			<string>/dev/disk9s1</string>
			<key>mount-point</key>
			<string>%s</string>
			<key>potentially-mountable</key>
			<true/>
		</dict>
	</array>
</dict>
</plist>
`

// scriptedInfoPlist is the plist the scripted hdiutil info prints, in the
// shape of hdiutil info -plist: an image whose file is gone, then the entry
// %s (scriptedInfoEntry), if any.
const scriptedInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>framework</key>
	<string>683</string>
	<key>images</key>
	<array>
		<dict>
			<key>image-path</key>
			<string>/private/var/tmp/other.dmg</string>
			<key>system-entities</key>
			<array>
				<dict>
					<key>dev-entry</key>
					<string>/dev/disk2</string>
				</dict>
			</array>
		</dict>%s
	</array>
</dict>
</plist>
`

// scriptedInfoEntry is an image as hdiutil info lists it: its file %s on
// the device %s.
const scriptedInfoEntry = `
		<dict>
			<key>image-path</key>
			<string>%s</string>
			<key>system-entities</key>
			<array>
				<dict>
					<key>dev-entry</key>
					<string>%s</string>
				</dict>
			</array>
		</dict>`

// TestHdiutilHelperProcess is the helper the hdiutil retry's tests run as a
// second process; it skips without its role, and refuses operands it does not
// take, saying so, with exit status 2. Its modes:
//
//   - exit16, exit1, exit2: exits with that status at once, saying nothing.
//   - hang: says hdiutilHanging, then waits a minute, for its parent to end it
//     with a signal.
//   - script: a scripted hdiutil over the state folder that follows, given the
//     rest of its operands (scriptedHdiutil).
func TestHdiutilHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != hdiutilRole {
		t.Skip("the hdiutil retry's helper process: run by its tests alone")
	}
	if len(args) > 2 && args[1] == "script" {
		os.Exit(scriptedHdiutil(args[2], args[3:]))
	}
	switch strings.Join(args[1:], " ") {
	case "exit16":
		os.Exit(hdiutilBusyStatus)
	case "exit1":
		os.Exit(1)
	case "exit2":
		os.Exit(2)
	case "hang":
		fmt.Println(hdiutilHanging)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	fmt.Fprintf(os.Stderr, "unknown mode %q\n", args[1:])
	os.Exit(2)
}

// TestInheritedHdiutilSelector: an ordinary run of the hdiutil retry's
// helper, given the mode and the state folder its parent once set (their old
// spellings, literal), with operands after its flags or none, skips at once in
// every mode, writing nothing in its decoy; so does its clean twin.
func TestInheritedHdiutilSelector(t *testing.T) {
	for _, c := range []struct {
		name, mode string
		args       []string
	}{{"ordinary", "script", nil}, {"script_write", "script", []string{"--", "info", "-plist"}},
		{"exit16", "exit16", nil}, {"exit1", "exit1", nil}, {"exit2", "exit2", nil}, {"hang", "hang", nil}} {
		t.Run(c.name, func(t *testing.T) {
			root := selectorRoot(t)
			decoy := filepath.Join(root, "decoy")
			env := []string{"BRIDGE_HDIUTIL_HELPER=" + c.mode}
			if c.mode == "script" {
				env = append(env, "BRIDGE_HDIUTIL_STATE="+decoy)
			}
			if c.args != nil { // a plan for the subcommand its operands name
				if err := os.WriteFile(filepath.Join(decoy, "info"), []byte("16"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, e := range [][]string{env, nil} {
				out, err := ordinaryRun(t, root, "TestHdiutilHelperProcess", e, c.args...)
				testverdict.RequireNamed(t, out, err, "TestHdiutilHelperProcess", "SKIP")
			}
		})
	}
}

// TestScriptedHdiutilRefusesMalformedCommands: the scripted hdiutil given a
// subcommand it does not answer, or operands outside that subcommand's form,
// exits 2 saying so before it records a call or reads a plan.
func TestScriptedHdiutilRefusesMalformedCommands(t *testing.T) {
	a := []string{"attach", "-plist", "-nobrowse", "-noautoopen", "-noverify", "-mountpoint", filepath.Join(t.TempDir(), "m"), filepath.Join(t.TempDir(), "i")}
	with := func(i int, v string) []string { return slices.Replace(slices.Clone(a), i, i+1, v) }
	for name, args := range map[string][]string{"unknown_subcommand": {"bogus"}, "info_extra_operand": {"info", "-plist", "extra"},
		"attach_wrong_flag": with(4, "-verify"), "attach_empty_mountpoint": with(6, ""), "attach_missing_image": a[:7],
		"attach_empty_image": with(7, ""), "detach_empty_target": {"detach", "-force", ""}, "detach_extra_operand": {"detach", "-force", a[6], "extra"},
		"attach_relative_mountpoint": with(6, "m"), "attach_flag_mountpoint": with(6, "-quiet"), "attach_relative_image": with(7, "i"),
		"attach_flag_image": with(7, "-quiet"), "detach_relative_target": {"detach", "-force", "m"}, "detach_flag_target": {"detach", "-force", "-quiet"}} {
		t.Run(name, func(t *testing.T) {
			root := selectorRoot(t)
			decoy := filepath.Join(root, "decoy")
			if name == "info_extra_operand" && os.WriteFile(filepath.Join(decoy, "info"), []byte("mine"), 0o644) != nil {
				t.Fatal("the info plan was not written")
			}
			says := cmp.Or(map[string]string{"bogus": `unknown scripted subcommand "bogus"`}[args[0]], "invalid scripted "+args[0]+" operands")
			out, err := ordinaryRun(t, root, "TestHdiutilHelperProcess", nil, append([]string{"--", hdiutilRole, "script", decoy}, args...)...)
			if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(out, says) {
				t.Errorf("%q = %v, want exit status 2 saying %q:\n%s", args, err, says, out)
			}
		})
	}
}

// TestTheScriptedHdiutilAnswersItsThreeForms: attach, info, then detach by the
// mount path, the paths holding spaces: each exits 0, the attach's plist names
// its mount point, each counter moves once and calls records them in order.
func TestTheScriptedHdiutilAnswersItsThreeForms(t *testing.T) {
	state := t.TempDir()
	mount, calls := filepath.Join(state, "mount point"), ""
	for _, args := range [][]string{{"attach", "-plist", "-nobrowse", "-noautoopen", "-noverify", "-mountpoint", mount, filepath.Join(state, "disk image.dmg")},
		{"info", "-plist"}, {"detach", "-force", mount}} {
		if err := os.WriteFile(filepath.Join(state, args[0]), []byte(cmp.Or(map[string]string{"info": "mine"}[args[0]], "0")), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(os.Args[0], append([]string{"-test.run=^TestHdiutilHelperProcess$", "--", hdiutilRole, "script", state}, args...)...).Output()
		count, _ := os.ReadFile(filepath.Join(state, args[0]+".count"))
		if calls += strings.Join(args, " ") + "\n"; err != nil || string(count) != "1" || args[0] == "attach" && !strings.Contains(string(out), "<string>"+html.EscapeString(mount)+"</string>") {
			t.Errorf("%s = %v, its counter %q:\n%s", args[0], err, count, out)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(state, "calls")); string(got) != calls {
		t.Errorf("the calls %q, want %q", got, calls)
	}
}

// scriptedForms is each call the scripted hdiutil answers, as the helpers make
// it (nested_roots_mount_test.go), "" standing for a path: an absolute one.
var scriptedForms = map[string][]string{"info": {"info", "-plist"}, "detach": {"detach", "-force", ""},
	"attach": {"attach", "-plist", "-nobrowse", "-noautoopen", "-noverify", "-mountpoint", "", ""}}

// scriptedHdiutil answers one call of the scripted hdiutil, refusing one outside scriptedForms before any write, and returns its
// exit status. It appends the call's arguments to the state folder's calls
// file, answering each with its subcommand's next planned answer: a status, its exit status (an
// attach's 0 printing scriptedAttachPlist, slices with no whole disk; info a non-zero one alone),
// or info's mine or other (b1046.dmg, other.dmg on scriptedDevice), elsewhere, gone, empty, bare or text.
func scriptedHdiutil(state string, args []string) int {
	if !filepath.IsAbs(state) || len(args) == 0 {
		fmt.Fprintln(os.Stderr, "no absolute state folder, or no subcommand")
		return 2
	}
	if form, ok := scriptedForms[args[0]]; !ok {
		fmt.Fprintf(os.Stderr, "unknown scripted subcommand %q\n", args[0])
		return 2
	} else if !slices.EqualFunc(args, form, func(a, f string) bool { return f == "" && filepath.IsAbs(a) || f != "" && a == f }) {
		fmt.Fprintf(os.Stderr, "invalid scripted %s operands %q\n", args[0], args[1:])
		return 2
	}
	calls, err := os.OpenFile(filepath.Join(state, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = fmt.Fprintln(calls, strings.Join(args, " "))
		if cerr := calls.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	sub := args[0]
	plan, err := os.ReadFile(filepath.Join(state, sub))
	if err != nil {
		fmt.Fprintf(os.Stderr, "no plan for scripted %s: %v\n", sub, err)
		return 2
	}
	counter := filepath.Join(state, sub+".count")
	n := 0
	if b, err := os.ReadFile(counter); err == nil {
		n, _ = strconv.Atoi(string(b))
	}
	if err := os.WriteFile(counter, []byte(strconv.Itoa(n+1)), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	statuses := strings.Fields(string(plan))
	if n >= len(statuses) {
		fmt.Fprintf(os.Stderr, "no answer planned for %s call %d\n", sub, n+1)
		return 2
	}
	self, other := html.EscapeString(filepath.Join(state, "b1046.dmg")), html.EscapeString(filepath.Join(state, "other.dmg"))
	info := map[string]string{
		"mine":      fmt.Sprintf(scriptedInfoPlist, fmt.Sprintf(scriptedInfoEntry, self, scriptedDevice)),
		"other":     fmt.Sprintf(scriptedInfoPlist, fmt.Sprintf(scriptedInfoEntry, other, scriptedDevice)),
		"elsewhere": fmt.Sprintf(scriptedInfoPlist, fmt.Sprintf(scriptedInfoEntry, self, "/dev/disk8")),
		"gone":      fmt.Sprintf(scriptedInfoPlist, ""), "empty": "", "bare": "<plist/>", "text": "hdiutil: no images\n",
	}
	at, plist := "", scriptedAttachPlist
	if i := slices.Index(args, "-mountpoint"); i >= 0 && i+1 < len(args) {
		at = html.EscapeString(args[i+1])
	}
	if out, ok := info[statuses[n]]; ok && sub == "info" {
		fmt.Print(out)
		return 0
	} else if statuses[n] == "slices" && sub == "attach" {
		plist, statuses[n] = strings.Replace(plist, "<string>/dev/disk9</string>", "<string>/dev/disk9s2</string>", 1), "0"
	}
	status, err := strconv.Atoi(statuses[n])
	if err != nil || sub == "info" && status == 0 {
		fmt.Fprintf(os.Stderr, "no answer %q for %s\n", statuses[n], sub)
		return 2
	} else if why := map[int]string{hdiutilBusyStatus: "Resource busy", 1: "No such file or directory"}[status]; status != 0 {
		fmt.Fprintf(os.Stderr, "hdiutil: %s failed - %s\n", sub, cmp.Or(why, "status "+statuses[n]))
	} else if sub == "attach" {
		fmt.Printf(plist, at)
	}
	return status
}

// helperExit runs this test binary as the helper in mode and returns the
// error its run answered, requiring the run silent, as a status child is.
func helperExit(t *testing.T, mode string) error {
	t.Helper()
	out, err := exec.Command(os.Args[0], "-test.run=^TestHdiutilHelperProcess$", "-test.timeout=2m", "--", hdiutilRole, mode).CombinedOutput()
	if len(out) != 0 {
		t.Fatalf("the helper in mode %s said %q (%v), want nothing", mode, out, err)
	}
	return err
}

// exitErrors runs the helper once for each mode and returns what each run
// answered, requiring each a real *exec.ExitError with the status it was
// told.
func exitErrors(t *testing.T) (busy, exit1 error) {
	t.Helper()
	busy, exit1 = helperExit(t, "exit16"), helperExit(t, "exit1")
	for _, c := range []struct {
		err  error
		want int
	}{{busy, hdiutilBusyStatus}, {exit1, 1}} {
		var exit *exec.ExitError
		if !errors.As(c.err, &exit) || exit.ExitCode() != c.want {
			t.Fatalf("premise: the helper answered %v, want an *exec.ExitError of exit status %d", c.err, c.want)
		}
	}
	return busy, exit1
}

// scriptedRuns is a command for retryBusy that answers its i-th run with
// answers[i] and counts its runs; a run past them fails the case.
type scriptedRuns struct {
	t       *testing.T
	answers []attempt
	runs    int
}

func (s *scriptedRuns) run() ([]byte, error) {
	s.t.Helper()
	if s.runs >= len(s.answers) {
		s.t.Fatalf("run %d: the command was run more times than it has answers", s.runs+1)
	}
	a := s.answers[s.runs]
	s.runs++
	return a.out, a.err
}

// recordedWaits is retryBusy's wait as the helpers make it (backoffWithin),
// with a sleeper that records what it was asked to sleep instead of sleeping,
// and the index of every call.
type recordedWaits struct {
	indexes []int
	slept   []time.Duration
}

func (w *recordedWaits) wait(deadline func() (time.Time, bool)) func(int) bool {
	inner := backoffWithin(deadline, func(d time.Duration) { w.slept = append(w.slept, d) })
	return func(i int) bool {
		w.indexes = append(w.indexes, i)
		return inner(i)
	}
}

// noDeadline is a test binary's deadline where it runs with none.
func noDeadline() (time.Time, bool) { return time.Time{}, false }

// requireRuns requires retryBusy's answer to hold exactly the outputs want,
// in order, ending with the error last.
func requireRuns(t *testing.T, tries []attempt, last error, want ...string) {
	t.Helper()
	var got []string
	for _, a := range tries {
		got = append(got, string(a.out))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the retry returned the outputs %q, want %q", got, want)
	}
	if err := tries[len(tries)-1].err; err != last {
		t.Fatalf("the retry ended with %v, want %v", err, last)
	}
}

// TestACommandBusyTwiceThenSucceedingRunsThreeTimes: the retry runs a command
// that answers busy twice again until it succeeds, waiting after the first
// two runs alone.
func TestACommandBusyTwiceThenSucceedingRunsThreeTimes(t *testing.T) {
	busy, _ := exitErrors(t)
	cmd := &scriptedRuns{t: t, answers: []attempt{{[]byte("busy 1"), busy}, {[]byte("busy 2"), busy}, {[]byte("done"), nil}, {[]byte("again"), nil}}}
	waits := &recordedWaits{}
	tries := retryBusy(hdiutilAttempts, cmd.run, hdiutilBusy, waits.wait(noDeadline))
	if cmd.runs != 3 {
		t.Fatalf("the command ran %d times, want 3", cmd.runs)
	}
	requireRuns(t, tries, nil, "busy 1", "busy 2", "done")
	if want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond}; !slices.Equal(waits.indexes, []int{0, 1}) || !slices.Equal(waits.slept, want) {
		t.Fatalf("the retry waited after runs %v, sleeping %v; want after 0 and 1, sleeping %v", waits.indexes, waits.slept, want)
	}
}

// TestACommandBusyEveryTimeRunsFiveTimesAndFails: a command that answers busy
// every time runs five times, waits the whole backoff between them and none
// after the last, and fails, every run's output returned and described.
func TestACommandBusyEveryTimeRunsFiveTimesAndFails(t *testing.T) {
	busy, _ := exitErrors(t)
	var answers []attempt
	for i := 1; i <= hdiutilAttempts+1; i++ {
		answers = append(answers, attempt{[]byte("busy " + strconv.Itoa(i)), busy})
	}
	cmd := &scriptedRuns{t: t, answers: answers}
	waits := &recordedWaits{}
	tries := retryBusy(hdiutilAttempts, cmd.run, hdiutilBusy, waits.wait(noDeadline))
	if cmd.runs != 5 {
		t.Fatalf("the command ran %d times, want 5", cmd.runs)
	}
	requireRuns(t, tries, busy, "busy 1", "busy 2", "busy 3", "busy 4", "busy 5")
	if want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}; !slices.Equal(waits.indexes, []int{0, 1, 2, 3}) || !slices.Equal(waits.slept, want) {
		t.Fatalf("the retry waited after runs %v, sleeping %v; want after 0, 1, 2 and 3, sleeping %v", waits.indexes, waits.slept, want)
	}
	said := describeAttempts(tries, "")
	for i := 1; i <= hdiutilAttempts; i++ {
		if want := fmt.Sprintf("run %d: exit status 16, output %q\n", i, "busy "+strconv.Itoa(i)); !strings.Contains(said, want) {
			t.Errorf("the description does not say %q:\n%s", want, said)
		}
	}
	snapshot := "holders after run 1: known\n"
	if got := describeAttempts(tries[:1], snapshot); got != "run 1: exit status 16, output \"busy 1\"\n"+snapshot {
		t.Errorf("one run and its snapshot are described %q, want the run's line, then the snapshot", got)
	}
}

// TestACommandFailingWithAnotherStatusRunsOnce: a command that answers exit
// status 1 is never run again, and nothing is waited.
func TestACommandFailingWithAnotherStatusRunsOnce(t *testing.T) {
	_, exit1 := exitErrors(t)
	cmd := &scriptedRuns{t: t, answers: []attempt{{[]byte("no"), exit1}, {[]byte("done"), nil}}}
	waits := &recordedWaits{}
	tries := retryBusy(hdiutilAttempts, cmd.run, hdiutilBusy, waits.wait(noDeadline))
	if cmd.runs != 1 {
		t.Fatalf("the command ran %d times, want once", cmd.runs)
	}
	requireRuns(t, tries, exit1, "no")
	if len(waits.indexes) != 0 {
		t.Fatalf("the retry waited after runs %v, want no wait", waits.indexes)
	}
}

// TestABusyRunThenAnotherStatusStopsAtTheSecond: busy, then exit status 1,
// then a run that would succeed: the retry stops at the second run, with one
// wait between, both outputs in order and status 1 its outcome.
func TestABusyRunThenAnotherStatusStopsAtTheSecond(t *testing.T) {
	busy, exit1 := exitErrors(t)
	cmd := &scriptedRuns{t: t, answers: []attempt{{[]byte("busy"), busy}, {[]byte("no such device"), exit1}, {[]byte("done"), nil}}}
	waits := &recordedWaits{}
	tries := retryBusy(hdiutilAttempts, cmd.run, hdiutilBusy, waits.wait(noDeadline))
	if cmd.runs != 2 {
		t.Fatalf("the command ran %d times, want twice", cmd.runs)
	}
	requireRuns(t, tries, exit1, "busy", "no such device")
	if !slices.Equal(waits.indexes, []int{0}) || !slices.Equal(waits.slept, []time.Duration{250 * time.Millisecond}) {
		t.Fatalf("the retry waited after runs %v, sleeping %v; want after 0 alone, sleeping 250ms", waits.indexes, waits.slept)
	}
}

// TestTheBackoffStopsTheRetryNearTheDeadline: where the next wait would end
// inside what the deadline leaves for the case's report, the wait sleeps
// nothing and the retry stops with the busy run its outcome.
func TestTheBackoffStopsTheRetryNearTheDeadline(t *testing.T) {
	busy, _ := exitErrors(t)
	cmd := &scriptedRuns{t: t, answers: []attempt{{[]byte("busy"), busy}, {[]byte("done"), nil}}}
	waits := &recordedWaits{}
	end := time.Now().Add(100 * time.Millisecond)
	tries := retryBusy(hdiutilAttempts, cmd.run, hdiutilBusy, waits.wait(func() (time.Time, bool) { return end, true }))
	if cmd.runs != 1 {
		t.Fatalf("the command ran %d times, want once", cmd.runs)
	}
	requireRuns(t, tries, busy, "busy")
	if !slices.Equal(waits.indexes, []int{0}) || len(waits.slept) != 0 {
		t.Fatalf("the retry waited after runs %v, sleeping %v; want one wait, after run 0, that slept nothing", waits.indexes, waits.slept)
	}
}

// TestTheBackoffKeepsHalfOfWhatTheDeadlineLeaves: 250 ms is refused with 400 ms
// left and slept with 600 ms or an hour (left/2 governs: watchWaitReserve is 30 s).
func TestTheBackoffKeepsHalfOfWhatTheDeadlineLeaves(t *testing.T) {
	for left, want := range map[time.Duration][]time.Duration{400 * time.Millisecond: nil, 600 * time.Millisecond: {250 * time.Millisecond}, time.Hour: {250 * time.Millisecond}} {
		waits := &recordedWaits{}
		if ok := waits.wait(func() (time.Time, bool) { return time.Now().Add(left), true })(0); ok != (want != nil) || !slices.Equal(waits.slept, want) {
			t.Errorf("with %v left the first wait answered %v, sleeping %v; want %v", left, ok, waits.slept, want)
		}
	}
}

// TestHdiutilBusyIsExitStatus16Alone: the predicate takes a process's exit
// status 16 for busy, and nothing else: another status, an error that only
// says the words, nil, and a process a signal ended.
func TestHdiutilBusyIsExitStatus16Alone(t *testing.T) {
	busy, exit1 := exitErrors(t)
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"exit status 16", busy, true},
		{"exit status 1", exit1, false},
		{"an error that is no exit", errors.New("exit status 16"), false},
		{"nil", nil, false},
	} {
		if got := hdiutilBusy(c.err); got != c.want {
			t.Errorf("%s: hdiutilBusy(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
	t.Run("a process a signal ended", func(t *testing.T) {
		if err := killedHelper(t); hdiutilBusy(err) {
			t.Errorf("hdiutilBusy(%v) = true, want false", err)
		}
	})
}

// killedHelper is the error of the helper's run a signal ended, once it said
// it hangs (within 30 s, however early its stdout ends); Windows, which ends it
// with an exit status, skips. A failure says its stderr, read once Wait returned.
func killedHelper(t *testing.T) error {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows ends a process with an exit status, not a signal")
	}
	var stderr bytes.Buffer
	cmd := exec.Command(os.Args[0], "-test.run=^TestHdiutilHelperProcess$", "-test.timeout=2m", "--", hdiutilRole, "hang")
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("the helper did not start: %v", err)
	}
	said, waited := make(chan bool, 1), make(chan error, 1)
	go func() {
		for sc := bufio.NewScanner(stdout); sc.Scan(); {
			if sc.Text() == hdiutilHanging {
				said <- true
				break
			}
		}
		waited <- cmd.Wait() // past stdout's end too, so the deadline below bounds a helper alive after it
	}()
	select {
	case <-said:
	case err := <-waited:
		t.Fatalf("the helper ended before it said it hangs (%v); its stderr:\n%s", err, stderr.Bytes())
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		err := <-waited
		t.Fatalf("the helper did not say it hangs within 30 s (killed: %v); its stderr:\n%s", err, stderr.Bytes())
	}
	if err := cmd.Process.Kill(); err != nil {
		waitErr := <-waited // the helper's -test.timeout=2m bounds this wait
		t.Fatalf("the helper would not end: %v (%v); its stderr:\n%s", err, waitErr, stderr.Bytes())
	}
	err, exit := <-waited, (*exec.ExitError)(nil)
	if !errors.As(err, &exit) || exit.ExitCode() != -1 {
		t.Fatalf("premise: the killed helper answered %v, want an *exec.ExitError a signal ended (exit code -1); its stderr:\n%s", err, stderr.Bytes())
	}
	return err
}

// TestHdiutilGoneIsExitStatus1SayingNoSuchFileAlone: the first row alone, not other words, status 2, nil or a signal.
func TestHdiutilGoneIsExitStatus1SayingNoSuchFileAlone(t *testing.T) {
	_, exit1 := exitErrors(t)
	exit2, gone := helperExit(t, "exit2"), []byte("hdiutil: detach failed - No such file or directory")
	if exit := (*exec.ExitError)(nil); !errors.As(exit2, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("premise: the helper answered %v, want an *exec.ExitError of exit status 2", exit2)
	}
	for i, c := range []attempt{{gone, exit1}, {[]byte("hdiutil: detach failed - Resource busy"), exit1}, {gone, exit2}, {gone, nil}} {
		if got := hdiutilGone(c); got != (i == 0) {
			t.Errorf("hdiutilGone(%q, %v) = %v, want %v", c.out, c.err, got, i == 0)
		}
	}
	t.Run("a process a signal ended", func(t *testing.T) {
		if err := killedHelper(t); hdiutilGone(attempt{gone, err}) {
			t.Errorf("hdiutilGone(%v) = true, want false", err)
		}
	})
}

// TestBoundWithinIsTheBoundOrHalfOfWhatTheDeadlineLeaves: the bound with no deadline, else min(bound, time.Until(end)/2), bracketed by the clock.
func TestBoundWithinIsTheBoundOrHalfOfWhatTheDeadlineLeaves(t *testing.T) {
	const bound = 30 * time.Second
	if got := boundWithin(noDeadline, bound); got != bound {
		t.Errorf("with no deadline: boundWithin = %v, want %v", got, bound)
	}
	for i, left := range []time.Duration{3 * bound, bound} {
		end, before := time.Now().Add(left), time.Now()
		got, after := boundWithin(func() (time.Time, bool) { return end, true }, bound), time.Now()
		if lo, hi := min(bound, end.Sub(after)/2), min(bound, end.Sub(before)/2); got < lo || got > hi {
			t.Errorf("row %d, %v left: boundWithin = %v, want %v to %v", i, left, got, lo, hi)
		}
	}
}

// TestTheInventoryParseRefusesEveryShapeOutsideItsGrammar: hdiutil info -plist's grammar alone is an inventory.
func TestTheInventoryParseRefusesEveryShapeOutsideItsGrammar(t *testing.T) {
	const in = "<plist><dict><key>images</key><array>%s</array></dict></plist>"
	mine := fmt.Sprintf(scriptedInfoEntry, "/b1046/self.dmg", scriptedDevice)
	self, none, empty := listedAs("/b1046/self.dmg"), "[] false no inventory", fmt.Sprintf(in, "")
	for _, c := range []struct{ name, plist, want string }{
		{"an empty inventory", scriptedInfoPlist[:strings.Index(scriptedInfoPlist, "<plist")] + empty, "[] false <nil>"},
		{"this image on one device", fmt.Sprintf(scriptedInfoPlist, mine), "[/dev/disk9] true <nil>"},
		{"another image's path alone", fmt.Sprintf(scriptedInfoPlist, ""), "[] false <nil>"},
		{"empty output", "", none},
		{"<plist/>", "<plist/>", none},
		{"text", "hdiutil: no images", none},
		{"a root that is no dict", "<plist><array/></plist>", none},
		{"no images key", "<plist><dict><key>framework</key><string>683</string></dict></plist>", none},
		{"text inside images", fmt.Sprintf(in, "text"), none},
		{"a string inside images", fmt.Sprintf(in, "<string>x</string>"), none},
		{"an element after the root", empty + "<plist/>", none},
		{"text after the root", empty + "text", none},
		{"a declaration after the root", empty + "<?xml version=\"1.0\"?>", none},
		{"a DOCTYPE after the root", empty + "<!DOCTYPE plist>", none},
		{"images twice, the second this image's", strings.Replace(fmt.Sprintf(in, mine), "<dict>", "<dict><key>images</key><array/>", 1), none},
		{"text before the root", "text" + empty, none},
		{"text inside the root", strings.Replace(empty, "<dict>", "text<dict>", 1), none},
		{"text inside a dict", strings.Replace(empty, "<dict>", "<dict>text", 1), none},
		{"a last key with no value", strings.Replace(empty, "</array>", "</array><key>vendor</key>", 1), none},
		{"a key with a child", strings.Replace(empty, "images", "images<x/>", 1), none},
		{"text inside system-entities", fmt.Sprintf(in, strings.Replace(mine, "<array>", "<array>text", 1)), none},
		{"an image-path with a child", fmt.Sprintf(in, strings.Replace(mine, "/b1046/self.dmg", "<x/>", 1)), none},
	} {
		if got := fmt.Sprint(listedIn([]byte(c.plist), self)); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: listedIn = %s, want %s", c.name, got, c.want)
		}
	}
}

// TestTheAttachPlistNamesItsWholeDisk: the parse of hdiutil's plists finds an
// attach's whole disk ahead of its slice, every device info lists, and
// refuses an answer that names no whole disk or is no plist.
func TestTheAttachPlistNamesItsWholeDisk(t *testing.T) {
	attach := fmt.Sprintf(scriptedAttachPlist, "/private/var/folders/x/b1046 &lt;mnt&gt;")
	if got, err := wholeDisk([]byte(attach)); err != nil || got != scriptedDevice {
		t.Errorf("wholeDisk(the attach's plist) = %q, %v; want %q", got, err, scriptedDevice)
	}
	if got, err := plistDevEntries([]byte(attach)); err != nil || !slices.Equal(got, []string{"/dev/disk9", "/dev/disk9s1"}) {
		t.Errorf("plistDevEntries(the attach's plist) = %q, %v", got, err)
	}
	for _, c := range []struct {
		entry string
		want  []string
	}{{fmt.Sprintf(scriptedInfoEntry, "/v/b1046.dmg", scriptedDevice), []string{"/dev/disk2", "/dev/disk9"}}, {"", []string{"/dev/disk2"}}} {
		if got, err := plistDevEntries([]byte(fmt.Sprintf(scriptedInfoPlist, c.entry))); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("plistDevEntries(info's plist) = %q, %v; want %q", got, err, c.want)
		}
	}
	for _, refused := range []string{"", "hdiutil: attach failed - Resource busy", strings.Replace(attach, "<string>/dev/disk9</string>", "<string>/dev/disk9s2</string>", 1), "<plist><dict><key>dev-entry</key><string>/dev/disk9"} {
		if got, err := wholeDisk([]byte(refused)); err == nil {
			t.Errorf("wholeDisk(%q) = %q, want an error", refused, got)
		}
	}
}
