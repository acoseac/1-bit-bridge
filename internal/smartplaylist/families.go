package smartplaylist

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/smartplaylist/season"
)

// --- shared item helpers ---

func pathsOf(stats []PlayStat) []string {
	out := make([]string, len(stats))
	for i, s := range stats {
		out[i] = s.Path
	}
	return out
}

// itemsFromPaths hydrates paths into items via the feature map, capped at
// maxItems. A path the map does not hold (a track deleted since its query
// ran) is dropped, as the second guard: the history queries choose among
// served tracks themselves, before their limits.
// Thin wrapper over itemsFromPathsDiverse with the diversity caps disabled
// (0 = no cap) — one implementation, no duplicated hydrate/append loop.
func itemsFromPaths(paths []string, features map[string]TrackFeature, maxItems int) []Item {
	return itemsFromPathsDiverse(paths, features, maxItems, 0, 0)
}

// itemsFromPathsDiverse is itemsFromPaths with per-artist and per-album
// diversity caps: it preserves the input (plays-desc) order but skips a track
// once its artist OR album has already contributed `perArtistCap` /
// `perAlbumCap` items, so one heavily-played artist/album can't flood the mix
// (the "13 Beatles tracks in a row" case). A cap <= 0 disables that axis; an
// empty artist/album key is never capped (so blank-tag tracks aren't all
// collapsed). Pure + testable.
func itemsFromPathsDiverse(paths []string, features map[string]TrackFeature, maxItems, perArtistCap, perAlbumCap int) []Item {
	if maxItems <= 0 {
		return nil
	}
	items := make([]Item, 0, min(len(paths), maxItems))
	artistCounts := map[string]int{}
	albumCounts := map[string]int{}
	for _, p := range paths {
		f, ok := features[p]
		if !ok {
			continue
		}
		aKey := diversityKey(f.Artist)
		alKey := diversityKey(f.Album)
		if perArtistCap > 0 && aKey != "" && artistCounts[aKey] >= perArtistCap {
			continue
		}
		if perAlbumCap > 0 && alKey != "" && albumCounts[alKey] >= perAlbumCap {
			continue
		}
		items = append(items, Item{Position: len(items), Path: p, Title: f.Title, Artist: f.Artist})
		artistCounts[aKey]++
		albumCounts[alKey]++
		if len(items) >= maxItems {
			break
		}
	}
	return items
}

// diversityKey normalizes an artist / album display string for the diversity
// caps so casing / surrounding whitespace variants count as the same act.
func diversityKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func itemsFromFeatures(feats []TrackFeature, maxItems int) []Item {
	if maxItems <= 0 {
		return nil
	}
	items := make([]Item, 0, min(len(feats), maxItems))
	for _, f := range feats {
		items = append(items, Item{Position: len(items), Path: f.Path, Title: f.Title, Artist: f.Artist})
		if len(items) >= maxItems {
			break
		}
	}
	return items
}

// --- listening families ---

func buildHeavyRotation(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	// Diversity-capped so one heavily-played artist/album can't dominate the
	// mix (the play-count floor is applied upstream in the query).
	items := itemsFromPathsDiverse(pathsOf(in.HeavyRotation), in.Features, opts.MaxItems,
		opts.HeavyRotationPerArtistCap, opts.HeavyRotationPerAlbumCap)
	if len(items) < opts.MinHeavyRotation {
		// The caps starved the mix (a pool dominated by a few artists/albums).
		// Fall back to the UNCAPPED list rather than hiding the family — the
		// upstream floor guaranteed the raw pool reached MinHeavyRotation, so a
		// less-diverse mix is better than none, and it preserves the operator's
		// play-count-floor intent (vs degrading the floor). CodeRabbit on #497.
		items = itemsFromPaths(pathsOf(in.HeavyRotation), in.Features, opts.MaxItems)
	}
	if len(items) < opts.MinHeavyRotation {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "heavy-rotation", Kind: KindHeavyRotation,
		Title: "Heavy Rotation", Subtitle: "Your most-played lately",
		Items: items,
	}, true
}

func buildRecentlyPlayed(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	items := itemsFromPaths(pathsOf(in.Recent), in.Features, opts.MaxItems)
	if len(items) < opts.MinRecentlyPlayed {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "recently-played", Kind: KindRecentlyPlayed,
		Title: "Recently Played", Subtitle: "Pick up where you left off",
		Items: items,
	}, true
}

func buildForgotten(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	items := itemsFromPaths(pathsOf(in.Forgotten), in.Features, opts.MaxItems)
	if len(items) < opts.MinForgotten {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "forgotten-favorites", Kind: KindForgottenFavorites,
		Title: "Forgotten Favorites", Subtitle: "Loved before, missing lately",
		Items: items,
	}, true
}

// --- Auto Mix (harmonic) ---

func buildAutoMix(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	if !opts.AnalysisEnabled || len(in.AnalyzedPool) < opts.MinAutoMixPool {
		return GeneratedPlaylist{}, false
	}
	ex := discoveryExclusions(in, opts)
	seq := autoMixSequence(in, opts, ex)
	relaxed := false
	if len(seq) < 5 && len(ex) > 0 {
		seq = autoMixSequence(in, opts, nil)
		relaxed = len(seq) >= 5
	}
	if len(seq) < 5 {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "auto-mix", Kind: KindAutoMix,
		Title: "Auto Mix", Subtitle: "A harmonic flow through your library",
		Items:            itemsFromFeatures(seq, opts.MaxItems),
		ExclusionRelaxed: relaxed,
	}, true
}

