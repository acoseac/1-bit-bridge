// Package smartplaylist generates server-side "smart" / dynamic playlists
// (Heavy Rotation, Auto Mix, Forgotten Favorites, time-of-day, Daily Mix,
// The Finish Line) from playback-history aggregations + offline audio
// analysis.
//
// It is PURE: no SQLite, no time.Now, no I/O. The daily regenerator
// (cmd/bridge) assembles Inputs from manifest.Store queries, calls Generate,
// and persists the result via Store.ReplaceSmartPlaylists. Keeping the logic
// store-agnostic makes it unit-testable with hand-built fixtures (the same
// discipline internal/analyze uses for its DSP).
package smartplaylist

import "github.com/acoseac/1-bit-bridge/internal/formatgate"

// Kind discriminates a generated-playlist family. Stable strings — the iOS
// client switches on them for section styling/icons, so do not rename.
type Kind string

const (
	KindHeavyRotation      Kind = "heavyRotation"
	KindForgottenFavorites Kind = "forgottenFavorites"
	KindRecentlyPlayed     Kind = "recentlyPlayed"
	KindAutoMix            Kind = "autoMix"
	KindDailyMix           Kind = "dailyMix"
	KindTimeOfDay          Kind = "timeOfDay"
	KindFinishLine         Kind = "finishLine"
	// New families (additive — old iOS builds map unknown wire strings to
	// `.other(raw)` and render generic chrome). Plan in
	// ~/.claude/plans/we-now-have-some-playful-sedgewick.md.
	KindDriveMix       Kind = "driveMix"
	KindOnRepeat       Kind = "onRepeat"
	KindArtistDeepCuts Kind = "artistDeepCuts"
	KindWindDown       Kind = "windDown"
	KindLiftOff        Kind = "liftOff"
	// Favorites: the tracks the user hearted (the iOS favorites backup,
	// F4/B2). Explicit taste, not play-derived — the only family whose
	// source is a deliberate user signal.
	KindFavorites Kind = "favorites"
	// Christmas: the library's Christmas music, by its tags alone (B750).
	// Generated all year and served only from 1 December to 5 January,
	// UTC: the API leaves it out of every response outside that window
	// (internal/smartplaylist/season).
	KindChristmas Kind = "christmas"
)

// TrackFeature is the metadata + analysis a track contributes to generation.
// BPM/ReplayGainTrackDB are EFFECTIVE values (curated tag wins, analysis
// fallback — resolved by the manifest query). KeyRoot/KeyMode are
// analysis-only.
type TrackFeature struct {
	Path              string
	Title             string
	Artist            string
	Album             string
	Genre             string
	Duration          float64 // seconds (0 = unknown)
	BPM               *int    // beats/min
	KeyRoot           *int    // 0..11, C=0
	KeyMode           string  // "major" / "minor"
	ReplayGainTrackDB *float64
	SampleRate        *int // Hz (drives the per-mix modal-rate glow color)
}

// PlayStat is aggregated play data for one track path (from one of the
// windowed history queries).
type PlayStat struct {
	Path        string
	Plays       int
	LastPlayed  int64 // UnixNano
	FirstPlayed int64 // UnixNano
}

// HourPath is a (UTC hour-of-day, path, plays) triple feeding time-of-day
// pools.
type HourPath struct {
	Hour  int // 0..23, UTC
	Path  string
	Plays int
}

// Event is a minimal (start, duration) play used for session segmentation
// (The Finish Line). Must be supplied in chronological order.
type Event struct {
	StartedAt    int64 // UnixNano
	DurationUsed float64
}

// Item is one ordered entry in a generated playlist.
type Item struct {
	Position int
	Path     string
	Title    string
	Artist   string
	// Album is set on the Christmas family's items alone, for the API's
	// floor in each request's view (season.MeetsFloor); nothing puts it on
	// the wire.
	Album string
	// Views is set on the items of a family built for each view a client
	// can declare (buildInEachView): the keys of the views whose build holds
	// the item, nil where that is every view that takes its path. Nothing
	// puts it on the wire.
	Views []string
}

// GeneratedPlaylist is one populated family the engine emits. For
// KindTimeOfDay, HourlyItems carries per-UTC-hour pools (the API shifts to
// the device's local hour at request time) and Items is empty; for every
// other kind Items is the ordered list and HourlyItems is nil.
type GeneratedPlaylist struct {
	Slug        string
	Kind        Kind
	Title       string
	Subtitle    string
	Items       []Item
	HourlyItems map[int][]Item

	// Energy is the normalized 0..1 loudness contour across this family's
	// members (one element per track, downsampled), driving the iOS
	// "waveform-signed cover" halo spline. ModalRateHz is the mix's modal
	// sample rate (tie-break → highest) for the halo glow color. Both are
	// stamped by Generate's post-pass (signEnergy); nil/0 = no analyzed
	// members (iOS falls back to a seeded waveform / fixed family color).
	Energy      []float64
	ModalRateHz int

	// ExclusionRelaxed is set when the 7-day already-shown exclusion would
	// have left this family under its minimum, so the family was built
	// without it. The regenerator logs that once. Not serialized.
	ExclusionRelaxed bool
}

