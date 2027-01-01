package admin

import (
	"errors"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The web player's read surface.
//
// Every response is a slice of ONE cached catalog snapshot (catalog.go),
// so two panels on the same screen can never disagree about the
// library. Filters and sorts narrow that snapshot here in the handler
// and never enter the cache key.
//
// DTOs are admin-local by the wire-type discipline: nothing in
// internal/librarycat or internal/manifest is encoded directly, so a
// future field added to a domain type can't silently reach a client.

// playerIDPattern validates a catalog id before any lookup. The ids are
// librarycat.HashID output — 16 lowercase hex — so the alphabet is
// bounded and a path separator cannot survive it. Same discipline as
// the artwork routes, applied here even though these ids only ever
// index a map, because "only ever" is a property that changes.
var playerIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

const (
	playerDefaultLimit = 60
	playerMaxLimit     = 200

	// playerTimeLayout is the snapshot timestamp format every player
	// response echoes. A named layout rather than five copies of the
	// same magic string: a list's restored place compares the
	// snapshotAt it was measured on with its answer's to notice a
	// rebuild (views.js), so the format is a contract between the two,
	// not incidental formatting.
	playerTimeLayout = "2006-01-02T15:04:05Z"
)

// snapshotStamp renders a catalog build time for the wire.
func snapshotStamp(t time.Time) string { return t.UTC().Format(playerTimeLayout) }

type playerPageMeta struct {
	Total      int    `json:"total"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
	SnapshotAt string `json:"snapshotAt"`

	// Rail and Buckets are the jump index for the CURRENT filter and
	// sort, emitted on the FIRST page only — the same first-page-only
	// convention Folders/Total already use, and for the same reason: it
	// describes the whole result set, so repeating it on every page is
	// pure wire cost.
	//
	// Rail is the kind of index the buckets are, which the client draws
	// them by (B1021): "letters" (# and A–Z), "years" (one a year, "?"
	// for the rest) or "dates" (Recently Added's periods: "this-month",
	// "this-year", each earlier year, "?"). Both are omitted where the
	// ordering has no index (a genre list ordered by track count) or the
	// list is empty, which is also how the client knows not to draw a
	// rail.
	Rail    string            `json:"rail,omitempty"`
	Buckets []playerBucketDTO `json:"buckets,omitempty"`
}

// index sets the page's jump index and its kind, neither for an empty one.
func (m *playerPageMeta) index(kind string, buckets []playerBucketDTO) {
	if len(buckets) > 0 {
		m.Rail, m.Buckets = kind, buckets
	}
}

// playerBucketDTO is one entry of the jump index: where its key starts
// in the filtered+sorted list, and how many entries it holds.
//
// Offset is an index into that list, so the client jumps by re-fetching
// at that offset rather than scrolling — which is the only thing that
// works when the target is past the pages loaded so far.
type playerBucketDTO struct {
	Key    string `json:"key"`
	Offset int    `json:"offset"`
	Count  int    `json:"count"`
}

// buildBuckets walks an already-sorted list and records where each
// key starts. Runs only for the first page, so it is O(n) once per
// filter change rather than per page.
//
// letterAt returns the bucket for one entry; a caller that sorts by a
// different key passes a different letterAt, which is why this takes a
// function instead of reading a Bucket field. A key that comes back
// after another makes a second bucket. Each caller's keys follow its
// sort, so every key is one run but the letters' #: a name that starts
// with a digit sorts before A, and one such as Łukaszewski after Z.
func buildBuckets(n int, letterAt func(i int) string) []playerBucketDTO {
	if n == 0 {
		return nil
	}
	out := make([]playerBucketDTO, 0, 27)
	for i := 0; i < n; i++ {
		k := letterAt(i)
		if len(out) > 0 && out[len(out)-1].Key == k {
			out[len(out)-1].Count++
			continue
		}
		out = append(out, playerBucketDTO{Key: k, Offset: i, Count: 1})
	}
	return out
}

type playerAlbumDTO struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	AlbumArtist string  `json:"albumArtist"`
	ArtistID    string  `json:"artistId"`
	Year        int     `json:"year,omitempty"`
	TrackCount  int     `json:"trackCount"`
	DiscCount   int     `json:"discCount,omitempty"`
	Duration    float64 `json:"duration,omitempty"`
	SizeBytes   int64   `json:"sizeBytes,omitempty"`

	Quality   string   `json:"quality"`
	Qualities []string `json:"qualities,omitempty"`
	RateHz    int      `json:"rateHz,omitempty"`
	Bits      int      `json:"bits,omitempty"`

	ArtworkMBID    string `json:"artworkMBID,omitempty"`
	ArtworkVersion string `json:"artworkVersion,omitempty"`
	FolderPath     string `json:"folderPath,omitempty"`

	AddedAt int64 `json:"addedAt,omitempty"`

	Routed       bool  `json:"routed,omitempty"`
	RoutedOnline *bool `json:"routedOnline,omitempty"`

	// Variants is the grid's per-album coverage badge, read O(1) from a
	// precomputed snapshot. Absent when the snapshot could not be built
	// — the tile then renders without a badge rather than with a wrong
	// one.
	Variants *albumCoverage `json:"variants,omitempty"`

	// Favorite marks the album an album's own page is about (heartMarks).
	// A grid says nothing of it: its tiles have no heart.
	Favorite bool `json:"favorite,omitempty"`
}

type playerAlbumsResponse struct {
	playerPageMeta
	Albums []playerAlbumDTO `json:"albums"`
}

type playerArtistDTO struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Bucket     string `json:"bucket"`
	TrackCount int    `json:"trackCount"`
	AlbumCount int    `json:"albumCount"`
	ArtistMBID string `json:"artistMBID,omitempty"`

	// HasImage says a cached portrait exists, so the client can ask for
	// one instead of firing a request per artist and eating a 404 for
	// everyone without one. Sourced from a single ReadDir, not a stat
	// per row.
	HasImage bool `json:"hasImage,omitempty"`
	// ImageVersion is the portrait's content token. Present only when
	// HasImage; the client appends it as `v=` so the response can be
	// served immutable instead of revalidating on every visit. Absent
	// (a portrait whose Info() could not be read) falls back to the
	// short max-age, which is the pre-2026-08-30 behaviour.
	ImageVersion string `json:"imageVersion,omitempty"`
	// ArtworkMBID/ArtworkVersion are the artist's TOP album's cover —
	// the fallback tile when there is no portrait, which most artists in
	// a real library are.
	//
	// The cover REF travels rather than the album id so the client can
	// reuse coverURL() unchanged (same field names as playerAlbumDTO)
	// and inherit its content-key caching. Sending an id instead would
	// have needed a new id-addressed cover endpoint for no gain.
	ArtworkMBID    string `json:"artworkMBID,omitempty"`
	ArtworkVersion string `json:"artworkVersion,omitempty"`
}

type playerArtistsResponse struct {
	playerPageMeta
	Artists []playerArtistDTO `json:"artists"`
}

type playerAxisDTO struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Bucket       string `json:"bucket"`
	TrackCount   int    `json:"trackCount"`
	AlbumCount   int    `json:"albumCount"`
	CoverAlbumID string `json:"coverAlbumId,omitempty"`
}

type playerAxisResponse struct {
	playerPageMeta
	Entries []playerAxisDTO `json:"entries"`
}

type playerStatsDTO struct {
	Tracks       int `json:"tracks"`
	Albums       int `json:"albums"`
	Artists      int `json:"artists"`
	Genres       int `json:"genres"`
	Composers    int `json:"composers"`
	RoutedTracks int `json:"routedTracks"`
}

func albumDTO(a librarycat.Album, online func(string) *bool) playerAlbumDTO {
	d := playerAlbumDTO{
		ID: a.ID, Title: a.Title, AlbumArtist: a.AlbumArtist, ArtistID: a.ArtistID,
		Year: a.Year, TrackCount: a.TrackCount, DiscCount: a.DiscCount,
		Duration: a.Duration, SizeBytes: a.SizeBytes,
		Quality: a.Quality.String(), RateHz: a.RateHz, Bits: a.Bits,
		ArtworkMBID: a.ArtworkMBID, ArtworkVersion: a.ArtworkVersion,
		FolderPath: a.FolderPath, AddedAt: a.AddedAt, Routed: a.Routed,
	}
	// Only send the mask when it is genuinely mixed — a single-value
	// list on every tile is noise the UI would have to filter anyway.
	if buckets := a.QualityMask.Buckets(); len(buckets) > 1 {
		d.Qualities = make([]string, len(buckets))
		for i, b := range buckets {
			d.Qualities[i] = b.String()
		}
	}
	if a.Routed && online != nil && len(a.RoutedUDNs) > 0 {
		d.RoutedOnline = online(a.RoutedUDNs[0])
	}
	return d
}

// routedOnline reports upstream reachability for a ROUTING KEY, or nil
// when the answer is unknown. nil is NOT false: a player that greyed
// out every routed album because it couldn't ask would be worse than
// one that lets the user try.
//
// The argument is Album.RoutedUDNs[0], which despite the field's name
// is `upnp_track_routing.server_udn` — the ingest's StableServerKey,
// not the device UDN the SSDP cache is keyed on (see admin.UPnPSource).
// This used to hand that key straight to UPnPHostOnline, which is an
// exact map lookup on the raw UDN, so it answered "offline" for any
// upstream whose device reports a non-lowercase UDN and for every
// manually-configured one, whose key is "manual:<hash>" and can never
// match. UPnPSources resolves liveness on the side that holds both
// spellings; UPnPHostOnline remains the fallback for a bridge wired
// without it, where the old approximation is still better than nil.
func (s *Server) routedOnline(routingKey string) *bool {
	if byKey := s.sourceOnlineByKey(); byKey != nil {
		if v, ok := byKey[routingKey]; ok {
			return &v
		}
		// A key with no configured upstream is an orphan awaiting the
		// next reap. Unknown, not offline — its tracks may well still
		// play, since the routing row still carries a res URL.
		return nil
	}
	if s.deps.UPnPHostOnline == nil {
		return nil
	}
	v := s.deps.UPnPHostOnline(routingKey)
	return &v
}

func (s *Server) playerCatalog(w http.ResponseWriter, r *http.Request) (*librarycat.Catalog, bool) {
	cat, err := s.libraryCatalog(r.Context())
	if err != nil {
		if errors.Is(err, errCatalogTooLarge) {
			writeError(w, http.StatusServiceUnavailable, "catalog_too_large",
				"this library is too large for the in-memory catalog the player uses")
			return nil, false
		}
		if r.Context().Err() == nil { // a reader who left is no fault
			logger.Error("build library catalog", "err", err)
		}
		writeError(w, http.StatusInternalServerError, "internal", "could not build the library catalog")
		return nil, false
	}
	return cat, true
}

func playerPaging(r *http.Request) (offset, limit int, err error) {
	q := r.URL.Query()
	limit = playerDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n <= 0 {
			return 0, 0, errors.New("invalid limit")
		}
		limit = min(n, playerMaxLimit)
	}
	if v := q.Get("offset"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 0 {
			return 0, 0, errors.New("invalid offset")
		}
		offset = n
	}
	return offset, limit, nil
}

// playerNameFilterMax bounds a list's name filter, q, in bytes once trimmed.
const playerNameFilterMax = 256

// nameFilter folds a list's name filter, q, as Catalog.Search folds a query;
// a fold that comes out empty is no filter. A row matches where its own fold
// holds the query's.
func nameFilter(raw string) (string, error) {
	q := strings.TrimSpace(raw)
	if len(q) > playerNameFilterMax {
		return "", errors.New("q is longer than 256 bytes")
	}
	return librarycat.SortKey(q), nil
}

// namedOnly keeps the rows whose fold holds key, in storage of the request's
// own: rows may be the catalog's own slice, which every reader shares.
func namedOnly[T any](rows []T, key string, fold func(T) string) []T {
	if key == "" {
		return rows
	}
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		if strings.Contains(fold(r), key) {
			out = append(out, r)
		}
	}
	return out
}

// pageSlice clamps an offset/limit window onto a length. An offset past
// the end yields an empty page rather than an error — a client racing a
// rebuild that shrank the library should see "no more", not a fault.
func pageSlice(total, offset, limit int) (start, end int) {
	if offset >= total {
		return total, total
	}
	end = offset + limit
	if end > total {
		end = total
	}
	return offset, end
}

// apiPlayerAlbums handles GET /api/player/albums.
func (s *Server) apiPlayerAlbums(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	offset, limit, err := playerPaging(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	q := r.URL.Query()
	zone, err := readerZone(q.Get("tz"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	// The `needs` filter is parsed FIRST, and its predicate — not the
	// parameter — decides whether coverage is required. The player always
	// sends the parameter (renderAlbums defaults it to the literal `all`,
	// and its query builder drops only the empty string), and
	// parseVariantFilter maps `all` to no filter; gating on
	// `q.Get("needs") != ""` therefore read every default grid load as a
	// filtered one and skipped the variant-free shortcut on exactly the
	// libraries it was built for. An invalid token is refused here, before
	// any fold is paid for it.
	wantVariants, err := parseVariantFilter(q.Get("needs"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	// One whole-library read, shared by the filter and the badges, so a
	// tile's numbers cost a map lookup rather than a query.
	//
	// Whether a filter is ACTIVE is passed in because it changes what the
	// snapshot is FOR: the badge reads presence, the filter reads the
	// denominator, and with no variants anywhere only the filter has
	// anything to read. albumCoverageFor skips the build entirely in that
	// case — see the gate there, including why it cannot be inferred from
	// a nil snapshot after the fact.
	cov := s.albumCoverageFor(r, cat, wantVariants != nil)

	idx, err := s.filterAlbums(cat, cov, wantVariants, q)
	if errors.Is(err, errCoverageUnavailable) {
		// The filter reads the denominator and there is no snapshot to
		// read it from — the build failed, or the upscale target could
		// not be resolved. Dropping the filter would answer with the
		// UNFILTERED library under a plausible total: a wrong answer
		// shaped like a right one. Refusing the view is the honest reply,
		// and the badge-only grid (no `needs`) still serves.
		writeError(w, http.StatusServiceUnavailable, "coverage_unavailable",
			"the variant coverage this filter reads could not be built; try again")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sortAlbumIndices(cat, idx, q.Get("sort"))

	start, end := pageSlice(len(idx), offset, limit)
	out := make([]playerAlbumDTO, 0, end-start)
	for _, i := range idx[start:end] {
		dto := albumDTO(cat.Albums[i], s.routedOnline)
		if c, ok := cov[cat.Albums[i].ID]; ok {
			dto.Variants = &c
		}
		out = append(out, dto)
	}
	meta := playerPageMeta{Total: len(idx), Offset: start, Limit: limit,
		SnapshotAt: snapshotStamp(cat.BuiltAt)}
	if start == 0 {
		meta.index(albumRail(cat, idx, q.Get("sort"), s.now(), zone))
	}
	writeJSON(w, http.StatusOK, playerAlbumsResponse{playerPageMeta: meta, Albums: out})
}

// readerZone is the reader's calendar for Recently Added's periods: tz, the
// minutes JavaScript's getTimezoneOffset gives (positive WEST of UTC, so
// UTC+2 is -120), a whole number within 14 hours; absent, UTC.
func readerZone(tz string) (*time.Location, error) {
	if tz == "" {
		return time.UTC, nil
	}
	m, err := strconv.Atoi(tz)
	if err != nil || m < -840 || m > 840 {
		return nil, errors.New("invalid tz: whole minutes west of UTC, within 840")
	}
	return time.FixedZone("", -m*60), nil
}

// albumRail is the jump index for a sorted album window, keyed as its sort
// orders the rows, so each key is one run, and the kind it is: letters by
// title or by artist; years under Year, one a year from 1000 to 9999 and "?"
// for the rest, which the sort sinks with the undated (yearSortValue); and
// dates under Recently Added: "this-month" from the first instant of the
// reader's month in zone (a future album with it), "this-year" from the
// year's, each earlier year's in that zone, and "?" for an album never
// indexed (B1021).
//
// The letter depends on the SORT, not on the row: Album.Bucket is
// derived from SortArtist (librarycat), which is right under an artist
// sort and wrong under a title sort — "Abbey Road" by The Beatles files
// under B by artist and A by title.
func albumRail(cat *librarycat.Catalog, idx []int, mode string, now time.Time, zone *time.Location) (string, []playerBucketDTO) {
	at := func(i int) librarycat.Album { return cat.Albums[idx[i]] }
	kind, keyAt := "letters", func(i int) string { return at(i).Bucket }
	switch mode {
	case "title":
		keyAt = func(i int) string { return librarycat.BucketOf(at(i).SortTitle) }
	case "year":
		kind, keyAt = "years", func(i int) string {
			if y := yearSortValue(at(i).Year); y != 0 {
				return strconv.Itoa(y)
			}
			return "?"
		}
	case "", "recent":
		local := now.In(zone)
		month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
		year := time.Date(local.Year(), time.January, 1, 0, 0, 0, 0, zone)
		kind, keyAt = "dates", func(i int) string {
			if at(i).AddedAt <= 0 {
				return "?"
			}
			switch t := time.Unix(0, at(i).AddedAt).In(zone); {
			case !t.Before(month):
				return "this-month"
			case !t.Before(year):
				return "this-year"
			default:
				return strconv.Itoa(t.Year())
			}
		}
	}
	return kind, buildBuckets(len(idx), keyAt)
}

// yearSortValue is the year the Year sort and its rail file an album by: its
// tag from 1000 to 9999, else 0, which sorts with the undated, last, as the
// phone's yearSortValue does; 12345 led the sort and 74 sorted below 1001
// while the rail's "?" took both, a key in two runs.
func yearSortValue(y int) int {
	if y < 1000 || y > 9999 {
		return 0
	}
	return y
}

// errCoverageUnavailable is filterAlbums' answer to an active variant
// filter with no coverage snapshot to read. The handler maps it to 503;
// it is deliberately NOT a "drop the filter" — see the comment at the
// predicate below.
var errCoverageUnavailable = errors.New("variant coverage unavailable")

// filterAlbums narrows the snapshot to the indices matching the query.
// Returns a fresh slice every call — the catalog's own ordering must
// never be mutated, since it is shared by every concurrent reader.
//
// The variant predicate arrives already parsed because the caller needs
// it BEFORE the coverage snapshot exists: whether one is built at all
// depends on it (see apiPlayerAlbums).
func (s *Server) filterAlbums(cat *librarycat.Catalog, cov map[string]albumCoverage,
	wantVariants func(albumCoverage) bool, q map[string][]string) ([]int, error) {
	get := func(k string) string {
		if v, ok := q[k]; ok && len(v) > 0 {
			return v[0]
		}
		return ""
	}
	// The name filter narrows the list, before its sort, its buckets and its
	// pages, so every one of them describes the filtered set.
	name, err := nameFilter(get("q"))
	if err != nil {
		return nil, err
	}

	allow, err := axisAllowSet(cat, get)
	if err != nil {
		return nil, err
	}
	// The source filter intersects with the axis filters rather than
	// replacing them, so "this genre, on that upstream" is a reachable
	// view — and so following a genre link while scoped to one source
	// stays scoped instead of silently widening back to the library.
	sourceID, err := parseSourceFilter(get("source"))
	if err != nil {
		return nil, err
	}
	if src := sourceAlbumSet(cat, sourceID); src != nil {
		allow = intersectAlbumSets(allow, src)
	}
	if allow != nil && len(allow) == 0 {
		// A filter naming something that isn't there yields an EMPTY
		// result, not an error: the id may simply have aged out of a
		// rebuilt snapshot.
		return []int{}, nil
	}

	wantQuality, err := parseQualityFilter(get("quality"))
	if err != nil {
		return nil, err
	}
	// The variant filter needs whole-library coverage, and it is the
	// reason that snapshot exists: filtering a PAGE would draw page 1 of
	// the filtered list from page 1 of the unfiltered one and report a
	// total for the wrong set. With no snapshot there are two wrong
	// answers and no right one — dropping the filter serves the whole
	// library as though it were the filtered set (which is what this
	// function did, under a comment that called it the safe direction),
	// and applying it to a nil map reads a zero coverage for every album
	// and serves nothing. Neither is what was asked; refuse instead.
	if wantVariants != nil && cov == nil {
		return nil, errCoverageUnavailable
	}

	idx := make([]int, 0, len(cat.Albums))
	for i, a := range cat.Albums {
		if allow != nil {
			if _, in := allow[a.ID]; !in {
				continue
			}
		}
		if wantQuality != nil && !wantQuality(a) {
			continue
		}
		if wantVariants != nil && !wantVariants(cov[a.ID]) {
			continue
		}
		// An album matches on its title or its album artist, as Search does.
		if name != "" && !strings.Contains(a.SortTitle, name) && !strings.Contains(a.SortArtist, name) {
			continue
		}
		idx = append(idx, i)
	}
	return idx, nil
}

// intersectAlbumSets narrows an allow-set by another, treating a nil
// left side as "nothing narrowed yet" rather than as the empty set —
// the same nil-vs-empty distinction axisAllowSet documents, which is
// what keeps a lone source filter from reading as "no results".
func intersectAlbumSets(allow, next map[string]struct{}) map[string]struct{} {
	if allow == nil {
		return next
	}
	out := make(map[string]struct{}, len(allow))
	for id := range allow {
		if _, in := next[id]; in {
			out[id] = struct{}{}
		}
	}
	return out
}

// axisAllowSet intersects the artist / genre / composer filters into one
// allowed-album set, or nil when none of them is present.
//
// A present filter naming an id the snapshot no longer has yields an
// EMPTY (non-nil) set rather than an error — the caller reads that as
// "no results", which is what an aged-out id should mean. nil and empty
// are therefore different answers here and the caller distinguishes
// them.
func axisAllowSet(cat *librarycat.Catalog, get func(string) string) (map[string]struct{}, error) {
	var allow map[string]struct{}
	for _, spec := range []struct {
		id   string
		load func(string) ([]string, bool)
	}{
		{get("artist"), func(id string) ([]string, bool) {
			a, ok := cat.ArtistByID(id)
			return a.AlbumIDs, ok
		}},
		{get("genre"), func(id string) ([]string, bool) {
			e, ok := cat.GenreByID(id)
			return e.AlbumIDs, ok
		}},
		{get("composer"), func(id string) ([]string, bool) {
			e, ok := cat.ComposerByID(id)
			return e.AlbumIDs, ok
		}},
	} {
		if spec.id == "" {
			continue
		}
		if !playerIDPattern.MatchString(spec.id) {
			return nil, errors.New("invalid id")
		}
		ids, ok := spec.load(spec.id)
		if !ok {
			return map[string]struct{}{}, nil
		}
		next := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if allow == nil {
				next[id] = struct{}{}
				continue
			}
			if _, in := allow[id]; in {
				next[id] = struct{}{}
			}
		}
		allow = next
	}
	return allow, nil
}

// parseVariantFilter maps the `needs` token to a predicate over an
// album's coverage.
//
// "Needs" is deliberately measured against the ELIGIBLE denominator,
// not the track count: an album of CD-quality tracks does not "need
// CarPlay copies", it is already at that target, and listing it under a
// filter called "needs CarPlay" would send an operator to generate
// nothing. Same reasoning as the coverage bars.
func parseVariantFilter(v string) (func(albumCoverage) bool, error) {
	switch v {
	case "", "all":
		return nil, nil
	case "upscale":
		return func(c albumCoverage) bool { return c.Upscale.Covered < c.Upscale.Eligible }, nil
	case "optimize":
		return func(c albumCoverage) bool { return c.Optimize.Covered < c.Optimize.Eligible }, nil
	case "stale":
		return func(c albumCoverage) bool { return c.Upscale.Stale > 0 || c.Optimize.Stale > 0 }, nil
	default:
		return nil, errors.New("invalid needs filter")
	}
}

// parseQualityFilter maps the query token to a predicate. "" and "all"
// mean no filter. "dsd" is the bridge-only any-DSD value that makes the
// rate-less DSD rows selectable; the seven others mirror iOS exactly.
// "anyPCM", the app's raw value, is an album with a track of known PCM
// (Album.AnyPCM): it overlaps "dsd" on a mixed album and is not its
// complement, since an album whose tracks name no codec and carry no DSD
// flag is under neither.
func parseQualityFilter(v string) (func(librarycat.Album) bool, error) {
	switch v {
	case "", "all":
		return nil, nil
	case "dsd":
		return func(a librarycat.Album) bool {
			for _, b := range a.QualityMask.Buckets() {
				if b.IsDSD() {
					return true
				}
			}
			return false
		}, nil
	case "anyPCM":
		return func(a librarycat.Album) bool { return a.AnyPCM }, nil
	}
	for b := librarycat.QualityUnknown; b <= librarycat.QualityDSDUnknownRate; b++ {
		if b.String() == v {
			want := b
			// Match on the MASK, not the dominant bucket: a mostly-FLAC
			// album with three DSD tracks should appear under DSD too,
			// or those tracks are unreachable by filter.
			return func(a librarycat.Album) bool { return a.QualityMask.Has(want) }, nil
		}
	}
	return nil, errors.New("unknown quality filter")
}

// sortAlbumIndices orders in place. Every comparator ends in a total
// tie-break on ID so a page boundary can't duplicate or drop a row.
func sortAlbumIndices(cat *librarycat.Catalog, idx []int, mode string) {
	al := cat.Albums
	switch mode {
	case "", "recent":
		// AddedAt is MIN(indexed_at) over the album's tracks — see
		// librarycat.Album. It is "recently indexed", not a true
		// first-seen date: the store keeps first_indexed_at, a set-once
		// added date, but the catalog does not read it
		// (manifest/catalog_refs.go), and ordering by it changes the sort
		// and the catalog's projection, an item of its own; so an album
		// whose every track was re-indexed (a tag edit) sorts, and its
		// rail files it, as this month's.
		sort.SliceStable(idx, func(i, j int) bool {
			x, y := al[idx[i]], al[idx[j]]
			if x.AddedAt != y.AddedAt {
				return x.AddedAt > y.AddedAt
			}
			return x.ID < y.ID
		})
	case "title":
		sort.SliceStable(idx, func(i, j int) bool {
			x, y := al[idx[i]], al[idx[j]]
			if c := strings.Compare(x.SortTitle, y.SortTitle); c != 0 {
				return c < 0
			}
			return x.ID < y.ID
		})
	case "year":
		sort.SliceStable(idx, func(i, j int) bool {
			x, y := al[idx[i]], al[idx[j]]
			if a, b := yearSortValue(x.Year), yearSortValue(y.Year); a != b {
				// Years it cannot place (0, or outside 1000-9999) sort
				// last under a year sort rather than leading it, which
				// is what a listener expects.
				if a == 0 || b == 0 {
					return b == 0
				}
				return a > b
			}
			return x.ID < y.ID
		})
	default: // "artist" — the catalog's own canonical order
	}
}

func (s *Server) apiPlayerArtists(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	offset, limit, err := playerPaging(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	artists, err := narrowArtists(cat, r.URL.Query().Get("source"))
	name, nameErr := nameFilter(r.URL.Query().Get("q"))
	if err = errors.Join(err, nameErr); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	artists = namedOnly(artists, name, func(a librarycat.Artist) string { return a.SortName })
	start, end := pageSlice(len(artists), offset, limit)
	// One ReadDir for the whole page, not one stat per artist.
	withImages := s.cachedArtistImages()
	out := make([]playerArtistDTO, 0, end-start)
	for _, a := range artists[start:end] {
		d := playerArtistDTO{
			ID: a.ID, Name: a.Name, Bucket: a.Bucket,
			TrackCount: a.TrackCount, AlbumCount: a.AlbumCount, ArtistMBID: a.ArtistMBID,
		}
		if a.ArtistMBID != "" {
			d.ImageVersion, d.HasImage = withImages[strings.ToLower(a.ArtistMBID)]
		}
		// AlbumIDs[0] is the artist's top album by in-group track count
		// (librarycat.rankAlbums), so this is a stable tile.
		if len(a.AlbumIDs) > 0 {
			if top, ok := cat.AlbumByID(a.AlbumIDs[0]); ok {
				d.ArtworkMBID, d.ArtworkVersion = top.ArtworkMBID, top.ArtworkVersion
			}
		}
		out = append(out, d)
	}
	meta := playerPageMeta{Total: len(artists), Offset: start, Limit: limit,
		SnapshotAt: snapshotStamp(cat.BuiltAt)}
	if start == 0 {
		meta.index("letters", buildBuckets(len(artists), func(i int) string { return artists[i].Bucket }))
	}
	writeJSON(w, http.StatusOK, playerArtistsResponse{playerPageMeta: meta, Artists: out})
}

func (s *Server) apiPlayerGenres(w http.ResponseWriter, r *http.Request) {
	s.serveAxis(w, r, false, func(c *librarycat.Catalog) []librarycat.AxisEntry { return c.Genres })
}

func (s *Server) apiPlayerComposers(w http.ResponseWriter, r *http.Request) {
	s.serveAxis(w, r, true, func(c *librarycat.Catalog) []librarycat.AxisEntry { return c.Composers })
}

// serveAxis answers a page of the genres or of the composers.
//
// alphabetical is the order the catalog gives the axis (librarycat.finishAxis):
// composers go by surname, genres by track count, over which a letter rail
// would point at scattered offsets and mislead. The caller says it, because
// the entries can't: a composer such as Łukaszewski sorts after Z and is filed
// under #, which is less than any letter, and counts can happen to fall in
// letter order.
func (s *Server) serveAxis(w http.ResponseWriter, r *http.Request, alphabetical bool,
	pick func(*librarycat.Catalog) []librarycat.AxisEntry) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	offset, limit, err := playerPaging(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	entries, err := narrowAxis(cat, pick(cat), alphabetical, r.URL.Query().Get("source"))
	name, nameErr := nameFilter(r.URL.Query().Get("q"))
	if err = errors.Join(err, nameErr); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	entries = namedOnly(entries, name, func(e librarycat.AxisEntry) string { return e.SortName })
	start, end := pageSlice(len(entries), offset, limit)
	out := make([]playerAxisDTO, 0, end-start)
	for _, e := range entries[start:end] {
		d := playerAxisDTO{ID: e.ID, Name: e.DisplayName, Bucket: e.Bucket,
			TrackCount: e.TrackCount, AlbumCount: len(e.AlbumIDs)}
		if len(e.AlbumIDs) > 0 {
			// AlbumIDs[0] is the group's stable primary tile — see
			// librarycat.rankAlbums.
			d.CoverAlbumID = e.AlbumIDs[0]
		}
		out = append(out, d)
	}
	meta := playerPageMeta{Total: len(entries), Offset: start, Limit: limit,
		SnapshotAt: snapshotStamp(cat.BuiltAt)}
	if start == 0 && alphabetical {
		meta.index("letters", buildBuckets(len(entries), func(i int) string { return entries[i].Bucket }))
	}
	writeJSON(w, http.StatusOK, playerAxisResponse{playerPageMeta: meta, Entries: out})
}

// artistImageSetTTL matches the sox-availability cache: short enough
// that a portrait fetched by the enricher shows up on the next page
// load, long enough that scrolling a large artist grid does not re-read
// the artwork directory per page.
const artistImageSetTTL = 30 * time.Second

// cachedArtistImages returns the set of artist MBIDs with a cached
// portrait, behind a short TTL.
//
// The underlying closure is ONE os.ReadDir over the artwork cache — the
// alternative being one os.Stat per artist, which on a 469-artist
// library is 469 syscalls per page of an infinite scroll. The TTL is
// there because portraits appear asynchronously as the enricher runs,
// so an unbounded cache would leave a freshly-fetched artist looking
// image-less until a restart, while an uncached one re-reads the
// directory on every page.
//
// A read error degrades to "no portraits", never to an error: the
// fallback tile is the artist's top album cover, so a failure here costs
// a nicer image, not a broken grid.
func (s *Server) cachedArtistImages() map[string]string {
	if s.deps.ArtistImages == nil {
		return nil
	}
	now := time.Now()
	s.artistImagesMu.Lock()
	if !s.artistImagesAt.IsZero() && now.Sub(s.artistImagesAt) < artistImageSetTTL {
		v := s.artistImages
		s.artistImagesMu.Unlock()
		return v
	}
	s.artistImagesMu.Unlock()

	// Read UNLOCKED: a cold directory read must not block concurrent
	// page requests behind artistImagesMu.
	files, err := s.deps.ArtistImages()
	if err != nil {
		logger.Warn("artist image set", "err", err)
		files = nil
	}
	s.artistImagesMu.Lock()
	s.artistImages, s.artistImagesAt = files, now
	s.artistImagesMu.Unlock()
	return files
}

func (s *Server) apiPlayerStats(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, playerStatsDTO{
		Tracks: cat.Stats.Tracks, Albums: cat.Stats.Albums, Artists: cat.Stats.Artists,
		Genres: len(cat.Genres), Composers: len(cat.Composers),
		RoutedTracks: cat.Stats.RoutedTracks,
	})
}

// ---- Detail ----

type playerTrackDTO struct {
	Path      string  `json:"path"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist,omitempty"`
	AlbumID   string  `json:"albumId,omitempty"`
	Disc      int     `json:"disc,omitempty"`
	Track     int     `json:"track,omitempty"`
	Duration  float64 `json:"duration,omitempty"`
	SizeBytes int64   `json:"sizeBytes,omitempty"`
	Codec     string  `json:"codec,omitempty"`
	RateHz    int     `json:"rateHz,omitempty"`
	Bits      int     `json:"bits,omitempty"`
	IsDSD     bool    `json:"isDsd,omitempty"`
	Routed    bool    `json:"routed,omitempty"`
	// SourceID names WHICH upstream a routed track came from, so an album
	// spanning two places can say which rows are where. Absent for a
	// filesystem track — the client reads absence as LocalSourceID, which
	// keeps it off every row of a pure-filesystem library.
	SourceID string `json:"sourceId,omitempty"`

	Play playerPlayabilityDTO `json:"play"`

	// Variants are the cached sidecars this track HAS. Distinct from
	// Play.VariantID, which names at most one sidecar the browser
	// should play INSTEAD of the source — these describe what exists,
	// including for a track whose source plays fine.
	Variants []playerVariantDTO `json:"variants,omitempty"`

	// VariantSkip explains why this track can never gain a variant:
	// "dsd_bitstream", "lossy_source", "unknown_format" or "" for no
	// hard block. Shared with the browse rows via fundamentalSkipReason
	// so the two surfaces cannot disagree about what is impossible.
	VariantSkip string `json:"variantSkip,omitempty"`

	// Bridge is how the bridge's own player plays this track (B634,
	// BridgeWayOf): additive, present while the player runs, absent
	// otherwise. converted is to PCM, never bit-exact.
	Bridge *PlayerBridgeWay `json:"bridge,omitempty"`

	// ArtworkMBID and ArtworkVersion are the cover of the album the catalog
	// files the track under, the album page's, under the album DTO's names
	// so coverURL takes the row as it takes an album (B1021). hydrateByPath
	// alone sets them, for the bridge's queue and a handover, and there
	// always: an album with no cover is an empty ArtworkMBID, which the bar
	// in this browser reads as the row's own answer, never the cover of the
	// queue it played before.
	ArtworkMBID    *string `json:"artworkMBID,omitempty"`
	ArtworkVersion string  `json:"artworkVersion,omitempty"`

	// Favorite marks a song that is one (heartMarks). A search hit and a
	// folder's row say it under the same name.
	Favorite bool `json:"favorite,omitempty"`
}

// playerVariantDTO is one cached sidecar as the UI needs it.
//
// Fresh compares the variant's stamped source facts against the
// SCANNER's record of the file, not against a live stat. That is the
// same definition ListAutoOptimizeCandidates uses to decide what needs
// regenerating, it works for routed rows that have no local file to
// stat, and it keeps this consistent with every other number on the
// page — size, codec and geometry all come from the library's record
// too. The playback path deliberately keeps its own live-stat check
// (variantFresh), because there the file is about to be opened anyway.
type playerVariantDTO struct {
	// Kind is "upscale" or "optimize" — the vocabulary the batch and
	// delete endpoints take, not the `upscaled-`/`optimized-` id prefix.
	Kind      string `json:"kind"`
	VariantID string `json:"variantId"`
	RateHz    int    `json:"rateHz,omitempty"`
	Bits      int    `json:"bits,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	Fresh     bool   `json:"fresh"`
}

// playerPlayabilityDTO tells the client what the SERVER knows. The
// browser still decides — canPlayType and a real decode attempt are the
// only authorities on whether a given engine can play a given file, and
// they disagree across Safari, Chromium and Firefox (notably on ALAC
// and AIFF). So this reports facts, not a verdict:
//
//	Source      what the audio route will announce for the source
//	Kind        a coarse hint: "universal" | "engine-dependent" | "none"
//	VariantID   a FRESH FLAC sidecar to prefer, when one exists
//
// "none" is reserved for DSD, WavPack and Monkey's Audio, where the
// answer really is universal: no browser decodes a 1-bit stream, a .wv or
// an .ape.
type playerPlayabilityDTO struct {
	Kind        string `json:"kind"`
	ContentType string `json:"contentType"`

	VariantID          string `json:"variantId,omitempty"`
	VariantContentType string `json:"variantContentType,omitempty"`
	VariantRateHz      int    `json:"variantRateHz,omitempty"`
	VariantBits        int    `json:"variantBits,omitempty"`

	Downloadable bool `json:"downloadable"`
}

// playerVariantCoverageDTO is one kind's coverage over a scope.
//
// Eligible is the DENOMINATOR — tracks that already have a variant of
// this kind PLUS tracks that could still get one — so a bar reads
// "62 / 62" for an album whose other tracks are natively at the CarPlay
// floor, rather than "62 / 136" against a target that will never move.
// Exempt is the remainder, surfaced as a muted note rather than as
// missing work.
type playerVariantCoverageDTO struct {
	// Covered counts tracks with a FRESH sidecar of the kind, the bar's
	// numerator (backlog B100): what the batch walks skip, so the bar
	// agrees with what a Generate enqueues.
	Covered  int `json:"covered"`
	Eligible int `json:"eligible"`
	Exempt   int `json:"exempt"`
	// Stale counts tracks whose sidecars of the kind no longer match their
	// source, with no fresh one beside them. They are NOT covered: a
	// batch renders them again, as the CLI, the on-demand path and the
	// sweep do. Until B100 they were counted covered, because the batch
	// walks skipped any track with a variant of the kind. Surfaced
	// separately because a copy that exists and will not be served is a
	// fact an operator cannot infer from a short bar, and because its
	// disk is real: covered + stale is what Delete removes.
	Stale int `json:"stale,omitempty"`
}

// playerVariantSummaryDTO is the album/artist-level variant readout.
//
// Enabled and SoxAvailable are separate on purpose: the feature can be
// switched off in config, or switched on with no toolchain to run it.
// A UI that collapses them tells the operator "unavailable" when the
// actionable answer is "install sox". SoxAvailable is Server.soxUsable, the
// sox half of the gate the submit reads (found, and with FLAC when the
// build's formats are known), so the two together close wherever the gate
// does, and the panel says so once, above both kinds.
//
// OptimizeActive says whether the CarPlay kind may be generated. It is not
// the configured `optimizeEnabled` but the predicate POST /api/upscale/batch
// reads for the kind (Server.optimizeActive, which in production is the
// upscale gate and `upscale.optimizeEnabled` together): the panel disables
// "Generate CarPlay" on it, so the button is off exactly where a click
// would be refused. Until 2026-09-28 the summary carried no such field, and
// the button stayed live with upscaling on and the CarPlay switch off. The
// panel names the CarPlay switch as the reason only when nothing above it
// has closed both kinds.
type playerVariantSummaryDTO struct {
	Upscale        playerVariantCoverageDTO `json:"upscale"`
	Optimize       playerVariantCoverageDTO `json:"optimize"`
	SourceBytes    int64                    `json:"sourceBytes"`
	VariantBytes   int64                    `json:"variantBytes"`
	Enabled        bool                     `json:"enabled"`
	SoxAvailable   bool                     `json:"soxAvailable"`
	OptimizeActive bool                     `json:"optimizeActive"`
}

type playerAlbumDetailResponse struct {
	Album        playerAlbumDTO           `json:"album"`
	Tracks       []playerTrackDTO         `json:"tracks"`
	Variants     *playerVariantSummaryDTO `json:"variants,omitempty"`
	Release      *aboutReleaseDTO         `json:"release,omitempty"`
	Artist       *aboutArtistDTO          `json:"artist,omitempty"`
	Booklet      *aboutBookletDTO         `json:"booklet,omitempty"`
	AtlasEnabled bool                     `json:"atlasEnabled"`
	SnapshotAt   string                   `json:"snapshotAt"`
}

type playerArtistDetailResponse struct {
	Artist       playerArtistDTO          `json:"artist"`
	Albums       []playerAlbumDTO         `json:"albums"`
	Variants     *playerVariantSummaryDTO `json:"variants,omitempty"`
	About        *aboutArtistDTO          `json:"about,omitempty"`
	HasImage     bool                     `json:"hasImage"`
	AtlasEnabled bool                     `json:"atlasEnabled"`
	SnapshotAt   string                   `json:"snapshotAt"`
}

func (s *Server) apiPlayerAlbumDetail(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !playerIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid album id")
		return
	}
	album, found := cat.AlbumByID(id)
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no such album")
		return
	}
	tracks, err := s.hydrateTracks(r, cat, album.TrackPaths)
	if err != nil {
		logger.Error("album detail hydrate", "album", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "could not read album tracks")
		return
	}
	cfg := s.deps.CfgHolder.Load()
	resp := playerAlbumDetailResponse{
		Album: albumDTO(album, s.routedOnline), Tracks: tracks,
		Variants:     s.variantSummaryFor(r, album.TrackPaths, album.SizeBytes),
		AtlasEnabled: cfg.Atlas.Enabled,
		SnapshotAt:   snapshotStamp(cat.BuiltAt),
	}
	resp.Album.Favorite = s.hearts(r.Context()).album(id)
	if cfg.Atlas.Enabled {
		resp.Release = s.releaseAbout(r.Context(), album.ReleaseMBID)
	}
	if album.ReleaseMBID != "" && s.deps.Manifest != nil {
		if row, err := s.deps.Manifest.GetBooklet(r.Context(), album.ReleaseMBID); err == nil &&
			row != nil && row.Available {
			// "cached" only when the PDF is actually on disk; the
			// player's booklet button 202s otherwise and the byte
			// route nudges the fetch.
			state := "pending"
			if s.deps.BookletPath != nil {
				if _, statErr := os.Stat(s.deps.BookletPath(album.ReleaseMBID)); statErr == nil {
					state = "cached"
				}
			}
			resp.Booklet = &aboutBookletDTO{MBID: album.ReleaseMBID, State: state}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) apiPlayerArtistDetail(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !playerIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid artist id")
		return
	}
	artist, found := cat.ArtistByID(id)
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no such artist")
		return
	}
	albums := make([]playerAlbumDTO, 0, len(artist.AlbumIDs))
	// Paths and sizes are unioned from the same albums the page lists,
	// so the artist's totals are exactly the sum of what is on screen —
	// no second definition of "this artist's tracks" to drift.
	var (
		paths       []string
		sourceBytes int64
	)
	for _, aid := range artist.AlbumIDs {
		a, ok := cat.AlbumByID(aid)
		if !ok {
			// AlbumIDs and Albums come from the same immutable
			// snapshot, so a miss is a Build contract violation rather
			// than a race. Skipping keeps the page well-formed under
			// any such bug.
			continue
		}
		albums = append(albums, albumDTO(a, s.routedOnline))
		paths = append(paths, a.TrackPaths...)
		sourceBytes += a.SizeBytes
	}
	cfg := s.deps.CfgHolder.Load()
	resp := playerArtistDetailResponse{
		Artist: playerArtistDTO{ID: artist.ID, Name: artist.Name, Bucket: artist.Bucket,
			TrackCount: artist.TrackCount, AlbumCount: artist.AlbumCount,
			ArtistMBID: artist.ArtistMBID},
		Albums:       albums,
		Variants:     s.variantSummaryFor(r, paths, sourceBytes),
		AtlasEnabled: cfg.Atlas.Enabled,
		SnapshotAt:   snapshotStamp(cat.BuiltAt),
	}
	if cfg.Atlas.Enabled {
		resp.About = s.artistAbout(r.Context(), artist.ArtistMBID)
	}
	// The detail view stats the one file directly rather than going
	// through the TTL-cached directory listing: it is a single artist,
	// and a portrait fetched seconds ago should show up here without
	// waiting out the list cache.
	if artist.ArtistMBID != "" && s.deps.ArtistImagePath != nil {
		if fi, err := os.Stat(s.deps.ArtistImagePath(artist.ArtistMBID)); err == nil {
			resp.HasImage = true
			resp.Artist.ImageVersion = manifest.ArtworkFileVersion(fi.ModTime(), fi.Size())
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- Search ----

type playerSearchHitDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Detail         string `json:"detail,omitempty"`
	ArtworkMBID    string `json:"artworkMBID,omitempty"`
	ArtworkVersion string `json:"artworkVersion,omitempty"`
}

// playerSearchTrackDTO is a song the search found: what the search's index says
// of it, and beside that all a list's row says, where the library serves a row
// of it. Where both name one thing, the index's word is the one sent.
type playerSearchTrackDTO struct {
	*playerTrackDTO
	Path     string `json:"path"`
	Title    string `json:"title"`
	Artist   string `json:"artist,omitempty"`
	Album    string `json:"album,omitempty"`
	AlbumID  string `json:"albumId,omitempty"`
	Favorite bool   `json:"favorite,omitempty"`
}

type playerSearchResponse struct {
	Query           string                 `json:"query"`
	Albums          []playerSearchHitDTO   `json:"albums"`
	Artists         []playerSearchHitDTO   `json:"artists"`
	Tracks          []playerSearchTrackDTO `json:"tracks"`
	TracksAvailable bool                   `json:"tracksAvailable"`
}

// apiPlayerSearch is the player's one search surface, and it is
// deliberately two-tier.
//
// Albums and artists come from the CACHED CATALOG — a linear scan over
// a few thousand value structs, matched on the sort key so "beatles"
// finds "The Beatles" and "eric" finds "Éric Serra". Tracks come from
// FTS5, which is the right tool for a full-text match over 25k rows and
// already exists.
//
// The catalog half is answered server-side rather than by shipping the
// whole catalog to the browser and filtering there: on a large library
// that payload is megabytes, and the scan is microseconds either way.
// The client debounces, so the cost is one request per pause in typing.
//
// A bridge whose SQLite lacks FTS5 still gets album and artist results;
// tracksAvailable tells the UI to say so rather than imply the library
// has no matching tracks.
func (s *Server) apiPlayerSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(safeQuery(r).Get("q"))
	resp := playerSearchResponse{
		Query:  q,
		Albums: []playerSearchHitDTO{}, Artists: []playerSearchHitDTO{},
		Tracks: []playerSearchTrackDTO{},
	}
	// Two runes, matching the FTS handler's floor — a one-character
	// query matches most of a library and helps nobody.
	if len([]rune(q)) < 2 {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	limit := 12
	if v := safeQuery(r).Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, 50)
		}
	}

	albums, artists := cat.Search(q, limit)
	for _, h := range albums {
		d := playerSearchHitDTO{ID: h.ID, Name: h.Name, Detail: h.Detail}
		if h.Album != nil {
			d.ArtworkMBID, d.ArtworkVersion = h.Album.ArtworkMBID, h.Album.ArtworkVersion
		}
		resp.Albums = append(resp.Albums, d)
	}
	for _, h := range artists {
		resp.Artists = append(resp.Artists, playerSearchHitDTO{ID: h.ID, Name: h.Name, Detail: h.Detail})
	}

	hits, err := s.deps.Manifest.SearchTracks(r.Context(), q, limit)
	switch {
	case errors.Is(err, manifest.ErrSearchUnavailable):
		// Not an error for this surface: the catalog half still
		// answered. tracksAvailable=false is the UI's cue.
	case err != nil:
		logger.Error("player search: tracks", "err", err)
	default:
		resp.TracksAvailable = true
		resp.Tracks = s.searchedTracks(r, cat, hits)
	}
	writeJSON(w, http.StatusOK, resp)
}

// searchedTracks is the songs the search found, in its order. The library's rows
// are joined by the path, since hydrateTracks leaves out a song it has none for:
// that one, and every one where the rows can't be read, keeps what the index
// says of it.
func (s *Server) searchedTracks(r *http.Request, cat *librarycat.Catalog, hits []manifest.TrackHit) []playerSearchTrackDTO {
	paths := make([]string, len(hits))
	for i, h := range hits {
		paths[i] = h.Path
	}
	rows, err := s.hydrateTracks(r, cat, paths)
	if failure := ctxerr.WithoutCancellation(r.Context(), err); failure != nil {
		logger.Error("player search: the songs' rows", "err", failure)
	}
	byPath := make(map[string]*playerTrackDTO, len(rows))
	for i := range rows {
		byPath[rows[i].Path] = &rows[i]
	}
	hearts := s.hearts(r.Context())
	out := make([]playerSearchTrackDTO, len(hits))
	for i, h := range hits {
		out[i] = playerSearchTrackDTO{
			playerTrackDTO: byPath[h.Path],
			Path:           h.Path, Title: h.Title, Artist: h.Artist, Album: h.Album, Favorite: hearts.song(h.Path),
		}
		out[i].AlbumID, _ = cat.AlbumIDForPath(h.Path)
	}
	return out
}
