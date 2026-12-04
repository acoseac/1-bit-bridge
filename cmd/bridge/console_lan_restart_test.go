package main

import (
	"errors"
	"html"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// The restart proof. Each configuration is started, the words a reader finds
// for it are read (the menu of a full page load, the console's doctor or
// bridge doctor), asserted, and applied as they say (applyWords); serve is
// then started again over what that leaves on disk and in the environment.
// The tests assert the words first, then the restart's home-network state,
// the sockets its box holds, and the check the words end with.

// restartB is the second home-network address the configurations name,
// beside serveLANAddr; the box of every start holds both.
const restartB = "192.168.88.30"

// The instructions applyWords acts on, as a reader finds them in the words.
const (
	// turnOffStep is TurnOff's first step up to the places it names.
	turnOffStep = "Remove every definition of adminLANAddress, a merged (<<) one and an empty one included, from the bridge.yaml " +
		"the service starts with: the file its --config names, or, for a service started without --config, each of these that exists: "
	// rollbackStep is RollbackWords' instruction.
	rollbackStep = "before you go back to one of them, remove every definition of adminLANAddress, a merged (<<) one and an empty one included"
)

var (
	// unsetWordsRe is an instruction to unset the variable.
	unsetWordsRe = regexp.MustCompile(`(?i)unset BRIDGE_ADMIN_LAN_ADDRESS`)
	// pageTagRe is an HTML tag.
	pageTagRe = regexp.MustCompile(`<[^>]*>`)
)

// restartLaunch is how a configuration's service starts: its --config, ""
// for none, and the file its start reads.
type restartLaunch struct {
	config, boot string
}

// applyWords edits launch's files and the test's environment, and returns
// what it did. Where words carry turnOffStep, it removes every definition of
// adminLANAddress the loader reads, a merged one and one keyed through an
// alias or escapes included, from the file launch's --config names, or, with
// none, from each place the words name that applies in this environment and
// exists; where they carry rollbackStep, from the boot file; and where they
// say to unset BRIDGE_ADMIN_LAN_ADDRESS, it sets that variable to the empty
// string, which sets nothing, for the rest of the test. It acts on nothing
// else in the words.
func applyWords(t *testing.T, words string, launch restartLaunch) []string {
	t.Helper()
	var did []string
	if strings.Contains(words, turnOffStep) {
		files := []string{launch.config}
		if launch.config == "" {
			files = turnOffFilesHere(t, words)
		}
		for _, f := range files {
			if removeEveryDefinition(t, f) {
				did = append(did, "removed every definition from "+f)
			}
		}
	}
	if strings.Contains(words, rollbackStep) && removeEveryDefinition(t, launch.boot) {
		did = append(did, "removed every definition from "+launch.boot)
	}
	if unsetWordsRe.MatchString(words) {
		t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
		did = append(did, "unset BRIDGE_ADMIN_LAN_ADDRESS")
	}
	return did
}

// removeEveryDefinition removes from the file at path, where there is one,
// every pair the loader reads as adminLANAddress, keeping the rest, and
// reports whether there was a file.
func removeEveryDefinition(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Content) > 0 {
		dropDefinitions(doc.Content[0])
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return true
}

// dropDefinitions removes from the mapping m each pair whose key decodes to
// adminLANAddress, however it is spelled, and the same from each mapping a
// merge key brings in, a merge left bringing in nothing going with it.
func dropDefinitions(m *yaml.Node) {
	m = yamlTarget(m)
	if m.Kind != yaml.MappingNode {
		return
	}
	kept := m.Content[:0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge" {
			merged := []*yaml.Node{yamlTarget(v)}
			if merged[0].Kind == yaml.SequenceNode {
				merged = merged[0].Content
			}
			left := false
			for _, mm := range merged {
				dropDefinitions(mm)
				left = left || len(yamlTarget(mm).Content) > 0
			}
			if !left {
				continue
			}
		} else if name := ""; yamlTarget(k).Decode(&name) == nil && name == config.ConsoleLANField {
			continue
		}
		kept = append(kept, k, v)
	}
	m.Content = kept
}

