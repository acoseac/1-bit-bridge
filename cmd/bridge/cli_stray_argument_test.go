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

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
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
		"<absent>", filepath.Join(d, "absent.yaml"), "<lib>", lib, "<fpA>", f.fpA, "<fpB>", f.fpB)
	return f
}

// argv is the arguments words names, "|" between them: <split> (the intended
// path as a shell's quoting splits it), <head>, <intended>, <lib> (the library)
// and <absent> (no file).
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

// strayRefusal is what cmd says of stray, in two lines: as a command that takes
// flags only or, given what, as one that takes one what.
func strayRefusal(cmd, stray, what string) string {
	takes, end := "flags only", "nothing after it was read"
	if what != "" {
		takes, end = "one "+what+", and its flags go before it", "nothing was done"
	}
	return cmd + ": unexpected argument \"" + stray + "\"\n" + cmd + " takes " + takes + ". If \"" + stray +
		"\" is part of a path, quote the whole path so it arrives as one argument; " + end + ".\n"
}

// strayCall runs a command through its real entry point: cert rotate and
// clear-missing declining their questions, restore and tsnet logout confirming
// theirs, update off by its file with the test's releases client, and serve
// through run, its deadline failing a case that would start a bridge.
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
	case "artwork":
		return artworkCmd(t.Context(), args, stdout, stderr)
	case "init":
		return initCmd(args, strings.NewReader(""), stdout, stderr)
	case "pair":
		return pairCmd(args, stdout, stderr)
	case "scan":
		return scanCmd(t.Context(), args, stdout, stderr)
	case "tsnet logout":
		return tsnetCmd(t.Context(), append([]string{"logout"}, args...), strings.NewReader(logoutConfirmPhrase+"\n"), stdout, stderr)
	case "variants move":
		return variantsCmd(t.Context(), append([]string{"move"}, args...), stdout, stderr)
	case "restore":
		return restoreCmd(t.Context(), args, strings.NewReader("yes\n"), stdout, stderr)
	case "token rotate", "token expire", "token revoke":
		return tokenCmd(append(strings.Fields(cmd)[1:], args...), stdout, stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code := run(ctx, append([]string{"serve"}, args...), stdout, stderr)
	if ctx.Err() != nil {
		t.Fatalf("serve %q had not returned by its deadline", args)
	}
	return code
}

