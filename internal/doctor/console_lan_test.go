package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// lanFacts is a running bridge listening on its home-network socket.
func lanFacts() ConsoleLANFacts {
	return ConsoleLANFacts{
		Port: 7789, Reported: true,
		FileKey: consolelan.FileKeyAddress,
		State: consolelan.State{
			State: consolelan.StateListening, Address: "192.168.1.20", URL: "http://192.168.1.20:7789",
			Source: consolelan.SourceFile, FileKeyAtBoot: consolelan.FileKeyAddress, FileAddressAtBoot: "192.168.1.20",
			Network: "192.168.1.0/24", Interface: "eth0", Hold: consolelan.HoldBindToIfindex,
		},
	}
}

func findCheck(cs []Check, name string) (Check, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func lanChecks(f *ConsoleLANFacts) []Check { return consoleLANChecks(Deps{ConsoleLAN: f}) }

// lanWay is what every console-lan line carries, whatever its facts.
func lanWay() string { return consolelan.TurnOff() + " " + consolelan.RollbackWords }

// TestTheConsoleLANLineSaysEachState holds console-lan to the plan's §5.3
// table, state by state (R9), each line carrying the same way whatever was
// asked or answered: a socket that listens warns with its URL, no password,
// the interface and the hold, the way in its hint; one that waits warns that
// the console answers on this machine only, with the reason's words and the
// retry but for not_supported_here, its hint the reason's remedy and then the
// way; a Windows box off the strong host model names the interface; and every
// other line is ok, its facts and then the way in its summary, which a plain
// report prints alone.
func TestTheConsoleLANLineSaysEachState(t *testing.T) {
	t.Run("listening", func(t *testing.T) {
		f := lanFacts()
		c, ok := findCheck(lanChecks(&f), checkNameConsoleLAN)
		if !ok || c.Status != Warn {
			t.Fatalf("console-lan = %+v, %v", c, ok)
		}
		for _, want := range []string{"http://192.168.1.20:7789", "no password", "plain HTTP", "eth0", "SO_BINDTOIFINDEX"} {
			if !strings.Contains(c.Summary, want) {
				t.Errorf("the line %q does not say %q", c.Summary, want)
			}
		}
		if c.Hint != lanWay()+" Don't forward this port on a router." {
			t.Errorf("the hint is %q, want the way and the port-forward warning", c.Hint)
		}
	})
	t.Run("waiting", func(t *testing.T) {
		f := lanFacts()
		f.State.State, f.State.Reason, f.State.URL, f.State.Interface, f.State.Hold = consolelan.StateWaiting, consolelan.ReasonAddressNotOnBox, "", "", ""
		c, _ := findCheck(lanChecks(&f), checkNameConsoleLAN)
		if c.Status != Warn || !strings.Contains(c.Summary, "this machine only") ||
			!strings.Contains(c.Summary, "192.168.1.20 is not on this box") || !strings.Contains(c.Summary, "every 5 s") {
			t.Fatalf("console-lan = %+v", c)
		}
		remedy := "If you meant to open it: " + consolelan.ReasonHint(consolelan.ReasonAddressNotOnBox, "") + ". "
		if c.Hint != remedy+lanWay() {
			t.Errorf("the hint is %q, want the reason's remedy first, then the way", c.Hint)
		}
		if strings.Contains(c.Summary, consolelan.TurnOff()) {
			t.Errorf("the summary of a warn carries the way too: %q", c.Summary)
		}
	})
	t.Run("not supported here", func(t *testing.T) {
		f := lanFacts()
		f.State.State, f.State.Reason = consolelan.StateWaiting, consolelan.ReasonNotSupportedHere
		c, _ := findCheck(lanChecks(&f), checkNameConsoleLAN)
		if !strings.Contains(c.Summary, "cannot hold") || strings.Contains(c.Summary, "every 5 s") || !strings.HasSuffix(c.Hint, lanWay()) {
			t.Fatalf("console-lan = %+v", c)
		}
	})
	t.Run("Windows off the strong host model", func(t *testing.T) {
		f := lanFacts()
		f.State.State, f.State.Reason, f.State.Interface = consolelan.StateWaiting, consolelan.ReasonInterfaceNotStrongHost, "vEthernet"
		c, _ := findCheck(lanChecks(&f), checkNameConsoleLAN)
		if !strings.Contains(c.Summary, "vEthernet") || !strings.Contains(c.Summary, "strong host model") || !strings.Contains(c.Hint, "vEthernet") {
			t.Fatalf("console-lan = %+v", c)
		}
	})
	for _, row := range []struct {
		name  string
		facts func() *ConsoleLANFacts
		says  string
	}{
		{"no facts", func() *ConsoleLANFacts { return nil }, "the running bridge was not asked where its console answers"},
		{"no report from the admin port", func() *ConsoleLANFacts {
			f := lanFacts()
			f.Reported, f.State = false, consolelan.State{}
			return &f
		}, "nothing on port 7789, the admin port this doctor's config names, said where the console answers"},
		{"off", func() *ConsoleLANFacts {
			f := lanFacts()
			f.FileKey, f.State = consolelan.FileKeyAbsent, consolelan.State{State: consolelan.StateOff, FileKeyAtBoot: consolelan.FileKeyAbsent}
			return &f
		}, "the console's home-network socket is off; the running bridge keeps what it took at its start until it restarts"},
		{"a state and a source this doctor does not know", func() *ConsoleLANFacts {
			f := lanFacts()
			f.State = consolelan.State{State: "sideways", Source: "elsewhere"}
			return &f
		}, "the console's home-network socket is in a state this doctor does not know"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, ok := findCheck(lanChecks(row.facts()), checkNameConsoleLAN)
			if !ok || c.Status != OK || c.Summary != row.says+". "+lanWay() {
				t.Fatalf("console-lan = %+v, %v; want ok, %q and then the way", c, ok, row.says)
			}
		})
	}
	t.Run("facts of a config that was not graded", func(t *testing.T) {
		f := lanFacts()
		f.NotGraded = "the config does not load"
		cs := lanChecks(&f)
		if c, ok := findCheck(cs, checkNameConsoleLAN); !ok || c.Status != Warn || !strings.HasPrefix(c.Hint, lanWay()) {
			t.Fatalf("console-lan over a config that was not graded = %+v, %v; want the listening line", c, ok)
		}
		if _, ok := findCheck(cs, checkNameConsoleLANRollback); ok {
			t.Errorf("a rollback line from facts of a config that was not graded: %+v", cs)
		}
	})
}

