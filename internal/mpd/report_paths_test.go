package mpd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/mpd/conf"
)

// shortDir is a folder whose path leaves room for a unix socket's name, with
// no link in it.
func shortDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	dir, err := os.MkdirTemp("/tmp", "b")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// socketMPD is a daemon on the unix socket sock, where MPD answers config:
// it names folder. It takes the password mpd.
func socketMPD(t *testing.T, sock, folder string) {
	t.Helper()
	fx := loadReplies(t)
	replies := fx.replies()
	replies["config"] = "music_directory: " + folder + "\nOK\n"
	startFake(t, fakeOpts{network: "unix", addr: sock, greeting: fx.Greeting, replies: replies, password: "mpd"})
}

// TestTheMusicFolderInspectKeeps: a music_directory written with ~ or a
// variable is the folder the daemon names, else what it means to an MPD of
// the bridge's own user, else no folder and one problem. Any other value is
// used as written. What the report shows is the value as written, or the
// daemon's redacted. The home is /home/pi, and no row reads the host's.
func TestTheMusicFolderInspectKeeps(t *testing.T) {
	const own, etc, tilde = "home/pi/.config/mpd/mpd.conf", "etc/mpd.conf", "~/Music"
	fx := loadReplies(t)
	tcp := startFake(t, fakeOpts{greeting: fx.Greeting, replies: fx.replies()})
	// onHost names the file by its path on the host, where a link can lie on
	// the way to it.
	onHost := func(file string) func(*testing.T, string, *Options) {
		return func(t *testing.T, root string, opt *Options) {
			if runtime.GOOS == "windows" {
				t.Skip("a home MPD expands begins with /")
			}
			opt.Root, opt.Home, opt.Conf = "", root+"/home/pi", root+"/"+file
		}
	}
	linked := func(target, name string, then func(*testing.T, string, *Options)) func(*testing.T, string, *Options) {
		return func(t *testing.T, root string, opt *Options) {
			if runtime.GOOS == "windows" {
				t.Skip("a home MPD expands begins with /")
			}
			_ = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
			then(t, root, opt)
		}
	}
	for _, tc := range []struct {
		name, file, dir, more, daemon, want string
		setup                               func(t *testing.T, root string, opt *Options)
	}{
		{"the daemon names another", own, tilde, "", "/srv/music", "/srv/music", nil},
		{"/etc/mpd.conf and the daemon names it", etc, tilde, "", "/srv/music", "/srv/music", nil},
		{"~/Music", own, tilde, "", "", "/home/pi/Music", nil},
		{"~", own, "~", "", "", "/home/pi", nil},
		{"$HOME", own, "$HOME/Music", "", "", "/home/pi/Music", nil},
		{"$XDG_MUSIC_DIR", own, "$XDG_MUSIC_DIR/x", "", "", "/media/music/x", nil},
		{"a file under XDG_CONFIG_HOME", "conf/mpd/mpd.conf", tilde, "", "", "/home/pi/Music", nil},
		{"a file in a home that is a link", "real/pi/mpd.conf", tilde, "", "", "ROOT/home/pi/Music", linked("real", "home", onHost("home/pi/mpd.conf"))},
		{"a relative name below the home", own, tilde, "", "", "ROOT/home/pi/Music", func(t *testing.T, root string, opt *Options) {
			if runtime.GOOS == "windows" {
				t.Skip("a home MPD expands begins with /")
			}
			t.Chdir(filepath.Join(root, "home", "pi"))
			opt.Root, opt.Home, opt.Conf = "", root+"/home/pi", ".config/mpd/mpd.conf"
		}},
		{"an absolute folder", own, "/srv/mine", "", "/srv/music", "/srv/mine", nil},
		{"a URL", own, "nfs://nas/music", "", "/srv/music", "nfs://nas/music", nil},
		{"no folder in the file", own, "", "", "/srv/music", "/srv/music", nil},
		{"no folder, with the bridge's own password in the daemon's", own, "", "", "/var/lib/mpd/music", "/var/lib/mpd/music",
			func(_ *testing.T, _ string, opt *Options) { opt.Password = "mpd" }},

		{"/etc/mpd.conf", etc, tilde, "", "", "", nil},
		{"/etc/mpd.conf, a link into the home", "home/pi/dot/mpd.conf", tilde, "", "", "", linked("../home/pi/dot/mpd.conf", "etc/mpd.conf", onHost("etc/mpd.conf"))},
		{"a folder beside the home", "home/pi2/mpd.conf", tilde, "", "", "", onHost("home/pi2/mpd.conf")},
		{"user", own, tilde, "user \"radio\"\n", "", "", nil},
		{"user in an included file", own, tilde, "include \"more.conf\"\n", "", "", func(t *testing.T, root string, _ *Options) {
			writeFile(t, filepath.Join(root, "home", "pi", ".config", "mpd", "more.conf"), "user \"radio\"\n")
		}},
		{"an include by pattern", own, tilde, "include_optional \"d/*.conf\"\n", "", "", nil},
		{"~name", own, "~pi/Music", "", "", "", nil},
		{"an unset variable", own, "$XDG_RUNTIME_DIR/x", "", "", "", nil},
		{"a tree with no home", etc, tilde, "", "", "", func(_ *testing.T, _ string, opt *Options) { opt.Home = "" }},
		{"a home of /", etc, tilde, "", "", "", func(_ *testing.T, _ string, opt *Options) { opt.Home = "/" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, text := t.TempDir(), tc.more
			if tc.dir != "" {
				text += "music_directory \"" + tc.dir + "\"\n"
			}
			writeFile(t, filepath.Join(root, tc.file), text)
			opt := Options{Root: root, Endpoint: tcp.addr, Home: "/home/pi", XDGConfigHome: "/conf", XDGMusicDir: "/media/music"}
			if tc.daemon != "" {
				opt.Endpoint = filepath.Join(shortDir(t), "s")
				socketMPD(t, opt.Endpoint, tc.daemon)
			}
			if tc.setup != nil {
				tc.setup(t, root, &opt)
			}
			rep := Inspect(context.Background(), opt)
			want, shown, lines, wantLines := strings.Replace(tc.want, "ROOT", root, 1), tc.dir, 0, 0
			if shown == "" {
				shown = conf.RedactSecrets(tc.daemon, opt.Password)
			}
			if want == "" {
				wantLines = 1
			}
			for _, p := range rep.Problems {
				if strings.Contains(p, "which folder it means") && !strings.Contains(p, "/") {
					lines++
				}
			}
			if rep.MusicFolder() != want || rep.MusicDirectory != shown || lines != wantLines {
				t.Fatalf("uses %q and shows %q, want %q and %q; problems %q", rep.MusicFolder(), rep.MusicDirectory, want, shown, rep.Problems)
			}
		})
	}
}