func autoMixSequence(in Inputs, opts Options, ex map[string]bool) []TrackFeature {
	pool := filterFeatures(in.AnalyzedPool, ex)
	if len(pool) < opts.MinAutoMixPool {
		return nil
	}
	return sequenceHarmonic(pickHarmonicSeed(in, pool, ex), pool, opts.MaxItems)
}

// pickHarmonicSeed prefers the top heavy-rotation track that has a key (so the
// mix starts from a favourite) and is not excluded; falls back to the first
// track of the pool it was given.
func pickHarmonicSeed(in Inputs, pool []TrackFeature, ex map[string]bool) TrackFeature {
	for _, s := range in.HeavyRotation {
		if ex[s.Path] {
			continue
		}
		if f, ok := in.Features[s.Path]; ok && f.KeyRoot != nil {
			return f
		}
	}
	if len(pool) > 0 {
		return pool[0]
	}
	return TrackFeature{}
}

// --- Time of Day ---

func buildTimeOfDay(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	if len(in.HourBuckets) == 0 {
		return GeneratedPlaylist{}, false
	}
	type pp struct {
		path  string
		plays int
	}
	byHour := map[int][]pp{}
	hourTotal := map[int]int{}
	for _, hb := range in.HourBuckets {
		byHour[hb.Hour] = append(byHour[hb.Hour], pp{hb.Path, hb.Plays})
		hourTotal[hb.Hour] += hb.Plays
	}
	// Gate: the busiest hour must carry enough signal to be meaningful. The
	// API picks the device's local hour at request time; an empty target hour
	// is omitted there.
	busiest := 0
	for _, t := range hourTotal {
		if t > busiest {
			busiest = t
		}
	}
	if busiest < opts.MinTimeOfDayPlays {
		return GeneratedPlaylist{}, false
	}

	// One play is not "what you usually play around this time". The family
	// still turns on from the busiest hour; a thinner hour is left out.
	minHour := opts.MinTimeOfDayHourPlays
	if minHour <= 0 {
		minHour = 2
	}
	hourly := map[int][]Item{}
	for h, lst := range byHour {
		if hourTotal[h] < minHour {
			continue
		}
		sort.SliceStable(lst, func(i, j int) bool {
			if lst[i].plays != lst[j].plays {
				return lst[i].plays > lst[j].plays
			}
			return lst[i].path < lst[j].path // deterministic tie-break
		})
		var items []Item
		for _, e := range lst {
			f, ok := in.Features[e.path]
			if !ok {
				continue
			}
			items = append(items, Item{Position: len(items), Path: e.path, Title: f.Title, Artist: f.Artist})
			if len(items) >= opts.MaxItems {
				break
			}
		}
		if len(items) > 0 {
			hourly[h] = items
		}
	}
	if len(hourly) == 0 {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "time-of-day", Kind: KindTimeOfDay,
		// The API retitles by the device's local window (Morning/Evening/…).
		Title: "For Right Now", Subtitle: "What you usually play around this time",
		HourlyItems: hourly,
	}, true
}

// --- Daily Mix ---

func buildDailyMix(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	var familiar []TrackFeature
	for _, s := range in.Familiar {
		if f, ok := in.Features[s.Path]; ok {
			familiar = append(familiar, f)
		}
	}
	if len(familiar) < opts.MinDailyFamiliar {
		return GeneratedPlaylist{}, false
	}

	// Discovery is analysis-gated for v1 (ranked from the key-bearing pool).
	var discovery []TrackFeature
	if opts.AnalysisEnabled {
		discovery = discoveryCandidates(familiar, in.AnalyzedPool, in.PlayedPaths)
		// The familiar slice stays. Only the discovery slice skips tracks
		// already shown, and tracks sitting on the familiar shelves.
		discovery = filterFeatures(discovery, discoveryExclusions(in, opts))
	}

	target := opts.MaxItems
	// Clamp everything to non-negative before slicing. MaxItems/DailyDiscoveryRatio
	// are sane defaults today, but a future config exposure with a negative MaxItems
	// or an out-of-[0,1] ratio would otherwise drive nDisc or nFam negative and panic
	// familiar[:nFam] / discovery[:nDisc] in this background regeneration pass.
	if target < 0 {
		target = 0
	}
	nDisc := int(math.Round(float64(target) * opts.DailyDiscoveryRatio))
	if nDisc < 0 {
		nDisc = 0
	} else if nDisc > target {
		nDisc = target
	}
	if nDisc > len(discovery) {
		nDisc = len(discovery)
	}
	nFam := target - nDisc
	if nFam > len(familiar) {
		nFam = len(familiar)
	}
	merged := interleave(familiar[:nFam], discovery[:nDisc])
	// Every sibling family ends with a `len(items) < min` drop; Daily Mix only
	// carries the PRE-build MinDailyFamiliar floor. A clamped-to-zero target
	// (opts.MaxItems <= 0) — or any fully-starved mix — otherwise slips through
	// as ok=true with nil Items, surfacing a visible-but-empty "Daily Mix"
	// shelf on iOS. Match the siblings: no items, no family. (B45)
	if len(merged) == 0 {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "daily-mix", Kind: KindDailyMix,
		Title: "Daily Mix", Subtitle: "Favorites and a few you might've missed",
		Items: itemsFromFeatures(merged, target),
	}, true
}

