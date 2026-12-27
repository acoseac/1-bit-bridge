package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/mpd"
	"github.com/acoseac/1-bit-bridge/internal/mpd/conf"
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
// where the file is not under that user's home. No folder is known then: the
// library's tracks are not read for it, and the element says so to the
// checklist, which reads it in this process, and not to a client.
func TestAMusicFolderWrittenWithTildeIsProven(t *testing.T) {
	for file, want := range map[string]struct {
		rule    OutputPathRule
		reads   int32
		unknown bool
	}{
		ownConf:        {OutputPathRule{Root: "Demo Library", PrependMpdPrefix: "INTERNAL/Demo Library/", State: "proven", Checked: 1, Found: 1}, 1, false},
		"etc/mpd.conf": {OutputPathRule{Root: "Demo Library", State: "unchecked"}, 0, true},
	} {
		rig := newHomeRig(t, file, "~/mpd/Music", "")
		var reads atomic.Int32
		tracks := rig.cfg.Tracks
		rig.cfg.Tracks = func(ctx context.Context) ([]string, error) {
			reads.Add(1)
			return tracks(ctx)
		}
		hs, token := newOutputsHTTP(t, "fp", rig.cfg)
		body, raw := decodeOutputs(t, outputsGet(t, hs, token, "/v1/outputs"))
		if len(body.Outputs) != 1 || !slices.Equal(body.Outputs[0].PathRules, []OutputPathRule{want.rule}) || body.Outputs[0].MPD.MusicFolderUnknown {
			t.Errorf("%s: want the rule %+v and nothing more in %s", file, want.rule, raw)
		}
		if got := reads.Load(); got != want.reads {
			t.Errorf("%s: the library's tracks were read %d times for one body, want %d", file, got, want.reads)
		}
		local := NewLocalOutputs(rig.cfg)
		t.Cleanup(local.Close)
		inProcess, err := local.Response(context.Background())
		if err != nil || len(inProcess.Outputs) != 1 || inProcess.Outputs[0].MPD.MusicFolderUnknown != want.unknown {
			t.Errorf("%s: want the folder unknown %v in %+v, %v", file, want.unknown, inProcess, err)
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

// TestAnOutputsIDIsMadeFromTheAddressShown: with MPD's password in the
// socket's path, the id in the outputs body and in the reading is the one the
// bridge gave this box before it kept the true address, and no hash of the
// password. The address dialled is the true one.
func TestAnOutputsIDIsMadeFromTheAddressShown(t *testing.T) {
	const sock = "/nonexistent/mpd/socket"
	rig := newHomeRig(t, ownConf, "HOME/mpd/Music", "password \"mpd\"\nbind_to_address \""+sock+"\"\n")
	var dialled []string
	rig.cfg.Dial = func(_ context.Context, endpoint, _ string) (outputSession, error) {
		dialled = append(dialled, endpoint)
		return rig.mpd, nil
	}
	hs, token, id := rig.serve()
	if id != "120bd3e827898d9acb14819cd833d267f7d8cd3b96e97e04252975cdb7fa99ca" {
		t.Errorf("id %s", id)
	}
	if code, got, raw := getReading(t, hs, token, id); code != http.StatusOK || got.OutputID != id {
		t.Errorf("the reading of %s: status %d, %s", id, code, raw)
	}
	if !slices.Equal(dialled, []string{sock}) {
		t.Errorf("dialled %q, want %s once", dialled, sock)
	}
}

// TestThePortIsReadFromTheFileAsItWasNamed: MPD dialled at a socket has the
// port its configuration file gives, read under the name the bridge is told,
// so an include beside a link to that file counts. After an inspection that
// was given up the file is not opened: its read may be what hung.
func TestThePortIsReadFromTheFileAsItWasNamed(t *testing.T) {
	rig := newHomeRig(t, "etc/mpd.conf", "HOME/mpd/Music", "bind_to_address \"/nonexistent/mpd/socket\"\ninclude \"port.conf\"\n")
	writeRigFile(t, filepath.Dir(rig.confPath), "port.conf", "port \"6611\"\n")
	target := filepath.Join(filepath.Dir(rig.confPath), "elsewhere", "mpd.conf")
	if err := errors.Join(os.Mkdir(filepath.Dir(target), 0o755), os.Rename(rig.confPath, target), os.Symlink("elsewhere/mpd.conf", rig.confPath)); err != nil {
		t.Fatal(err)
	}
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	for _, x := range []struct {
		name    string
		inspect func(context.Context, mpd.Options) mpd.Report
		port    int
	}{
		{"the inspection answered", nil, 6611},
		{"the inspection was given up", func(context.Context, mpd.Options) mpd.Report { <-hung; return mpd.Report{} }, conf.DefaultPort},
	} {
		rig.cfg.Inspect = x.inspect
		hs, token := newOutputsHTTP(t, "fp", rig.cfg)
		if body, raw := decodeOutputs(t, outputsGet(t, hs, token, "/v1/outputs")); len(body.Outputs) == 0 || body.Outputs[0].MPD.Port != x.port {
			t.Errorf("%s: want the port %d in %s", x.name, x.port, raw)
		}
	}
}

// TestTheReadingsFolderWhenTheFileChanged: the reading reads mpd.conf again
// and expands nothing. A folder written with ~ is the inspection's while the
// file says what it said then, the user included, and none otherwise, as
// where the file names a folder no longer. An absolute one is used as
// written, and a file that cannot be read leaves the inspection's.
func TestTheReadingsFolderWhenTheFileChanged(t *testing.T) {
	const tilde = "~/mpd/Music"
	for _, x := range []struct {
		name, before string
		change       func(*homeRig)
		read, row    bool
	}{
		{"another folder written with ~", tilde, func(r *homeRig) { r.setConf("~/Other", "") }, true, false},
		{"a user, the folder as it was", tilde, func(r *homeRig) { r.setConf(tilde, "user \"radio\"\n") }, true, false},
		{"no folder", tilde, func(r *homeRig) { r.setConf("", "") }, true, false},
		{"an absolute folder", "~/Other", func(r *homeRig) { r.setConf("HOME/mpd/Music", "") }, true, true},
		{"a file that cannot be read", tilde, func(r *homeRig) {
			// A folder in the file's place: root cannot read one as a file either.
			if err := errors.Join(os.Remove(r.confPath), os.Mkdir(r.confPath, 0o755)); err != nil {
				r.t.Fatal(err)
			}
		}, false, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			rig := newHomeRig(t, ownConf, x.before, "")
			hs, token, id := rig.serve()
			x.change(rig)
			_, got, raw := getReading(t, hs, token, id)
			if got.MPD == nil || (got.MPD.Config != nil) != x.read {
				t.Errorf("want the file read %v: %s", x.read, raw)
			}
			if got.Song == nil || (got.Song.Row != nil) != x.row {
				t.Errorf("want a row %v: %s", x.row, raw)
			}
		})
	}
}
