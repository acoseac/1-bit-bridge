package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// ownConf is where the bridge finds an mpd.conf of its own user's, beside
// the folder a homeRig's home is in.
const ownConf = "home/.config/mpd/mpd.conf"

// homeRig is newReadingRig's box as mpd.Inspect itself reads it: a home of
// the test's own, its music folder at ~/mpd/Music, and an mpd.conf the
// bridge finds at ownConf or, anywhere else, is told of. The daemon Inspect
// dials refuses config, as MPD does over TCP.
type homeRig struct {
	*readingRig
	home, port string
}

func newHomeRig(t *testing.T, file, dir, more string) *homeRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a home MPD expands begins with /")
	}
	c, box := piCaptures[0], t.TempDir()
	r := &homeRig{readingRig: newReadingRig(t, c.name, c.file, c.track, capturedStatus(t, c.name)), home: filepath.Join(box, "home")}
	from := r.music
	r.music = filepath.Join(r.home, "mpd", "Music")
	r.root = filepath.Join(r.music, "INTERNAL", "Demo Library")
	r.confPath = filepath.Join(box, file)
	if err := os.MkdirAll(filepath.Dir(r.music), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, r.music); err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{"config": "ACK [4@0] {config} Command only permitted to local clients\n"}
	_, r.port, _ = net.SplitHostPort(startTCPMPD(t, "", refused, nil).addr())
	r.setConf(dir, more)
	out := config.OutputConfig{MPD: "on"}
	if file != ownConf {
		out.Conf = r.confPath
	}
	r.cfg.Output = func() config.OutputConfig { return out }
	r.cfg.Inspect = nil
	r.cfg.Getenv = func(name string) string { return map[string]string{"HOME": r.home}[name] }
	return r
}

// setConf writes the mpd.conf: Volumio's own without its user, dir as its
// music_directory, with the home for HOME, the daemon's port, and more.
func (r *homeRig) setConf(dir, more string) {
	r.t.Helper()
	text := volumioConf(r.t, strings.Replace(dir, "HOME", r.home, 1))
	text = regexp.MustCompile(`(?m)^user\s.*$`).ReplaceAllString(text, "")
	writeRigFile(r.t, filepath.Dir(r.confPath), "mpd.conf", text+"port \""+r.port+"\"\n"+more)
}

// TestAMusicFolderWrittenWithTildeIsProven: the outputs body proves a root in
// ~/mpd/Music where MPD is the bridge's own user's, and leaves it unchecked
// where the file is not under that user's home.
func TestAMusicFolderWrittenWithTildeIsProven(t *testing.T) {
	for file, want := range map[string]OutputPathRule{
		ownConf:        {Root: "Demo Library", PrependMpdPrefix: "INTERNAL/Demo Library/", State: "proven", Checked: 1, Found: 1},
		"etc/mpd.conf": {Root: "Demo Library", State: "unchecked"},
	} {
		rig := newHomeRig(t, file, "~/mpd/Music", "")
		hs, token := newOutputsHTTP(t, "fp", rig.cfg)
		body, raw := decodeOutputs(t, outputsGet(t, hs, token, "/v1/outputs"))
		if len(body.Outputs) != 1 || !slices.Equal(body.Outputs[0].PathRules, []OutputPathRule{want}) {
			t.Errorf("%s: want the rule %+v in %s", file, want, raw)
		}
	}
}

// TestPathsThatHoldThePasswordAreUsedAsTheyAre: with the password mpd, a
// name in the socket's path, in the path of the file the bridge finds and in
// the music folder's, the outputs body and the reading each dial the true
// socket, read the true file and prove the root, and neither says a path.
func TestPathsThatHoldThePasswordAreUsedAsTheyAre(t *testing.T) {
	rig := newHomeRig(t, ownConf, "HOME/mpd/Music", "")
	sock := filepath.Join(rig.home, "mpd", "socket")
	rig.setConf("HOME/mpd/Music", "password \"mpd\"\nport \"6611\"\nbind_to_address \""+sock+"\"\n")
	var dialled []string
	rig.cfg.Dial = func(_ context.Context, endpoint, _ string) (outputSession, error) {
		dialled = append(dialled, endpoint)
		return rig.mpd, nil
	}
	clock := manualClockOn(rig.readingRig)
	hs, token, id := rig.serve()
	body, raw := decodeOutputs(t, outputsGet(t, hs, token, "/v1/outputs"))
	if out := body.Outputs[0]; out.MPD.Port != 6611 || len(out.PathRules) != 1 || out.PathRules[0].State != "proven" {
		t.Errorf("the port and the rule: %s", raw)
	}
	// The outputs body's session closes, so the reading dials one of its own.
	clock.Advance(outputIdle)
	_, got, said := getReading(t, hs, token, id)
	if got.MPD == nil || got.MPD.Config == nil || got.Song == nil || got.Song.Row == nil || got.Song.Row.Path != rig.file {
		t.Errorf("the reading's config and row: %s", said)
	}
	if !slices.Equal(dialled, []string{sock, sock}) {
		t.Errorf("dialled %q, want %s twice", dialled, sock)
	}
	if jsonContains(raw, rig.home) || jsonContains(said, rig.home) {
		t.Errorf("a path is in the outputs body or the reading:\n%s\n%s", raw, said)
	}
}

// TestAnOrdinaryOutputKeepsItsID: the id is the one the bridge gave this box
// before a Report kept the paths it does not show, and phones store it.
func TestAnOrdinaryOutputKeepsItsID(t *testing.T) {
	rig := newHomeRig(t, ownConf, "HOME/mpd/Music", "bind_to_address \"/nonexistent/mpd/socket\"\n")
	if _, _, id := rig.serve(); id != "bef1f74769e5c5b7feba3a25b63a8a617a6cdf8322aa554ce258927aa6350e76" {
		t.Errorf("id %s", id)
	}
}

// TestTheReadingsFolderWhenTheFileChanged: the reading reads mpd.conf again
// and expands nothing. A folder written with ~ is the inspection's while the
// file says what it said then, the user included, and none otherwise. An
// absolute one is used as written, and a file that names none, or cannot be
// read, leaves the inspection's.
func TestTheReadingsFolderWhenTheFileChanged(t *testing.T) {
	const tilde = "~/mpd/Music"
	for _, x := range []struct {
		name, before string
		change       func(*homeRig)
		row          bool
	}{
		{"another folder written with ~", tilde, func(r *homeRig) { r.setConf("~/Other", "") }, false},
		{"a user, the folder as it was", tilde, func(r *homeRig) { r.setConf(tilde, "user \"radio\"\n") }, false},
		{"no folder", tilde, func(r *homeRig) { r.setConf("", "") }, true},
		{"an absolute folder", "~/Other", func(r *homeRig) { r.setConf("HOME/mpd/Music", "") }, true},
		{"a file that cannot be read", tilde, func(r *homeRig) {
			_ = os.Remove(r.confPath)
			_ = os.Mkdir(r.confPath, 0o755)
		}, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			rig := newHomeRig(t, ownConf, x.before, "")
			hs, token, id := rig.serve()
			x.change(rig)
			_, got, raw := getReading(t, hs, token, id)
			if got.Song == nil || (got.Song.Row != nil) != x.row {
				t.Errorf("want a row %v: %s", x.row, raw)
			}
		})
	}
}
