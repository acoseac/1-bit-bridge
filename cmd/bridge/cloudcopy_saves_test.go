package main

import (
	"bytes"
	"cmp"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// What a save of bridge.yaml makes of cloudCopy.enabled (backlog B2059): nothing. The copying to
// 1-bit Cloud is on where the file does not name the switch, so each of the two values that it
// can have there is somebody's own. And a file that does not name it is never given it: a release
// from before the switch does not start with one that does.

// settingsSaver is a writer that saves a settings file which is there. setup lays the file out,
// with written at its end, and answers its path and the save.
type settingsSaver struct {
	name  string
	setup func(t *testing.T, written string) (cfgPath string, save func())
}

// theConsole saves through the settings PATCH of a bridge that runs on the file, and that asks
// nobody for a release, a cover or a lyric.
var theConsole = settingsSaver{"the console", func(t *testing.T, written string) (string, func()) {
	b := startConsoleBridge(t, asksNobody+written, nil, func(o *serveOpts) { o.tailscaleCLI = noTailscaleCLI() })
	saves := 0
	return filepath.Join(filepath.Dir(b.dataDir), "bridge.yaml"), func() {
		t.Helper()
		saves++
		if status, body := patchSettings(t, b, fmt.Sprintf(`{"libraryName": "Saved %d"}`, saves)); status != http.StatusOK {
			t.Fatalf("the console's save %d: %d %s", saves, status, body)
		}
	}
}}

// settingsSavers are the console and the commands of configWriterCases, but for the two that save
// no file which is there: serve's seed, which writes a first one, and a restore, which puts a
// snapshot's back.
func settingsSavers() []settingsSaver {
	savers := []settingsSaver{theConsole}
	for _, w := range configWriterCases() {
		if w.name == "serve's seed" || w.name == "restore" {
			continue
		}
		savers = append(savers, settingsSaver{w.name, func(t *testing.T, written string) (string, func()) {
			cfgPath, run := w.setup(t)
			appendToConfigFile(t, cfgPath, written)
			return cfgPath, func() {
				t.Helper()
				if code, out := run(); code != 0 {
					t.Fatalf("%s exited %d:\n%s", w.name, code, out)
				}
			}
		}})
	}
	return savers
}

// requireCloudSwitch fails the test unless the file at cfgPath has the switch at want, or, for
// nil, does not name it at all, and a start without the variable goes by that.
func requireCloudSwitch(t *testing.T, cfgPath string, want *bool) {
	t.Helper()
	raw := readBytes(t, cfgPath)
	var file struct {
		CloudCopy map[string]any `yaml:"cloudCopy"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	got, there := file.CloudCopy["enabled"]
	if there != (want != nil) || want != nil && got != *want {
		t.Errorf("the file has the switch at %v (there: %t), want %s:\n%s", got, there, saidOf(want), raw)
	}
	if named := bytes.Contains(raw, []byte("cloudCopy")); named && want == nil {
		t.Errorf("the file names the switch, which it did not:\n%s", raw)
	}

	variable, set := os.LookupEnv(cloudVar)
	os.Unsetenv(cloudVar)
	cfg, err := config.Load(cfgPath)
	if set {
		os.Setenv(cloudVar, variable) // which t.Setenv takes back at the test's end
	}
	if err != nil {
		t.Fatal(err)
	}
	if offered, why := cfg.CloudCopyOffered(); offered != (want == nil || *want) {
		t.Errorf("a start without the variable offers the copying: %t (%s), with the switch %s in the file", offered, why, saidOf(want))
	}
}

// saidOf is a switch in words, for a failure.
func saidOf(v *bool) string {
	switch {
	case v == nil:
		return "nowhere"
	case *v:
		return "on"
	}
	return "off"
}

// byHand changes the settings file at cfgPath as somebody does beside the bridge.
func byHand(t *testing.T, cfgPath string, change func(settings map[string]any)) {
	t.Helper()
	settings := map[string]any{}
	if err := yaml.Unmarshal(readBytes(t, cfgPath), &settings); err != nil {
		t.Fatal(err)
	}
	change(settings)
	raw, err := yaml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCloudCopySurvivesEverySave: each of them leaves cloudCopy.enabled as the file has it, on,
// off or not there, whatever the variable of the program that saves makes of it for its run. A
// file without the switch is never given one, nor an empty cloudCopy block, and a first file has
// none. The console keeps to that beside a change that another program makes to the file
// meanwhile, and keeps the switch too that somebody writes into the file, or takes out of it,
// while the bridge runs.
func TestCloudCopySurvivesEverySave(t *testing.T) {
	on, off := true, false
	files := []struct {
		name, written string
		keeps         *bool
	}{
		{"nothing written", "", nil},
		{"an empty block", "cloudCopy: {}\n", nil},
		{"on", cloudCopyOn, &on},
		{"off", cloudCopyOff, &off},
	}
	variables := []string{"", "true", "false"}
	for _, variable := range variables {
		named := "the variable " + cmp.Or(variable, "not set")
		for _, file := range files {
			for _, saver := range settingsSavers() {
				t.Run(saver.name+"/"+file.name+", "+named, func(t *testing.T) {
					t.Setenv(cloudVar, variable)
					cfgPath, save := saver.setup(t, file.written)
					before := readBytes(t, cfgPath)
					save()
					if bytes.Equal(readBytes(t, cfgPath), before) {
						t.Fatal("the save wrote nothing")
					}
					requireCloudSwitch(t, cfgPath, file.keeps)
				})
			}

			t.Run("the console, beside changes of the file/"+file.name+", "+named, func(t *testing.T) {
				t.Setenv(cloudVar, variable)
				cfgPath, save := theConsole.setup(t, file.written)
				save()
				byHand(t, cfgPath, func(s map[string]any) { s["scanIntervalSec"] = 7200 })
				save()
				requireCloudSwitch(t, cfgPath, file.keeps)
				for _, by := range []*bool{&on, &off, nil, &off, &on} {
					byHand(t, cfgPath, func(s map[string]any) {
						delete(s, "cloudCopy")
						if by != nil {
							s["cloudCopy"] = map[string]any{"enabled": *by}
						}
					})
					save()
					save()
					requireCloudSwitch(t, cfgPath, by)
				}
				if cfg, err := config.Load(cfgPath); err != nil || cfg.ScanIntervalSec != 7200 {
					t.Errorf("the other program's own change is gone: %v", err)
				}
			})
		}

		t.Run("a first file, "+named, func(t *testing.T) {
			t.Setenv(cloudVar, variable)
			dir := t.TempDir()
			if code, out := loopbackInit(t, filepath.Join(dir, "init"), testLibrary(t), "First"); code != 0 {
				t.Fatalf("bridge init exited %d:\n%s", code, out)
			}
			requireCloudSwitch(t, filepath.Join(dir, "init", "bridge.yaml"), nil)
			seed := filepath.Join(dir, "serve", "bridge.yaml")
			if wrote, err := writeAutoInitConfig(seed); err != nil || !wrote {
				t.Fatalf("serve's own first file: written %t (%v)", wrote, err)
			}
			requireCloudSwitch(t, seed, nil)
		})
	}
}
