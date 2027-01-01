// The iOS client-key mirror. Every function is named after and annotated
// with its Swift twin in the 1-bit app repo:
//
//	com.acoseac.dsdplayer/MetadataNormalizer.swift   (the normaliser)
//	com.acoseac.dsdplayer/BridgeSyncActor.swift      (the fallback order)
//	com.acoseac.dsdplayer/CrossSourceTrackDedup.swift (the ContentKey)
//
// Expected values in clientkey_test.go are lifted VERBATIM from
// MetadataNormalizerTests.swift so an iOS-side rule change trips a
// failing test here instead of silently de-synchronising the partition.
//
// Divergences honoured on purpose (do not "fix"):
//
//   - Whitespace is unicode.IsSpace, hand-rolled — Swift regex \s is
//     Unicode-aware, Go regexp's is ASCII-only, so no \s appears in any
//     pattern here.
//   - trackNumberFromFilename accepts a BARE SPACE separator after the
//     digits ("07 Song.flac" → 7) because Swift's trackPrefixRegex does.
//     The bridge's own parseLeadingTrackNumber (internal/manifest/
//     extractors.go) deliberately requires punctuation and returns 0
//     there — it is the WRONG helper for this mirror, which is why it is
//     not reused. Pinned by TestTrackNumberFallbackUsesTheSwiftRule.
//   - strings.ToLower applies Unicode SIMPLE case mappings where Swift's
//     lowercased() applies full ones. The one known delta, the Turkish İ,
//     either keeps the partition identical or makes the bridge group two
//     spellings of the same word that the client separates — accepted, and
//     vanishingly rare in real tags. A Greek capital sigma is no delta:
//     both write σ for it, at a word's end too, never the final form ς
//     (measured).
package dupes

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// trimSpace mirrors Swift `trimmingCharacters(in: .whitespacesAndNewlines)`.
func trimSpace(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}

// collapseSpace mirrors Swift `replacing(/\s+/, with: " ")` LITERALLY:
// every run of Unicode whitespace becomes one ASCII space, including a
// leading or trailing run (callers trim afterwards, exactly like the
// Swift call sites).
func collapseSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inRun := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inRun {
				b.WriteByte(' ')
			}
			inRun = true
			continue
		}
		inRun = false
		b.WriteRune(r)
	}
	return b.String()
}

// normalize mirrors MetadataNormalizer.normalize(_:lower:true):
// trim → collapse whitespace runs → lowercase.
func normalize(s string) string {
	return strings.ToLower(collapseSpace(trimSpace(s)))
}

// Bracket-cruft patterns from MetadataNormalizer.cleanDisplayName. The
// classes are ASCII on both sides except Swift's \d (Unicode digits) vs
// [0-9] here — see the package-doc divergence note.
var (
	explicitBracketRE = regexp.MustCompile(`(?i)\[(?:e|explicit|clean)\]`)
	numericBracketRE  = regexp.MustCompile(`\[[0-9]+\]`)
)

// cleanDisplayName mirrors MetadataNormalizer.cleanDisplayName: strip
// leading [E]/[Explicit]/[Clean] markers and all-digit bracket groups
// ("[90777496]", "[2014]"), preserve non-numeric brackets ("[Deluxe]"),
// and return the original trimmed string if cleaning would empty it.
// NEVER strips `*` — that is artist-scoped (a title can be "F***").
func cleanDisplayName(s string) string {
	trimmed := trimSpace(s)
	if trimmed == "" {
		return s
	}
	result := explicitBracketRE.ReplaceAllString(trimmed, "")
	result = numericBracketRE.ReplaceAllString(result, "")
	result = trimSpace(collapseSpace(result))
	if result == "" {
		return trimmed
	}
	return result
}

// stripArtistDisambiguation mirrors MetadataNormalizer's Discogs-`*`
// strip: remove each `*` that sits immediately before whitespace, a name
// separator (& , ; /), or end-of-string (the Swift lookahead
// /\*(?=\s|[&,;\/]|$)/ — Go RE2 has no lookahead, hence the scan).
// A mid-token `*` ("A*B") is preserved. Returns the input unchanged if
// stripping would empty it. Fast-paths the no-`*` common case.
func stripArtistDisambiguation(s string) string {
	if !strings.Contains(s, "*") {
		return s
	}
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range rs {
		if r == '*' {
			if i+1 >= len(rs) {
				continue // boundary: end-of-string
			}
			next := rs[i+1]
			if unicode.IsSpace(next) || next == '&' || next == ',' || next == ';' || next == '/' {
				continue // boundary: separator
			}
		}
		b.WriteRune(r)
	}
	stripped := trimSpace(collapseSpace(b.String()))
	if stripped == "" {
		return s
	}
	return stripped
}