// Inputs is the data snapshot the engine generates from, assembled by the
// regenerator from manifest.Store queries.
type Inputs struct {
	HeavyRotation []PlayStat     // qualifying plays, recent window, plays-desc
	Familiar      []PlayStat     // wider window, the Daily Mix "familiar" set
	Forgotten     []PlayStat     // forgotten-favorites candidates (loved, untouched lately)
	Recent        []PlayStat     // recently played, newest first
	HourBuckets   []HourPath     // (hour, path, plays), all routes
	Events        []Event        // chronological qualifying events (Finish Line)
	AnalyzedPool  []TrackFeature // tracks WITH an estimated key (harmonic + discovery)

	// Drive Mix: CarPlay-only plays, plays-desc.
	Drive []PlayStat

	// On Repeat: paths whose per-day repeat behaviour qualifies them as
	// "sustained obsessions" — the manifest query enforces the total-plays +
	// repeat-days thresholds. The builder applies the hysteresis floor.
	OnRepeat []PlayStat

	// From Artists You Love: per-artist-capped deep cuts from currently-loved
	// artists, NOT played in the deep-cut cutoff window, the pool the
	// regenerator read for each view a client can declare, over the tracks
	// that view takes (ArtistDeepCutsByView). ArtistDeepCuts is the pool of a
	// view the map lacks, less what that view does not take: the regenerator
	// sets it to formatgate.All()'s, and the engine's tests set it alone.
	ArtistDeepCuts       []PlayStat
	ArtistDeepCutsByView map[formatgate.Set][]PlayStat

	// Mood bands: BPM + ReplayGain band pools (full library cohorts; the
	// engine shuffles deterministically by WeekSeed and caps the result).
	QuietSlowPool []TrackFeature
	LoudFastPool  []TrackFeature

	// Favorites: the BRIDGE-LOCAL favorited tracks (hydrated by the
	// manifest's FavoritedTrackFeatures — foreign favorites never enter,
	// so the MinFavorites gate counts only what this bridge can serve).
	Favorites []TrackFeature

	// Christmas: every served track MatchChristmas accepts, read from the
	// whole library's tags (the manifest's MatchingTrackFeatures), so a
	// track needs no play, heart or analysis to be here: an unheard album
	// is what the family is for. Suppressed duplicates never enter. WavPack
	// and Monkey's Audio tracks are here too, each format stored on its own
	// (storeChristmas) and picked for the views that declare it at the
	// response (season.Pick).
	Christmas []TrackFeature

	// ChristmasSeed orders the Christmas family: SeedFromSeason of the
	// season's year (season.Year), which the regenerator computes, so one
	// season keeps one order across New Year and the next season moves it.
	ChristmasSeed uint64

	// PlayedPaths is the set of paths with any qualifying play (Daily Mix
	// discovery anti-join).
	PlayedPaths map[string]bool

	// ServedRecently is the set of paths a discovery shelf served on the 7
	// UTC days before the run's own. The run's own day is never in it, so
	// every build on one day gets the same set. Daily Mix's discovery
	// slice, deep cuts, the mood bands and Auto Mix skip these plus the
	// familiar shelves (Heavy Rotation, Favorites, Recently Played), unless
	// that would hide the family.
	ServedRecently map[string]bool

	// exclusions memoizes discoveryExclusions for one Generate: the five
	// discovery shelves read the same set, so it is built once rather than
	// once per shelf, each time rebuilding Heavy Rotation, Favorites and
	// Recently Played (Gemini on #1276). Nil outside Generate, where a
	// builder computes the set on demand.
	exclusions *exclusionMemo

	// Features maps every candidate path (PlayStat lists + hour buckets) to
	// its hydrated feature, for item building + harmonic sort.
	Features map[string]TrackFeature

	// PreviouslyVisible maps a family slug (e.g. "on-repeat") to true if the
	// last regeneration emitted that family with at least one item. Populated
	// by the regenerator from the existing smart_playlists cache (presence in
	// the cache = was visible, since the regenerator only writes populated
	// families). Hysteresis-capable builders (currently On Repeat) read this
	// to apply a lower exit floor when the family was already visible — so a
	// borderline week doesn't flicker it on and off. Empty/nil = cold cache.
	PreviouslyVisible map[string]bool

	// WeekSeed is a deterministic seed derived from the UTC ISO week of the
	// generating run (regenerator computes it via SeedFromISOWeek). It orders
	// the analyzed-pool and deep-cut candidate windows, and drives the
	// weekly shuffle for Artist Deep Cuts, Favorites and the two mood bands.
	// Stable for a 7-day window, rotates on Monday-UTC. Same input → same
	// output, keeping the engine pure (no clock read inside).
	WeekSeed uint64
}