// TestTheMusicFolderOnceTheFileIsReadAgain: Inspect settles on the folder the
// daemon names over its socket, and the file changes afterwards. For one
// written with ~ that folder is still the one to use only while the value and
// every user the file and its includes name are what they were, and nothing
// that may name one went unread either time. A file that names no folder has
// it only where the one Inspect read named none, and a file that cannot be
// read keeps it. isDir puts a directory in a file's place, which no user can
// read as one.
func TestTheMusicFolderOnceTheFileIsReadAgain(t *testing.T) {
	const folder, isDir, include, pattern = "/srv/music", "\x00", "include \"more.conf\"\n", "include_optional \"d/*.conf\"\n"
	const alice, tilde = "user \"alice\"\n" + include, "music_directory \"~/Music\"\n"
	type files map[string]string
	for _, tc := range []struct {
		name        string
		first, then files // what differs at the inspection, and after it
		want        string
	}{
		{"nothing changed", nil, nil, folder},
		{"alice, then bob", nil, files{"mpd.conf": "user \"bob\"\n" + include + tilde}, ""},
		{"alice, then no user", nil, files{"mpd.conf": include + tilde}, ""},
		{"another folder", nil, files{"mpd.conf": alice + "music_directory \"~/Other\"\n"}, ""},
		{"an include gains a user", nil, files{"more.conf": "user \"bob\"\n"}, ""},
		{"an include within one gains a user", nil, files{"deep.conf": "user \"bob\"\n"}, ""},
		{"an include that cannot be read now", nil, files{"more.conf": isDir}, ""},
		{"an include within one that cannot be read now", nil, files{"deep.conf": isDir}, ""},
		{"an include that could not be read then", files{"more.conf": isDir}, files{"more.conf": ""}, ""},
		{"a pattern now", nil, files{"more.conf": pattern}, ""},
		{"a pattern then and now", files{"more.conf": pattern}, nil, ""},
		{"a line too long", nil, files{"more.conf": strings.Repeat("x", 65<<10) + "\n"}, ""},
		{"a user that does not parse", nil, files{"more.conf": "user bob\n"}, ""},

		{"no folder now", nil, files{"mpd.conf": alice}, ""},
		{"an empty folder now", nil, files{"mpd.conf": alice + "music_directory \"\"\n"}, ""},
		{"no folder then or now, another user", files{"mpd.conf": alice}, files{"mpd.conf": "user \"bob\"\n"}, folder},
		{"no folder now, and no file read then", files{"mpd.conf": isDir}, files{"mpd.conf": alice}, ""},
		{"an absolute folder now", nil, files{"mpd.conf": alice + "music_directory \"/srv/other\"\n"}, "/srv/other"},
		{"a file that cannot be read now", nil, files{"mpd.conf": isDir}, folder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := shortDir(t)
			file, sock := filepath.Join(dir, "mpd.conf"), filepath.Join(dir, "s")
			put := func(texts files) {
				for name, text := range texts {
					path := filepath.Join(dir, name)
					if err := os.RemoveAll(path); err != nil {
						t.Fatal(err)
					}
					if text != isDir {
						writeFile(t, path, text)
					} else if err := os.Mkdir(path, 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			put(files{"mpd.conf": alice + tilde, "more.conf": "include \"deep.conf\"\n", "deep.conf": "# nothing\n"})
			put(tc.first)
			socketMPD(t, sock, folder)
			rep := Inspect(context.Background(), Options{Conf: file, Endpoint: sock})
			if rep.MusicFolder() != folder {
				t.Fatalf("Inspect settled on %q; problems %q", rep.MusicFolder(), rep.Problems)
			}
			put(tc.then)
			f, err := conf.ReadHost("", file)
			if unread := tc.then["mpd.conf"] == isDir; (err != nil) != unread {
				t.Fatalf("reading the file again: %v, want an error %v", err, unread)
			}
			if got := rep.MusicFolderIn(f, err == nil); got != tc.want {
				t.Errorf("the folder is %q, want %q; problems %q", got, tc.want, f.Problems)
			}
		})
	}
}

// TestPathsThatHoldThePasswordAreKeptAndNotShown: with the password mpd, the
// socket, the configuration file's path and the music folder are given for
// use as they are, and the daemon is reached at that socket. The exported
// fields, and every way of printing the report, say [redacted] in the place
// of the password. The file's user is called mpd too, so that name is not
// printed either.
func TestPathsThatHoldThePasswordAreKeptAndNotShown(t *testing.T) {
	// A JSON key and the types' names in %#v hold the word and are no value.
	names := regexp.MustCompile(`"mpd":|\bmpd\.(?:Report|Software|Daemon|Output|Named\w+|reportPaths)\b`)
	hide := func(s string) string { return conf.RedactSecrets(s, "mpd") }
	for _, tc := range []struct {
		name             string
		listening, named bool // a daemon listens; the file names the folder
	}{
		{"the file names the folder", true, true},
		{"the daemon names the folder", true, false},
		{"nobody listens", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(shortDir(t), "mpd")
			sock, file, music := dir+"/s", dir+"/mpd.conf", dir+"/music"
			text, version := "user \"mpd\"\npassword \"mpd\"\nbind_to_address \""+sock+"\"\n", ""
			if tc.named {
				text += "music_directory \"" + music + "\"\n"
			}
			writeFile(t, file, text)
			if tc.listening {
				socketMPD(t, sock, music)
				version = "0.24.0"
			}
			rep := Inspect(context.Background(), Options{Conf: file})
			if rep.MPD.Version != version || rep.DialEndpoint() != sock || rep.ConfFile() != file || rep.MusicFolder() != music {
				t.Errorf("version %q, endpoint %q, file %q, folder %q; problems %q",
					rep.MPD.Version, rep.DialEndpoint(), rep.ConfFile(), rep.MusicFolder(), rep.Problems)
			}
			if rep.MPD.Endpoint != hide(sock) || rep.ConfPath != hide(file) || rep.MusicDirectory != hide(music) {
				t.Errorf("shows endpoint %q, file %q, folder %q", rep.MPD.Endpoint, rep.ConfPath, rep.MusicDirectory)
			}
			body, err := json.Marshal(rep)
			if err != nil {
				t.Fatal(err)
			}
			texts := []string{string(body)}
			for _, verb := range []string{"%v", "%+v", "%#v"} {
				texts = append(texts, fmt.Sprintf(verb, rep), fmt.Sprintf(verb, &rep))
			}
			for _, text := range texts {
				if values := names.ReplaceAllString(text, ""); hide(values) != values {
					t.Errorf("the password is printed: %s", text)
				}
			}
		})
	}
}