// cleanArtistName mirrors MetadataNormalizer.cleanArtistName — the
// artist-scoped cleaning chokepoint: cleanDisplayName + the `*` strip.
func cleanArtistName(s string) string {
	return stripArtistDisambiguation(cleanDisplayName(s))
}

// splitArtistDisplayName mirrors MetadataNormalizer.splitArtistDisplayName:
// split on the project's multi-value separator `"; "` ONLY (a bare `;` is
// a legitimate name character), trim each segment, drop empties, dedup
// case-insensitively on normalize() keeping the first-seen casing.
// Returns nil for empty / whitespace-only input.
func splitArtistDisplayName(s string) []string {
	if trimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, "; ")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		t := trimSpace(p)
		if t == "" {
			continue
		}
		key := normalize(t)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}
	return out
}

// compilationMarkers mirrors MetadataNormalizer.compilationMarkers —
// exact-match set, no fuzzy matching (a band literally named "V.A."
// mis-collapsing outweighs the benefit).
var compilationMarkers = map[string]struct{}{
	"various artists": {}, "various": {}, "va": {}, "v.a.": {}, "v/a": {},
	"soundtrack": {}, "ost": {}, "original soundtrack": {},
}

// isCompilationMarker mirrors MetadataNormalizer.isCompilationMarker:
// trimmed + lowercased (NOT normalize — no whitespace collapse, exactly
// like the Swift twin).
func isCompilationMarker(s string) bool {
	_, ok := compilationMarkers[strings.ToLower(trimSpace(s))]
	return ok
}

// primaryAlbumArtistForGrouping mirrors
// MetadataNormalizer.primaryAlbumArtistForGrouping: the first "; "
// segment owns album identity; an empty input and a compilation-marker
// primary are preserved WHOLE.
func primaryAlbumArtistForGrouping(albumArtist string) string {
	segs := splitArtistDisplayName(albumArtist)
	if len(segs) == 0 {
		return albumArtist
	}
	if isCompilationMarker(segs[0]) {
		return albumArtist
	}
	return segs[0]
}

// albumID mirrors MetadataNormalizer.albumID: the client's album identity
// "<aa>|<album>|<year>". The album component runs through
// cleanDisplayName ONLY when it carries a "[" (the Swift fast-gate), and
// year ≤ 0 is absent (Some(0) ≡ nil — the bridge itself sends year: 0 for
// tag-absent, and the client collapses both to the empty suffix).
func albumID(albumArtist, album string, year int) string {
	aa := normalize(primaryAlbumArtistForGrouping(albumArtist))
	al := album
	if strings.Contains(album, "[") {
		al = cleanDisplayName(album)
	}
	y := ""
	if year > 0 {
		y = strconv.Itoa(year)
	}
	return aa + "|" + normalize(al) + "|" + y
}

// discNumberForFolderName mirrors MetadataNormalizer.discNumber(
// forFolderName:) — the whole-match, case-insensitive
// `\s*(?:cd|disc|disk|vol|volume)\s*0*([0-9]{1,2})\s*` rule, hand-rolled
// (Swift \s is Unicode). Greedy-`0*`-then-capture semantics are
// reproduced exactly: "003" → 3, "00" → 0, "1234" → no match.
//
// NOTE this is the CLIENT's disc-folder rule and deliberately includes
// vol/volume — it is NOT the bridge's own discFolderRe (extractors.go),
// which excludes them for the folder-art climb. Different contracts.
func discNumberForFolderName(name string) (int, bool) {
	rs := []rune(name)
	n := len(rs)
	i := 0
	for i < n && unicode.IsSpace(rs[i]) {
		i++
	}
	matched := false
	for _, kw := range []string{"volume", "disc", "disk", "vol", "cd"} {
		j := i
		ok := true
		for _, kr := range kw {
			if j >= n || unicode.ToLower(rs[j]) != kr {
				ok = false
				break
			}
			j++
		}
		if ok {
			i = j
			matched = true
			break
		}
	}
	if !matched {
		return 0, false
	}
	for i < n && unicode.IsSpace(rs[i]) {
		i++
	}
	start := i
	for i < n && rs[i] >= '0' && rs[i] <= '9' {
		i++
	}
	digits := rs[start:i]
	if len(digits) == 0 {
		return 0, false
	}
	for i < n && unicode.IsSpace(rs[i]) {
		i++
	}
	if i != n {
		return 0, false // wholeMatch: nothing may follow
	}
	// Greedy 0* consumes leading zeros but must leave 1–2 digits for the
	// capture; more than 2 non-zero-prefixed digits cannot match at all.
	z := 0
	for z < len(digits) && digits[z] == '0' {
		z++
	}
	k := z
	if k > len(digits)-1 {
		k = len(digits) - 1
	}
	if len(digits)-k > 2 {
		return 0, false
	}
	v, err := strconv.Atoi(string(digits[k:]))
	if err != nil {
		return 0, false
	}
	return v, true
}

