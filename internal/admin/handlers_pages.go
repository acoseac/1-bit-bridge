package admin

import (
	"encoding/json"
	"html/template"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/advertise"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// tmplFuncs are helpers every page template has access to. Keep minimal —
// templates should stay mostly declarative; computation belongs in the
// handler before Execute.
var tmplFuncs = template.FuncMap{
	"bytesHuman":  bytesHuman,
	"uptimeHuman": uptimeHuman,
	"timeAgo":     timeAgo,
	"timeAgoPtr":  timeAgoPtr,
	"formatTime":  formatTime,
	"basename":    filepath.Base,
	// json embeds a value as a JSON literal inside a <script
	// type="application/json"> block for client-side hydration. Returns
	// template.JS so html/template inserts it verbatim; json.Marshal
	// HTML-escapes <>& so there's no </script> breakout.
	"json": func(v any) (template.JS, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return template.JS(b), nil
	},
}

// pageData is the common envelope every template receives. Page-specific
// data lives under Data so the layout.html can pull nav-relevant bits
// (active tab, library name) from the outer struct.
//
// **`IsPublic`** flags the bridge's deployment posture so templates can
// hide nav entries / chrome that don't apply to a public deployment.
// Today: layout.html uses it to suppress the UPnP nav link (the
// upnpUpstream feature is `Config.Validate`-rejected in public mode
// because SSDP multicast is LAN-only AND the upstream's RFC1918 byte
// URLs are unreachable from a public VPS) and to render the sign-out
// button (loopback installs have no session to end). upnp.html uses it
// to render a "Not available on public deployments" panel for the case
// where the operator bookmarked the URL directly; data.html gates its
// "never leaves the loopback admin console" copy on it. renderPage
// itself reads it for the frame-ancestors clickjacking headers.
type pageData struct {
	ActiveTab     string
	ActiveSection string
	// PlayerNav is the player sub-section that has a sidebar entry of
	// its OWN, or "" when the current player route is covered by Browse.
	// Empty on every operator page.
	//
	// It exists because every player route renders the "player" tab and
	// the "player" section, so tab-or-section matching cannot tell
	// /albums from /mixes — and with Smart mixes now pointing into the
	// player, two rail entries would light at once. layout.html branches
	// on this; boot.js applies the same rule client-side for navigations
	// that never reach the server.
	PlayerNav string
	// UPnPSources are the operator's configured upstream MediaServers,
	// listed as their own sidebar group. Empty on a bridge with none, and
	// the group is then not rendered at all.
	UPnPSources []sidebarSourceRow
	// SourceCurrent is true when one of those rows is the current view.
	// Browse reads it to stand DOWN: every player route renders the player
	// section, so without this both Browse and the source row would light,
	// and TestPrimaryNavHighlightsEveryEntry would fail — correctly, since
	// two "you are here" marks tell the reader nothing.
	SourceCurrent   bool
	LibraryName     string
	Fingerprint     string
	ServerVersion   string
	ProtocolVersion int
	IsPublic        bool
	// Managed answers `{{if .Managed.roots}}` from any page's template.
	// A map rather than a field per control: the set is config, and a
	// bool per name would need a struct edit for every control added.
	// Server-rendered rather than hidden by JS for the reason the
	// restart button is — a control that appears and then vanishes is one
	// somebody can click, and these are the controls the endpoint
	// refuses.
	Managed map[string]bool
	// Socket is the socket the page was served on, "loopback" or "lan"
	// (backlog B989): a page the home-network socket served warns before
	// a token is minted or rotated, since its answer crosses the network
	// in the clear, and says beside the result what ends that.
	Socket string
	// ConsoleLANLine is the menu's line saying where the console answers,
	// from the home-network socket's state at this page load (consolelan.Line),
	// "" for none.
	ConsoleLANLine string
	Data           any
}

// playerNavEntry maps a player sub-section to the sidebar entry that
// owns it. Only sections with their own rail entry appear here;
// everything else belongs to Browse and returns "".
//
// NO SECTION CURRENTLY HAS ONE. Playlists and Smart mixes did until the
// sidebar's Library group was found to be offering a second route to two
// views that Browse's own section rail already lists; both entries were
// removed and every player route now lights Browse.
//
// The seam is kept rather than deleted because it is a three-way contract
// — this function, the data-player-section attribute in layout.html, and
// updateSidebarNav in boot.js — and boot.js's two-pass highlight exists
// specifically so a section-keyed entry does not light alongside a
// tab-keyed one. That subtlety is what a future re-add would get wrong if
// it had to be rebuilt from nothing. The parity tests in
// page_init_parity_test.go assert the empty case explicitly, so adding a
// case here without the other two sides fails immediately.
//
// A DETAIL route must fold onto the same entry as its grid (return the
// same string for "mix" as for "mixes"), so drilling in keeps that entry
// lit rather than jumping the highlight back to Browse.
func playerNavEntry(section string) string {
	_ = section
	return ""
}

// sectionForTab maps a page's ActiveTab to its top-level nav SECTION so
// the header highlights the parent entry while the in-page sub-tab bar
// tracks the specific page.
func sectionForTab(tab string) string {
	switch tab {
	case "player":
		return "player"
	case "stats", "settings":
		return tab
	default:
		// Everything else is an operator surface and lives under the
		// single Server entry. Written as a default rather than an
		// enumeration deliberately: a new operator page should appear
		// under Server automatically, and the alternative — forgetting
		// to add it — leaves its nav entry unhighlighted with nothing
		// failing anywhere.
		return "server"
	}
}

// activePlayerNav resolves the sidebar entry for a player page, reusing
// playerSectionFor so the section is derived exactly once — the same
// value pagePlayer seeds the shell with.
func activePlayerNav(active string, r *http.Request) string {
	if active != "player" || r == nil {
		return ""
	}
	section, _ := playerSectionFor(r)
	return playerNavEntry(section)
}

// sidebarSourceRow is one upstream in the sidebar's UPNP group.
//
// Status is a STRING, not the *bool the API carries, because a Go
// template's `if` on a pointer tests non-nil — so a pointer to false
// reads as true and every offline upstream would render online. Resolving
// it here leaves the template with a plain three-way comparison.
type sidebarSourceRow struct {
	ID      string
	Name    string
	Status  string // "online" | "offline" | "unknown"
	Label   string // the human word, for the accessible name and the tooltip
	Current bool
}

// sidebarSources lists the configured upstreams for the nav group.
//
// Config plus the SSDP cache, no DB and no catalog — this runs on every
// page render, including operator pages that have nothing to do with the
// library.
//
// It lists what the operator CONFIGURED rather than what has been
// ingested. That is the opposite of the Sources page's rule, and
// deliberately so: this is a list of their upstreams, and an upstream
// that has not been walked yet is exactly when its status is most worth
// seeing. Its scoped grid is empty until the first walk, which is the
// honest answer rather than a hidden one.
func (s *Server) sidebarSources(r *http.Request) []sidebarSourceRow {
	if s.deps.UPnPSources == nil {
		return nil
	}
	srcs := s.deps.UPnPSources()
	if len(srcs) == 0 {
		return nil
	}
	// safeQuery, not r.URL.Query: a `+` in a source id would decode to a
	// space. Ids are hex today, so this is guarding the rule rather than a
	// live bug — but the rule is the one this console has broken twice.
	want := safeQuery(r).Get("source")
	out := make([]sidebarSourceRow, 0, len(srcs))
	for _, src := range srcs {
		id := librarycat.SourceID(src.Key)
		status, label := "offline", "Offline"
		if src.Online {
			status, label = "online", "Online"
		}
		out = append(out, sidebarSourceRow{
			ID: id, Name: src.Name, Status: status, Label: label,
			Current: want != "" && want == id,
		})
	}
	return out
}

func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, active string, data any) {
	s.renderPageStatus(w, r, active, http.StatusOK, data)
}

