package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/analyze"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// gcDryRunRefusal is what cmd says of --gc with --dry-run.
func gcDryRunRefusal(cmd string) string {
	return cmd + ": --gc and --dry-run cannot be used together: --gc has no preview. Nothing was removed.\n"
}

// writeOrphanInstall writes an install for cmd's --gc: a file a row names and,
// beside it, orphans old enough to go, which it returns with the config's path.
// Its temp dir is its own, since a sweep of renditions purges old scratch there.
func writeOrphanInstall(t *testing.T, cmd string) (cfg string, orphans []string) {
	t.Helper()
	variants := t.TempDir()
	cfg, data := gcRenditionCLIConfig(t, variants)
	body, err := os.ReadFile(cfg)
	if err == nil { // which ends inside its upscale block
		body = fmt.Appendf(body, "    tempDir: %q\nanalysis:\n    enabled: true\nadminAddress: 127.0.0.1:0\n", t.TempDir())
		err = os.WriteFile(cfg, body, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	store := openGCStore(t, manifest.DefaultDBPath(data))
	if cmd == "analyze" {
		orphans = gcWaveformOrphans(t, store, analyze.WaveformDirFor(data))
	} else {
		_, orphans, _ = gcRenditionFixture(t, store, variants)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return cfg, orphans
}

// TestGCWithDryRunIsRefused: each of the four took --gc before it read
// --dry-run, so a preview removed the orphans (backlog B1872). The pair is
// refused in either order, exit 2, on stderr alone and before any config is
// read, every orphan still there; --gc without it still removes them.
func TestGCWithDryRunIsRefused(t *testing.T) {
	for _, c := range filterScopeCommands {
		for _, flags := range []string{"--gc --dry-run", "--dry-run --gc"} {
			t.Run(c.name+" "+flags, func(t *testing.T) {
				cfg, orphans := writeOrphanInstall(t, c.name)
				for _, path := range []string{cfg + ".absent", cfg} {
					var stdout, stderr bytes.Buffer
					code := c.run(t.Context(), append([]string{"--config", path}, strings.Fields(flags)...), &stdout, &stderr)
					if want := gcDryRunRefusal(c.name); code != 2 || stdout.Len() != 0 || stderr.String() != want {
						t.Errorf("%s --config %s %s exited %d, want 2 and only %q on stderr\nstdout: %s\nstderr: %s",
							c.name, path, flags, code, want, stdout.String(), stderr.String())
					}
				}
				for _, p := range orphans {
					requireFile(t, p, "the orphan "+filepath.Base(p))
				}
			})
		}
		for _, flags := range []string{"--gc", "--gc --dry-run=false"} {
			t.Run(c.name+" "+flags, func(t *testing.T) {
				cfg, orphans := writeOrphanInstall(t, c.name)
				var stdout, stderr bytes.Buffer
				if code := c.run(t.Context(), append([]string{"--config", cfg}, strings.Fields(flags)...), &stdout, &stderr); code != 0 {
					t.Errorf("%s %s exited %d, want 0\nstdout: %s\nstderr: %s", c.name, flags, code, stdout.String(), stderr.String())
				}
				for _, p := range orphans {
					requireNoFile(t, p, "the orphan "+filepath.Base(p))
				}
			})
		}
	}
}

// TestParseTranscodeArgsRefusesOnlyGCWithDryRun: the check reads the values
// parsed, so a flag switched off is no conflict, nor is one the command does not
// define, and a stray word is answered first and alone. A whole dry run needs
// sox or ffmpeg, so that --dry-run is still taken is asked here.
func TestParseTranscodeArgsRefusesOnlyGCWithDryRun(t *testing.T) {
	both, stray := gcDryRunRefusal("render"), "render: unexpected argument \"stray\"\n"
	for _, c := range []struct{ defines, args, says string }{
		{"gc dry-run", "--gc --dry-run", both},
		{"gc dry-run", "--dry-run --gc", both},
		{"gc dry-run", "--gc --dry-run stray", stray},
		{"gc dry-run", "--gc", ""},
		{"gc dry-run", "--dry-run", ""},
		{"gc dry-run", "--gc=false --dry-run", ""},
		{"gc dry-run", "--gc --dry-run=false", ""},
		{"gc", "--gc", ""},
		{"dry-run", "--dry-run", ""},
		{"", "", ""},
	} {
		fs := flag.NewFlagSet("render", flag.ContinueOnError)
		for _, name := range strings.Fields(c.defines) {
			fs.Bool(name, false, "")
		}
		var stderr bytes.Buffer
		ok, said := parseTranscodeArgs(fs, "render", strings.Fields(c.args), &stderr), stderr.String()
		if ok != (c.says == "") || !strings.HasPrefix(said, c.says) || (ok && said != "") || (c.says == stray && strings.Contains(said, both)) {
			t.Errorf("parseTranscodeArgs of %q, defining %q, answered %v and said %q; want %v, saying %q", c.args, c.defines, ok, said, c.says == "", c.says)
		}
	}
}