// effectiveAlbumPath mirrors MetadataNormalizer.effectiveAlbumPath:
// the album root is the parent folder, or the grandparent when the parent
// is a disc subfolder; backslashes are normalised so Windows-authored
// paths don't flatten to one component.
func effectiveAlbumPath(trackPath string) (albumPath string, disc int) {
	normalized := strings.ReplaceAll(trackPath, "\\", "/")
	components := splitPathComponents(normalized)
	if len(components) < 2 {
		return normalized, 1
	}
	parent := components[len(components)-2]
	if d, ok := discNumberForFolderName(parent); ok && len(components) >= 3 {
		return "/" + strings.Join(components[:len(components)-2], "/"), d
	}
	return "/" + strings.Join(components[:len(components)-1], "/"), 1
}

// splitPathComponents mirrors Swift `split(separator: "/",
// omittingEmptySubsequences: true)`.
func splitPathComponents(p string) []string {
	raw := strings.Split(p, "/")
	out := raw[:0]
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

// trackNumberFromFilename mirrors MetadataNormalizer.trackNumber(
// fromFilename:) — Swift's trackPrefixRegex /\s*(\d{1,3})[\s._\-–—]+/
// as a prefix match, hand-rolled. The bare-space separator is
// deliberately accepted ("07 Song.flac" → 7); see the package-doc
// divergence note about parseLeadingTrackNumber.
func trackNumberFromFilename(filename string) int {
	rs := []rune(filename)
	n := len(rs)
	i := 0
	for i < n && unicode.IsSpace(rs[i]) {
		i++
	}
	start := i
	for i < n && rs[i] >= '0' && rs[i] <= '9' {
		i++
	}
	d := i - start
	if d < 1 || d > 3 {
		return 0
	}
	if i >= n {
		return 0 // at least one separator must follow
	}
	if r := rs[i]; !unicode.IsSpace(r) && r != '.' && r != '_' && r != '-' && r != '–' && r != '—' {
		return 0
	}
	v, err := strconv.Atoi(string(rs[start:i]))
	if err != nil {
		return 0
	}
	return v
}

// deletePathExtension mirrors NSString.deletingPathExtension for plain
// filenames: "track.flac" → "track", ".hidden" → ".hidden".
func deletePathExtension(name string) string {
	ext := path.Ext(name)
	if ext == "" || ext == name {
		return name
	}
	return strings.TrimSuffix(name, ext)
}

// pathDefaults mirrors MetadataNormalizer.PathDefaults — the
// path-inferred fallbacks assuming .../Artist/Album/Track.ext with disc
// subfolders absorbed.
type pathDefaults struct {
	title       string
	artist      string
	album       string
	trackNumber int
	discNumber  int
}

// UnknownArtist and UnknownAlbum are the placeholders the client shows
// when a path is too shallow to derive a name from — the mirror of the
// Swift defaults, and part of what this package guarantees agrees with
// the phone.
//
// They are DISPLAY values, never search terms. A caller that persists a
// resolved field onto a row (internal/upnpingest does, to give the
// enricher something to match by) must drop them: written through, they
// would send "Unknown Artist" to MusicBrainz, and any match it returned
// would be attributed to an arbitrary track.
const (
	UnknownArtist = "Unknown Artist"
	UnknownAlbum  = "Unknown Album"
)

// pathDefaultsFor mirrors MetadataNormalizer.pathDefaults(fullPath:
// filename:).
func pathDefaultsFor(fullPath, filename string) pathDefaults {
	albumPath, disc := effectiveAlbumPath(fullPath)
	albumComponents := splitPathComponents(albumPath)
	title := deletePathExtension(filename)
	album := UnknownAlbum
	if len(albumComponents) >= 1 {
		album = albumComponents[len(albumComponents)-1]
	}
	artist := UnknownArtist
	if len(albumComponents) >= 2 {
		artist = albumComponents[len(albumComponents)-2]
	}
	return pathDefaults{
		title:       cleanDisplayName(title),
		artist:      cleanArtistName(artist),
		album:       cleanDisplayName(album),
		trackNumber: trackNumberFromFilename(filename),
		discNumber:  disc,
	}
}

// nonEmptyTrimmed mirrors BridgeSyncActor.nonEmpty (BridgeSyncActor.swift):
// the tag value TRIMMED, or "" when it trims to nothing — the client
// stores the trimmed form, so the key must derive from it too.
func nonEmptyTrimmed(s string) string {
	return trimSpace(s)
}

// Resolved is the value set KeyFor derives BEFORE it keys: the
// tag → artist → path-default ladder, already applied. It is exported
// because the album/artist catalog (internal/librarycat) has to label a
// tile with the SAME strings the key was computed from — re-deriving
// the ladder in a second package is precisely how a mirror drifts.
//
// DiscInferred / TrackInferred record whether the value came from the
// tag or from the folder/filename rule. That distinction is not
// decorative here: on a real library `discNumber` is tagged on well
// under 1% of rows, so the inferred value is what actually orders a
// multi-disc album.
type Resolved struct {
	Title       string
	Artist      string
	AlbumArtist string
	Album       string
	Year        int

	Disc          int
	DiscInferred  bool
	Track         int
	TrackInferred bool
}

// Resolve applies the client's field-resolution ladder to one manifest
// row. It is the whole of KeyFor except the final Key construction, so
// KeyFor(r) == keyFrom(Resolve(r)) by construction — the extraction is
// behaviour-preserving and clientkey_test.go's Swift-lifted literals,
// unmodified, are the proof.
//
// See KeyFor's docblock for the per-field rules; they live there
// because that is the mirror's entry point.
func Resolve(r Row) Resolved {
	sharePath := "/" + r.Path
	// Filename mirrors `(bt.path as NSString).lastPathComponent`, which
	// splits on "/" ONLY — deliberately NOT LastIndexAny("/\\"): the
	// client computes ITS key from the manifest path verbatim, so if a
	// backslash path ever reached the wire both sides would treat the
	// whole string as the filename and the partitions would still agree
	// (the mirror contract). In practice it can't: the scanner stores
	// wire paths through filepath.ToSlash, so store paths are always
	// forward-slash. The separator-agnostic helpers elsewhere in this
	// package (pathSegments) serve DIFFERENT, bridge-side contracts.
	filename := r.Path
	if idx := strings.LastIndex(filename, "/"); idx >= 0 {
		filename = filename[idx+1:]
	}
	d := pathDefaultsFor(sharePath, filename)

	title := nonEmptyTrimmed(r.Title)
	if title == "" {
		title = d.title
	}
	artist := nonEmptyTrimmed(r.Artist)
	if artist == "" {
		artist = d.artist
	}
	artist = cleanArtistName(artist)
	albumArtist := nonEmptyTrimmed(r.AlbumArtist)
	if albumArtist == "" {
		albumArtist = artist
	} else {
		albumArtist = cleanArtistName(albumArtist)
	}
	album := nonEmptyTrimmed(r.Album)
	if album == "" {
		album = d.album
	}
	track, trackInferred := d.trackNumber, true
	if r.TrackTagged {
		track, trackInferred = r.Track, false
	}
	disc, discInferred := d.discNumber, true
	if r.DiscTagged {
		disc, discInferred = r.Disc, false
	}
	return Resolved{
		Title:         title,
		Artist:        artist,
		AlbumArtist:   albumArtist,
		Album:         album,
		Year:          r.Year,
		Disc:          disc,
		DiscInferred:  discInferred,
		Track:         track,
		TrackInferred: trackInferred,
	}
}

// AlbumIDOf is albumID over an already-Resolved row — the exported
// entry point for callers that hold a Resolved (the catalog) or that
// need to map an iOS `(albumArtist, album, year)` favourites triple
// onto the same identity.
func AlbumIDOf(res Resolved) string {
	return albumID(res.AlbumArtist, res.Album, res.Year)
}

// KeyFor computes the client's ContentKey for one manifest row —
// CrossSourceTrackDedup's ContentKey{albumID, disc, track, normTitle}
// with the field values resolved exactly as BridgeSyncActor.
// upsertBridgeTrack resolves them (BridgeSyncActor.swift:693-724):
//
//   - sharePath is "/" + path; path-inferred defaults come from
//     MetadataNormalizer.pathDefaults over it;
//   - title:  tag (trimmed) or the cleaned filename;
//   - artist: cleanArtistName(tag or path default);
//   - albumArtist: cleanArtistName(tag), FALLING BACK TO THE CLEANED
//     ARTIST when the tag is empty (6.7% of the measured library);
//   - album:  tag (trimmed, NOT display-cleaned — cleaning happens
//     inside albumID's bracket gate) or the path default;
//   - track:  tag if present (an explicit 0 is a value), else the
//     Swift filename rule; disc: tag if present, else the disc-folder
//     rule (which yields 1, never 0, when no disc folder matches);
//   - year:   ≤ 0 is absent.
func KeyFor(r Row) Key {
	res := Resolve(r)
	return Key{
		AlbumID:   AlbumIDOf(res),
		Disc:      res.Disc,
		Track:     res.Track,
		NormTitle: normalize(res.Title),
	}
}
