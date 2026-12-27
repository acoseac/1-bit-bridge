package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
	"github.com/acoseac/1-bit-bridge/internal/updater"
)

// strayFixture is a case's directory D (backlog B1282): D/O, a config that loads
// with pair A in D/dataA, and the intended config, in a folder named with two
// U+2019 apostrophes, with pair B in D/dataB; update checks are off in both.
type strayFixture struct {
	dir, certA, certB, fpA, fpB, intended string
	r                                     *strings.Replacer
}

// newStrayFixture builds a strayFixture once isolateConfigEnv has emptied the
// working and platform config dirs, so an unparsed --config finds no config.
func newStrayFixture(t *testing.T) strayFixture {
	t.Helper()
	isolateConfigEnv(t)
	d := t.TempDir()
	lib, head := filepath.Join(d, "Music"), filepath.Join(d, "O")
	f := strayFixture{dir: d, intended: filepath.Join(d, "O\u2019Brien\u2019s Dir", "bridge.yaml")}
	if err := errors.Join(os.MkdirAll(lib, 0o755), os.MkdirAll(filepath.Dir(f.intended), 0o755)); err != nil {
		t.Fatal(err)
	}
	pair := func(cfg, data string) (string, string) {
		// An ephemeral admin port: clear-missing asks a fixed one, the default
		// included, whether a bridge runs, and one on this host would answer.
		body := "libraryRoots:\n  - " + lib + "\ndataDir: " + data + "\nupdate:\n  checkEnabled: false\nadminAddress: 127.0.0.1:0\n"
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cert, key := servertls.DefaultPaths(data)
		certFixtureWindow(t, cert, key, time.Now().Add(-time.Hour), time.Now().Add(397*24*time.Hour))
		return cert, strayFingerprint(t, cert)
	}
	f.certA, f.fpA = pair(head, filepath.Join(d, "dataA"))
	f.certB, f.fpB = pair(f.intended, filepath.Join(d, "dataB"))
	f.r = strings.NewReplacer("<split>", "--config|"+head+"|Briens Dir/bridge.yaml", "<head>", head, "<intended>", f.intended,
		"<absent>", filepath.Join(d, "absent.yaml"), "<fpA>", f.fpA, "<fpB>", f.fpB)
	return f
}

// argv is the arguments words names, "|" between them: <split> (the intended
// path as a shell's quoting splits it), <head>, <intended> and <absent> (no file).
func (f strayFixture) argv(words string) []string { return strings.Split(f.r.Replace(words), "|") }

