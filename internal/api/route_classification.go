// Package api — per-route slow-loris defence via
// `http.ResponseController.SetWriteDeadline`.
//
// The LAN + tsnet `http.Server` instances run with `WriteTimeout: 0`
// (the documented `cmd/bridge/main.go` comment explains why — DSD
// downloads stream multi-GB files over slow links AND the SSE event
// stream is a long-lived connection). Without ANY write deadline, a
// slow-reading client on a bounded endpoint (POST /v1/upscale,
// GET /v1/health, etc.) can hold a server goroutine indefinitely
// while we wait for `Write` to drain.
//
// Per-route `SetWriteDeadline` closes this gap: bounded routes get
// a 60 s budget (covers the slowest legitimate non-streaming
// response even over a Tailscale relay); streaming routes (`/v1/read`,
// `/v1/download`, `/v1/manifest`) and SSE routes (`/v1/events`,
// `/v1/pairing/.../events`) opt out via the `streamingRoute` kind, as do a
// chunk and a commit of music another bridge sends (`/v1/uploads/...`).
//
// The route registry below is the single source of truth. The
// `Handler()` body iterates it; a per-route classification test
// asserts every entry has an explicit kind (no zero-value ambiguity).
package api

import (
	"context"
	"net/http"
	"time"
)

// routeKind classifies a route's response-write semantics:
//
//   - boundedRoute: response is finite and small (<= a few MB).
//     A 60 s SetWriteDeadline applies — generous enough for a 1 MB
//     artwork JPEG over a slow Tailscale relay but tight enough to
//     surface a stuck connection before it accumulates.
//
//   - streamingRoute: response is unbounded (multi-GB downloads,
//     50k-track manifest streams) OR long-lived (SSE event streams).
//     NO write deadline applied. The client is expected to read
//     continuously; a slow reader is a legitimate operational mode,
//     not an attack surface.
//
// Don't pick by lexical guesswork — add new routes to the registry
// below with an explicit kind. The classification test fails on
// any unknown handler-pointer hitting `Handler()`.
type routeKind int

const (
	// boundedRoute is the default for any handler whose response
	// fits inside a 60 s write budget at the slowest supported
	// network (LAN: microseconds; Tailscale relay over mobile:
	// rare-case seconds, never minutes).
	boundedRoute routeKind = iota

	// streamingRoute opts a handler out of the per-route write
	// deadline. Used for /v1/download (multi-GB DSD files),
	// /v1/manifest (100+ MB JSON stream), /v1/read (byte-range
	// reads — typically small but conceptually streaming, and
	// some clients use it for tag-header windows much larger
	// than the bounded-route budget allows under a slow
	// network), and the two SSE routes (/v1/events,
	// /v1/pairing/.../events) whose write lifetime IS the
	// connection lifetime. A chunk and a commit below
	// /v1/uploads may take many minutes before the first byte
	// of an answer; they set a deadline of their own as they
	// answer (answerNow).
	streamingRoute
)

// boundedRouteWriteDeadline is the per-route write budget. 60 s
// covers the slowest legitimate non-streaming response on the
// project's supported network surface (Tailscale relay over
// mobile, fully-buffered admin responses). Set tighter and we
// false-positive on legitimate slow links; set looser and the
// slow-loris attacker holds the goroutine for too long. 60 s is
// the conservative middle.
const boundedRouteWriteDeadline = 60 * time.Second

// upscaleLongOpWriteDeadline is the per-route override for the two
// upscale endpoints whose synchronous server-side work scales with
// library size (POST /v1/upscale's folder walk; DELETE
// /v1/upscale/variants' per-variant fsync'd delete loop). 15 min is
// sized for a 50k-track library on a slow NAS; both routes are authed,
// so the relaxed slow-loris posture is acceptable.
const upscaleLongOpWriteDeadline = 15 * time.Minute

// boundedHandler wraps a handler with `SetWriteDeadline(now + d)`.
// Uses `http.ResponseController` (Go 1.20+) so the deadline travels
// through middleware that wraps the `ResponseWriter` (e.g. our
// `requestLogging` wrapper) — accessing the underlying TCP/TLS conn
// directly via type assertion would break under wrappers.
//
// Failure to set the deadline (older listener type, unsupported
// underlying conn) logs once at debug and proceeds; the route still
// runs unprotected, but no legitimate path on either of our two
// listeners (LAN crypto/tls.Conn, tsnet wrapped conn) returns a
// not-supported error in practice. The wrapper is fail-open by
// design: a bounded route running without a deadline is a
// pre-this-PR-state functional regression, NOT an outage.
func boundedHandler(h http.HandlerFunc) http.HandlerFunc {
	return boundedHandlerWithDeadline(h, boundedRouteWriteDeadline)
}