// renderPageStatus is renderPage with an explicit status code, for the
// one page that is not a 200. Each branch writes the status immediately
// before executing its template and never earlier — WriteHeader freezes
// the header map, so an early call would silently drop Content-Type,
// Cache-Control, Vary, the public-mode framing guards, and the three
// X-Bridge-* headers the partial-boost router reads.
func (s *Server) renderPageStatus(w http.ResponseWriter, r *http.Request, active string, status int, data any) {
	cfg := s.deps.CfgHolder.Load()
	t, ok := s.pageTmpls[active]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// A response's shape depends on X-Bridge-Partial, so any cache between
	// here and the browser must key on it — otherwise a stored fragment
	// could answer a full-page request or vice versa. Cache-Control above
	// is already no-store, but Vary is the correct primitive and costs
	// nothing.
	w.Header().Set("Vary", "X-Bridge-Partial")
	if cfg.IsPublic() {
		// Clickjacking guard for the internet-facing console:
		// authenticated pages carry destructive buttons (revoke,
		// delete-all-variants, restart), and only the /login page
		// previously sent X-Frame-Options. frame-ancestors is the
		// modern primitive; XFO SAMEORIGIN covers legacy browsers.
		// Loopback mode stays as-is, and a full CSP remains future
		// work (see the layout.html head note) — inline scripts rule
		// out script-src for now.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	}
	sources := s.sidebarSources(r)
	sourceCurrent := false
	for _, src := range sources {
		if src.Current {
			sourceCurrent = true
			break
		}
	}
	envelope := pageData{
		ActiveTab:       active,
		ActiveSection:   sectionForTab(active),
		PlayerNav:       activePlayerNav(active, r),
		UPnPSources:     sources,
		SourceCurrent:   sourceCurrent,
		LibraryName:     cfg.LibraryName,
		Fingerprint:     s.deps.Fingerprint,
		ServerVersion:   version.ServerVersion,
		ProtocolVersion: version.ProtocolVersion,
		IsPublic:        cfg.IsPublic(),
		Managed:         managedControlSet(cfg),
		Socket:          pageSocket(r),
		ConsoleLANLine:  s.consoleLANLine(),
		Data:            data,
	}

	// Partial-boost (PR 11): when the client router fetches a page to
	// swap into the live document, it sends X-Bridge-Partial: 1 and we
	// render just the "content" block — the same inner HTML <main> would
	// hold — instead of the whole "layout". The persistent chrome (the
	// <head>, the header/nav, and crucially the player module's <audio>
	// element and now-playing bar, which live on <body>) is left
	// untouched, so playback survives the navigation.
	//
	// The two X-Bridge-* headers are the authoritative active-tab/section
	// for the fetched page: the client updates body[data-active] /
	// [data-section] and the top-nav highlight from them rather than
	// re-deriving the mapping in JS, so the server stays the single
	// source of truth for sectionForTab. A full-page fallback
	// (location.assign) covers any client that can't or won't boost, so
	// this path is a pure enhancement.
	if r != nil && r.Header.Get("X-Bridge-Partial") == "1" {
		w.Header().Set("X-Bridge-Active", active)
		w.Header().Set("X-Bridge-Section", sectionForTab(active))
		// Third value, for the same reason as the other two: the client
		// must not re-derive which sidebar entry owns a player route.
		// Sent only when there IS one — an absent header means Browse.
		if nav := envelope.PlayerNav; nav != "" {
			w.Header().Set("X-Bridge-Player-Nav", nav)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		if err := t.ExecuteTemplate(w, "content", envelope); err != nil {
			logger.Error("render partial", "page", active, "err", err)
		}
		return
	}

	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := t.ExecuteTemplate(w, "layout", envelope); err != nil {
		logger.Error("render", "page", active, "err", err)
	}
}

// pageStats renders the operator dashboard. It moved off "/" when the
// library player took the root; the template and every element id are
// unchanged, which is what lets applyStats / applyComposition /
// applySources / applyEnrichment keep working with no JS edit.
func (s *Server) pageStats(w http.ResponseWriter, r *http.Request) {
	// Library composition for first paint (live updates come from the
	// SSE stats frame via app.js applyStats). Best-effort — a SQL
	// hiccup leaves the breakdown zeroed. RollupByPrefix("") runs the
	// same `SELECT COUNT(*) FROM tracks` fast path CountTracks would, so
	// rollup.TrackCount IS the indexed-track total — a separate
	// CountTracks call was redundant AND opened a divergence window with
	// the SSE readStatsDBPart path (which sources TracksIndexed from the
	// same rollup).
	rollup, _ := s.deps.Manifest.RollupByPrefix(r.Context(), "")
	var variantFiles int
	var variantBytes int64
	if byKind, err := s.deps.Manifest.VariantStatsByKind(r.Context()); err == nil {
		for _, st := range byKind {
			variantFiles += st.Files
			variantBytes += st.Bytes
		}
	}
	// Uptime / StartedAt / DBBytes were in this map and in no template —
	// dashboard.html renders none of the three and layout.html reads no
	// .Data at all. They went out with their wire twins on statsResponse
	// (see the docblocks there); the Diagnostics page owns both facts.
	data := map[string]any{
		"TracksIndexed":       rollup.TrackCount,
		"TracksWithUpscaled":  rollup.UpscaledTrackCount,
		"TracksWithOptimized": rollup.OptimizedTrackCount,
		"VariantFiles":        variantFiles,
		"VariantBytes":        variantBytes,
		"IsScanning":          s.deps.Scanner.IsScanning(),
		"ScanProgress":        s.deps.Scanner.ScanProgress(),
		"LastFullScan":        s.deps.Scanner.LastFullScan(),
		"DeviceCount":         len(s.deps.Auth.List()),
		"Roots":               s.deps.Scanner.Roots(),
		"Update":              s.dashboardUpdateStatus(),
		// The Update tile's "Install & restart" button POSTs
		// /api/restart after install, then auto-reloads the page
		// after 2.5 s assuming the service manager will respawn.
		// On an unsupervised process the auto-reload races a
		// listener that's never coming back. Thread the flag
		// through so the JS can drop the auto-reload + tell the
		// operator to restart manually. (Qodo on PR #124.)
		"IsSupervised": s.deps.IsSupervised,
		// Harmonic coverage, inherited from the retired /smartmixes
		// page. A key distribution is a fact about the library, like
		// the composition bars above it — not a control — so this is
		// where it belongs. Cheap: a GROUP BY on real
		// track_analysis columns, no json_extract.
		"KeyCoverage": s.keyCoverage(r.Context()),
	}
	// The player checklist's Phone line opens the pairing dialog, the
	// Devices page's own (layout.html's "pair-dialog").
	pairDialogData(s.deps.CfgHolder.Load(), data)
	s.renderPage(w, r, "stats", data)
}

// dashboardUpdateStatus returns the UpdateStatus the dashboard tile
// should render at first paint. Subsequent updates come from the JS
// tick hitting /api/updates. Nil-safe — returns a placeholder
// "not-configured" status when no updater is wired so the template
// doesn't have to branch on nil.
func (s *Server) dashboardUpdateStatus() UpdateStatus {
	if s.deps.Updater == nil {
		return UpdateStatus{CurrentVersion: version.ServerVersion, Channel: "not-configured"}
	}
	return s.deps.Updater.Status()
}

func (s *Server) pageLibrary(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	roots := s.deps.Scanner.Roots()
	multi := len(roots) > 1
	rows := make([]libraryRootRow, 0, len(roots))
	for _, root := range roots {
		// Single-root scans store paths WITHOUT the root-basename
		// prefix, so RollupByPrefix("") gives the whole library; the
		// multi-root form prefixes every path with the basename.
		// RollupByPrefix appends the "/%" LIKE suffix itself, so pass
		// the bare basename — basename+"/" would build a "<base>//%"
		// pattern that matches nothing (CodeRabbit on PR #340).
		prefix := ""
		if multi {
			prefix = filepath.Base(root)
		}
		ru, err := s.deps.Manifest.RollupByPrefix(r.Context(), prefix)
		if err != nil {
			logger.Warn("library page: rollup", "path", root, "err", err)
		}
		rows = append(rows, libraryRootRow{
			Path:            root,
			Tracks:          ru.TrackCount,
			UpscaledTracks:  ru.UpscaledTrackCount,
			OptimizedTracks: ru.OptimizedTrackCount,
			UpscaledBytes:   ru.UpscaledSizeBytes,
			OptimizedBytes:  ru.OptimizedSizeBytes,
		})
	}
	data := libraryPageData{
		Roots:       rows,
		VariantsDir: cfg.Upscale.EffectiveVariantsDir(cfg.DataDir),
		// Cumulative recovered-panic count from the scanner — the
		// "N files unreadable" hint PanickedCount's docblock promises
		// this page surfaces. Zero renders nothing.
		FilesUnreadable: s.deps.Scanner.PanickedCount(),
	}
	// Global per-kind cache summary for the "Transcoded cache" header.
	if byKind, err := s.deps.Manifest.VariantStatsByKind(r.Context()); err != nil {
		logger.Warn("library page: variant stats", "err", err)
	} else {
		up := byKind["upscale"]
		opt := byKind["optimize"]
		data.UpscaledVariants = up.Files
		data.OptimizedVariants = opt.Files
		data.UpscaledBytes = up.Bytes
		data.OptimizedBytes = opt.Bytes
	}
	s.renderPage(w, r, "library", data)
}

// pairDialogData adds what the shared pairing dialog reads (layout.html's
// "pair-dialog"): the dial URL it pre-fills, and the reason when there is
// none to offer. The Devices page and the dashboard both render the
// dialog, so they fill it the same way.
func pairDialogData(cfg *config.Config, data map[string]any) {
	dial := defaultBridgeURL(cfg)
	data["DefaultURL"] = dial
	if dial == "" {
		data["PairingHint"] = advertise.PairingNeedsEndpoint
	}
}

func (s *Server) pageDevices(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	tokens := s.deps.Auth.List()
	rows := make([]tokenRow, 0, len(tokens))
	for _, t := range tokens {
		// ExpiresText is as load-bearing as the rest: the template renders
		// "never" for an empty one, and `#tokens-body` is never repainted
		// from /api/tokens — the only client-side write to `.expires-cell`
		// is the in-session echo of the PATCH response. Omitting ExpiresAt
		// here (as this did until 2026-08-06) meant an expiry set in one
		// session reverted to "never" on the next page load, while
		// auth.Store went on enforcing it and the device stopped working.
		// apiTokensList already populates ExpiresAt and RotatedAt; keep the
		// two projections in step.
		rows = append(rows, tokenRow{
			ID: t.ID, Name: t.Name,
			CreatedAt: t.CreatedAt, LastUsedAt: zeroTime(t.LastUsedAt),
			RotatedAt: zeroTime(t.RotatedAt), ExpiresAt: t.ExpiresAt,
			ExpiresText: expiresText(t.ExpiresAt), ClientVersion: t.LastClientVersion,
		})
	}
	data := map[string]any{"Tokens": rows}
	pairDialogData(cfg, data)
	// Console sign-ins, for the "Sign out all other sessions" panel the
	// template renders in public mode, the one mode with sessions.
	if s.deps.AdminAuth != nil {
		data["ConsoleSessions"] = s.deps.AdminAuth.LiveSessionCount()
	}
	s.renderPage(w, r, "devices", data)
}

// pageUPnP serves the dedicated /upnp page (Configured / Discovered /
// Add manually sections). The template is hidden behind a feature-
// disabled empty state when the operator hasn't set
// `upnpUpstream.enabled = true` in bridge.yaml; the JS detects this
// from the `/api/upnp/servers` probe (returns enabled=false) and
// renders an informational placeholder.
//
// **Why a dedicated page** (vs the legacy embedded panel in
// `/devices`): the v1 surface was a read-only telemetry block;
// adding discovery + CRUD inflates it into a page-sized concern.
// Splitting the concerns gives Devices a single purpose (paired iOS
// clients) and UPnP its own page with room to grow (future:
// per-server diagnostics, advanced container picker, walk progress).
func (s *Server) pageUPnP(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	// Surface the operator-side feature flag so the template can
	// render a one-line "enable upnpUpstream.enabled in bridge.yaml"
	// hint when the flag is false. The JS probe still drives the
	// dynamic empty state (enabled = wired-up-on-the-server-side),
	// but this snapshot lets the SSR-rendered page already carry the
	// right initial copy.
	//
	// **`IsPublic`** flows in via the layout envelope (`pageData`) so
	// the template can pivot between "enable it in YAML" (loopback
	// deploy) and "feature not available on public deployments"
	// (public deploy — Config.Validate rejects the enable bit).
	data := map[string]any{
		"FeatureEnabled": cfg != nil && cfg.UPnPUpstream.Enabled,
	}
	s.renderPage(w, r, "upnp", data)
}

func (s *Server) pageSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	// Shared builder — the single source of truth for every config-derived
	// settings field, so this server-rendered page and the JSON apiSettingsGet
	// can't diverge (they previously did: this handler omitted the enrich /
	// atlas / mDNS / Tailscale fields, so the General tab rendered them blank
	// and a Save would clobber them). Handler-specific sox hints layered below.
	data := settingsResponseFromConfig(cfg, s.deps.IsSupervised)
	// Live update status for the Updates panel (moved here from Stats).
	// Same nil-safe accessor the dashboard used; a bridge with no
	// updater wired renders the panel's empty state rather than
	// failing.
	upd := s.dashboardUpdateStatus()
	data.Update = &upd
	// v1.2 Audio quality section: pre-compute the boolean +
	// install hint so the template doesn't need a `deref`
	// helper or a runtime.GOOS switch. The hint is OS-aware
	// for the BRIDGE host (`runtime.GOOS` here resolves on
	// the server, not the browser viewing the admin UI) so
	// an operator on Windows sees the choco hint, on Linux
	// sees the apt/dnf/pacman variants, and on macOS sees
	// the brew one. `printSoxInstallHint` in cmd/bridge
	// keeps the same coverage for the CLI.
	if s.deps.UpscalePrecheck != nil {
		ok := s.deps.UpscalePrecheck() == nil
		data.UpscaleSoxAvailable = &ok
		data.UpscaleSoxMissing = !ok
		if !ok {
			data.UpscaleSoxInstallHint = soxInstallHintForCurrentOS()
		}
	}
	// The DSD → PCM renditions' toolchain: ffmpeg with the dsd_* decoders.
	// Same shape as the sox block — the switch stays usable (the flag
	// persists and hot-applies) and the page says why nothing would render.
	if s.deps.DSDRenderToolchain != nil {
		ok, why := s.deps.DSDRenderToolchain()
		data.DSDRenderFFmpegOK = &ok
		if !ok {
			data.DSDRenderFFmpegMissing = true
			data.DSDRenderFFmpegHint = why
		}
	}
	// FLAC sub-check: the bridge forces `-t flac`, so a sox WITHOUT FLAC
	// passes the availability check above but fails every job at runtime.
	// Only flag it when sox itself IS present — a missing sox is already
	// covered by the install-hint block above (the template uses else-if).
	if hasFLAC, known := s.soxFLACStatus(); known {
		data.UpscaleSoxHasFLAC = &hasFLAC
		if !data.UpscaleSoxMissing && !hasFLAC {
			data.UpscaleSoxFLACMissing = true
			data.UpscaleSoxFormatHint = soxFormatHintForCurrentOS()
		}
	}
	s.renderPage(w, r, "settings", data)
}

// soxInstallHintForCurrentOS returns the package-manager one-
// liner for installing sox on the bridge's host OS. Multi-line
// for Linux because distro coverage is meaningful (apt /
// dnf / pacman are mutually exclusive). Mirrors the CLI's
// `printSoxInstallHint` in `cmd/bridge/upscale.go` — keep the
// two in sync if a future package manager joins the table.
func soxInstallHintForCurrentOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "brew install sox"
	case "linux":
		return "Debian/Ubuntu:  sudo apt install sox\n" +
			"Fedora:         sudo dnf install sox\n" +
			"Arch:           sudo pacman -S sox"
	case "windows":
		return "choco install sox.portable\n" +
			"(or download from https://sourceforge.net/projects/sox/)"
	default:
		return "Install sox via your platform's package manager, or see https://sox.sourceforge.net"
	}
}

