package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestARewriteKeepsTheCloudCopySwitch: `bridge init --force` keeps cloudCopy.enabled as the
// config it replaces writes it, in either posture, and the run's list of what it kept has it
// (backlog B2059). Off is kept since the default would turn the copying to 1-bit Cloud on without
// a word, and on as well, which a bridge with a setting that a control plane decides goes by. One
// that does not read is not kept and is named, by its line and never by its value, and the run
// says how to turn the copying off; and the variable of whoever runs init is not written.
func TestARewriteKeepsTheCloudCopySwitch(t *testing.T) {
	on, off := true, false
	for _, p := range rewritePostures {
		for _, tc := range []struct {
			name, written, listed string
			keeps                 *bool
		}{
			{"off", cloudCopyOff, "false", &off},
			{"on", cloudCopyOn, "true", &on},
			{"off as the file may write it", "cloudCopy:\n  enabled: off\n", "false", &off},
			{"nothing written", "", "", nil},
			{"an empty block", "cloudCopy: {}\n", "", nil},
			{"a switch without a value", "cloudCopy:\n  enabled:\n", "", nil},
		} {
			t.Run(p.name+": "+tc.name, func(t *testing.T) {
				cfgDir := filepath.Join(t.TempDir(), "cfg")
				rewrite := p.setUp(t, cfgDir)
				appendToConfig(t, cfgDir, tc.written)

				code, out := rewrite()
				defer logRunOnFailure(t, out)

				if code != 0 {
					t.Fatalf("the rewrite exited %d", code)
				}
				requireCloudSwitch(t, filepath.Join(cfgDir, "bridge.yaml"), tc.keeps)
				if v, listed := keptValue(out, "cloudCopy.enabled"); v != tc.listed || listed != (tc.keeps != nil) {
					t.Errorf("the run's list of what it kept gives cloudCopy.enabled %q (listed: %t), want %q", v, listed, tc.listed)
				}
			})
		}
	}

	const secret = "maybe-s3cret"
	for _, tc := range []struct{ name, written, says string }{
		{"one that does not read is named and not kept", "cloudCopy:\n  enabled: " + secret + "\n", "cloudCopy.enabled (line "},
		{"a block that is no block is named and not kept", "cloudCopy: " + secret + "\n", "cloudCopy (line "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			rewrite := rewritePostures[0].setUp(t, cfgDir)
			appendToConfig(t, cfgDir, tc.written)

			code, out := rewrite()
			defer logRunOnFailure(t, out)

			if code != 0 {
				t.Fatalf("the rewrite exited %d: a switch that does not read must not stop it", code)
			}
			requireCloudSwitch(t, filepath.Join(cfgDir, "bridge.yaml"), nil)
			for _, want := range []string{tc.says, "cloudCopy.enabled: false in bridge.yaml"} {
				if !strings.Contains(out, want) {
					t.Errorf("the run says nothing of %q", want)
				}
			}
			if strings.Contains(strings.ToLower(out), secret) {
				t.Error("the run printed the value it did not keep")
			}
		})
	}

	t.Run("the environment is not written", func(t *testing.T) {
		t.Setenv(cloudVar, "false")
		cfgDir := filepath.Join(t.TempDir(), "cfg")
		rewrite := rewritePostures[0].setUp(t, cfgDir)

		code, out := rewrite()
		defer logRunOnFailure(t, out)

		if code != 0 {
			t.Fatalf("the rewrite exited %d", code)
		}
		requireCloudSwitch(t, filepath.Join(cfgDir, "bridge.yaml"), nil)
	})
}