// boundedHandlerWithDeadline is the parameterized form backing both the
// 60 s default and the per-route `writeDeadline` overrides.
func boundedHandlerWithDeadline(h http.HandlerFunc, d time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Now().Add(d)); err != nil {
			logger.Debug("boundedHandler: SetWriteDeadline failed; route runs unbounded",
				"err", err, "path", r.URL.Path)
		}
		h(w, r)
	}
}

// withCtxTimeout wraps the handler with `context.WithTimeout(r.Context(), d)`.
// Composes with `boundedHandler`: the write-deadline guards the
// socket; the ctx-timeout guards the DOWNSTREAM work (SQLite,
// resolver lookups, etc.) — both run against the same request.
//
// Used for fast-query routes (/v1/health, /v1/upscale/stats, etc.)
// where a wedged DB shouldn't be allowed to consume the full
// 60 s write-deadline budget before the goroutine releases. The
// 2 s / 10 s budgets here are deliberately well below the
// boundedRouteWriteDeadline so the ctx fires first and the
// downstream Store query returns `context.DeadlineExceeded`
// promptly (now possible because the Store methods are all
// ctx-aware — PR #216).
//
// On timeout the handler still emits its own response (the
// downstream Store error path will surface via writeErrorLog
// → 5xx). The wrapper doesn't itself write anything; it only
// adjusts the request's ctx.
func withCtxTimeout(d time.Duration, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		h(w, r.WithContext(ctx))
	}
}

// route is the per-route registry entry. `pattern` is the
// `http.ServeMux` pattern (method + path); `kind` is the
// classification; `handler` is the per-route handler closure
// the Server's `Handler()` builds.
//
// Kept as a method on Server so the handler closures can capture
// the Server pointer; the registry itself is computed inside
// `routeRegistry()` rather than as a package-level var so the
// methods are bound to the right instance for each call (no
// global state, tests can spin up multiple Servers in parallel).
type route struct {
	pattern string
	kind    routeKind
	handler http.HandlerFunc
	// writeDeadline overrides boundedRouteWriteDeadline for this route
	// (zero = the 60 s default). ONLY for bounded routes whose
	// server-side compute can legitimately exceed the default — the
	// deadline clock starts BEFORE the handler runs, so a synchronous
	// whole-library walk or per-variant delete loop would otherwise
	// finish its work server-side and then fail the response write,
	// which the client reads as a transport error and retries (re-running
	// the whole operation). Ignored on streaming routes.
	writeDeadline time.Duration

	// rateClass selects the per-token bucket this route draws from.
	// EVERY entry must set it explicitly: the zero value (rateUnset) is
	// invalid and the classification test refuses it. Unlike `kind`,
	// whose zero value is the safe default, the permissive answer here is
	// the dangerous one — a new route that forgets to choose would
	// silently get no limit, which is the gap this exists to close.
	rateClass rateClass
}

