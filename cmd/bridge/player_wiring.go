package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/upnp"
	"github.com/acoseac/1-bit-bridge/internal/upnpingest"
	"github.com/acoseac/1-bit-bridge/internal/upnpproxy"
)

// Wiring for the admin web player's runtime dependencies. These live
// here rather than in internal/admin because the admin package must
// stay free of internal/upnpproxy and internal/updater — the same
// closure/adapter boundary every other foreign dependency crosses.

// playerUPnPAudioAdapter adapts upnpproxy.Proxy to admin's
// ProxyUPnPAudio closure shape.
//
// The proxy instance is the SAME one the /v1 download fast-path and the
// DLNA file handler use, so all three surfaces observe one SSDP cache
// and a DHCP-floated upstream host heals for all of them at once.
// It builds its OWN Proxy rather than borrowing the DLNA server's:
// the player must serve routed tracks whether or not the DLNA
// MediaServer is enabled, and dlna_wiring's instance only exists when
// it is. What matters is the shared HOST RESOLVER underneath — that is
// the SSDP cache, so a DHCP-floated upstream heals for every surface at
// once. A second http.Client per surface is the cost dlna_wiring
// already documents as acceptable at operator scale.
func playerUPnPAudioAdapter(lc *upnpUpstreamLifecycle, log *slog.Logger) func(http.ResponseWriter, *http.Request, *manifest.UPnPRouting) *admin.RoutedAudioError {
	hr := lc.HostResolver()
	if hr == nil {
		return nil
	}
	proxy := upnpproxy.New(hr, log)
	return func(w http.ResponseWriter, r *http.Request, rt *manifest.UPnPRouting) *admin.RoutedAudioError {
		if err := proxy.Serve(r.Context(), w, r.Method, r.Header, rt); err != nil {
			return &admin.RoutedAudioError{
				Status: err.Status, Code: err.Code, Message: err.Message,
			}
		}
		return nil
	}
}

// playerHostOnlineAdapter answers "is this upstream reachable right
// now" from the SSDP cache — a map lookup, no network. Nil when
// discovery isn't running, which admin reports as UNKNOWN rather than
// offline.
func playerHostOnlineAdapter(lc *upnpUpstreamLifecycle) func(string) bool {
	hr := lc.HostResolver()
	if hr == nil {
		return nil
	}
	return func(udn string) bool {
		_, _, ok := hr.LiveHost(udn)
		return ok
	}
}

// playerSessionAdapter hands admin the updater's session tracker so a
// self-update can't swap the binary out from under an active stream.
func playerSessionAdapter(t *updater.Tracker) func() func() {
	if t == nil {
		return nil
	}
	return func() func() {
		t.Begin()
		return t.End
	}
}

// startCatalogInvalidator drains the post-scan nudge and tells the console
// that a full scan ended (LibraryScanned): the player's library catalog is
// marked stale, and a warm of it is asked for. Then it passes the nudge on
// through `again`, for the first page of Folders to be prepared anew
// (keepFolderRootReady).
//
// Until 2026-12-29 (backlog B1997) it only marked the catalog stale, and the
// next reader rebuilt it. That cost nothing while nobody had the player open,
// and the first person who did, after every full scan, waited for the whole
// fold: 4.7 s on a Raspberry Pi with 22,000 songs. A bulk import still costs
// one build and not one for each folder: postScanNudges fires once after a
// successful FULL scan, and this channel holds one nudge.
//
// A folder scan (ScanSubtree) does not fire it: the scanner's post-scan
// hook is full-scan-only. The console's own two, after an upload and after
// a delete or a restore, move the epoch themselves (internal/admin's
// upload_scan.go, backlog B1838), and so does serve once it has scanned a
// folder that music from another bridge arrived in (serve_upload_receiver.go).
// One the file watcher starts does not, so its changes reach the catalog at
// the next full scan or at the refresh after the snapshot's TTL;
// this comment said otherwise until 2026-09-29 (backlog B83).
//
// Not joined to bgWriters: this loop moves an epoch and leaves a request, so
// it neither reads nor writes the store and has no ordering relationship with
// Store.Close. scanCtx cancellation is its whole lifecycle. The warm it asks
// for does read the store: that runs beside this loop, in KeepCatalogWarm,
// which bgWriters joins, and so a second nudge moves the epoch while the
// first one's build is still under way.
func startCatalogInvalidator(ctx context.Context, nudge <-chan struct{}, srv *admin.Server, again chan<- struct{}) {
	if nudge == nil || srv == nil {
		return
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-nudge:
				// A CLOSED channel makes this case succeed immediately
				// and forever — a 100%-CPU spin, not a stall, which is
				// the kind of failure that looks like a hardware
				// problem. Nothing closes this channel today; the guard
				// costs one line and removes the possibility.
				if !ok {
					return
				}
				srv.LibraryScanned()
				// After the epoch has moved, and never waited for: one
				// request is enough, since whoever takes it reads the
				// library as it is by then.
				select {
				case again <- struct{}{}:
				default:
				}
			}
		}
	}()
}