// soxFormatHintForCurrentOS returns the per-OS one-liner for the narrower
// case where sox IS installed but its build lacks FLAC support — the bridge
// forces `-t flac`, so a FLAC-less sox fails at runtime. On Debian/Ubuntu
// FLAC ships in a separate plugin package (libsox-fmt-all); Fedora/Arch/
// brew/choco bundle it, so the fix there is a reinstall. Mirrors the CLI's
// `printSoxFormatHint` in cmd/bridge/upscale.go — keep the two in sync.
func soxFormatHintForCurrentOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "brew reinstall sox   # the Homebrew bottle includes FLAC"
	case "linux":
		return "Debian/Ubuntu:  sudo apt install libsox-fmt-all\n" +
			"Fedora:         sudo dnf install sox        # bundles FLAC\n" +
			"Arch:           sudo pacman -S sox          # bundles FLAC"
	case "windows":
		return "choco install sox.portable\n" +
			"(or download a full build from https://sourceforge.net/projects/sox/)"
	default:
		return "Reinstall sox with FLAC support, or see https://sox.sourceforge.net"
	}
}

// --- tmpl helpers ---

func bytesHuman(n int64) string {
	const kb, mb, gb = 1024.0, 1024.0 * 1024.0, 1024.0 * 1024.0 * 1024.0
	f := float64(n)
	switch {
	case f >= gb:
		return formatUnit(f/gb, "GB")
	case f >= mb:
		return formatUnit(f/mb, "MB")
	case f >= kb:
		return formatUnit(f/kb, "KB")
	default:
		return formatUnit(f, "B")
	}
}