// routeRegistry returns the complete route table for this Server.
// Single source of truth — `Handler()` iterates this; the
// classification test reads it.
//
// **Ordering**: any order is functionally fine (ServeMux indexes
// by pattern), but the registry is grouped by feature area
// (browse / manifest / artwork / upscale / events / pairing) so a
// new route lands next to its siblings.
//
// Adding a new route: append a `route` entry with an EXPLICIT
// `kind`. The boundedRoute / streamingRoute distinction is the
// single decision an author must make per route; the test catches
// missing-classification because every entry needs a kind by
// construction (zero-value `boundedRoute` is the safe-by-default
// path — a streaming author who forgets to set `streamingRoute`
// gets a too-aggressive write deadline AND a test failure if
// they bypass `routeRegistry` entirely).
func (s *Server) routeRegistry() []route {
	return []route{
		// /v1/health is unauthed; everything below is authed.
		// 2 s ctx-timeout: health probe must NEVER block more than
		// ~the iOS UI's "still alive?" poll interval. A wedged
		// CountTracks should surface as 5xx within 2 s rather
		// than backing up the goroutine queue.
		{pattern: "GET /v1/health", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.health)},

		// Browse — short JSON responses except `/v1/read` and
		// `/v1/download`, which stream file bytes.
		// 10 s ctx-timeout: directory enumerations on a 50k-track
		// SMB-mounted library can legitimately take seconds on
		// the cold path; 10 s leaves comfortable headroom while
		// still bounding a hung mount.
		{pattern: "GET /v1/list", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(10*time.Second, s.authed(s.list))},
		{pattern: "GET /v1/stat", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.stat)},
		{pattern: "GET /v1/read", kind: streamingRoute, rateClass: rateNone, handler: s.authed(s.read)},
		{pattern: "GET /v1/download", kind: streamingRoute, rateClass: rateNone, handler: s.authed(s.download)},
		// Direct media's resolver (B1004 PR 3c): where a client fetches a
		// track, a read that draws from no bucket of the bridge's (the
		// signer's own mint limit answers its 429), 404
		// direct_media_not_supported until the resolver is on; its twin
		// answers every other method 405. 10 s ctx-timeout: the signer's whole
		// exchange is bounded at 5 s within it.
		{pattern: "POST /v1/media-url", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(10*time.Second, s.authed(s.mediaURL))},
		{pattern: "/v1/media-url", kind: boundedRoute, rateClass: rateNone, handler: s.mediaURLMethod},

		// Library search. rateWrite is wrong (it reads) and rateNone is
		// wrong too: this is the one route a client calls PER KEYSTROKE,
		// so it gets its own bucket — generous enough that a person
		// typing never trips it, tight enough that a stuck client is
		// bounded. 5 s ctx-timeout: an FTS MATCH on a 50k-track library
		// is milliseconds, so anything near this is a wedged query.
		{pattern: "GET /v1/search", kind: boundedRoute, rateClass: rateSearch, handler: withCtxTimeout(5*time.Second, s.authed(s.rateLimitSearch(s.search)))},

		// Manifest — 50k-track libraries produce 100+ MB streams.
		// Rate-limit middleware wraps authed which wraps the
		// streaming handler.
		{pattern: "GET /v1/manifest", kind: streamingRoute, rateClass: rateManifest, handler: s.authed(s.rateLimitManifest(s.manifestHandler))},

		// Artwork — bounded JPEG payloads (~600 px = ~50-200 KB).
		{pattern: "GET /v1/artwork/{mbid}", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.artwork)},
		{pattern: "GET /v1/artist-image/{mbid}", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.artistImage)},

		// PDF album booklet — streamingRoute, NOT bounded: booklets run
		// 10-64 MB, and over a slow Tailscale DERP relay (~1 MB/s) the
		// bounded 60s write deadline would tear the transfer mid-file.
		// Same classification rationale as /v1/download.
		{pattern: "GET /v1/booklet/{mbid}", kind: streamingRoute, rateClass: rateNone, handler: s.authed(s.booklet)},

		// Custom playlist / smart-mix cover art — operator-uploaded JPEGs
		// (~600 px). 404 when none (iOS falls back to the auto-mosaic).
		{pattern: "GET /v1/smart-playlist-image/{slug}", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.smartMixCover)},
		{pattern: "GET /v1/playlist-image/{id}", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.playlistCover)},

		// Waveform — tiny binary peak-envelope sidecar (~1-25 KB).
		// boundedRoute: it's a small file, no streaming exemption
		// needed. /v1/analysis/stats is a cheap stats snapshot for
		// operators / third-party tooling (no iOS consumer) —
		// 2 s ctx-timeout like /v1/upscale/stats so a wedged
		// CountAnalysis query surfaces as 5xx fast instead of
		// backing up the goroutine queue under repeated polling.
		{pattern: "GET /v1/waveform", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.waveform)},
		// The spectrum is ~84 bytes — boundedRoute like its waveform
		// sibling, never a streamingRoute.
		{pattern: "GET /v1/spectrum", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.spectrum)},
		// A lyrics document is ≤ 512 KiB JSON — bounded like its siblings.
		{pattern: "GET /v1/lyrics", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.lyrics)},
		{pattern: "GET /v1/analysis/stats", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.analysisStats))},

		// Upscale — small JSON responses on every endpoint
		// (stats / batches / variants — never streams).
		// POST /v1/upscale runs a SYNCHRONOUS filepath.WalkDir over the
		// requested folder before responding — a whole-library enqueue
		// on a big SMB/FUSE-mounted root takes minutes, so it gets the
		// long-op write deadline instead of the 60 s default.
		{pattern: "POST /v1/upscale", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.upscaleRequest)), writeDeadline: upscaleLongOpWriteDeadline},
		// 2 s ctx-timeout: /v1/upscale/stats is a cheap stats
		// snapshot for operators / third-party tooling (the iOS
		// management section that polled it at 5 s was removed
		// with operator-driven upscaling; zero iOS consumers
		// today). The bound stands on its own: a wedged
		// CountVariants query backs up at scary rates under any
		// repeated polling. Surface as 5xx within 2 s instead.
		{pattern: "GET /v1/upscale/stats", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.upscaleStats))},
		// Diagnostics summary — atomic-counter + sliding-window
		// reads only; no SQLite queries, no subprocess spawns, no
		// disk-blocking work. 2 s ctx-timeout matches the other
		// fast-query routes; the handler returns in <1 ms in
		// steady state.
		{pattern: "GET /v1/diagnostics", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.diagnostics))},
		{pattern: "POST /v1/upscale/batch", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.upscaleBatchSubmit))},
		{pattern: "GET /v1/upscale/batches", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.upscaleBatchList)},
		{pattern: "DELETE /v1/upscale/batches/{id}", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.upscaleBatchCancel))},
		// The ?confirm=true all-variants shape deletes one fsync'd
		// row + file per variant — tens of thousands of cached
		// variants exceed the 60 s default, so long-op deadline.
		{pattern: "DELETE /v1/upscale/variants", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.upscaleDelete)), writeDeadline: upscaleLongOpWriteDeadline},

		// DLNA renderer discovery — bounded JSON snapshot of the
		// SSDP-discovered MediaRenderer cache. 2 s ctx-timeout
		// matches the other fast-query routes; the handler is a
		// single cache-snapshot RLock + JSON marshal, returns in
		// <1 ms in steady state.
		{pattern: "GET /v1/renderers", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.renderers))},
		// Local outputs — the box this bridge runs on, as an MPD output.
		// A cold call dials MPD, greets the advertised addresses and
		// samples path rules, so the deadline is the long-op one rather
		// than the 2s of a cache snapshot. The flag in /v1/health is
		// what a client gates on; the route 404s when it is off.
		{pattern: "GET /v1/outputs", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(15*time.Second, s.authed(s.outputs))},
		// The live reading of one output's DAC. A miss of the reading's
		// 500 ms cache dials MPD at most once and gives every /proc read
		// and MPD command its own deadline, the whole under a few seconds;
		// the route's 10 s is a ceiling the reading never reaches.
		{pattern: "GET /v1/outputs/{id}/reading", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(10*time.Second, s.authed(s.outputReading))},
		// The write of the bridge's player's DAC's DSD choice (B728 B9 PR 3):
		// a small body, one write of the player's DSD state at a time, made
		// only while the player is stopped. Its budget bounds the waits for
		// the writes' turn, the box's reading and a probe; the state's write,
		// once begun, is not interrupted, and the handler answers every way
		// out, the budget's end included.
		{pattern: "PUT /v1/outputs/{id}/dsd", kind: boundedRoute, rateClass: rateWrite, handler: withCtxTimeout(s.dsdChoiceBudget(), s.authed(s.rateLimitWrite(s.putOutputDSD)))},

		// Playlists — user-wide backup safe (any paired device can
		// list / restore / update / delete). Small JSON on list /
		// delete; PUT carries a (capped) playlist body. All bounded.
		{pattern: "GET /v1/playlists", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.listPlaylists)},
		{pattern: "GET /v1/playlists/{id}", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.getPlaylist)},
		{pattern: "PUT /v1/playlists/{id}", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.putPlaylist))},
		{pattern: "DELETE /v1/playlists/{id}", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.deletePlaylist))},

		// Favorites — user-wide singleton backup document (any paired
		// device reads/replaces the whole set; LWW-guarded). Small JSON
		// on GET; PUT carries a (capped) document body. Both bounded.
		{pattern: "GET /v1/favorites", kind: boundedRoute, rateClass: rateNone, handler: s.authed(s.getFavorites)},
		{pattern: "PUT /v1/favorites", kind: boundedRoute, rateClass: rateWrite, handler: s.authed(s.rateLimitWrite(s.putFavorites))},

		// Playback telemetry — bulk insert from the iOS offline queue,
		// plus the cursor-paged all-devices read feed (user-wide
		// listening history; 2 s ctx-timeout matches the other
		// fast-query routes).
		{pattern: "POST /v1/history/batch", kind: boundedRoute, rateClass: rateWrite, handler: withCtxTimeout(10*time.Second, s.authed(s.rateLimitWrite(s.historyBatch)))},
		{pattern: "GET /v1/history", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.historyList))},

		// Atlas rich-tier metadata (Phase 2) — the iOS app (holding the Atlas
		// credential) ferries bios / descriptions / genres in via POST; the
		// bridge caches them + serves them back to all the user's devices.
		// Small JSON, single-row DB ops. 2 s ctx-timeout on the reads matches
		// the other fast-query routes; 10 s on the ingest's couple of UPSERTs.
		{pattern: "GET /v1/atlas-meta/release/{mbid}", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.atlasMetaRelease))},
		{pattern: "GET /v1/atlas-meta/artist/{mbid}", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(2*time.Second, s.authed(s.atlasMetaArtist))},
		{pattern: "POST /v1/atlas-ingest", kind: boundedRoute, rateClass: rateWrite, handler: withCtxTimeout(10*time.Second, s.authed(s.rateLimitWrite(s.atlasIngest)))},
		// Phase-H bulk-harvest credential handoff from the iOS app — a single
		// small atomic file write.
		{pattern: "POST /v1/atlas-harvest/credential", kind: boundedRoute, rateClass: rateWrite, handler: withCtxTimeout(5*time.Second, s.authed(s.rateLimitWrite(s.atlasHarvestCredential)))},
		{pattern: "DELETE /v1/atlas-harvest/credential", kind: boundedRoute, rateClass: rateWrite, handler: withCtxTimeout(5*time.Second, s.authed(s.rateLimitWrite(s.atlasHarvestCredentialDelete)))},

		// Server-generated smart playlists — a single fast cache read
		// (bounded; generation is background/admin, never in-request).
		{pattern: "GET /v1/smart-playlists", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(10*time.Second, s.authed(s.smartPlaylists))},
		// Playlist files the scanner read from the library (backlog B431),
		// a page at a time (B442). Bounded: one page holds what fits
		// manifest.PlaylistFilePageBudget (8 MiB, gzip'd on the wire), or
		// one file the per-file caps bound. 10 s ctx-timeout: a page's
		// members resolve against the track rows on each request, a few
		// indexed lookups per playlist; anything near it is a wedged store,
		// and it answers 500.
		{pattern: "GET /v1/playlist-files", kind: boundedRoute, rateClass: rateNone, handler: withCtxTimeout(10*time.Second, s.authed(s.playlistFiles))},

		// SSE — long-lived per-connection write stream; MUST opt
		// out of the per-route write deadline.
		{pattern: "GET /v1/events", kind: streamingRoute, rateClass: rateNone, handler: s.authed(s.events)},
		{pattern: "GET /v1/pairing/{requestID}/events", kind: streamingRoute, rateClass: rateNone, handler: s.pairingEvents},

		// Pairing — small JSON / 204 responses (unauthed by
		// design; pollSecret + cert pin are the trust anchors).
		{pattern: "POST /v1/pairing/requests", kind: boundedRoute, rateClass: rateNone, handler: s.pairingRequest},
		{pattern: "POST /v1/pairing/redeem", kind: boundedRoute, rateClass: rateNone, handler: s.pairingRedeem},
		{pattern: "GET /v1/pairing/{requestID}", kind: boundedRoute, rateClass: rateNone, handler: s.pairingPoll},
		{pattern: "DELETE /v1/pairing/{requestID}", kind: boundedRoute, rateClass: rateNone, handler: s.pairingDelete},

		// Music another bridge sends (uploads.go). A token that can only add
		// music, never a paired device's; 404 while upload.receiver is off.
		// The reads are limited too: each may stat a thousand files or count
		// the whole library. A chunk draws from no bucket, because the create
		// that admitted its session did, and a session is thousands of them.
		{pattern: "GET /v1/uploads/capacity", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(bodyless(s.uploadCapacity)))},
		{pattern: "POST /v1/uploads/check", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(s.checkUploads))},
		{pattern: "POST /v1/uploads/sessions", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(s.createUpload))},
		{pattern: "GET /v1/uploads/sessions", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(bodyless(s.listUploads)))},
		{pattern: "GET /v1/uploads/sessions/{sid}", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(bodyless(s.getUpload)))},
		{pattern: "DELETE /v1/uploads/sessions/{sid}", kind: boundedRoute, writeDeadline: uploadsWriteDeadline, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(bodyless(s.abandonUpload)))},
		{pattern: "PUT /v1/uploads/sessions/{sid}/files/{fid}", kind: streamingRoute, rateClass: rateNone, handler: s.uploadAuthed(s.putUploadChunk)},
		{pattern: "POST /v1/uploads/sessions/{sid}/commit", kind: streamingRoute, rateClass: rateWrite, handler: s.uploadAuthed(s.rateLimitWrite(bodyless(s.commitUpload)))},
	}
}