// discoveryCandidates ranks unplayed key-bearing tracks by closeness to the
// familiar set's centroid (dominant genre + median BPM). Lower score first;
// deterministic (path-stable input order + stable sort).
func discoveryCandidates(familiar, pool []TrackFeature, played map[string]bool) []TrackFeature {
	domGenre := dominantGenre(familiar)
	medBPM := medianBPM(familiar)
	var cands []TrackFeature
	for _, f := range pool {
		if played[f.Path] {
			continue
		}
		cands = append(cands, f)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		si, sj := discoveryScore(cands[i], domGenre, medBPM), discoveryScore(cands[j], domGenre, medBPM)
		if si != sj {
			return si < sj
		}
		return cands[i].Path < cands[j].Path
	})
	return cands
}

// unknownBPMPenaltyFraction is what an unanalysed track "costs" in the
// discovery ranking, as a fraction of the familiar set's median BPM.
//
// A nil BPM used to add nothing. Since the caller sorts ASCENDING with
// no threshold, that scored an unanalysed track 0.0 — a PERFECT match,
// unbeatable by any real BPM-bearing candidate (which scores
// |bpm − median|, > 0 for anything not exactly at the median). So the
// tracks promoted to the front of the discovery pool were precisely the
// ones analysis had failed on, which inverts the intent.
//
// Half the median makes an unknown BPM rank like an average-distance
// match: still present in the mix, never crowding out close ones. The
// genre penalty (100) still dominates, so this only reorders WITHIN a
// genre — which is the ordering this function exists to produce.
const unknownBPMPenaltyFraction = 0.5

func discoveryScore(f TrackFeature, domGenre string, medBPM float64) float64 {
	score := 0.0
	if domGenre != "" && f.Genre != domGenre {
		score += 100 // genre mismatch penalised, but not excluded
	}
	if medBPM > 0 {
		// `*f.BPM > 0` matches medianBPM's own filter: a non-positive
		// BPM is an extraction artefact, not a real tempo. Without the
		// bound, a stored 0 scored |0 − median| — the FULL median as a
		// penalty, worse than the honest "unknown" charge below, purely
		// because the analyser wrote a placeholder instead of nothing.
		if f.BPM != nil && *f.BPM > 0 {
			score += math.Abs(float64(*f.BPM) - medBPM)
		} else {
			score += medBPM * unknownBPMPenaltyFraction
		}
	}
	return score
}

// interleave distributes discovery tracks evenly through the familiar set
// (familiar-heavy, matching the ~70/30 ratio the caller sized the slices to).
func interleave(familiar, discovery []TrackFeature) []TrackFeature {
	total := len(familiar) + len(discovery)
	if total == 0 {
		return nil
	}
	out := make([]TrackFeature, 0, total)
	fi, di := 0, 0
	for i := 0; i < total; i++ {
		// Place a discovery track when we're "behind" the even ratio.
		wantDisc := di*total < i*len(discovery)
		switch {
		case wantDisc && di < len(discovery):
			out = append(out, discovery[di])
			di++
		case fi < len(familiar):
			out = append(out, familiar[fi])
			fi++
		case di < len(discovery):
			out = append(out, discovery[di])
			di++
		}
	}
	return out
}

func dominantGenre(feats []TrackFeature) string {
	counts := map[string]int{}
	for _, f := range feats {
		if f.Genre != "" {
			counts[f.Genre]++
		}
	}
	best, bestN := "", 0
	for g, n := range counts {
		if n > bestN || (n == bestN && (best == "" || g < best)) {
			best, bestN = g, n
		}
	}
	return best
}

func medianBPM(feats []TrackFeature) float64 {
	var bpms []float64
	for _, f := range feats {
		if f.BPM != nil && *f.BPM > 0 {
			bpms = append(bpms, float64(*f.BPM))
		}
	}
	if len(bpms) == 0 {
		return 0
	}
	sort.Float64s(bpms)
	return bpms[len(bpms)/2]
}

// --- The Finish Line ---

func buildFinishLine(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	avg, sessions := averageSessionDuration(in.Events, opts.SessionGapSeconds)
	if sessions < opts.MinSessions || avg <= 0 {
		return GeneratedPlaylist{}, false
	}
	// Candidate pool: recent then heavy favourites with a known duration,
	// deduped, order-preserving. Two flat loops (no throwaway path slices, no
	// closure) over the pre-sized seen map + feats slice.
	seen := make(map[string]bool, len(in.Recent)+len(in.HeavyRotation))
	feats := make([]TrackFeature, 0, len(in.Recent)+len(in.HeavyRotation))
	for _, s := range in.Recent {
		if seen[s.Path] {
			continue
		}
		f, ok := in.Features[s.Path]
		if !ok || f.Duration <= 0 {
			continue
		}
		seen[s.Path] = true
		feats = append(feats, f)
	}
	for _, s := range in.HeavyRotation {
		if seen[s.Path] {
			continue
		}
		f, ok := in.Features[s.Path]
		if !ok || f.Duration <= 0 {
			continue
		}
		seen[s.Path] = true
		feats = append(feats, f)
	}
	// Greedy chain toward the average session length.
	var chosen []TrackFeature
	var sum float64
	for _, f := range feats {
		if sum >= avg || len(chosen) >= opts.MaxItems {
			break
		}
		chosen = append(chosen, f)
		sum += f.Duration
	}
	if len(chosen) < 3 || sum < avg*0.8 {
		return GeneratedPlaylist{}, false
	}
	mins := int(math.Round(avg / 60))
	return GeneratedPlaylist{
		Slug: "finish-line", Kind: KindFinishLine,
		Title:    "The Finish Line",
		Subtitle: fmt.Sprintf("About %d min — your usual session", mins),
		Items:    itemsFromFeatures(chosen, opts.MaxItems),
	}, true
}