func formatUnit(v float64, unit string) string {
	if v >= 10 {
		return formatRound(v, 0) + " " + unit
	}
	return formatRound(v, 1) + " " + unit
}

func formatRound(v float64, digits int) string {
	// fmt.Sprintf %.*f, but inline to avoid importing fmt here.
	if digits == 0 {
		return itoa(int64(v + 0.5))
	}
	scaled := int64(v*10 + 0.5)
	return itoa(scaled/10) + "." + itoa(scaled%10)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func uptimeHuman(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d >= 24*time.Hour:
		days := int(d / (24 * time.Hour))
		rem := d - time.Duration(days)*24*time.Hour
		return itoa(int64(days)) + "d " + rem.String()
	default:
		return d.String()
	}
}

// timeAgoPtr is timeAgo for an OPTIONAL time.
//
// text/template auto-indirects a pointer argument for a value parameter, but a
// NIL pointer is an execution error ("nil pointer evaluating"), which fails the
// whole page rather than rendering "never". So the moment a DTO field this
// template touches becomes a *time.Time — which is what makes `omitempty`
// mean what it says — every call site has to move with it, and that is the
// half no Go type check can see: the template compiles either way and breaks
// at render.
//
// One helper rather than `{{if .X}}{{timeAgo .X}}{{else}}never{{end}}` at each
// site: timeAgo already answers "never" for a zero time, so the nil case is
// the same answer and belongs in the same place.
func timeAgoPtr(t *time.Time) string {
	if t == nil {
		return "never"
	}
	return timeAgo(*t)
}

