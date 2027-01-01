package admin

import (
	"net/http"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The console's page "1-bit Cloud" (backlog B2023).

// cloudPage is what the page is rendered from. How the sign-in, the plan and the copy
// stand is not in it: static/cloud.js asks for the three, so that a page just loaded and
// one that stayed open show the same.
type cloudPage struct {
	// Shut says why the page has nothing to offer, "" where it has.
	Shut string
	// Folders are the library folders, by the names that POST /api/cloud-copy/plan takes.
	Folders []string
}

// pageCloud renders the page.
func (s *Server) pageCloud(w http.ResponseWriter, r *http.Request) {
	page := cloudPage{Shut: s.cloudShut(r)}
	if page.Shut == "" {
		for _, root := range s.deps.Resolver.Roots() {
			page.Folders = append(page.Folders, filepath.Base(root))
		}
	}
	s.renderPage(w, r, "cloud", page)
}

// cloudShut is what the page says to whoever asks with r where it has nothing to offer them,
// "" where it has; the menu lists the page only there. Whether the feature runs was decided
// as the bridge started (Config.CloudCopyOffered), and the settings as they are now are not
// asked: they can have been edited since, and the page, the menu and the routes would
// disagree. A job without the data directory's lock is one all the same, and the page draws
// what it says of itself.
func (s *Server) cloudShut(r *http.Request) string {
	switch {
	case s.deps.CloudCopy == nil:
		return cloudShutWords(s.deps.CloudCopyShut)
	case pageSocket(r) == pageSocketLAN:
		return "Open this page on the bridge's own computer. At this address the console asks for no password, so it offers no sign-in to 1-bit Cloud."
	}
	return ""
}

// cloudShutWords is the one sentence for somebody at the console on why this bridge copies
// nothing to 1-bit Cloud: the page's, and that of the routes' 404. A reason that has none of
// its own here gets the plain one.
func cloudShutWords(why config.CloudCopyShut) string {
	switch why {
	case config.CloudCopyDemo:
		return "This is a demo bridge, and it copies no music to 1-bit Cloud."
	case config.CloudCopyControlled, config.CloudCopyOwned, config.CloudCopyHosted, config.CloudCopyDirect:
		return "The service that runs this bridge decides this, and it copies no music to 1-bit Cloud."
	case config.CloudCopyMirror:
		return "This bridge's library is a copy of another bridge's, and it copies no music to 1-bit Cloud."
	case config.CloudCopyReceiver:
		return "This bridge takes music from other bridges, and it copies no music to 1-bit Cloud."
	case config.CloudCopyUnasked:
		return "Some settings of this bridge are decided elsewhere, so it copies no music to 1-bit Cloud unless cloudCopy.enabled in its settings file, or the variable BRIDGE_CLOUD_COPY_ENABLED, turns that on."
	case config.CloudCopyOff:
		return "Copying to 1-bit Cloud is turned off on this bridge, by cloudCopy.enabled in its settings file or by the variable BRIDGE_CLOUD_COPY_ENABLED."
	}
	return "This bridge copies no music to 1-bit Cloud."
}