// keepFolderRootReady computes the first page of Folders ahead of its first
// visitor, at once and again each time `again` asks.
//
// Serve's first scan runs beside it, and the end of every scan puts a page
// prepared earlier out of date. So the first page waits for no scan, which may
// fail and then asks for nothing, and is prepared once more after every one
// that ends well. It waits for no build of the catalog either: after a scan
// that is the longer of the two.
//
// It returns once ctx has ended. The caller joins it before Store.Close: it
// reads the store.
func keepFolderRootReady(ctx context.Context, prepare func(context.Context), again <-chan struct{}) {
	for ctx.Err() == nil {
		prepare(ctx)
		select {
		case <-ctx.Done():
		case <-again:
		}
	}
}

// playerUPnPSourcesAdapter lists the configured upstream MediaServers
// for the player's source facet.
//
// Config + SSDP cache only — no DB, unlike the admin adapter's
// ConfiguredServers, which issues a COUNT(*) per upstream. The facet
// gets its counts from the library catalog instead, so this only has
// to supply identity and liveness.
//
// The pairing of the two keys is the whole point (see admin.UPnPSource):
// StableServerKey is what the manifest's routing rows carry, while the
// SSDP cache is keyed on the raw UDN, and only the config row knows
// both. Reads the live holder per call so an upstream added or removed
// through the admin console shows up without a restart.
func playerUPnPSourcesAdapter(lc *upnpUpstreamLifecycle, holder *config.RuntimeConfig) func() []admin.UPnPSource {
	if lc == nil || lc.cache == nil || holder == nil {
		return nil
	}
	return func() []admin.UPnPSource {
		cfg := holder.Load()
		if cfg == nil {
			return nil
		}
		out := make([]admin.UPnPSource, 0, len(cfg.UPnPUpstream.Servers))
		for _, srv := range cfg.UPnPUpstream.Servers {
			out = append(out, upnpSourceFor(srv, lc.cache))
		}
		return out
	}
}

// upnpSourceFor resolves one configured upstream to its facet row.
//
// Online means that the cache holds the entry its walk uses
// (configuredServerEntry), so a server given by its address is online once
// the manual poller has fetched it, and offline when that entry ages out.
func upnpSourceFor(srv config.UPnPUpstreamServerConfig, cache *upnp.ServerCache) admin.UPnPSource {
	info, online := configuredServerEntry(cache, srv)
	name := strings.TrimSpace(srv.Name)
	if name == "" {
		// Trimmed too: a whitespace-only friendly name would otherwise
		// pass the empty check below and render as a blank row.
		name = strings.TrimSpace(info.FriendlyName)
	}
	if name == "" {
		name = "Upstream server"
	}
	return admin.UPnPSource{Key: upnpingest.StableServerKey(srv), Name: name, Online: online}
}

// playerUPnPWalkAdapter reports the upstream walk in flight.
//
// Atomic reads on the ingester — no lock and no DB — which is what makes
// it safe on the SSE fast tick, and why it is a separate closure from
// the sources snapshot rather than a field added to it.
func playerUPnPWalkAdapter(lc *upnpUpstreamLifecycle) func() admin.UPnPWalkStatus {
	if lc == nil || lc.ingester == nil {
		return nil
	}
	return func() admin.UPnPWalkStatus {
		st := lc.ingester.WalkProgress()
		return admin.UPnPWalkStatus{Key: st.Key, Walking: st.Walking, Items: st.Items}
	}
}
