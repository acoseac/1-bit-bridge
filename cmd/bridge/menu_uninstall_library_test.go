package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// The menu's wipe over a music library that is, or can be, in the settings
// folder it deletes (backlog B1948). Each run of its uninstall row has a home of
// the test's own, with the settings folder and one recording in it, and WIPE is
// typed behind every answer, so that a wipe that is offered is carried out.

// recordingHolds is what the recording of each run holds.
const recordingHolds = "the test's recording\n"

// wipeHome is the home of one run. In a path given to its methods "~" is the
// home and "@" the settings folder.
type wipeHome struct {
	home, settings, recording string
	painted, atWipe           func()            // called once the menu is painted, and as the line with WIPE is read
	files                     map[string]string // what the home holds before the row runs, and after the test changed something in it since
}

// newWipeHome makes a home whose folder music holds the recording, as
// Album/song.flac.
func newWipeHome(t *testing.T, music string) *wipeHome {
	t.Helper()
	h := &wipeHome{settings: standInForSettings(t), painted: func() {}, atWipe: func() {}}
	var err error
	if h.home, err = os.UserHomeDir(); err != nil {
		t.Fatal(err)
	}
	h.recording = h.at(music + "/Album/song.flac")
	if err := errors.Join(os.MkdirAll(filepath.Dir(h.recording), 0o700), os.WriteFile(h.recording, []byte(recordingHolds), 0o600)); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *wipeHome) at(path string) string {
	return filepath.FromSlash(strings.NewReplacer("~", h.home, "@", h.settings).Replace(path))
}

// link makes the link from, leading to to. Where from is the settings folder,
// the folder moves to the place the link leads to.
func (h *wipeHome) link(t *testing.T, from, to string) {
	t.Helper()
	if from == "@" {
		if err := os.Rename(h.settings, h.at(to)); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, h.at(to), h.at(from))
}

