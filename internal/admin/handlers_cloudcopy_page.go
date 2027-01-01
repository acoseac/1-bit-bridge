package admin

import (
	"net/http"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The console's page "1-bit Cloud" (backlog B2023).

// Why the page has nothing to offer.
const (
	cloudShutManaged = "managed" // this bridge's control plane decides the switch
	cloudShutDemo    = "demo"
	cloudShutLAN     = "lan"     // the home-network socket, which asks for no password
	cloudShutRestart = "restart" // switched on since the bridge started
	cloudShutOff     = "off"
)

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
	page := cloudPage{Shut: s.cloudShut(r, s.deps.CfgHolder.Load())}
	if page.Shut == "" {
		for _, root := range s.deps.Resolver.Roots() {
			page.Folders = append(page.Folders, filepath.Base(root))
		}
	}
	s.renderPage(w, r, "cloud", page)
}

// cloudShut is why the page has nothing to offer to whoever asks with r, under cfg. What
// holds whatever the owner does comes first. Whether the feature is on goes by the job,
// which serve makes at its start; the setting says only why there is none.
func (s *Server) cloudShut(r *http.Request, cfg *config.Config) string {
	switch {
	case cfg.CloudCopyManaged():
		return cloudShutManaged
	case cfg.Demo.Enabled:
		return cloudShutDemo
	case pageSocket(r) == pageSocketLAN:
		return cloudShutLAN
	case s.deps.CloudCopy != nil:
		return ""
	case s.cloudCopyWaits(cfg):
		return cloudShutRestart
	}
	return cloudShutOff
}

// cloudListed reports whether the menu lists a page that is shut for this reason: also
// while the switch is off, or nobody would find the feature, and not where no press of the
// owner's on this console would open it.
func cloudListed(shut string) bool {
	return shut != cloudShutManaged && shut != cloudShutDemo && shut != cloudShutLAN
}