// TestTheConsoleLANLinesNameTheSourceAndWhatClearsIt: the running bridge's
// source in one wording (D7) beside the one way, the same for every source
// and whatever the file's key held at the start; and the shell's variable
// said apart where it is not the running bridge's (D14), which the console's
// own doctor, whose environment is the service's, never says.
func TestTheConsoleLANLinesNameTheSourceAndWhatClearsIt(t *testing.T) {
	for _, c := range []struct {
		name, source, key, addr, where string
	}{
		{"file", consolelan.SourceFile, consolelan.FileKeyAddress, "192.168.1.20", "It is set in bridge.yaml (adminLANAddress)"},
		{"environment", consolelan.SourceEnvironment, consolelan.FileKeyAbsent, "", "It is set by BRIDGE_ADMIN_LAN_ADDRESS in the bridge's environment"},
		{"both over an address", consolelan.SourceBoth, consolelan.FileKeyAddress, "192.168.1.30", "over bridge.yaml's adminLANAddress"},
		{"both over an empty key", consolelan.SourceBoth, consolelan.FileKeyEmpty, "", "over bridge.yaml's adminLANAddress"},
		{"both over a key that is no address", consolelan.SourceBoth, consolelan.FileKeyNotAnAddress, "", "over bridge.yaml's adminLANAddress"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := lanFacts()
			f.State.Source, f.State.FileKeyAtBoot, f.State.FileAddressAtBoot = c.source, c.key, c.addr
			f.FileKey = c.key
			f.EnvSet = c.source != consolelan.SourceFile
			line, _ := findCheck(lanChecks(&f), checkNameConsoleLAN)
			if !strings.Contains(line.Summary, c.where) {
				t.Errorf("console-lan %q does not say %q", line.Summary, c.where)
			}
			if line.Hint != lanWay()+" Don't forward this port on a router." {
				t.Errorf("console-lan's hint for %s is %q, want the one way", c.name, line.Hint)
			}
			if strings.Contains(line.Summary, "this shell's") {
				t.Errorf("a shell that matches the running bridge was told it does not: %q", line.Summary)
			}
		})
	}
	t.Run("this shell's variable is not the running bridge's", func(t *testing.T) {
		f := lanFacts()
		f.EnvSet = true
		line, _ := findCheck(lanChecks(&f), checkNameConsoleLAN)
		if !strings.Contains(line.Summary, "this shell's BRIDGE_ADMIN_LAN_ADDRESS is not the running bridge's") {
			t.Fatalf("console-lan = %+v", line)
		}
		f.Console = true
		line, _ = findCheck(lanChecks(&f), checkNameConsoleLAN)
		if strings.Contains(line.Summary, "this shell's") {
			t.Fatalf("the console's own doctor spoke of a shell: %+v", line)
		}
	})
}

