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

// TestConsoleRootAddRefusesLinkNestingBeforeWipe (backlog B796): the console
// refuses, in either order, roots one inside the other through a link: the
// folder usb reached as alias/usb (alias leading to the library's one root)
// added beside that root, and the root added beside alias/usb configured
// already. Each is 409 `nested-through-link` in one fixed message that names no
// path and says what to do in either order, before any root change: the
// indexed track, bridge.yaml's bytes and the scanner's and the resolver's
// roots are as they were. Before B796 the first was answered 201, the library
// flipped to two roots and its track wiped. The folder by its own path is
// added.
func TestConsoleRootAddRefusesLinkNestingBeforeWipe(t *testing.T) {
	for _, tc := range []struct {
		name, order string
		want        int
	}{
		{"the inner folder through a link", "inner", http.StatusConflict},
		{"the outer root beside an inner root configured through a link", "outer", http.StatusConflict},
		{"the folder by its own path", "direct", http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, dataDir, cfgPath, _, _, _ := seedSingleRootTrack(t)
			music := srv.deps.Scanner.Roots()[0]
			usb := filepath.Join(music, "usb")
			if err := os.MkdirAll(usb, 0o755); err != nil {
				t.Fatal(err)
			}
			// The link is made in the fixture's folder as it resolves, so no
			// link of the host's (macOS's /var, a Windows short name) is on its
			// way but the one the case makes.
			parent, err := fsutil.ResolveLinks(filepath.Dir(dataDir))
			if err != nil {
				t.Fatal(err)
			}
			linkDir(t, music, filepath.Join(parent, "alias"))
			child := filepath.Join(parent, "alias", "usb")
			if tc.order == "outer" {
				holdRootsInTheConsole(t, srv, child)
			}
			add := map[string]string{"inner": child, "outer": music, "direct": usb}[tc.order]
			before, scanner, resolver := readFileOrNil(cfgPath), srv.deps.Scanner.Roots(), srv.deps.Resolver.Roots()
			var out map[string]any
			code := doJSON(t, srv.Handler(), http.MethodPost, "/api/roots", map[string]string{"path": add}, &out)
			srvBgScansWait(t, srv)
			if code != tc.want {
				t.Errorf("the add of %s answered %d, want %d: %v", add, code, tc.want, out)
			}
			if tc.want != http.StatusConflict {
				return
			}
			msg, _ := out["message"].(string)
			if out["error"] != "nested-through-link" || msg != errMsgRootThroughALink {
				t.Errorf("the refusal is %v, want nested-through-link in the one fixed message", out)
			}
			for _, want := range []string{"through a link or another spelling", "add it by its path inside the outer root",
				"edit the inner root already configured in place", "a folder name of its own"} {
				if !strings.Contains(msg, want) {
					t.Errorf("the refusal does not say %q: %q", want, msg)
				}
			}
			for _, p := range []string{music, child, usb} {
				if strings.Contains(msg, p) {
					t.Errorf("the refusal names the path %s: %q", p, msg)
				}
			}
			if tr, err := srv.deps.Manifest.GetTrack(t.Context(), singleRootSong); tr == nil || err != nil {
				t.Errorf("the indexed track is gone: %v", err)
			}
			if got := readFileOrNil(cfgPath); !bytes.Equal(got, before) {
				t.Errorf("the refused add wrote bridge.yaml:\n%s", got)
			}
			if got := srv.deps.Scanner.Roots(); !slices.Equal(got, scanner) {
				t.Errorf("the scanner's roots are %q, want %q", got, scanner)
			}
			if got := srv.deps.Resolver.Roots(); !slices.Equal(got, resolver) {
				t.Errorf("the resolver's roots are %q, want %q", got, resolver)
			}
		})
	}
}