func timeAgo(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t).Round(time.Second)
	// A future timestamp (clock skew between the bridge and whatever
	// stamped the row, NTP stepping, or sub-second rounding on a
	// just-written value) makes d negative — and every negative duration
	// satisfies `d < time.Minute`, so the dashboard would render "-5s
	// ago". Collapse the whole negative range to "just now".
	if d < 0 {
		return "just now"
	}
	if d < time.Minute {
		return itoa(int64(d.Seconds())) + "s ago"
	}
	if d < time.Hour {
		return itoa(int64(d.Minutes())) + "m ago"
	}
	if d < 24*time.Hour {
		return itoa(int64(d.Hours())) + "h ago"
	}
	return itoa(int64(d.Hours()/24)) + "d ago"
}

func formatTime(t time.Time) string { return t.Format("2006-01-02 15:04:05 MST") }

// expiresText is a token's Expires cell on the Devices page: "" for no expiry
// and for a zero time, which auth.Store does not enforce (the page writes
// never); its moment in UTC while it is ahead; "expired 3d ago" once the store
// refuses the token. timeAgo alone says "just now" of every time ahead
// (backlog B1858).
func expiresText(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	if time.Now().After(*t) {
		return "expired " + timeAgo(*t)
	}
	return formatTime(t.UTC())
}