// TestFlagsOnlyCommandsRefuseAStrayArgument: flag stops at the first argument
// that is not a flag, so a config path a shell's quoting split arrives as
// --config <its head> and a stray tail. Each command that takes flags only names
// the first stray argument on stderr in two lines and exits 2, nothing else
// printed or changed under D; plain serve, though, then does exactly what the
// call without it does.
func TestFlagsOnlyCommandsRefuseAStrayArgument(t *testing.T) {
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
		{"artwork", "artwork", tail, "--gc|--confirm|GC-ARTWORK|<split>"},
		{"artwork, its phrase after the argument", "artwork", "extra", "--gc|extra|--confirm|GC-ARTWORK"},
		{"artwork without --gc", "artwork", "gc", "gc"},
		{"init", "init", "extra", "--dir|<absent>|--library|<lib>|--no-service|--skip-doctor|--yes|extra"},
		{"pair", "pair", tail, "--name|iPad|<split>"},
		{"pair --upload-only", "pair", tail, "--upload-only|--grant|box|--name|iPad|<split>"},
		{"scan", "scan", tail, "<split>"},
		{"tsnet logout", "tsnet logout", tail, "--force|<split>"},
		{"variants move", "variants move", tail, "--to|<absent>|--confirm|MOVE|<split>"},
		{"variants move, --to after the argument", "variants move", "extra", "--confirm|MOVE|extra|--to|<absent>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStrayFixture(t)
			args, plain := f.argv(c.words), c.name == "serve (plain)"
			wantCode, wantOut, wantErr := 2, "", strayRefusal(c.cmd, c.stray, "")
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

// TestFlagsOnlyCommandsTakeAPathWithASpaceAsOneArgument is the guard beside it:
// handed the intended config's path as one argument, each command here reads that
// config (exiting with one of code's) and refuses nothing, pair B as it was, and
// cert info with nothing after its flags runs as before; the others are in
// TestFlagsBeforeTheWordReachTheInstallTheyName. Each row tells B from A, at
// <head>: cert info and cert rotate by B's fingerprint, doctor by its config-file
// and data-dir lines, clear-missing by the config it prints before the question
// it is declined at, update by the path its refusal names, and serve
// --validate-config by taking B where A, made to refuse first, is refused.
func TestFlagsOnlyCommandsTakeAPathWithASpaceAsOneArgument(t *testing.T) {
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

// strayInstalls is two installs of one making: here, which a command finds with
// no --config, and other, its path with a space in it, which <other> names. Each
// holds the same two tokens, <A> and <B>, a cover that a track names and one that
// none does, a rendition and a tailnet node's state.
type strayInstalls struct {
	dir, here, other string
	raw              []string
	r                *strings.Replacer
}

// newStrayInstalls writes the two in one folder, here the platform's. Where cmd
// opens the library database, each has one, and <snap> is a snapshot of here from
// before its config and its database last changed.
func newStrayInstalls(t *testing.T, cmd string) strayInstalls {
	t.Helper()
	_, dir := isolateConfigEnv(t)
	f := strayInstalls{dir: dir, here: filepath.Join(dir, "here"), other: filepath.Join(dir, "another install")}
	defaultConfigDirFn = func() (string, error) { return f.here, nil }
	library := cmd == "artwork" || cmd == "restore" || cmd == "scan" || cmd == "variants move"
	for _, install := range []string{f.here, f.other} {
		writeStrayInstall(t, install, library)
	}
	must := func(err error) {
		if t.Helper(); err != nil {
			t.Fatal(err)
		}
	}
	store, err := auth.OpenStore(filepath.Join(f.here, "data", tokensFileName))
	must(err)
	var ids []string
	for _, device := range []string{"Kitchen iPad", "Hall iPhone"} {
		raw, tok, err := store.Mint(device)
		must(err)
		f.raw, ids = append(f.raw, raw), append(ids, tok.ID)
	}
	tokens, err := os.ReadFile(filepath.Join(f.here, "data", tokensFileName))
	must(errors.Join(err, os.WriteFile(filepath.Join(f.other, "data", tokensFileName), tokens, 0o600)))

	cfg, db, snap := filepath.Join(f.here, "bridge.yaml"), manifest.DefaultDBPath(filepath.Join(f.here, "data")), ""
	if library {
		awaitNoHolds(t, "an earlier test's backup work still held the process")
		snap, err = backup.Snapshot(t.Context(), backup.Sources{DataDir: filepath.Join(dir, "snaps"), BridgeYAML: cfg, ManifestDB: db})
		must(err)
		written, err := os.ReadFile(cfg)
		must(errors.Join(err, os.WriteFile(cfg, append(written, "# changed since\n"...), 0o600)))
		live := openGCStore(t, db)
		must(errors.Join(live.UpsertTrack(t.Context(), &manifest.Track{Path: "Since.flac", Size: 1, ModTime: time.Unix(0, 0).UTC()}), live.Close()))
	}
	f.r = strings.NewReplacer("<A>", ids[0], "<B>", ids[1], "<here>", cfg, "<other>", filepath.Join(f.other, "bridge.yaml"),
		"<snap>", snap, "<moved>", filepath.Join(dir, "moved"),
		"<init>", "--dir|"+f.here+"|--library|"+filepath.Join(f.here, "Music")+"|--no-service|--skip-doctor|--yes")
	return f
}

// writeStrayInstall writes one of them at dir, all but its tokens.
func writeStrayInstall(t *testing.T, dir string, library bool) {
	t.Helper()
	const track, variant = "Artist/Album/01 - Track.flac", "upscaled-v2-176400-24"
	data, lib := filepath.Join(dir, "data"), filepath.Join(dir, "Music")
	sidecar := transcode.VariantSidecarPath(filepath.Join(data, "variants"), track, variant)
	cfg := fmt.Sprintf("libraryRoots:\n  - %q\ndataDir: %q\nadminAddress: 127.0.0.1:0\ntailscale:\n  mode: tsnet\n", lib, data)
	for _, file := range [][2]string{
		{filepath.Join(dir, "bridge.yaml"), cfg},
		{filepath.Join(lib, "README.txt"), "no track"},
		{filepath.Join(data, artworkDirName, "local-keep-500.jpg"), "a cover"},
		{filepath.Join(data, artworkDirName, "local-orphan-500.jpg"), "a cover no track names"},
		{filepath.Join(data, "tailscale", "tailscaled.state"), "{}"},
		{sidecar, "a rendition"},
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(file[0]), 0o755), os.WriteFile(file[0], []byte(file[1]), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if !library {
		return
	}
	store := openGCStore(t, manifest.DefaultDBPath(data))
	if err := errors.Join(
		store.UpsertTrack(t.Context(), &manifest.Track{Path: track, Size: 1, ModTime: time.Unix(0, 0).UTC(), ArtworkMBID: "local-keep"}),
		store.UpsertVariant(t.Context(), manifest.VariantRow{SourcePath: track, VariantID: variant, SidecarPath: sidecar, Format: "flac",
			SampleRate: 176400, BitsPerSample: 24, SizeBytes: 11, SourceMTimeNS: 1, SourceSize: 1}),
		store.Close(),
	); err != nil {
		t.Fatal(err)
	}
}

// strayChanges is the lines of before that after lacks, then the reverse.
func strayChanges(before, after string) (changes string) {
	for _, way := range [][3]string{{"- ", before, after}, {"+ ", after, before}} {
		for line := range strings.Lines(way[1]) {
			if !strings.Contains(way[2], line) {
				changes += way[0] + line
			}
		}
	}
	return changes
}

// TestARefusedArgumentChangesNeitherInstall: a flag after a word was dropped, so
// a preview deleted, --config <X> after the word left the command on the install
// found without it, and token revoke A B revoked A alone (backlog B1878). Each
// call here is refused, exit 2, in two lines naming what was left unread, with no
// prompt and nothing on stdout; every file of both installs is byte for byte as
// it was, none new, a lock file included, and both tokens open both.
func TestARefusedArgumentChangesNeitherInstall(t *testing.T) {
	for _, c := range []struct{ name, cmd, words, stray, what string }{
		{"artwork, --dry-run after a word", "artwork", "--gc|--confirm|GC-ARTWORK|word|--dry-run", "word", ""},
		{"variants move, --dry-run after a word", "variants move", "--to|<moved>|--confirm|MOVE|word|--dry-run", "word", ""},
		{"init over an install", "init", "<init>|--force|--name|Pantry|word", "word", ""},
		{"tsnet logout, --config after a word", "tsnet logout", "--force|word|--config|<other>", "word", ""},
		{"pair, --config after a word", "pair", "--name|iPad|word|--config|<other>", "word", ""},
		{"pair --upload-only, --config after a word", "pair", "--upload-only|--grant|box|--name|iPad|word|--config|<other>", "word", ""},
		{"scan, --config after a word", "scan", "word|--config|<other>", "word", ""},
		{"restore, --config after its snapshot", "restore", "--yes|<snap>|--config|<other>", "--config", "snapshot directory"},
		{"restore, two words", "restore", "<snap>|extra", "extra", "snapshot directory"},
		{"token rotate, --config after its ID", "token rotate", "<A>|--config|<other>", "--config", "token ID"},
		{"token rotate, two IDs", "token rotate", "<A>|<B>", "<B>", "token ID"},
		{"token expire, --config after its ID", "token expire", "--in|24h|<A>|--config|<other>", "--config", "token ID"},
		{"token expire, two words", "token expire", "--in|24h|<A>|extra", "extra", "token ID"},
		{"token expire, --in after its ID", "token expire", "<A>|--in|24h", "--in", "token ID"},
		{"token revoke, --config after its ID", "token revoke", "<A>|--config|<other>", "--config", "token ID"},
		{"token revoke, two IDs", "token revoke", "<A>|<B>", "<B>", "token ID"},
		{"token revoke --grant, --config after a word", "token revoke", "--grant|box|word|--config|<other>", "--config", "token ID"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStrayInstalls(t, c.cmd)
			args, before := strings.Split(f.r.Replace(c.words), "|"), strayTree(t, f.dir)
			var stdout, stderr bytes.Buffer
			if code := strayCall(t, c.cmd, args, &stdout, &stderr); code != 2 {
				t.Errorf("%s %q exited %d, want 2", c.cmd, args, code)
			}
			if want := strayRefusal(c.cmd, f.r.Replace(c.stray), c.what); stderr.String() != want || stdout.Len() != 0 {
				t.Errorf("%s %q printed on stderr:\n%s\nwant:\n%s\nand on stdout, want nothing:\n%s", c.cmd, args, stderr.String(), want, stdout.String())
			}
			if after := strayTree(t, f.dir); after != before {
				t.Errorf("%s %q changed the installs:\n%s", c.cmd, args, strayChanges(before, after))
			}
			for _, install := range []string{f.here, f.other} {
				store, err := auth.OpenStore(filepath.Join(install, "data", tokensFileName))
				if err != nil {
					t.Fatal(err)
				}
				for i, raw := range f.raw {
					if _, ok := store.Validate(raw); !ok {
						t.Errorf("%s %q left %s without its token %d", c.cmd, args, install, i)
					}
				}
			}
		})
	}
}

// TestFlagsBeforeTheWordReachTheInstallTheyName is the guard beside it: with the
// flags first, the config's path with a space one argument, each command does its
// work on the install --config names (init's --dir), and on that one alone.
func TestFlagsBeforeTheWordReachTheInstallTheyName(t *testing.T) {
	for _, c := range []struct{ cmd, words, says string }{
		{"artwork", "--config|<other>|--gc|--confirm|GC-ARTWORK", "GC: removed 1 orphan(s), kept 1 known cache file(s)"},
		{"variants move", "--config|<other>|--to|<moved>|--confirm|MOVE", "Done. moved=1 skipped=0 failed=0\n"},
		{"init", "<init>|--force|--name|Pantry", "kept from the config this run replaces:"},
		{"tsnet logout", "--config|<other>|--force", "tsnet: state wiped."},
		{"pair", "--config|<other>|--name|iPad", "Paired successfully."},
		{"pair", "--config|<other>|--upload-only|--grant|box|--name|iPad", `{"id":"up_`},
		{"scan", "--config|<other>", "Scan complete: "},
		{"restore", "--config|<here>|--yes|<snap>", "Restore complete."},
		{"token rotate", "--config|<other>|<A>", "Token rotated."},
		{"token expire", "--config|<other>|--in|24h|<A>", "Token <A> (Kitchen iPad) will expire at "},
		{"token revoke", "--config|<other>|<A>", "Token <A> revoked."},
	} {
		t.Run(c.cmd, func(t *testing.T) {
			f := newStrayInstalls(t, c.cmd)
			named, left := f.other, f.here
			if c.cmd == "init" || c.cmd == "restore" {
				named, left = left, named
			}
			wasNamed, wasLeft := strayTree(t, named), strayTree(t, left)
			var stdout, stderr bytes.Buffer
			args := strings.Split(f.r.Replace(c.words), "|")
			if code := strayCall(t, c.cmd, args, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), f.r.Replace(c.says)) {
				t.Errorf("%s %q exited %d, want 0 saying %q:\n%s%s", c.cmd, args, code, f.r.Replace(c.says), stdout.String(), stderr.String())
			}
			if strayTree(t, named) == wasNamed {
				t.Errorf("%s %q changed nothing in the install it names", c.cmd, args)
			}
			if is := strayTree(t, left); is != wasLeft {
				t.Errorf("%s %q changed the other install:\n%s", c.cmd, args, strayChanges(wasLeft, is))
			}
		})
	}
}

// TestACallWithNoWordIsAnsweredByItsCommand: the refusals leave a call with no
// word to its command, which says what is missing in the words it always had: the
// four that take one word, and artwork without --gc.
func TestACallWithNoWordIsAnsweredByItsCommand(t *testing.T) {
	for _, c := range [][2]string{
		{"artwork", "Usage: bridge artwork --gc [--dry-run | --confirm GC-ARTWORK] [--config bridge.yaml]\n\n" +
			"Removes cached artwork files (local-<hash>-500.jpg, <mbid>-{250,500,1200}.jpg, and the\n" +
			"thumbnails in thumbs/) under <dataDir>/artwork/ that no track row references. Use --dry-run to preview\n" +
			"or --confirm GC-ARTWORK to authorize destructive deletion.\n"},
		{"restore", "restore: missing snapshot directory argument\n" +
			"Usage: bridge restore [--config bridge.yaml] [--yes] <snapshot-dir>\n" + restoreEnvHelp + "\n"},
		{"token rotate", "rotate: missing token ID argument\nUsage: bridge token rotate [--config X] <id>\n"},
		{"token expire", "expire: missing token ID argument\nUsage: bridge token expire [--config X] (--in <duration> | --clear) <id>\n"},
		{"token revoke", "revoke: missing token ID argument\nUsage: bridge token revoke [--config X] <id>\n"},
	} {
		t.Run(c[0], func(t *testing.T) {
			isolateConfigEnv(t)
			var stdout, stderr bytes.Buffer
			if code := strayCall(t, c[0], nil, &stdout, &stderr); code != 2 || stderr.String() != c[1] || stdout.Len() != 0 {
				t.Errorf("%s with no word exited %d, want 2, and printed on stderr:\n%s\nwant:\n%s\nand on stdout, want nothing:\n%s",
					c[0], code, stderr.String(), c[1], stdout.String())
			}
		})
	}
}

// strayPin is a command whose call of its refusal is pinned: the function that
// parses its flags, its FlagSet's name, and what that function looks at next.
type strayPin struct{ file, fn, name, reads string }

// TestEachFlagsOnlyCommandCallsTheStrayArgumentRefusal pins the place of
// refuseStrayArgument in each command that takes flags only.
func TestEachFlagsOnlyCommandCallsTheStrayArgumentRefusal(t *testing.T) {
	pinRefusalCalls(t, "refuseStrayArgument", "", []strayPin{
		{"cert.go", "certInfoCmd", "cert info", "loadCLIConfig("},
		{"cert.go", "certRotateCmd", "cert rotate", "loadCLIConfig("},
		{"doctor.go", "doctorCmd", "doctor", "buildDoctorDeps("},
		{"manifest.go", "manifestClearMissingCmd", "manifest clear-missing", "loadCLIConfig("},
		{"main.go", "serveCmd", "serve", "checkServeConfig( runServe("},
		{"update.go", "updateCmd", "update", "loadCLIConfigFile("},
		{"artwork.go", "artworkCmd", "artwork", "!*gc loadCLIConfig("},
		{"init.go", "initCmd", "init", "config.CleanTypedLibraryName("},
		{"main.go", "pairCmd", "pair", "*uploadOnly pairUploadOnly( openTokenStoreFromCfg("},
		{"main.go", "scanCmd", "scan", "loadCLIConfig("},
		{"tsnet.go", "tsnetLogoutCmd", "tsnet logout", "loadCLIConfig("},
		{"variants.go", "variantsMoveCmd", "variants move", "*to loadCLIConfig("},
	})
}

// TestEachOneWordCommandCallsTheSecondArgumentRefusal pins the place of
// refuseSecondArgument in each command that takes one word.
func TestEachOneWordCommandCallsTheSecondArgumentRefusal(t *testing.T) {
	pinRefusalCalls(t, "refuseSecondArgument", "snapshot directory", []strayPin{
		{"backup.go", "restoreCmd", "restore", "loadCLIConfigFile("},
	})
	pinRefusalCalls(t, "refuseSecondArgument", "token ID", []strayPin{
		{"token.go", "tokenRotateCmd", "token rotate", "refuseUploadToken( openTokenStoreFromCfg("},
		{"token.go", "tokenExpire", "token expire", "refuseUploadToken( *in openTokenStoreFromCfg("},
		{"token.go", "tokenRevokeCmd", "token revoke", "grants[0] revokeUploadToken( openTokenStoreFromCfg("},
	})
}

// pinRefusalCalls pins the call of refusal, handed what if it takes one, as
// TestEveryPathScopedFlagsetGuardsItsPositionals pins its guard: once in each
// pin's function, after fs.Parse and before every one of its reads, with comments
// and literals stripped (readPackageFile), and by its FlagSet's name as written: a
// literal, but for clear-missing's, which manifest.go keeps in a constant.
func pinRefusalCalls(t *testing.T, refusal, what string, pins []strayPin) {
	t.Helper()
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
			if what != "" {
				name, blanked = name+`, "`+what+`"`, blanked+`, ""`
			}
			call := refusal + "(fs, " + blanked + ", stderr)"
			if n := strings.Count(body, call); n != 1 {
				t.Fatalf("%s calls %s %d times, want 1", p.fn, refusal, n)
			}
			if p.reads == "" {
				t.Fatalf("%s has no read pinned, so its call's place is not", p.fn)
			}
			at, parse := strings.Index(body, call), strings.Index(body, "fs.Parse(args)")
			for _, read := range strings.Fields(p.reads) {
				if i := strings.Index(body, read); parse < 0 || at < parse || i < 0 || at > i {
					t.Errorf("%s does not call %s after fs.Parse(args) and before %s", p.fn, refusal, read)
				}
			}
			if n := strings.Count(written, refusal+"(fs, "+name+", stderr)"); n != 1 {
				t.Errorf("%s calls %s naming %s %d times, want 1", p.file, refusal, name, n)
			}
		})
	}
}