// --- Drive Mix (CarPlay-only Heavy Rotation) ---

func buildDriveMix(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	cap := opts.MaxDriveMixItems
	if cap <= 0 {
		cap = opts.MaxItems
	}
	items := itemsFromPaths(pathsOf(in.Drive), in.Features, cap)
	if len(items) < opts.MinDriveMix {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "drive-mix", Kind: KindDriveMix,
		Title: "Drive Mix", Subtitle: "Your road favorites",
		Items: items,
	}, true
}

// --- Favorites (the hearted tracks — explicit curation, F4/B2) ---

// favoritesSeedOffset keeps the Favorites weekly shuffle independent of the
// mood bands' (same WeekSeed-XOR convention as moodSeedOffset*).
const favoritesSeedOffset uint64 = 0x46415645_5f484554 // "FAVE_HET"

func buildFavorites(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	// Defensive floor default (the buildOnRepeat convention): a zero-value
	// Options must not let an EMPTY favorites family through — `0 >= 0`
	// would populate a zero-item mix for every caller that doesn't tune
	// MinFavorites.
	minN := opts.MinFavorites
	if minN <= 0 {
		minN = 5
	}
	if len(in.Favorites) < minN {
		return GeneratedPlaylist{}, false
	}
	capN := opts.MaxFavoritesItems
	if capN <= 0 {
		capN = opts.MaxItems
	}

	// Deterministic weekly rotation of the whole pool first, so BOTH arms
	// below rotate on Monday-UTC: the harmonic arm's seed track (and thus
	// its whole flow) changes weekly, and the fallback arm is the shuffle
	// itself. Without the rotation a large favorites set past the cap
	// would render the same prefix forever.
	shuffled := shuffleFeaturesByWeek(in.Favorites, in.WeekSeed^favoritesSeedOffset)

	// Harmonic when analysis is on and enough hearts map onto the wheel.
	// Hearts the chain cannot place (no key, or a mode ToCamelot rejects)
	// reserve slots inside the cap and fill that tail. Asking the chain
	// for the whole cap filled it with keyed tracks and the append never ran.
	var ordered []TrackFeature
	if opts.AnalysisEnabled {
		keyed := make([]TrackFeature, 0, len(shuffled))
		unkeyed := make([]TrackFeature, 0)
		for _, f := range shuffled {
			if camelotOK(f) {
				keyed = append(keyed, f)
			} else {
				unkeyed = append(unkeyed, f)
			}
		}
		if len(keyed) >= 5 {
			reserve := len(unkeyed)
			if reserve > capN {
				reserve = capN
			}
			chainCap := capN - reserve
			var seq []TrackFeature
			if chainCap > 0 {
				seq = sequenceHarmonic(keyed[0], keyed, chainCap)
			}
			ordered = make([]TrackFeature, 0, capN)
			used := make(map[string]bool, capN)
			for _, f := range seq {
				if len(ordered) >= capN {
					break
				}
				ordered = append(ordered, f)
				used[f.Path] = true
			}
			for _, f := range unkeyed {
				if len(ordered) >= capN {
					break
				}
				if used[f.Path] {
					continue
				}
				ordered = append(ordered, f)
				used[f.Path] = true
			}
			for _, f := range keyed {
				if len(ordered) >= capN {
					break
				}
				if used[f.Path] {
					continue
				}
				ordered = append(ordered, f)
			}
		}
	}
	if ordered == nil {
		ordered = shuffled
	}

	items := itemsFromFeatures(ordered, capN)
	if len(items) < minN {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "favorites", Kind: KindFavorites,
		Title: "Favorites", Subtitle: "The tracks you hearted",
		Items: items,
	}, true
}

// --- Christmas (the library's Christmas music, B750) ---

// christmasSlug is the Christmas family's slug: the key the app's per-mix
// hide and an operator's cover are stored under.
const christmasSlug = "christmas"