// yamlTarget is n, or the node the alias n names.
func yamlTarget(n *yaml.Node) *yaml.Node {
	for depth := 0; n.Kind == yaml.AliasNode && n.Alias != nil && depth < 64; depth++ {
		n = n.Alias
	}
	return n
}

// startForRestart starts serve as launch says, on a loopback admin socket of
// its own that BRIDGE_ADMIN_ADDRESS names for the rest of the test, and a box
// holding both addresses the configurations name.
func startForRestart(t *testing.T, launch restartLaunch) (*lanServe, *serveBox) {
	t.Helper()
	ln := holdAdmin(t)
	t.Setenv("BRIDGE_ADMIN_ADDRESS", ln.Addr().String())
	box := newServeBox(serveLANAddr+"/24", restartB+"/24")
	return startLANServe(t, launch.config, ln, box), box
}

// belowTheBuildLine loads a page of s's console whole, as a browser's reload
// does, requires the menu's build line on it, and returns the text directly
// below that line in the menu, "" for none.
func belowTheBuildLine(t *testing.T, s *lanServe) string {
	t.Helper()
	ctx, cancel := lanWaitContext(s, serveGiveUpTime(t))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.admin+"/stats", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the console's page answered %d, %v", resp.StatusCode, err)
	}
	build := `<p class="build-line">bridge ` + version.ServerVersion + " · protocol v" + strconv.Itoa(version.ProtocolVersion) + "</p>"
	page := string(body)
	at := strings.Index(page, build)
	if at < 0 {
		t.Fatalf("the console's page holds no build line %q:\n%s", build, page)
	}
	rest := page[at+len(build):]
	end := strings.Index(rest, "</div>")
	if end < 0 {
		t.Fatalf("the menu's foot does not end after its build line:\n%s", rest)
	}
	return strings.TrimSpace(html.UnescapeString(pageTagRe.ReplaceAllString(rest[:end], "")))
}

// requireNoLANSocket asserts the start s holds no home-network socket, its
// state off and its box holding no listener, and that the check the words end
// with passes on a full load of its console's page: below the build line,
// neither status line. It returns the state s reports.
func requireNoLANSocket(t *testing.T, s *lanServe, box *serveBox) consolelan.State {
	t.Helper()
	st := firstLANState(t, s)
	if st.State != consolelan.StateOff {
		if st.State != consolelan.StateListening {
			st = waitLANState(t, s, "listening", lanListening)
		}
		t.Errorf("the restart listens on the home network at %s, source %s, %d socket(s)", st.URL, st.Source, box.count())
		return st
	}
	if n := box.count(); n != 0 {
		t.Errorf("the restart holds %d home-network socket(s), want none", n)
	}
	below := belowTheBuildLine(t, s)
	for _, status := range []string{"Open on your home network", "Not open on your home network yet"} {
		if strings.Contains(below, status) {
			t.Errorf("below the build line the menu says %q: %q", status, below)
		}
	}
	return st
}

// restartRow is one configuration of the restart proof.
type restartRow struct {
	name string
	// variable is BRIDGE_ADMIN_LAN_ADDRESS at the first start, "" for none.
	variable string
	// launch writes the configuration's files and says how it starts.
	launch func(t *testing.T) restartLaunch
	// listening says the first start listens; it is off otherwise.
	listening bool
	// before runs once the first start is up, before its words are read.
	before func(t *testing.T, launch restartLaunch)
	// read reads the words where a reader finds them.
	read func(t *testing.T, s *lanServe, launch restartLaunch) string
	// rollbackOnly says the words are RollbackWords alone.
	rollbackOnly bool
	// after runs once the words are applied, before the restart.
	after func(t *testing.T, launch restartLaunch)
}