// TestTheRollbackLineIsReadFromTheFileAsItIsNow: console-lan-rollback warns
// while the file holds the key now, an address, empty or not an address,
// whatever the running bridge does, with RollbackWords; and says nothing for
// a file without it, for no facts and for facts of a config that was not
// graded (§2.7, D16).
func TestTheRollbackLineIsReadFromTheFileAsItIsNow(t *testing.T) {
	for _, key := range []string{consolelan.FileKeyAddress, consolelan.FileKeyEmpty, consolelan.FileKeyNotAnAddress} {
		for _, reported := range []bool{true, false} {
			f := lanFacts()
			f.FileKey, f.Reported = key, reported
			if !reported {
				f.State = consolelan.State{}
			}
			line, ok := findCheck(lanChecks(&f), checkNameConsoleLANRollback)
			if !ok || line.Status != Warn || !strings.Contains(line.Summary, "the bridge.yaml this doctor read defines adminLANAddress") ||
				!strings.Contains(line.Summary, "0.2.3 and earlier refuse this file") || !strings.HasPrefix(line.Hint, consolelan.RollbackWords) {
				t.Errorf("key %s, reported %v: console-lan-rollback = %+v, %v", key, reported, line, ok)
			}
		}
	}
	f := lanFacts()
	f.FileKey = consolelan.FileKeyAbsent
	if _, ok := findCheck(lanChecks(&f), checkNameConsoleLANRollback); ok {
		t.Error("a file without the key has a rollback line")
	}
	if _, ok := findCheck(lanChecks(nil), checkNameConsoleLANRollback); ok {
		t.Error("no facts gave a rollback line")
	}
}

// TestRunPrintsTheConsoleLANLinesAfterTheAdminPort: Run places both lines
// right after port-admin, and console-lan alone where there are no facts.
func TestRunPrintsTheConsoleLANLinesAfterTheAdminPort(t *testing.T) {
	f := lanFacts()
	for _, c := range []struct {
		name string
		deps Deps
		want []string
	}{
		{"facts", Deps{ConsoleLAN: &f}, []string{checkNameConsoleLAN, checkNameConsoleLANRollback}},
		{"no facts", Deps{}, []string{checkNameConsoleLAN, checkNameLibraryRoots}},
	} {
		rep := Run(context.Background(), c.deps)
		at := -1
		for i, ch := range rep.Checks {
			if ch.Name == checkNamePortAdmin {
				at = i
			}
		}
		if at < 0 || at+2 >= len(rep.Checks) {
			t.Fatalf("%s: no port-admin line, or nothing after it: %d of %d", c.name, at, len(rep.Checks))
		}
		if rep.Checks[at+1].Name != c.want[0] || rep.Checks[at+2].Name != c.want[1] {
			t.Fatalf("%s: after port-admin come %q and %q, want %q", c.name, rep.Checks[at+1].Name, rep.Checks[at+2].Name, c.want)
		}
	}
}