// strayFingerprint is the fingerprint of the certificate at path.
func strayFingerprint(t *testing.T, path string) string {
	t.Helper()
	info, err := servertls.Inspect(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Fingerprint
}

// strayTree is every path under dir with its kind, and a file's size and SHA-256.
func strayTree(t *testing.T, dir string) string {
	t.Helper()
	var tree strings.Builder
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		var b []byte
		if err == nil && e.Type().IsRegular() {
			b, err = os.ReadFile(p)
		}
		if err == nil {
			fmt.Fprintf(&tree, "%s %v %d %x\n", p, e.Type(), len(b), sha256.Sum256(b))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return tree.String()
}

// strayCall runs one of the six through its real entry point: cert rotate and
// clear-missing declining their questions, update off by its file with the test's
// releases client, and serve through run, its deadline failing a case that would
// start a bridge.
func strayCall(t *testing.T, cmd string, args []string, stdout, stderr *bytes.Buffer) int {
	t.Helper()
	switch cmd {
	case "cert info":
		return certInfoCmd(args, stdout, stderr)
	case "cert rotate":
		return certRotateCmd(args, strings.NewReader("no\n"), stdout, stderr)
	case "doctor":
		return doctorCmd(args, stdout, stderr)
	case "manifest clear-missing":
		return manifestClearMissingCmd(t.Context(), args, strings.NewReader("no\n"), stdout, stderr)
	case "update":
		t.Setenv(updateCheckVar, "")
		os.Unsetenv(updateCheckVar)
		newReleasesStandIn(t).asCLIs(t)
		return updateCmd(t.Context(), args, strings.NewReader("no\n"), stdout, stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code := run(ctx, append([]string{"serve"}, args...), stdout, stderr)
	if ctx.Err() != nil {
		t.Fatalf("serve %q had not returned by its deadline", args)
	}
	return code
}

// TestTheSixCommandsRefuseAStrayArgument: flag stops at the first argument
// that is not a flag, so a config path a shell's quoting split arrives as
// --config <its head> and a stray tail. Each of the six names the first stray
// argument on stderr in two lines and exits 2, nothing else printed or changed
// under D; plain serve, though, then does exactly what the call without it does.
func TestTheSixCommandsRefuseAStrayArgument(t *testing.T) {
	const tail = "Briens Dir/bridge.yaml"
	for _, c := range []struct{ name, cmd, stray, words string }{
		{"cert info", "cert info", tail, "<split>"},
		{"cert rotate", "cert rotate", tail, "<split>|--yes"},
		{"doctor", "doctor", tail, "<split>"},
		{"manifest clear-missing", "manifest clear-missing", tail, "--yes|<split>"},
		{"serve --validate-config", "serve", tail, "--validate-config|<split>"},
		{"serve (plain)", "serve", tail, "--config|<absent>|" + tail},
		{"update", "update", tail, "<split>|--check"},
		{"cert info, argument first", "cert info", "extra", "extra|--config|<head>"},
		{"doctor, after --", "doctor", "extra", "--config|<head>|--|extra"},
		{"update, two strays", "update", "one", "--config|<head>|one|two"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStrayFixture(t)
			args, plain := f.argv(c.words), c.name == "serve (plain)"
			wantCode, wantOut := 2, ""
			wantErr := c.cmd + ": unexpected argument \"" + c.stray + "\"\n" + c.cmd + " takes flags only. If \"" + c.stray +
				"\" is part of a path, quote the whole path so it arrives as one argument; nothing after it was read.\n"
			if plain {
				var refOut, refErr bytes.Buffer
				wantCode = strayCall(t, c.cmd, args[:2], &refOut, &refErr)
				if refErr.Len() == 0 {
					t.Fatalf("serve %q printed nothing on stderr (exit %d)", args[:2], wantCode)
				}
				t.Logf("serve %q: exit %d, stdout %q, stderr %q", args[:2], wantCode, refOut.String(), refErr.String())
				wantOut, wantErr = refOut.String(), wantErr+refErr.String()
			}
			before := strayTree(t, f.dir)
			var stdout, stderr bytes.Buffer
			if code := strayCall(t, c.cmd, args, &stdout, &stderr); code != wantCode {
				t.Errorf("%s %q exited %d, want %d", c.cmd, args, code, wantCode)
			}
			if plain && stdout.String() != wantOut {
				t.Errorf("serve %q printed %q on stdout, want %q", args, stdout.String(), wantOut)
			}
			if stderr.String() != wantErr {
				t.Errorf("%s %q printed on stderr:\n%s\nwant:\n%s", c.cmd, args, stderr.String(), wantErr)
			}
			if !plain && stdout.Len() != 0 {
				t.Errorf("%s %q printed on stdout:\n%s", c.cmd, args, stdout.String())
			}
			if after := strayTree(t, f.dir); after != before || strayFingerprint(t, f.certA)+strayFingerprint(t, f.certB) != f.fpA+f.fpB {
				t.Errorf("%s %q changed the tree under D, or a pair's fingerprint:\nbefore:\n%safter:\n%s", c.cmd, args, before, after)
			}
		})
	}
}

// TestTheSixCommandsTakeAPathWithASpaceAsOneArgument is the guard beside it:
// handed the intended config's path as one argument, the six read that config
// (exiting with one of code's) and refuse nothing, pair B as it was, and cert
// info with nothing after its flags runs as before. Each row tells B from A, at
// <head>: cert info and cert rotate by B's fingerprint, doctor by its config-file
// and data-dir lines, clear-missing by the config it prints before the question
// it is declined at, update by the path its refusal names, and serve
// --validate-config by taking B where A, made to refuse first, is refused.
func TestTheSixCommandsTakeAPathWithASpaceAsOneArgument(t *testing.T) {
	for _, c := range []struct{ name, cmd, words, says, saysNot, code string }{
		{"cert info", "cert info", "--config|<intended>", "<fpB>", "<fpA>", "0"},
		{"cert rotate", "cert rotate", "--config|<intended>", "Current fingerprint: <fpB>\n|\nAborted.\n", "<fpA>", "1"},
		{"doctor", "doctor", "--config|<intended>", "", "", "0|1"},
		{"manifest clear-missing", "manifest clear-missing", "--config|<intended>", "Config:   <intended>\n|Type WIPE to confirm: ", "", "1"},
		{"serve --validate-config", "serve", "--validate-config|--config|<intended>", "", "", "0"},
		{"update", "update", "--config|<intended>|--check", "update checks are off (update.checkEnabled is false in <intended>)", "", "1"},
		{"cert info, nothing after its flags", "cert info", "--config|<head>|--json", "", "", "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStrayFixture(t)
			if c.cmd == "serve" {
				head, refusal := f.r.Replace("<head>"), updater.ConfigRefusedPrefix+"line 7: that key is not a field of type config.Config"
				a, err := os.ReadFile(head)
				if err == nil {
					err = os.WriteFile(head, append(a, "notASetting: 1\n"...), 0o600)
				}
				var aOut, aErr bytes.Buffer
				if code := strayCall(t, c.cmd, []string{"--validate-config", "--config", head}, &aOut, &aErr); err != nil ||
					code != updater.ConfigCheckRefusedExit || !strings.Contains(aErr.String(), refusal) {
					t.Fatalf("serve --validate-config --config %s exited %d (%v), want %d saying %q:\n%s", head, code, err,
						updater.ConfigCheckRefusedExit, refusal, aErr.String())
				}
			}
			var stdout, stderr bytes.Buffer
			code := strayCall(t, c.cmd, f.argv(c.words), &stdout, &stderr)
			out := stdout.String() + stderr.String()
			if !strings.Contains("|"+c.code+"|", "|"+fmt.Sprint(code)+"|") {
				t.Errorf("%s %q exited %d, want %s:\n%s", c.cmd, c.words, code, c.code, out)
			}
			for _, says := range strings.Split(f.r.Replace(c.says), "|") {
				if not := f.r.Replace(c.saysNot); !strings.Contains(out, says) || (not != "" && strings.Contains(out, not)) {
					t.Errorf("%s %q does not say %q, or says %q:\n%s", c.cmd, c.words, says, not, out)
				}
			}
			if strings.Contains(stderr.String(), "unexpected argument") || strayFingerprint(t, f.certB) != f.fpB {
				t.Errorf("%s %q refused an argument it was not handed, or replaced pair B:\n%s", c.cmd, c.words, out)
			}
			lines, ok, intended := strings.Split(out, "\n"), "  "+badgeForStatus(doctor.OK)+" ", f.r.Replace("<intended>")
			if i := reportRow(lines, "config-file"); c.cmd == "doctor" && (i < 0 || !strings.HasPrefix(lines[i], ok) || !strings.Contains(lines[i], intended)) {
				t.Fatalf("doctor's config-file line is not %q naming %s:\n%s", ok, intended, out)
			}
			dataB := filepath.Join(f.dir, "dataB") + " is a directory"
			if i := reportRow(lines, "data-dir"); c.cmd == "doctor" && (i < 0 || !strings.HasPrefix(lines[i], ok) || !strings.Contains(lines[i], dataB)) {
				t.Fatalf("doctor's data-dir line is not %q saying %s:\n%s", ok, dataB, out)
			}
		})
	}
}

// missingRows are the rows writeMissingInstall's installs hold, each marked
// missing: one in the album a stray folder names, one in another.
var missingRows = []string{"Album A/01.flac", "Album B/01.flac"}

// writeMissingInstall writes an install holding missingRows at dir and returns
// its config's path. Its admin port is ephemeral, as newStrayFixture's are.
func writeMissingInstall(t *testing.T, dir string) string {
	t.Helper()
	cfg, data, lib := filepath.Join(dir, "bridge.yaml"), filepath.Join(dir, "data"), filepath.Join(dir, "Music")
	body := fmt.Sprintf("libraryRoots:\n  - %q\ndataDir: %q\nadminAddress: 127.0.0.1:0\n", lib, data)
	if err := errors.Join(os.Mkdir(lib, 0o755), os.WriteFile(cfg, []byte(body), 0o600)); err != nil {
		t.Fatal(err)
	}
	store := openGCStore(t, manifest.DefaultDBPath(data))
	for _, row := range missingRows {
		if err := store.UpsertTrack(t.Context(), &manifest.Track{Path: row, Size: 1, ModTime: time.Unix(0, 0).UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := store.IncrementMissingTracksAndDeleteAtThreshold(t.Context(), missingRows, 99)
	if err = errors.Join(err, store.Close()); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestClearMissingRefusesAWordAfterItsFlags: a folder after --yes was dropped,
// and every row marked missing went; a word before --config had it purge the
// install of the folder it ran from (backlog B1868). Both are refused, exit 2,
// the word named before any config is read, and no row goes from either install;
// with flags alone the rows of the install --config names go, and no others.
func TestClearMissingRefusesAWordAfterItsFlags(t *testing.T) {
	for _, c := range []struct{ name, words, stray string }{
		{"a folder", "--yes|Album A", "Album A"},
		{"a word before --config", "--yes|stray|--config|<other>", "stray"},
		{"a folder, its config not there", "--yes|--config|<absent>|Album A", "Album A"},
		{"flags alone", "--yes|--config|<other>", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			here, _ := isolateConfigEnv(t)
			other := t.TempDir()
			writeMissingInstall(t, here)
			cfg := writeMissingInstall(t, other)
			args := strings.Split(strings.NewReplacer("<other>", cfg, "<absent>", cfg+".absent").Replace(c.words), "|")
			code, says := 0, ""
			if c.stray != "" {
				code, says = 2, "manifest clear-missing: unexpected argument \""+c.stray+"\"\n"
			}
			var stdout, stderr bytes.Buffer
			if got := strayCall(t, "manifest clear-missing", args, &stdout, &stderr); got != code || !strings.HasPrefix(stderr.String(), says) {
				t.Errorf("clear-missing %q exited %d, want %d and first %q\nstdout: %s\nstderr: %s", args, got, code, says, stdout.String(), stderr.String())
			}
			for _, row := range missingRows {
				if !trackExists(t, here, row) {
					t.Errorf("clear-missing %q removed %q from the install of the folder it ran in", args, row)
				}
				if there := trackExists(t, other, row); there != (c.stray != "") {
					t.Errorf("clear-missing %q left %q in the other install: %v, want %v", args, row, there, c.stray != "")
				}
			}
		})
	}
}

// TestEachOfTheSixCallsTheStrayArgumentRefusal pins the call as
// TestEveryPathScopedFlagsetGuardsItsPositionals pins its guard: once in each of
// the six, after fs.Parse and before every read of the config, with comments and
// literals stripped (readPackageFile), and by its FlagSet's name as written: a
// literal, but for clear-missing's, which manifest.go keeps in a constant.
func TestEachOfTheSixCallsTheStrayArgumentRefusal(t *testing.T) {
	pins := []struct{ file, fn, name, reads string }{
		{"cert.go", "certInfoCmd", "cert info", "loadCLIConfig("},
		{"cert.go", "certRotateCmd", "cert rotate", "loadCLIConfig("},
		{"doctor.go", "doctorCmd", "doctor", "buildDoctorDeps("},
		{"manifest.go", "manifestClearMissingCmd", "manifest clear-missing", "loadCLIConfig("},
		{"main.go", "serveCmd", "serve", "checkServeConfig( runServe("},
		{"update.go", "updateCmd", "update", "loadCLIConfigFile("},
	}
	if len(pins) == 0 {
		t.Fatal("no command is pinned")
	}
	for _, p := range pins {
		t.Run(p.name, func(t *testing.T) {
			stripped := strings.ReplaceAll(readPackageFile(t, p.file), "\r\n", "\n")
			heads := regexp.MustCompile(`(?m)^func `+p.fn+`\(`).FindAllStringIndex(stripped, -1)
			if len(heads) != 1 {
				t.Fatalf("%d lines of %s begin func %s(, want 1", len(heads), p.file, p.fn)
			}
			body := stripped[heads[0][0]:]
			if end := strings.Index(body, "\nfunc "); end >= 0 {
				body = body[:end]
			}
			raw, err := os.ReadFile(p.file)
			if err != nil {
				t.Fatal(err)
			}
			written := strings.ReplaceAll(string(raw), "\r\n", "\n")
			name, blanked := `"`+p.name+`"`, `""`
			if p.name == cmdNameManifestClearMissing {
				name, blanked = "cmdNameManifestClearMissing", "cmdNameManifestClearMissing"
			}
			if n := strings.Count(written, "flag.NewFlagSet("+name+","); n != 1 {
				t.Fatalf("%s makes a FlagSet named %s %d times, want 1", p.file, name, n)
			}
			call := "refuseStrayArgument(fs, " + blanked + ", stderr)"
			if n := strings.Count(body, call); n != 1 {
				t.Fatalf("%s calls refuseStrayArgument %d times, want 1", p.fn, n)
			}
			at, parse := strings.Index(body, call), strings.Index(body, "fs.Parse(args)")
			for _, read := range strings.Fields(p.reads) {
				if i := strings.Index(body, read); parse < 0 || at < parse || i < 0 || at > i {
					t.Errorf("%s does not call refuseStrayArgument after fs.Parse(args) and before %s", p.fn, read)
				}
			}
			if n := strings.Count(written, "refuseStrayArgument(fs, "+name+", stderr)"); n != 1 {
				t.Errorf("%s calls refuseStrayArgument naming %s %d times, want 1", p.file, name, n)
			}
		})
	}
}

// TestInRepoLaunchersPassTheSixNoPositionalArgument holds every launcher this
// repository writes to flags alone: each word after the command a flag of it or
// the value of a flag that takes one, and, in the four lines a shell or systemd
// splits into words, the config's value in double quotes, or a path with a space
// would arrive as two arguments. Plain serve only warns of a stray word, but one
// in its launcher is a split path or a mistake, and the warning is all that would
// say so. It cannot see a unit, a task or a wrapper written by hand on a host.
// Each anchor takes the binary's one word and gives the words after it.
func TestInRepoLaunchersPassTheSixNoPositionalArgument(t *testing.T) {
	takesValue := map[string]map[string]bool{
		"serve":  {"config": true, "addr": true, "init-if-missing": false, "validate-config": false},
		"update": {"config": true, "check": false, "yes": false, "y": false, "override-client-floor": false},
	}
	for _, l := range []struct{ name, path, anchor, kind, cmd string }{
		{"the image", "Dockerfile", `(?m)^CMD \[(.*)\]$`, "list", "serve"},
		{"the systemd unit", "internal/packaging/systemd.service.tmpl", `(?m)^ExecStart="[^"]*" (.*)$`, "shell", "serve"},
		{"the launchd plist", "internal/packaging/launchd.plist.tmpl", `(?s)<key>ProgramArguments</key>\s*<array>\s*<string>[^<]*</string>(.*?)</array>`, "plist", "serve"},
		{"the Startup launcher", "internal/packaging/startup.cmd.tmpl", `(?m)^start "1-bit-bridge" /min "[^"]*" (.*)$`, "shell", "serve"},
		{"the detached start", "internal/packaging/spawn_windows.go", "`start \"1-bit-bridge\" /min \"%s\" ([^`]*)`", "shell", "serve"},
		{"the Windows service", "internal/packaging/service_windows.go", `createServiceWithRetry\(m, config, p\.BinaryPath,([^)]*)\)`, "list", "serve"},
		{"the settings check", "internal/updater/configcheck.go", `runCandidate\(ctx, configCheckTimeout, candidate,([^)]*)\)`, "list", "serve"},
		{"the installer", "scripts/install.sh", `(?m)^\s*"\$ru_bin" (update.*)$`, "shell", "update"},
	} {
		t.Run(l.name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("..", "..", l.path))
			if err != nil {
				t.Fatal(err)
			}
			found := regexp.MustCompile(l.anchor).FindAllStringSubmatch(strings.ReplaceAll(string(b), "\r\n", "\n"), -1)
			if len(found) != 1 {
				t.Fatalf("%s holds %s %d times, want 1: a premise of this test, so fix its reader", l.path, l.anchor, len(found))
			}
			words := launcherWords(l.kind, found[0][1])
			if len(words) == 0 || words[0] != l.cmd {
				t.Fatalf("%s does not run %s: %q", l.path, l.cmd, words)
			}
			for i := 1; i < len(words); i++ {
				name := strings.TrimLeft(words[i], "-")
				switch value, ok := takesValue[l.cmd][name]; {
				case !ok || !strings.HasPrefix(words[i], "-"):
					t.Errorf("%s hands %s %q, neither a flag of it nor a flag's value: %q", l.path, l.cmd, words[i], words)
				case value && i+1 == len(words):
					t.Errorf("%s ends at --%s, which takes a value: %q", l.path, name, words)
				case value:
					if i++; name == "config" && l.kind == "shell" && !regexp.MustCompile(`^".*"$`).MatchString(words[i]) {
						t.Errorf("%s hands --config %s unquoted, which a path with a space splits", l.path, words[i])
					}
				}
			}
		})
	}
}

// launcherWord finds a launcher's words by its kind: a list's items, a plist's
// strings, or a line's words, a double-quoted string or template action in one.
var launcherWord = map[string]*regexp.Regexp{
	"list":  regexp.MustCompile(`\s*([^,]+)`),
	"plist": regexp.MustCompile(`<string>([^<]*)</string>`),
	"shell": regexp.MustCompile(`((?:"[^"]*"|\{\{[^}]*\}\}|[^\s"])+)`),
}

// launcherWords is a launcher's words as what runs it splits them, a list's
// unquoted and the flag ConfigCheckFlag names read by that name, a line's up to
// its first redirection.
func launcherWords(kind, s string) (words []string) {
	for _, m := range launcherWord[kind].FindAllStringSubmatch(s, -1) {
		w := strings.TrimSpace(m[1])
		if kind == "list" {
			if w = strings.Trim(w, `"`); strings.Contains(w, "ConfigCheckFlag") {
				w = "--validate-config"
			}
		} else if kind == "shell" && regexp.MustCompile(`^[0-9]*[<>|&]`).MatchString(w) {
			break
		}
		words = append(words, w)
	}
	return words
}