// readMenu reads the menu of a full load of s's console's page.
func readMenu(t *testing.T, s *lanServe, _ restartLaunch) string {
	t.Helper()
	return belowTheBuildLine(t, s)
}

// readConsoleDoctor reads the console's doctor's two home-network lines.
func readConsoleDoctor(t *testing.T, s *lanServe, _ restartLaunch) string {
	t.Helper()
	checks := consoleDoctorChecks(t, s)
	lan, rollback := checks["console-lan"], checks["console-lan-rollback"]
	return lan.Summary + " | " + lan.Hint + " || " + rollback.Summary + " | " + rollback.Hint
}

// readDoctorOverAnUnreadableFile reads bridge doctor's two home-network lines
// over the boot file while a directory stands in its place, which its read
// cannot take; the file is put back, its bytes as they were, before the words
// return.
func readDoctorOverAnUnreadableFile(t *testing.T, _ *lanServe, launch restartLaunch) string {
	t.Helper()
	aside := launch.boot + ".aside"
	if err := os.Rename(launch.boot, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(launch.boot, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(launch.boot); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, launch.boot); err != nil {
			t.Fatal(err)
		}
	}()
	printed, checks := lanDoctorReports(t, launch.boot)
	if c := checks["config-file"]; c.Status != "fail" {
		t.Errorf("bridge doctor's config-file is %+v, want its read's failure", c)
	}
	if reportRow(strings.Split(printed, "\n"), "console-lan") < 0 {
		t.Errorf("the printed report has no console-lan row:\n%s", printed)
	}
	lan, rollback := checks["console-lan"], checks["console-lan-rollback"]
	return lan.Summary + " | " + lan.Hint + " || " + rollback.Summary + " | " + rollback.Hint
}

// withoutConfig is a launch with no --config, from a working directory and a
// home of the case's own, packaging.DefaultConfigDir's own place for the
// platform's file: local is ./bridge.yaml's lines (none written where it is
// "-"), and platform the platform's file's.
func withoutConfig(local, platform string) func(t *testing.T) restartLaunch {
	return func(t *testing.T) restartLaunch {
		t.Helper()
		prev := defaultConfigDirFn
		defaultConfigDirFn = packaging.DefaultConfigDir
		t.Cleanup(func() { defaultConfigDirFn = prev })
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Setenv("LOCALAPPDATA", t.TempDir())
		t.Chdir(t.TempDir())
		dir, err := packaging.DefaultConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		boot := writeConsoleLANConfig(t, dir, "127.0.0.1:7789", platform)
		if local != "-" {
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			boot = writeConsoleLANConfig(t, cwd, "127.0.0.1:7789", local)
		}
		return restartLaunch{boot: boot}
	}
}

// platformFile is the platform's bridge.yaml in this environment.
func platformFile(t *testing.T) string {
	t.Helper()
	dir, err := packaging.DefaultConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, defaultConfigPath)
}

// requireNoDefinition fails the test where the file at path defines
// adminLANAddress in any way.
func requireNoDefinition(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if k, err := config.LANKeyOf(raw); err != nil || k.InFile() {
		t.Errorf("%s still defines adminLANAddress (%+v, %v)", path, k, err)
	}
}