// Options carries tunable thresholds + the analysis gate. The engine is pure
// (no clock); all time-windowing already happened in the SQL queries.
type Options struct {
	AnalysisEnabled bool
	MaxItems        int // cap per family

	MinHeavyRotation int
	// Heavy Rotation per-artist / per-album diversity caps: no single artist
	// or album may take more than this many of the mix's slots, so one
	// heavily-played album can't flood the list (e.g. 13 tracks in a row).
	// <= 0 disables the cap.
	HeavyRotationPerArtistCap int
	HeavyRotationPerAlbumCap  int
	MinRecentlyPlayed         int
	MinForgotten              int
	MinAutoMixPool            int // analyzed-pool size gate for Auto Mix
	MinTimeOfDayPlays         int // the busiest single hour must reach this
	// MinTimeOfDayHourPlays is the floor for storing one hour's pool. The
	// family still turns on from the busiest hour; a thinner hour is not
	// served. <= 0 uses the production floor (2).
	MinTimeOfDayHourPlays int
	MinDailyFamiliar      int
	MinSessions           int // sessions needed to trust the Finish Line target

	SessionGapSeconds   float64 // idle gap that ends a session (Gemini: 60 min)
	DailyDiscoveryRatio float64 // fraction of the Daily Mix that is discovery

	// Drive Mix thresholds.
	MinDriveMix      int
	MaxDriveMixItems int

	// On Repeat hysteresis floors. A track is "visible" when the count is
	// >= OnRepeatEnterFloor; once visible the family stays until the count
	// drops below OnRepeatExitFloor. Without hysteresis a borderline week
	// would flicker the family on and off.
	OnRepeatEnterFloor int
	OnRepeatExitFloor  int
	MaxOnRepeatItems   int

	// Artist Deep Cuts thresholds.
	MinArtistDeepCuts      int
	MaxArtistDeepCutsItems int

	// Mood band thresholds (Wind Down + Lift Off share both).
	MinMoodBand      int
	MaxMoodBandItems int

	// Favorites thresholds. MinFavorites gates on the BRIDGE-LOCAL joined
	// pool (foreign favorites never reach Inputs.Favorites); the cap is
	// deliberately generous — favorites are explicit curation, so the mix
	// carries much more of the set than the play-derived families do.
	MinFavorites      int
	MaxFavoritesItems int

	// Christmas threshold: ChristmasPerArtistCap is how many tracks one
	// artist takes before the others have had theirs; a value <= 0 is the
	// production one, as MinFavorites' is. Neither the floor nor the cap is
	// an option: they are season.MeetsFloor and season.MaxTracks, which the
	// API's pick of each request's view asks too, so generation and the
	// response cannot hold two of either (backlog B489, rounds 4 and 5).
	ChristmasPerArtistCap int
}

// DefaultOptions returns the tuned production thresholds. These are the
// "in-implementation tuning" knobs flagged in the plan — adjust here.
func DefaultOptions(analysisEnabled bool) Options {
	return Options{
		AnalysisEnabled:           analysisEnabled,
		MaxItems:                  50,
		MinHeavyRotation:          10,
		HeavyRotationPerArtistCap: 4,
		HeavyRotationPerAlbumCap:  4,
		MinRecentlyPlayed:         5,
		MinForgotten:              10,
		MinAutoMixPool:            20,
		MinTimeOfDayPlays:         15,
		MinTimeOfDayHourPlays:     2,
		MinDailyFamiliar:          10,
		MinSessions:               20,
		SessionGapSeconds:         60 * 60, // 60-min idle = new session (Gemini 2026-06-14)
		DailyDiscoveryRatio:       0.30,
		// Drive Mix.
		MinDriveMix:      10,
		MaxDriveMixItems: 30,
		// On Repeat hysteresis (12 enter / 8 exit).
		OnRepeatEnterFloor: 12,
		OnRepeatExitFloor:  8,
		MaxOnRepeatItems:   25,
		// Artist Deep Cuts.
		MinArtistDeepCuts:      9,
		MaxArtistDeepCutsItems: 20,
		// Mood bands.
		MinMoodBand:      15,
		MaxMoodBandItems: 25,
		// Favorites (explicit curation — low floor, high cap).
		MinFavorites:      5,
		MaxFavoritesItems: 100,
		// Christmas: 8 an artist before the others are heard; its floor, 15
		// tracks at least (an 18-minute mix looks broken), is
		// season.MinTracks, and its cap, 100, season.MaxTracks.
		ChristmasPerArtistCap: 8,
	}
}

// exclusionMemo holds one Generate's discovery exclusions once computed. The
// builders only read the set; discoveryExclusions is its only writer.
type exclusionMemo struct {
	done bool
	set  map[string]bool
}