// buildChristmas orders the library's Christmas tracks (Inputs.Christmas)
// by the season's seed and spreads them by artist. It reads no history,
// heart or analysis: a library with one unheard Christmas album and nothing
// else gets the family. Its window is the API's, at response time
// (season.InWindow); the family is built all year, so the cache is ready
// the moment the window opens and no regeneration has to land on 1
// December.
//
// It neither reads nor feeds the discovery shelves' 7-day exclusion: it
// calls no discoveryExclusions, and it is no DiscoveryShelf, so
// recordDiscoveryServed writes none of its items to smart_playlist_served.
// Every other shelf may hold its tracks, and what they showed takes
// nothing away from it.
//
// The floor is season.MeetsFloor, the owner's rule: season.MinTracks tracks,
// from 3 distinct albums or 3 distinct artists (the track's artist, so a
// Various Artists compilation counts by its performers). A single album by a
// single artist gets no family, even a 40-track box set: that is an album,
// which can be played as one. It is asked of what each request is sent, the
// pick of its view (season.Pick), never of the qualifying tracks as a whole
// (round 5 of backlog B489, two reviewers: a pool that cleared it could be
// capped into a family no view cleared, and one selection could not suit four
// views). So the family is stored as the material every view is picked from
// (storeChristmas, up to season.MaxTracks of each format), and it is stored
// when the pick of one of the four views a client can declare (nothing,
// WavPack, Monkey's Audio, both) clears the floor; the API picks each
// request's view from the same items with the same function
// (buildSmartPlaylistDTO).
//
// Each item stores its album (Item.Album) for the pick's floor alone: nothing
// puts it on the wire.
func buildChristmas(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	perArtist := opts.ChristmasPerArtistCap
	if perArtist <= 0 {
		perArtist = 8
	}
	stored := storeChristmas(in.Christmas, in.ChristmasSeed, perArtist)
	if !someChristmasView(stored) {
		return GeneratedPlaylist{}, false
	}
	items := itemsFromFeatures(stored, len(stored))
	for i := range items {
		items[i].Album = stored[i].Album
	}
	return GeneratedPlaylist{
		Slug: christmasSlug, Kind: KindChristmas,
		Title: "Christmas", Subtitle: "Carols and Christmas albums from your library",
		Items: items,
	}, true
}

// featurePath, featureAlbum and featureArtist are what season.Pick,
// season.KeepSpread and season.MeetsFloor read of a track.
func featurePath(f TrackFeature) string   { return f.Path }
func featureAlbum(f TrackFeature) string  { return f.Album }
func featureArtist(f TrackFeature) string { return f.Artist }

// clientViews are the four views a client can declare: nothing, WavPack,
// Monkey's Audio, both.
var clientViews = []formatgate.Set{
	{}, formatgate.SetOf(formatgate.WavPack), formatgate.SetOf(formatgate.APE), formatgate.All(),
}

// ClientViews returns a copy of clientViews, the views the regenerator reads
// a pool for each of (Inputs.ArtistDeepCutsByView).
func ClientViews() []formatgate.Set { return slices.Clone(clientViews) }

// someChristmasView reports whether the pick of one of the four views clears
// the floor, which is whether some client would be sent the family.
func someChristmasView(stored []TrackFeature) bool {
	for _, view := range clientViews {
		if _, ok := season.Pick(stored, featurePath, featureAlbum, featureArtist, view); ok {
			return true
		}
	}
	return false
}

// storeChristmas is the family as the regenerator stores it: the material
// every request's view is picked from at the response (season.Pick). Each
// format on its own, the tracks every client is served (no gated format:
// formatgate.Of), then the WavPack ones, then the Monkey's Audio ones, in the
// order the family takes it in (ChristmasOrder) and kept by season.KeepSpread:
// the first track of each of its first three albums and of its first three
// artists ahead of its cut at season.MaxTracks, so the cut keeps every spread
// a view's pick may need of it (round 5 of backlog B489: one choir's album of
// 110 tracks beside one track each of two more lost the third album to a cut
// over the season's order, in a season that put it past the cap). A format
// has the cap to itself: a thousand .wv files cannot crowd out fifteen .ape
// files or the FLACs a client that declares neither can play (round 4). The
// season's order of a format is the order its tracks have in the whole pool
// (shuffleFeaturesBySeason hashes each path alone), so a library with no
// gated file is ordered as before but for the spread moved to its front.
func storeChristmas(pool []TrackFeature, seed uint64, perArtist int) []TrackFeature {
	var served, wavpack, ape []TrackFeature
	for _, f := range pool {
		switch formatgate.Of(f.Path) {
		case formatgate.WavPack:
			wavpack = append(wavpack, f)
		case formatgate.APE:
			ape = append(ape, f)
		default:
			served = append(served, f)
		}
	}
	var out []TrackFeature
	for _, format := range [][]TrackFeature{served, wavpack, ape} {
		out = append(out, season.KeepSpread(ChristmasOrder(format, seed, perArtist), featureAlbum, featureArtist)...)
	}
	return out
}

// ChristmasOrder is the order the Christmas family takes one format's tracks
// in, before season.KeepSpread moves the floor's spread to its front and cuts
// it: the season's (shuffleFeaturesBySeason, so one season is one order
// whatever order the tracks arrive in), spread by artist with perArtist
// tracks of each before the rest (spreadByArtist), uncapped. A test that pins
// a season by where a track falls asks it.
func ChristmasOrder(pool []TrackFeature, seed uint64, perArtist int) []TrackFeature {
	return spreadByArtist(shuffleFeaturesBySeason(pool, seed), perArtist, len(pool))
}

// spreadByArtist walks ordered taking at most perArtist tracks of each
// artist, then fills from the tracks it passed over, in the same order, up
// to capN. The cap spreads and never starves: the result holds
// min(len(ordered), capN) tracks however few artists there are. An empty
// artist is one artist here, so untagged tracks spread like the rest.
func spreadByArtist(ordered []TrackFeature, perArtist, capN int) []TrackFeature {
	out := make([]TrackFeature, 0, min(len(ordered), capN))
	var later []TrackFeature
	taken := map[string]int{}
	for _, f := range ordered {
		if len(out) >= capN {
			break
		}
		k := diversityKey(f.Artist)
		if taken[k] >= perArtist {
			later = append(later, f)
			continue
		}
		taken[k]++
		out = append(out, f)
	}
	for _, f := range later {
		if len(out) >= capN {
			break
		}
		out = append(out, f)
	}
	return out
}