// TestTheTurnOffWordsAndARestartByConfiguration asserts, for each
// configuration, the words a reader finds (TurnOff and RollbackWords, or
// RollbackWords alone, and nothing of what one step alone or the next start
// does), then, once they are applied and serve started again: no home-network
// socket, the state off, the box holding no listener, and the check the words
// end with passing on a full page load. Where the words are RollbackWords
// alone, the restart over the file as it was is the case's control: no socket
// either, the key at the start still there; and once the words are applied,
// none.
func TestTheTurnOffWordsAndARestartByConfiguration(t *testing.T) {
	key := "adminLANAddress: \"" + restartB + "\"\n"
	merged := "<<: {adminLANAddress: \"" + restartB + "\"}\n"
	typed := func(lines string) func(t *testing.T) restartLaunch {
		return func(t *testing.T) restartLaunch {
			t.Helper()
			cfg := writeConsoleLANConfig(t, t.TempDir(), "127.0.0.1:7789", lines)
			return restartLaunch{config: cfg, boot: cfg}
		}
	}
	for _, row := range []restartRow{
		{name: "1 a key in the file", launch: typed(key), listening: true, read: readMenu},
		{name: "2 the variable", variable: serveLANAddr, launch: typed(""), listening: true, read: readMenu},
		{name: "3 the variable and a key in the file", variable: serveLANAddr, launch: typed(key), listening: true, read: readMenu},
		{name: "4 an address a merge key brings in", launch: typed(merged), listening: true, read: readMenu},
		{name: "5 an empty key over an address a merge key brings in", launch: typed(merged + "adminLANAddress: \"\"\n"),
			read: readMenu, rollbackOnly: true},
		{name: "6 names both candidate files (a)", variable: serveLANAddr, launch: withoutConfig("", key), listening: true,
			read: readMenu, after: func(t *testing.T, launch restartLaunch) {
				requireNoDefinition(t, platformFile(t))
				if err := os.Remove(launch.boot); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "7 names both candidate files (b)", launch: withoutConfig("-", ""), read: readConsoleDoctor,
			before: func(t *testing.T, _ restartLaunch) {
				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				writeConsoleLANConfig(t, cwd, "127.0.0.1:7789", key)
			}},
		{name: "8 bridge doctor over a bridge.yaml its read cannot take", launch: typed(key), listening: true,
			read: readDoctorOverAnUnreadableFile},
		{name: "9 a key written through an alias", launch: typed("libraryName: &k adminLANAddress\n*k : \"" + restartB + "\"\n"),
			listening: true, read: readMenu},
		{name: "9 a key written with escapes", launch: typed("\"adminLAN\\x41ddress\": \"" + restartB + "\"\n"), listening: true,
			read: readMenu},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", row.variable)
			launch := row.launch(t)
			s, _ := startForRestart(t, launch)
			if row.listening {
				waitLANState(t, s, "listening", lanListening)
			} else if st := firstLANState(t, s); st.State != consolelan.StateOff {
				t.Fatalf("precondition: the first start's home-network socket is %+v, want off", st)
			}
			if row.before != nil {
				row.before(t, launch)
			}
			words := row.read(t, s, launch)
			s.stop(t)
			want := []string{consolelan.RollbackWords}
			if !row.rollbackOnly {
				want = append(want, consolelan.TurnOff())
			}
			for _, w := range want {
				if !strings.Contains(words, w) {
					t.Errorf("the words do not say %q:\n%s", w, words)
				}
			}
			for _, said := range []string{"alone", "next start"} {
				if strings.Contains(words, said) {
					t.Errorf("the words say %q:\n%s", said, words)
				}
			}
			if row.rollbackOnly {
				s, box := startForRestart(t, launch)
				if st := requireNoLANSocket(t, s, box); st.FileKeyAtBoot != consolelan.FileKeyEmpty {
					t.Errorf("precondition: over the file as it was, the start's key is %q, want %q", st.FileKeyAtBoot, consolelan.FileKeyEmpty)
				}
				s.stop(t)
			}
			t.Logf("the words applied: %q", applyWords(t, words, launch))
			if row.after != nil {
				row.after(t, launch)
			}
			s, box := startForRestart(t, launch)
			if st := requireNoLANSocket(t, s, box); row.rollbackOnly && st.FileKeyAtBoot != consolelan.FileKeyAbsent {
				t.Errorf("the restart's key at the start is %q, want %q", st.FileKeyAtBoot, consolelan.FileKeyAbsent)
			}
			s.stop(t)
		})
	}
}

