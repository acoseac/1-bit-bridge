package config

import (
	"os"
	"strings"
	"testing"
)

// TestLocalHistoryOptIn: output.player.localHistory is the player's boot
// opt-in for local history (B1041 PR 2b), off by default and off for anything
// but an explicit true; a value that does not read leaves the block unread and
// the player off, as a neighbour's does, with a reason that names the setting
// and quotes no value; a save writes it back as written, and a block that does
// not name it is saved naming none; a clone copies it and shares nothing; and a
// restart, a Load of the saved file, reads what was saved. The setting asks
// for capture and grants none: while the production prerequisite is
// outstanding nothing reads it, so it changes neither the player's gate nor
// anything serve starts.
func TestLocalHistoryOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, block string
		on          bool
		saved       string // what the save holds, "" for no key at all
	}{
		{"unset", "", false, ""},
		{"explicit true", "    localHistory: true\n", true, "localHistory: true"},
		{"explicit false", "    localHistory: false\n", false, ""},
		{"true beside the OpenHome opt-in", "    openhome: true\n    localHistory: true\n", true, "localHistory: true"},
		{"explicit True", "    localHistory: True\n", true, "localHistory: true"},
		{"null", "    localHistory: null\n", false, ""},
		{"an alias to true", "    openhome: &on true\n    localHistory: *on\n", true, "localHistory: true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writePlayerConfig(t, "  player:\n    enabled: true\n"+tc.block)
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			p := cfg.Output.Player
			if p.Unread() != nil || p.LocalHistory != tc.on {
				t.Fatalf("lost local history opt-in: loaded %v (unread %v), want %v", p.LocalHistory, p.Unread(), tc.on)
			}
			if on, why := cfg.PlayerEnabled("linux"); !on || why != nil {
				t.Fatalf("PlayerEnabled = %v, %v: the opt-in moved the player's gate", on, why)
			}
			clone := Clone(cfg)
			if clone.Output.Player.LocalHistory != tc.on {
				t.Fatalf("a clone holds %v, want %v", clone.Output.Player.LocalHistory, tc.on)
			}
			clone.Output.Player.LocalHistory = !tc.on
			if cfg.Output.Player.LocalHistory != tc.on {
				t.Fatal("changing a clone's opt-in changed the config's")
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.saved != "" && !strings.Contains(string(b), tc.saved) {
				t.Errorf("the save lacks %q:\n%s", tc.saved, b)
			}
			if tc.saved == "" && strings.Contains(string(b), "localHistory") {
				t.Errorf("a save wrote a local history setting the block did not hold:\n%s", b)
			}
			again, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if q := again.Output.Player; q.Unread() != nil || q.LocalHistory != tc.on {
				t.Errorf("after a restart: localHistory %v (unread %v), want %v", q.LocalHistory, q.Unread(), tc.on)
			}
		})
	}

	t.Run("alone in the block", func(t *testing.T) {
		path := writePlayerConfig(t, "  player:\n    localHistory: true\n")
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Output.Player.IsZero() || !cfg.Output.Player.LocalHistory {
			t.Fatalf("a block holding the opt-in alone reads as none: %+v", cfg.Output.Player.LocalHistory)
		}
		if err := saveAt(cfg, path); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), "localHistory: true") {
			t.Fatalf("a save dropped a block holding the opt-in alone (%v):\n%s", err, b)
		}
	})

	for _, tc := range []struct{ name, value string }{
		{"a word", "maybe"},
		{"a pasted word", pastedWord},
		{"a list", "[true]"},
		{"a number", "1"},
		{"a map", "{on: true}"},
	} {
		t.Run("invalid: "+tc.name, func(t *testing.T) {
			cfg, err := Load(writePlayerConfig(t, "  player:\n    enabled: true\n    localHistory: "+tc.value+"\n"))
			if err != nil {
				t.Fatalf("an invalid opt-in stopped the load: %v", err)
			}
			if cfg.Output.Player.LocalHistory {
				t.Fatal("an invalid opt-in read as on")
			}
			on, why := cfg.PlayerEnabled("linux")
			if on || why == nil || !strings.Contains(why.Error(), "output.player.localHistory (line") {
				t.Fatalf("PlayerEnabled = %v, %v; want off, naming output.player.localHistory", on, why)
			}
			if strings.Contains(why.Error(), pastedWord) || strings.Contains(why.Error(), "maybe") {
				t.Errorf("the reason quotes the value: %v", why)
			}
		})
	}

	// Only a plain true or false answers (B1553), none of the other words a
	// neighbour reads as a bool, quoted or not. The reason is compared whole: a
	// search for y finds the setting's own name.
	const refusal = "output.player.localHistory (line 10): must be true or false"
	for _, value := range []string{"yes", "on", "y", "no", "off", "n", `"true"`, `"yes"`, "1", "!!bool yes"} {
		t.Run("not true or false: "+value, func(t *testing.T) {
			cfg, err := Load(writePlayerConfig(t, "  player:\n    enabled: true\n    localHistory: "+value+"\n"))
			if err != nil {
				t.Fatal(err)
			}
			p := cfg.Output.Player
			if why := p.Unread(); why == nil || why.Error() != refusal || p.LocalHistory {
				t.Errorf("the block reads with localHistory %v (unread %v), want it unread: %s", p.LocalHistory, why, refusal)
			}
			if on, why := cfg.PlayerEnabled("linux"); on || why == nil || why.Error() != refusal {
				t.Errorf("PlayerEnabled = %v, %v; want off: %s", on, why, refusal)
			}
		})
	}
}