// --- On Repeat (per-day repeat behaviour, with hysteresis) ---

// onRepeatSlug is the cache-cached slug for the On Repeat family AND the key
// `Inputs.PreviouslyVisible` looks up when applying the hysteresis floor. The
// bridge persists by slug (StoredSmartPlaylist.Slug) so the regenerator's
// "was visible last run" map is naturally keyed by this kebab-case string —
// NOT the camelCase wire `Kind`. Don't fork: route every read through this
// constant so a future rename can't desync.
const onRepeatSlug = "on-repeat"

func buildOnRepeat(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	cap := opts.MaxOnRepeatItems
	if cap <= 0 {
		cap = opts.MaxItems
	}
	items := itemsFromPaths(pathsOf(in.OnRepeat), in.Features, cap)

	enterFloor := opts.OnRepeatEnterFloor
	if enterFloor <= 0 {
		enterFloor = 12
	}
	exitFloor := opts.OnRepeatExitFloor
	if exitFloor <= 0 {
		exitFloor = 8
	}
	if exitFloor > enterFloor {
		exitFloor = enterFloor
	}

	qualifies := len(items) >= enterFloor ||
		(in.PreviouslyVisible[onRepeatSlug] && len(items) >= exitFloor)
	if !qualifies {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: onRepeatSlug, Kind: KindOnRepeat,
		Title: "On Repeat", Subtitle: "Tracks you couldn't stop playing",
		Items: items,
	}, true
}