// write has the settings file hold text.
func (h *wipeHome) write(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(h.at("@/bridge.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// name has the settings file name roots as the library's folders, and nothing
// else.
func (h *wipeHome) name(t *testing.T, roots ...string) {
	t.Helper()
	var quoted []string
	for _, root := range roots {
		quoted = append(quoted, strconv.Quote(h.at(root)))
	}
	h.write(t, "libraryRoots: ["+strings.Join(quoted, ", ")+"]\n")
}

// uninstall runs the row, which first removes a service where one is there. The
// outcome's printed is one line, however the text is broken into lines. Its
// settings are "kept" where the settings folder is there and every file of the
// home is as it was, "wiped" where that folder is gone and every file outside it
// is as it was, or what else came of them. The recording is there after any run.
func (h *wipeHome) uninstall(t *testing.T, service bool) (out uninstallOutcome) {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	resetColorState(t)
	var now serviceCheck
	row, typed := '5', &typedLines{lines: []string{"WIPE"}}
	if service {
		now.kind, row, typed.lines = packaging.KindLaunchdUser, '6', []string{"y", "WIPE"}
	}
	standInForServiceChecks(t, &now)
	orig := uninstallService
	uninstallService = func() (string, error) {
		out.removals++
		now = serviceCheck{}
		return "the test's unit", nil
	}
	t.Cleanup(func() { uninstallService = orig })

	state := detectState()
	act := menuAction(t, state, row)
	h.painted()
	h.files = filesBelow(t, h.home)
	typed.atWipe = func() {
		h.atWipe()
		h.files = filesBelow(t, h.home)
	}
	var printed bytes.Buffer
	out.code = act(context.Background(), bufio.NewReader(typed), &printed, &printed, state)
	out.printed = strings.Join(strings.Fields(printed.String()), " ")

	before := h.files
	out.settings = "kept"
	if _, err := os.Lstat(h.settings); errors.Is(err, os.ErrNotExist) {
		out.settings = "wiped"
		maps.DeleteFunc(before, func(path, _ string) bool {
			return strings.HasPrefix(path, h.settings+string(filepath.Separator))
		})
	}
	if after := filesBelow(t, h.home); !maps.Equal(after, before) {
		out.settings += fmt.Sprintf(" with the files %q left, want %q as they were",
			slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
	if got, err := os.ReadFile(h.recording); string(got) != recordingHolds {
		t.Errorf("after the run the recording holds %q (%v), want it as it was", got, err)
	}
	return out
}

// What a refusal says for each of the two reasons, and the question that no run
// refused at the first check comes to.
const (
	saysOverlap = "overlap, or the bridge cannot tell whether they do, so the wipe could delete your music. " +
		"Move the music somewhere else and give the bridge the new place, or delete the bridge's own files by hand."
	saysNotRead = "the library's place could not be read from"
	saysRepair  = "so the wipe could delete your music. Repair that file, or move the whole settings folder aside by hand."
	saysWipe    = "Wipe local config + data dirs?"
)

// refusal is the reason given over the library folder root.
func (h *wipeHome) refusal(root string) string {
	return "Skipping the config + data wipe: the library folder " + h.at(root) + " and the settings folder " + h.settings + " " + saysOverlap
}

// TestTheWipeIsWithheldWhereTheLibraryCanBeInTheSettingsFolder: a library
// folder that is the settings folder, lies in it or holds it, or for which that
// cannot be told, and that the settings file or the variable names, keeps every
// file. The wipe is never offered, and the reason names both folders and says
// what to do.
func TestTheWipeIsWithheldWhereTheLibraryCanBeInTheSettingsFolder(t *testing.T) {
	for _, c := range []struct {
		name     string
		roots    []string // the settings file's
		variable string   // BRIDGE_LIBRARY_ROOTS, where it is set
		link, to string   // a link made first, and where it leads
		service  bool     // one is installed, and the row removes it first
		named    string   // the folder in the reason
	}{
		{name: "the library in it", roots: []string{"@/Music"}, named: "@/Music"},
		{name: "the settings folder itself", roots: []string{"@"}, named: "@"},
		{name: "the second of two in it", roots: []string{"~/Music", "@/Music"}, named: "@/Music"},
		{name: "a relative one", roots: []string{"Music"}, named: "@/Music"},
		{name: "a link that leads into it", roots: []string{"~/Albums"}, link: "~/Albums", to: "@/Music", named: "~/Albums"},
		{name: "a missing folder below it", roots: []string{"@/gone/Music"}, named: "@/gone/Music"},
		{name: "a link that leads to itself", roots: []string{"~/Albums"}, link: "~/Albums", to: "~/Albums", named: "~/Albums"},
		{name: "the settings folder in the library", roots: []string{"~"}, named: "~"},
		{name: "one that only the variable names", variable: "@/Music", named: "@/Music"},
		{name: "one that only the file names", roots: []string{"@/Music"}, variable: "~/Music", named: "@/Music"},
		{name: "a service removed first", roots: []string{"@/Music"}, service: true, named: "@/Music"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newWipeHome(t, "@/Music")
			h.name(t, c.roots...)
			if c.variable != "" {
				t.Setenv("BRIDGE_LIBRARY_ROOTS", h.at(c.variable))
			}
			if c.link != "" {
				h.link(t, c.link, c.to)
			}
			says, removals := h.refusal(c.named), 0
			if c.service {
				says, removals = saysRemoved+" "+says, 1
			}
			h.uninstall(t, c.service).want(t, 1, removals, "kept", []string{says}, []string{saysWipe, saysOffer, saysNotRead})
		})
	}
}

// TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs: settings that
// cannot be read, or that hold a library folder with no name, keep every file.
// The wipe is never offered, and the reason names the settings file, says what
// to do and quotes nothing the file holds, which can be a secret.
func TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs(t *testing.T) {
	const secret = "made-up-secret"
	outside := t.TempDir()
	for _, c := range []struct {
		name, file string
		gone       bool // removed once the menu is painted
	}{
		{name: "no YAML", file: "tailscale:\n    authKey: *" + secret + "\n"}, // unquoted, a leading * names an anchor
		{name: "a key it does not know", file: secret + ": 1\n"},
		{name: "an empty file", file: ""},
		{name: "no file", gone: true},
		{name: "a library folder with no name", file: "libraryRoots: [\"\"]\n"},
		{name: "a library folder that is null", file: "libraryRoots: [null]\n"},
		{name: "a dash with nothing behind it", file: "libraryRoots:\n    -\n"},
		{name: "a null beside a folder that lies outside", file: "libraryRoots:\n    - " + strconv.Quote(outside) + "\n    - ~\n"},
	} {
		if err := config.DecodeFile([]byte(c.file), &config.Config{}); strings.Contains(c.file, secret) && !strings.Contains(fmt.Sprint(err), secret) {
			t.Fatalf("the decoder says %v and quotes nothing of %q, so its row shows nothing", err, c.file)
		}
		t.Run(c.name, func(t *testing.T) {
			h := newWipeHome(t, "@/Music")
			h.write(t, c.file)
			if c.gone {
				h.painted = func() {
					if err := os.Remove(h.at("@/bridge.yaml")); err != nil {
						t.Fatal(err)
					}
				}
			}
			says := "Skipping the config + data wipe: " + saysNotRead + " " + h.at("@/bridge.yaml") + " " + saysRepair
			h.uninstall(t, false).want(t, 1, 0, "kept", []string{says}, []string{saysWipe, saysOffer, "overlap", secret})
		})
	}
}

// TestALibraryNamedBetweenTheOfferAndWIPEIsKept: the settings are read again
// once WIPE was typed. The offer before it says of the library what the first
// look found, and no more.
func TestALibraryNamedBetweenTheOfferAndWIPEIsKept(t *testing.T) {
	h := newWipeHome(t, "@/Music")
	h.name(t, "~/Music")
	h.atWipe = func() { h.name(t, "@/Music") }
	h.uninstall(t, false).want(t, 1, 0, "kept", []string{
		"your music library — this wipe removes only the settings folder named above; the library folders in your settings lie outside it and are not touched",
		saysOffer, h.refusal("@/Music"),
	}, nil)
}

// TestALibraryNamedDuringTheComparisonIsKept: the comparison of a folder whose
// disk is slow to answer can last, and the settings are read again behind it,
// each time that they changed.
func TestALibraryNamedDuringTheComparisonIsKept(t *testing.T) {
	for _, c := range []struct {
		name  string
		names [][]string // the folders that the settings name once a comparison ran, one list for each
		gone  bool       // the settings file is removed during the first comparison
		says  string     // in the reason, beside what every refusal says
	}{
		{name: "one in the settings folder", names: [][]string{{"~/Music", "@/Music"}}},
		{name: "one that a second change names", names: [][]string{{"~/Albums"}, {"@/Music"}}},
		{name: "settings that are gone", gone: true, says: saysNotRead},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newWipeHome(t, "@/Music")
			h.name(t, "~/Music")
			real, asked := libraryOverlaps, 0
			libraryOverlaps = func(layout integrity.LibraryLayout, trees ...string) string {
				asked++
				if c.gone && asked == 1 {
					if err := os.Remove(h.at("@/bridge.yaml")); err != nil {
						t.Fatal(err)
					}
				}
				if asked <= len(c.names) {
					h.name(t, c.names[asked-1]...)
				}
				h.files = filesBelow(t, h.home)
				return real(layout, trees...)
			}
			t.Cleanup(func() { libraryOverlaps = real })
			says := c.says
			if says == "" {
				says = h.refusal("@/Music")
			}
			h.uninstall(t, false).want(t, 1, 0, "kept", []string{says}, []string{saysWipe, saysOffer})
		})
	}
}

// TestTheWipeIsCarriedOutWhereTheLibraryLiesOutside is what the cases above must
// not cost. A link goes and nothing that it leads to.
func TestTheWipeIsCarriedOutWhereTheLibraryLiesOutside(t *testing.T) {
	for _, c := range []struct {
		name     string
		music    string   // the folder with the recording
		roots    []string // the settings file's
		link, to string   // a link made first, and where it leads
	}{
		{name: "a library elsewhere", music: "~/Music", roots: []string{"~/Music"}},
		{name: "a neighbour whose name begins with its name", music: "@-music", roots: []string{"@-music"}},
		{name: "a library whose disk is away", music: "~/Music", roots: []string{"~/away/Music"}},
		{name: "no library", music: "~/Music"},
		{name: "a link in it that leads to the library", music: "~/Music", roots: []string{"@/Music"}, link: "@/Music", to: "~/Music"},
		{name: "a settings folder that is a link", music: "~/Music", roots: []string{"~/Music"}, link: "@", to: "~/kept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newWipeHome(t, c.music)
			h.name(t, c.roots...)
			if c.link != "" {
				h.link(t, c.link, c.to)
			}
			h.uninstall(t, false).want(t, -1, 0, "wiped", []string{saysOffer, "config + data dirs removed."}, nil)
		})
	}
}
