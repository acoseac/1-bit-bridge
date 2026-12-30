package consolelan_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// TestTheTurnOffTextNamesTheVariableTheLoaderReads: the variable TurnOff says
// to unset is each one config.EnvOverrideDocs gives for
// config.ConsoleLANField, a legacy alias included, it names no other BRIDGE_
// variable, and its definitions are the field's own key.
func TestTheTurnOffTextNamesTheVariableTheLoaderReads(t *testing.T) {
	var names []string
	for _, line := range config.EnvOverrideDocs() {
		name, path, _ := strings.Cut(line, "\t")
		if strings.TrimSuffix(path, " (legacy alias)") == config.ConsoleLANField {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatalf("config.EnvOverrideDocs gives no variable for %s", config.ConsoleLANField)
	}
	text := consolelan.TurnOff()
	for _, name := range names {
		if !strings.Contains(text, "Unset "+name+" wherever the service's environment sets it") {
			t.Errorf("TurnOff does not say to unset %s: %q", name, text)
		}
	}
	for _, named := range regexp.MustCompile(`BRIDGE_[A-Z0-9_]+`).FindAllString(text, -1) {
		if !slices.Contains(names, named) {
			t.Errorf("TurnOff names %s, which the loader does not read for %s", named, config.ConsoleLANField)
		}
	}
	for _, text := range []string{text, consolelan.RollbackWords} {
		if !strings.Contains(text, "every definition of "+config.ConsoleLANField+", a merged (<<) one and an empty one included") {
			t.Errorf("%q does not name every definition of %s", text, config.ConsoleLANField)
		}
	}
}

// TestTheTurnOffTextIsBuiltFromNothingRead: TurnOff is the same whatever the
// environment and the working directory, and neither it nor the rollback words
// say what one step alone does.
func TestTheTurnOffTextIsBuiltFromNothingRead(t *testing.T) {
	before := consolelan.TurnOff()
	for _, v := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "192.168.1.20")
	t.Chdir(t.TempDir())
	if after := consolelan.TurnOff(); after != before {
		t.Fatalf("TurnOff changed with the environment:\n%s\n%s", before, after)
	}
	for _, text := range []string{before, consolelan.RollbackWords, consolelan.RollbackWarning} {
		for _, said := range []string{"alone", "next start", "opens the console at", "turns the console off", "does not read as an address"} {
			if strings.Contains(text, said) {
				t.Errorf("%q says %q", text, said)
			}
		}
	}
}

// TestTheThirdStepRereadsAnEditedDefinitionBeforeTheRestart: TurnOff's step 3
// opens with the reread, where the service's definition was edited and its
// manager needs a separate reload, with systemctl --user daemon-reload for a
// systemd user unit as its example, and the step's instruction to restart
// follows that clause directly.
func TestTheThirdStepRereadsAnEditedDefinitionBeforeTheRestart(t *testing.T) {
	const reread = "3) Where the service's definition was edited and its manager needs a separate reload, have it read the " +
		"definition again before the restart, for example systemctl --user daemon-reload for a systemd user unit."
	const restart = " Restart the service so that it starts from that file and that environment;"
	if text := consolelan.TurnOff(); !strings.Contains(text, reread+restart) {
		t.Errorf("TurnOff does not open step 3 with %q followed by %q: %q", reread, restart, text)
	}
}

// TestTheFourthStepOpensAMenuShownAsIcons: a menu folded to icons does not draw
// the line step 4 sends the reader to.
func TestTheFourthStepOpensAMenuShownAsIcons(t *testing.T) {
	const step = "open the menu if it is collapsed or shown as icons (its button is at the top), find the line \"bridge … · protocol v…\""
	if text := consolelan.TurnOff(); !strings.Contains(text, step) {
		t.Errorf("TurnOff's step 4 does not say %q: %q", step, text)
	}
}

// TestTheMenuLineByState: for a socket that listens or waits, Line gives its
// words, where the address came from, TurnOff and RollbackWords, in that
// order, whatever the file held at the start; no source's words for a source
// it does not know; and for one that is off, RollbackWords alone where the
// file held the key at the start and nothing where it did not.
func TestTheMenuLineByState(t *testing.T) {
	way := " " + consolelan.TurnOff() + " " + consolelan.RollbackWords
	listening := consolelan.State{State: consolelan.StateListening, Address: "192.168.1.20", URL: "http://192.168.1.20:7789",
		Source: consolelan.SourceEnvironment, FileKeyAtBoot: consolelan.FileKeyAbsent}
	waiting := consolelan.State{State: consolelan.StateWaiting, Reason: consolelan.ReasonAddressNotOnBox, Address: "192.168.1.20",
		Source: consolelan.SourceFile, FileKeyAtBoot: consolelan.FileKeyAddress, FileAddressAtBoot: "192.168.1.20"}
	unknown := listening
	unknown.Source = "elsewhere"
	for _, c := range []struct {
		name string
		st   consolelan.State
		want string
	}{
		{"listening", listening, "Open on your home network at http://192.168.1.20:7789, with no password: anyone on that network can use this console. " +
			"It is set by BRIDGE_ADMIN_LAN_ADDRESS in the bridge's environment." + way},
		{"waiting", waiting, "Not open on your home network yet: 192.168.1.20 is not on this box (tried again every 5 s). " +
			"Until then this console answers on this machine only. It is set in bridge.yaml (adminLANAddress)." + way},
		{"a source it does not know", unknown, "Open on your home network at http://192.168.1.20:7789, with no password: anyone on that network can use this console." + way},
		{"off with an empty key at the start", consolelan.State{State: consolelan.StateOff, FileKeyAtBoot: consolelan.FileKeyEmpty}, consolelan.RollbackWords},
		{"off with no key at the start", consolelan.State{State: consolelan.StateOff, FileKeyAtBoot: consolelan.FileKeyAbsent}, ""},
	} {
		if got := consolelan.Line(c.st, 7789); got != c.want {
			t.Errorf("%s: Line = %q\nwant %q", c.name, got, c.want)
		}
	}
}