// playerRoutes are the player's client-side routes, registered
// server-side so a deep link (a bookmark, a shared URL, a reload) works
// on a cold load. Each renders the same shell; the module reads
// location.pathname and mounts the matching view.
//
// Registered as real routes rather than served from a hash fragment on
// purpose: TestTemplateHrefsResolveToRegisteredRoutes drops "#" hrefs,
// so a hash router would silently disable the guard that catches dead
// nav links.
var playerRoutes = []string{
	"/albums", "/artists", "/favorites", "/playlists", "/mixes",
	"/composers", "/genres", "/folders", "/search", "/tracks",
	"/album/{id}", "/artist/{id}", "/genre/{id}", "/composer/{id}",
	"/playlist/{id}", "/mix/{slug}", "/now",
}

// playerPageData is the seed the shell hydrates from, so the first view
// paints without a redundant round-trip for the parts that are cheap.
//
// Nothing a gear on a player page can save belongs here: the seed is read
// once per page load, and neither a save nor the player's own navigation
// reloads it. The smart-mix switch was here until 2026-09-28
// (`mixesEnabled`) and left "Smart mixes are off" beside its own tray's
// "Saved."; the mixes endpoint carries it now (playerMixesResponse).
type playerPageData struct {
	Section      string `json:"section"`
	ID           string `json:"id"`
	Query        string `json:"query"`
	AtlasEnabled bool   `json:"atlasEnabled"`
	LibraryName  string `json:"libraryName"`
}