// TestInRepoLaunchersPassNoPositionalArgument holds every launcher this
// repository writes to flags alone: each word after the command a flag of it or
// the value of a flag that takes one, and, in a line a shell or systemd splits
// into words, the config's value in double quotes, or a path with a space would
// arrive as two arguments. Plain serve only warns of a stray word, but one
// in its launcher is a split path or a mistake, and the warning is all that would
// say so. It cannot see a unit, a task or a wrapper written by hand on a host.
// Each anchor takes the binary's one word and gives the words after it.
func TestInRepoLaunchersPassNoPositionalArgument(t *testing.T) {
	takesValue := map[string]map[string]bool{
		"serve":  {"config": true, "addr": true, "init-if-missing": false, "validate-config": false},
		"update": {"config": true, "check": false, "yes": false, "y": false, "override-client-floor": false},
		"init":   {"dir": true, "library": true, "name": true, "yes": false, "no-service": false},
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
		{"the installer's init", "scripts/install.sh", `(?m)^\s*"\$TARGET" (init --yes .*)$`, "shell", "init"},
		{"the installer's init that asks", "scripts/install.sh", `(?m)^\s*"\$TARGET" (init --library .*)$`, "shell", "init"},
		{"the Windows setup script", "deploy/windows/setup-bridge-windows.ps1", `(?m)^\s*& \$exe (init .*)$`, "shell", "init"},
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
