package admin

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestConsoleRootAddRefusesLinkNestingBeforeWipe (backlog B796): over a
// library of one populated, indexed root, the console refuses a root that is
// that root's folder usb reached through a link (alias/usb, alias leading to
// the root), 409 in fixed words that name no path and say to add the folder
// by its path inside the outer root, before the single-to-multi flip: the
// root's indexed track, bridge.yaml's bytes and the scanner's and the
// resolver's roots are as they were. Before B796 it answered 201 and flipped
// the library to two roots, wiping the track. The folder by its own path is
// added.
func TestConsoleRootAddRefusesLinkNestingBeforeWipe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		viaLink bool
		want    int
	}{
		{"the folder through a link to the root", true, http.StatusConflict},
		{"the folder by its own path", false, http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, dataDir, cfgPath, _, _, _ := seedSingleRootTrack(t)
			music := srv.deps.Scanner.Roots()[0]
			if err := os.MkdirAll(filepath.Join(music, "usb"), 0o755); err != nil {
				t.Fatal(err)
			}
			// The link is made in the fixture's folder as it resolves, so no
			// link of the host's (macOS's /var, a Windows short name) is on its
			// way but the one the case makes.
			parent, err := fsutil.ResolveLinks(filepath.Dir(dataDir))
			if err != nil {
				t.Fatal(err)
			}
			child := filepath.Join(music, "usb")
			if tc.viaLink {
				linkDir(t, music, filepath.Join(parent, "alias"))
				child = filepath.Join(parent, "alias", "usb")
			}
			before := readFileOrNil(cfgPath)
			var out map[string]any
			code := doJSON(t, srv.Handler(), http.MethodPost, "/api/roots", map[string]string{"path": child}, &out)
			srvBgScansWait(t, srv)
			if code != tc.want {
				t.Errorf("the add of %s answered %d, want %d: %v", child, code, tc.want, out)
			}
			if !tc.viaLink {
				return
			}
			msg, _ := out["message"].(string)
			if !strings.Contains(msg, "through a link") || !strings.Contains(msg, "by its path inside the outer root") ||
				strings.Contains(msg, music) || strings.Contains(msg, child) {
				t.Errorf("the refusal is not the fixed, path-free words that say to add the folder by its path inside the outer root: %q", msg)
			}
			if tr, err := srv.deps.Manifest.GetTrack(t.Context(), singleRootSong); tr == nil || err != nil {
				t.Errorf("the root's indexed track is gone: %v", err)
			}
			if got := readFileOrNil(cfgPath); !bytes.Equal(got, before) {
				t.Errorf("the refused add wrote bridge.yaml:\n%s", got)
			}
			if got := srv.deps.Scanner.Roots(); !slices.Equal(got, []string{music}) {
				t.Errorf("the scanner's roots are %q, want %q", got, music)
			}
			if got := srv.deps.Resolver.Roots(); !slices.Equal(got, []string{music}) {
				t.Errorf("the resolver's roots are %q, want %q", got, music)
			}
		})
	}
}