// pagePlayer renders the player shell for every player route.
func (s *Server) pagePlayer(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	section, id := playerSectionFor(r)
	s.renderPage(w, r, "player", playerPageData{
		Section:      section,
		ID:           id,
		Query:        r.URL.Query().Get("q"),
		AtlasEnabled: cfg.Atlas.Enabled,
		LibraryName:  cfg.LibraryName,
	})
}

// playerSectionFor derives (section, id) from the request path. The
// wildcard value comes from r.PathValue, which is already
// percent-decoded per segment.
func playerSectionFor(r *http.Request) (section, id string) {
	p := strings.Trim(r.URL.Path, "/")
	if p == "" {
		return "albums", ""
	}
	head, _, _ := strings.Cut(p, "/")
	switch head {
	case "album", "artist", "genre", "composer", "playlist":
		return head, r.PathValue("id")
	case "mix":
		return "mix", r.PathValue("slug")
	default:
		return head, ""
	}
}

// notFound is the catch-all registered on "/". Two shapes, because two
// kinds of caller land here: an API client gets the same JSON error
// envelope every other admin endpoint returns, and a browser gets a real
// page with the nav intact.
//
// Written because guessing "/roots" and "/duplicates" from the sidebar
// labels — the real paths are /library and /library/duplicates — landed
// on unstyled black-on-white "404 page not found" with no way back. On a
// hosted bridge that page is what a stale bookmark or a mistyped URL
// reaches, so it is worth the twenty lines.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	// ActiveTab "notfound" matches no nav entry, so nothing is
	// highlighted — which is correct: the reader is nowhere.
	s.renderPageStatus(w, r, "notfound", http.StatusNotFound, map[string]any{"Path": r.URL.Path})
}