// TestApplyWordsActsOnEachInstructionAsWritten: given TurnOff, applyWords
// removes every definition, merged and keyed through an alias or escapes,
// from the file the service's --config names alone, the variable unset; or,
// with no --config, from each place the text names that exists, making none;
// given RollbackWords alone, it removes them from the boot file, the variable
// left as it was; and given no instruction, it does nothing. Every other key
// stays.
func TestApplyWordsActsOnEachInstructionAsWritten(t *testing.T) {
	const fixture = "libraryName: kept\n<<: {adminLANAddress: \"192.168.88.30\"}\nadminLANAddress: \"\"\n"
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key := func(t *testing.T, path string) config.LANKey {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		k, err := config.LANKeyOf(raw)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil || doc["libraryName"] != "kept" {
			t.Errorf("%s lost its other keys: %v, %v", path, doc, err)
		}
		return k
	}
	t.Run("TurnOff with --config", func(t *testing.T) {
		t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", serveLANAddr)
		named, other := filepath.Join(t.TempDir(), "named.yaml"), filepath.Join(t.TempDir(), "bridge.yaml")
		write(t, named, "libraryName: kept\n<<: {adminLANAddress: \"192.168.88.30\"}\n\"adminLAN\\x41ddress\": \"192.168.88.31\"\n")
		write(t, other, fixture)
		applyWords(t, consolelan.TurnOff(), restartLaunch{config: named, boot: named})
		if k := key(t, named); k.InFile() || os.Getenv("BRIDGE_ADMIN_LAN_ADDRESS") != "" {
			t.Errorf("TurnOff left %+v in the named file and the variable %q", k, os.Getenv("BRIDGE_ADMIN_LAN_ADDRESS"))
		}
		if k := key(t, other); !k.InFile() {
			t.Errorf("TurnOff with --config changed a file it does not name: %+v", k)
		}
	})
	t.Run("TurnOff without --config", func(t *testing.T) {
		withoutConfig("-", "")(t)
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		local := filepath.Join(cwd, defaultConfigPath)
		write(t, platformFile(t), fixture)
		applyWords(t, consolelan.TurnOff(), restartLaunch{boot: platformFile(t)})
		requireNoDefinition(t, platformFile(t))
		if _, err := os.Stat(local); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("TurnOff made %s, which was not there: %v", local, err)
		}
		write(t, local, "libraryName: &k adminLANAddress\n*k : \"192.168.88.30\"\n")
		write(t, platformFile(t), fixture)
		applyWords(t, consolelan.TurnOff(), restartLaunch{boot: local})
		requireNoDefinition(t, local)
		requireNoDefinition(t, platformFile(t))
	})
	t.Run("RollbackWords alone", func(t *testing.T) {
		t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", serveLANAddr)
		boot := filepath.Join(t.TempDir(), "bridge.yaml")
		write(t, boot, fixture)
		applyWords(t, consolelan.RollbackWords, restartLaunch{config: boot, boot: boot})
		if k := key(t, boot); k.InFile() || os.Getenv("BRIDGE_ADMIN_LAN_ADDRESS") != serveLANAddr {
			t.Errorf("RollbackWords left %+v and the variable %q, want no definition and the variable as it was", k, os.Getenv("BRIDGE_ADMIN_LAN_ADDRESS"))
		}
	})
	t.Run("no instruction", func(t *testing.T) {
		boot := filepath.Join(t.TempDir(), "bridge.yaml")
		write(t, boot, fixture)
		if did := applyWords(t, "the console's home-network socket is off", restartLaunch{config: boot, boot: boot}); len(did) != 0 {
			t.Errorf("words with no instruction did %q", did)
		}
		if raw, err := os.ReadFile(boot); err != nil || string(raw) != fixture {
			t.Errorf("words with no instruction changed the file: %q, %v", raw, err)
		}
	})
}