// buildInEachView builds a family once for each view a client can declare,
// each build from the tracks that view takes, and stores the builds as one
// family (backlog B764): stored when one view's build is, ExclusionRelaxed
// when one view's build was, its items every build's items, once each by
// path, renumbered, in the order shufflePathsByWeek gives them for seed. Each
// build takes its items in that order of its own seed, so a view's items are
// its own build, in order: a family whose builds are not in that order is
// not merged here. An item names the views whose build holds it (Item.Views),
// nil where that is every view that takes its path, so a library with no
// gated file stores what one build stored.
func buildInEachView(seed uint64, build func(formatgate.Set) (GeneratedPlaylist, bool)) (GeneratedPlaylist, bool) {
	var out GeneratedPlaylist
	stored := false
	items := map[string]Item{}
	held := map[string][]string{}
	var paths []string
	for _, view := range clientViews {
		p, ok := build(view)
		if !ok {
			continue
		}
		if !stored {
			out, stored = p, true
		}
		out.ExclusionRelaxed = out.ExclusionRelaxed || p.ExclusionRelaxed
		for _, it := range p.Items {
			if _, seen := items[it.Path]; !seen {
				items[it.Path], paths = it, append(paths, it.Path)
			}
			held[it.Path] = append(held[it.Path], view.Key())
		}
	}
	if !stored {
		return GeneratedPlaylist{}, false
	}
	out.Items = make([]Item, 0, len(paths))
	order := shufflePathsByWeek(paths, seed)
	for _, p := range order {
		it := items[p]
		it.Position = len(out.Items)
		for _, view := range clientViews {
			if view.Takes(p) && !slices.Contains(held[p], view.Key()) {
				it.Views = held[p]
				break
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, true
}

// takenBy is the members of xs whose path view takes, in their order.
func takenBy[T any](xs []T, view formatgate.Set, path func(T) string) []T {
	out := make([]T, 0, len(xs))
	for _, x := range xs {
		if view.Takes(path(x)) {
			out = append(out, x)
		}
	}
	return out
}

// --- From Artists You Love (per-artist-capped library deep cuts) ---

// buildArtistDeepCuts builds the family once for each view a client can
// declare (buildInEachView, by the week seed), so a WavPack or Monkey's Audio
// file takes no slot of a view that does not declare it.
func buildArtistDeepCuts(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	return buildInEachView(in.WeekSeed, func(view formatgate.Set) (GeneratedPlaylist, bool) {
		return buildDeepCutsForView(in, opts, view)
	})
}

// buildDeepCutsForView is the family as view's build: the pool the
// regenerator read for view (ArtistDeepCutsByView), else ArtistDeepCuts, less
// the tracks view does not take, under every cut and floor of the family.
func buildDeepCutsForView(in Inputs, opts Options, view formatgate.Set) (GeneratedPlaylist, bool) {
	pool, ok := in.ArtistDeepCutsByView[view]
	if !ok {
		pool = in.ArtistDeepCuts
	}
	in.ArtistDeepCuts = takenBy(pool, view, func(s PlayStat) string { return s.Path })
	// The manifest query already kept three tracks per artist and a pool,
	// both ordered by the week seed. Re-order that pool with the same seed
	// so the visible window rotates Monday-to-Monday without churning daily.
	capN := opts.MaxArtistDeepCutsItems
	if capN <= 0 {
		capN = opts.MaxItems
	}
	ex := discoveryExclusions(in, opts)
	items := artistDeepCutItems(in, capN, ex)
	relaxed := false
	if len(items) < opts.MinArtistDeepCuts && len(ex) > 0 {
		items = artistDeepCutItems(in, capN, nil)
		relaxed = len(items) >= opts.MinArtistDeepCuts
	}
	if len(items) < opts.MinArtistDeepCuts {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: "artist-deep-cuts", Kind: KindArtistDeepCuts,
		Title: "From Artists You Love", Subtitle: "Hidden gems by artists in your rotation",
		Items: items, ExclusionRelaxed: relaxed,
	}, true
}

func artistDeepCutItems(in Inputs, capN int, ex map[string]bool) []Item {
	paths := shufflePathsByWeek(pathsOf(filterStats(in.ArtistDeepCuts, ex)), in.WeekSeed)
	return itemsFromPaths(paths, in.Features, capN)
}

// --- Mood bands (Wind Down / Lift Off) ---

// Per-family seed offsets so Wind Down and Lift Off shuffle independently of
// each other (otherwise both families with overlapping tracks would carry the
// same relative ordering). Pure constants — XORed with WeekSeed before hashing.
const (
	moodSeedOffsetWindDown uint64 = 0x57494e44_5f44574e // "WIND_DWN"
	moodSeedOffsetLiftOff  uint64 = 0x4c494654_5f4f4646 // "LIFT_OFF"
)

func buildWindDown(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	return buildMoodBand(in.QuietSlowPool, in, opts, in.WeekSeed^moodSeedOffsetWindDown,
		"wind-down", KindWindDown, "Wind Down", "Calm music for slow moments")
}

func buildLiftOff(in Inputs, opts Options) (GeneratedPlaylist, bool) {
	return buildMoodBand(in.LoudFastPool, in, opts, in.WeekSeed^moodSeedOffsetLiftOff,
		"lift-off", KindLiftOff, "Lift Off", "Tracks to get moving")
}

// buildMoodBand builds a band once for each view a client can declare
// (buildInEachView, by the band's own seed), each build from pool less the
// tracks that view does not take: a WavPack or Monkey's Audio file carries
// tag BPM and ReplayGain, and takes no slot of a view that does not declare it.
func buildMoodBand(pool []TrackFeature, in Inputs, opts Options, seed uint64, slug string, kind Kind, title, subtitle string) (GeneratedPlaylist, bool) {
	return buildInEachView(seed, func(view formatgate.Set) (GeneratedPlaylist, bool) {
		return buildMoodBandForView(takenBy(pool, view, featurePath), in, opts, seed, slug, kind, title, subtitle)
	})
}

// buildMoodBandForView is a band as one view's build, from that view's pool,
// under every cut and floor of the band.
func buildMoodBandForView(pool []TrackFeature, in Inputs, opts Options, seed uint64, slug string, kind Kind, title, subtitle string) (GeneratedPlaylist, bool) {
	if len(pool) < opts.MinMoodBand {
		return GeneratedPlaylist{}, false
	}
	capN := opts.MaxMoodBandItems
	if capN <= 0 {
		capN = opts.MaxItems
	}
	ex := discoveryExclusions(in, opts)
	items := itemsFromFeatures(shuffleFeaturesByWeek(filterFeatures(pool, ex), seed), capN)
	relaxed := false
	if len(items) < opts.MinMoodBand && len(ex) > 0 {
		items = itemsFromFeatures(shuffleFeaturesByWeek(pool, seed), capN)
		relaxed = len(items) >= opts.MinMoodBand
	}
	if len(items) < opts.MinMoodBand {
		return GeneratedPlaylist{}, false
	}
	return GeneratedPlaylist{
		Slug: slug, Kind: kind, Title: title, Subtitle: subtitle,
		Items: items, ExclusionRelaxed: relaxed,
	}, true
}

// DiscoveryShelf reports whether slug is a shelf that records what it
// served and skips what the discovery shelves served on the 7 UTC days
// before the run's own: Daily Mix, Auto Mix, deep cuts, Lift Off and Wind
// Down. Daily Mix records every track it showed; only its discovery slice
// is filtered on the way in.
func DiscoveryShelf(slug string) bool {
	switch slug {
	case "daily-mix", "auto-mix", "artist-deep-cuts", "wind-down", "lift-off":
		return true
	default:
		return false
	}
}

func camelotOK(f TrackFeature) bool {
	if f.KeyRoot == nil {
		return false
	}
	_, ok := ToCamelot(*f.KeyRoot, f.KeyMode)
	return ok
}

// discoveryExclusions is the set a discovery shelf skips: paths any of
// those shelves served on the 7 UTC days before the run's own
// (Inputs.ServedRecently), plus the paths on the familiar shelves as those
// shelves will actually be built (Heavy Rotation, Favorites, Recently
// Played). The Heavy Rotation input is a candidate window, not the shelf,
// so the built items are what counts. Nil when there is nothing to skip,
// so a builder can tell "no exclusion" from "an exclusion that removed
// nothing".
func discoveryExclusions(in Inputs, opts Options) map[string]bool {
	if m := in.exclusions; m != nil && m.done {
		return m.set
	}
	ex := map[string]bool{}
	add := func(p GeneratedPlaylist, ok bool) {
		if !ok {
			return
		}
		for _, it := range p.Items {
			ex[it.Path] = true
		}
	}
	add(buildHeavyRotation(in, opts))
	add(buildFavorites(in, opts))
	add(buildRecentlyPlayed(in, opts))
	for p := range in.ServedRecently {
		ex[p] = true
	}
	if len(ex) == 0 {
		ex = nil
	}
	if m := in.exclusions; m != nil {
		m.done, m.set = true, ex
	}
	return ex
}

func filterFeatures(feats []TrackFeature, ex map[string]bool) []TrackFeature {
	if len(ex) == 0 {
		return feats
	}
	out := make([]TrackFeature, 0, len(feats))
	for _, f := range feats {
		if !ex[f.Path] {
			out = append(out, f)
		}
	}
	return out
}

func filterStats(stats []PlayStat, ex map[string]bool) []PlayStat {
	if len(ex) == 0 {
		return stats
	}
	out := make([]PlayStat, 0, len(stats))
	for _, s := range stats {
		if !ex[s.Path] {
			out = append(out, s)
		}
	}
	return out
}

// --- shared deterministic shuffle helpers ---

// shufflePathsByWeek returns a stable shuffle of paths keyed by the (seed,
// path) pair so the order is stable for a given seed and rotates when the
// seed changes (the regenerator computes the seed from the UTC ISO week).
// Pure; same input always returns the same output. Path tie-break preserves
// determinism when two paths hash to the same score.
func shufflePathsByWeek(paths []string, seed uint64) []string {
	type scored struct {
		index int
		score uint64
	}
	arr := make([]scored, len(paths))
	for i, p := range paths {
		arr[i] = scored{index: i, score: hashSeedPath(seed, p)}
	}
	sort.SliceStable(arr, func(i, j int) bool {
		if arr[i].score != arr[j].score {
			return arr[i].score < arr[j].score
		}
		return paths[arr[i].index] < paths[arr[j].index]
	})
	out := make([]string, len(arr))
	for i, s := range arr {
		out[i] = paths[s.index]
	}
	return out
}

// shuffleFeaturesByWeek is the TrackFeature-typed analogue used by the mood
// bands' Feature pool flow. Sorts by INDEX into the pool (16 bytes per scored
// element) rather than carrying the 120-byte TrackFeature through the swap
// loop — meaningful for the mood-band pools, which can run to several thousand
// rows per regeneration (Gemini bot review on PR #431).
func shuffleFeaturesByWeek(pool []TrackFeature, seed uint64) []TrackFeature {
	type scored struct {
		index int
		score uint64
	}
	arr := make([]scored, len(pool))
	for i, f := range pool {
		arr[i] = scored{index: i, score: hashSeedPath(seed, f.Path)}
	}
	sort.SliceStable(arr, func(i, j int) bool {
		if arr[i].score != arr[j].score {
			return arr[i].score < arr[j].score
		}
		return pool[arr[i].index].Path < pool[arr[j].index].Path
	})
	out := make([]TrackFeature, len(arr))
	for i, s := range arr {
		out[i] = pool[s.index]
	}
	return out
}

// shuffleFeaturesBySeason is shuffleFeaturesByWeek's sibling for the one
// family that turns over by the season rather than the week: the same
// stable order by (seed, path), seeded with Inputs.ChristmasSeed. A sibling
// rather than a parameter of the weekly one, so no caller of that one can
// be handed a season's seed or the reverse.
func shuffleFeaturesBySeason(pool []TrackFeature, seasonSeed uint64) []TrackFeature {
	return shuffleFeaturesByWeek(pool, seasonSeed)
}

// hashSeedPath produces a 64-bit shuffle score from (seed, path) via INLINED
// FNV-1a (RFC-aligned constants — offset basis 14695981039346656037, prime
// 1099511628211). Inlined rather than `fnv.New64a()`-per-call because the
// hot path runs this up to 50_000× per mood-band regeneration and the per-
// call hasher allocation was visible GC pressure (Gemini bot review on PR
// #431). Functionally identical to the prior `hash/fnv` implementation.
// manifest.mixWeekHash is the same bytes; the SQL windows order by it.
// The packages cannot import each other, so a change here has to change
// both.
func hashSeedPath(seed uint64, path string) uint64 {
	const (
		fnvOffsetBasis uint64 = 14695981039346656037
		fnvPrime       uint64 = 1099511628211
	)
	hash := fnvOffsetBasis
	var buf [8]byte
	putUint64(buf[:], seed)
	for _, b := range buf {
		hash ^= uint64(b)
		hash *= fnvPrime
	}
	for i := 0; i < len(path); i++ {
		hash ^= uint64(path[i])
		hash *= fnvPrime
	}
	return hash
}

// averageSessionDuration segments chronological events into listening
// sessions — a gap from the previous event's END to the next event's START
// greater than gapSeconds starts a new session — and returns the mean
// session length (seconds) and the session count.
func averageSessionDuration(events []Event, gapSeconds float64) (avg float64, sessions int) {
	if len(events) == 0 {
		return 0, 0
	}
	gapNS := int64(gapSeconds * 1e9)
	var total, cur float64
	sessions = 1
	cur = events[0].DurationUsed
	prevEnd := events[0].StartedAt + int64(events[0].DurationUsed*1e9)
	for i := 1; i < len(events); i++ {
		e := events[i]
		if e.StartedAt-prevEnd > gapNS {
			total += cur
			cur = 0
			sessions++
		}
		cur += e.DurationUsed
		prevEnd = e.StartedAt + int64(e.DurationUsed*1e9)
	}
	total += cur
	return total / float64(sessions), sessions
}
