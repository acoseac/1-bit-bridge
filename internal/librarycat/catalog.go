package librarycat

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
)

// Row is one track's catalog-relevant projection.
//
// Deliberately a SEPARATE struct from dupes.Row rather than an
// embedding or an alias: dupes.Row is a mirror struct whose field set
// is part of the iOS contract, and growing it with genre / composer /
// MBIDs — none of which the client key uses — would invite keying the
// mirror on non-mirror fields. dupeRow() adapts.
type Row struct {
	Path        string
	Title       string
	Artist      string
	AlbumArtist string
	Album       string
	Year        int
	Disc        int
	DiscTagged  bool
	Track       int
	TrackTagged bool
	Size        int64
	Duration    float64

	SampleRate    int
	BitsPerSample int
	IsDSD         bool
	Codec         string

	Genre          string
	Composer       string
	ArtworkMBID    string
	ArtworkVersion string
	ReleaseMBID    string
	ArtistMBID     string
	IndexedAt      int64
	RoutedUDN      string // "" for a filesystem track
}

func (r Row) dupeRow() dupes.Row {
	return dupes.Row{
		Path: r.Path, Title: r.Title, Album: r.Album, AlbumArtist: r.AlbumArtist,
		Artist: r.Artist, Year: r.Year,
		Disc: r.Disc, DiscTagged: r.DiscTagged,
		Track: r.Track, TrackTagged: r.TrackTagged,
		Size: r.Size, Duration: r.Duration,
		SampleRate: r.SampleRate, BitsPerSample: r.BitsPerSample,
		IsDSD: r.IsDSD, Codec: r.Codec,
	}
}

// Album is one grouped release.
type Album struct {
	ID          string
	Title       string
	AlbumArtist string
	ArtistID    string
	Year        int
	TrackCount  int
	DiscCount   int
	Duration    float64
	SizeBytes   int64

	Quality     QualityBucket
	QualityMask QualityMask
	AnyPCM      bool // a track of known PCM (IsKnownPCM), which the mask cannot say
	RateHz      int
	Bits        int

	ArtworkMBID    string
	ArtworkVersion string
	ReleaseMBID    string
	FolderPath     string

	AddedAt   int64
	UpdatedAt int64

	SortTitle  string
	SortArtist string
	Bucket     string

	Routed     bool
	RoutedUDNs []string

	// SourceIDs are the library sources this album draws from, sorted:
	// LocalSourceID when at least one track is a filesystem track, plus
	// one SourceID per upstream contributing a track. An album with
	// tracks from two places carries both, and matches a filter for
	// either — membership is "has a track here", not "belongs here".
	//
	// Derived rather than left to the reader: `!Routed` happens to mean
	// "has a local track" today, but only because Routed is itself
	// `routedAll && len(udns) > 0`. Stacking a second derivation on
	// that would make the source filter silently wrong the day either
	// definition moved.
	SourceIDs []string

	// TrackPaths are the member paths, pre-sorted by (disc, track,
	// path). Paths only, not hydrated rows: album detail re-queries by
	// path so variant / analysis / favourite state is fresh without a
	// catalog rebuild, and holding 50k full rows in the snapshot is the
	// memory the OOM discipline exists to avoid.
	TrackPaths []string
	// LocalPaths are those of TrackPaths that are files on this bridge's own
	// disks, in the same order: TrackPaths itself where no upstream has a song
	// of the album, nil where Routed. The path of any other names no file here,
	// though a folder here may have the same one.
	LocalPaths []string
}

// Artist is one artist row. Every "; " segment of a track's artist AND
// album-artist gets one, mirroring the client's secondary-artist rows —
// a featured credit is findable without owning album identity.
type Artist struct {
	ID         string
	Name       string
	SortName   string
	Bucket     string
	TrackCount int
	AlbumCount int
	AlbumIDs   []string
	// AlbumTracks[i] is how many of this artist's tracks sit in
	// AlbumIDs[i]. Aligned by construction — rankAlbums emits the two
	// together and nothing else writes them.
	//
	// Here so a filtered view can state a TRUE count. TrackCount is
	// whole-library, and an artist grid narrowed to one source that
	// went on reporting it would be quietly wrong on every tile; the
	// sum over the surviving albums is the honest number.
	AlbumTracks []int
	ArtistMBID  string
	AddedAt     int64
}

// AxisEntry mirrors iOS LibraryAxisEntry field-for-field: one genre or
// composer group.
type AxisEntry struct {
	ID          string
	DisplayName string
	SortName    string
	Bucket      string
	TrackCount  int
	AlbumIDs    []string
	// AlbumTracks[i] is how many of this group's tracks sit in
	// AlbumIDs[i] — see Artist.AlbumTracks. Load-bearing for genres
	// twice over: finishAxis ORDERS them by TrackCount, so a filtered
	// list that kept the whole-library number would be sorted by
	// something the reader cannot see.
	AlbumTracks []int
	RawVariants []string
}

// Stats are the whole-library totals a header can render without
// walking the slices.
type Stats struct {
	Tracks       int
	Albums       int
	Artists      int
	RoutedTracks int
}

// Catalog is one immutable snapshot. Never mutated after Build
// returns — the admin server publishes it through an atomic.Pointer,
// so a reader holding an older snapshot must stay correct.
type Catalog struct {
	BuiltAt   time.Time
	Albums    []Album
	Artists   []Artist
	Genres    []AxisEntry
	Composers []AxisEntry
	Stats     Stats

	// SourceTracks counts tracks per source id (LocalSourceID or a
	// SourceID). Accumulated during Build, where every row's own source
	// is in hand, which makes it exact for free — the alternative was
	// deriving it from albums, and an album spanning two sources cannot
	// be split without asking the store per track.
	//
	// Read-only, like every other field here: the snapshot is published
	// through an atomic.Pointer and shared by concurrent readers.
	SourceTracks map[string]int

	albumIndex  map[string]int
	artistIndex map[string]int
	genreIndex  map[string]int
	compIndex   map[string]int
	trackAlbum  map[string]string
}

// AlbumByID returns the album and whether it exists.
func (c *Catalog) AlbumByID(id string) (Album, bool) {
	i, ok := c.albumIndex[id]
	if !ok {
		return Album{}, false
	}
	return c.Albums[i], true
}

// ArtistByID returns the artist and whether it exists.
func (c *Catalog) ArtistByID(id string) (Artist, bool) {
	i, ok := c.artistIndex[id]
	if !ok {
		return Artist{}, false
	}
	return c.Artists[i], true
}

// GenreByID / ComposerByID resolve an axis entry.
func (c *Catalog) GenreByID(id string) (AxisEntry, bool) {
	i, ok := c.genreIndex[id]
	if !ok {
		return AxisEntry{}, false
	}
	return c.Genres[i], true
}

func (c *Catalog) ComposerByID(id string) (AxisEntry, bool) {
	i, ok := c.compIndex[id]
	if !ok {
		return AxisEntry{}, false
	}
	return c.Composers[i], true
}

// AlbumIDForPath maps a track path to its album, for hydrating
// favourites, playlists, mixes and search hits.
func (c *Catalog) AlbumIDForPath(p string) (string, bool) {
	id, ok := c.trackAlbum[p]
	return id, ok
}

// HashID is the URL-safe stable id for a natural key. The natural keys
// here (an albumID is "<artist>|<album>|<year>", an axis key is
// arbitrary tag text) contain "|", "/", spaces and any Unicode, so
// they cannot be path segments. A 16-hex digest is bounded-alphabet,
// so a route regex can validate it BEFORE any lookup — the same
// discipline the artwork routes use.
func HashID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// Builder accumulates rows into a Catalog. Not safe for concurrent
// use; build one per snapshot.
type Builder struct {
	albums       map[string]*albumAcc
	artists      map[string]*artistAcc
	genres       map[string]*axisAcc
	composers    map[string]*axisAcc
	stats        Stats
	sourceTracks map[string]int

	// These two maps keep the album artist's id off a performer's page (backlog
	// B1911). Before B1825 the lookup of a performer MusicBrainz did not know went
	// on to the album artist, and a row with an id is as a rule not looked up
	// again. The row does not say so; the album artist's own tracks can. Nothing
	// of the maps goes into the Catalog. The enricher looks each row this proves
	// wrong up once more (WrongArtistIDs, backlog B1911b); the votes are left out
	// all the same, for a row it has not reached and for one that comes later.
	//
	// witnesses: by artist key, the ids the artist's own tracks carry (witnessKey).
	// doubtful: how often a performer got an id on the albums of one artist who is
	// another by name (enrich.MayBeOneArtist). Build leaves those votes out where
	// the album artist's witnesses hold that id and no other, and the performer's
	// own do not hold it.
	//
	// Accepted: a performer who is the album artist under a name the comparison
	// does not match (initials, another spelling, a former name) loses the right
	// picture where every vote is from that artist's albums. No picture is better
	// than another artist's. An id a fingerprint gave is judged like any other.
	witnesses witnesses
	doubtful  map[doubtfulVote]int
}

// witnesses is, by artist key, the ids the artist's own tracks carry.
type witnesses map[string]map[string]struct{}

// doubtfulVote is a performer's vote for id on an album of albumArtist, by key.
type doubtfulVote struct{ performer, albumArtist, id string }

type voteMap map[string]int

func (v voteMap) add(s string) {
	if s != "" {
		v[s]++
	}
}

// pick returns the most-voted value; ties break on the
// lexicographically smallest so the result never depends on map
// iteration or arrival order.
func (v voteMap) pick() string {
	best, bestN := "", -1
	for s, n := range v {
		if n > bestN || (n == bestN && s < best) {
			best, bestN = s, n
		}
	}
	return best
}

type albumAcc struct {
	id           string
	titleVotes   voteMap
	artistVotes  voteMap
	yearVotes    map[int]int
	coverVotes   voteMap
	versionVotes voteMap
	releaseVotes voteMap
	qualityVotes map[QualityBucket]int
	rateVotes    map[int]int
	bitsVotes    map[int]int
	mask         QualityMask
	anyPCM       bool
	discs        map[int]struct{}
	udns         map[string]struct{}
	routedAll    bool
	tracks       []albumTrack
	duration     float64
	size         int64
	addedAt      int64
	updatedAt    int64
	dirs         []string
}

type albumTrack struct {
	path   string
	disc   int
	track  int
	routed bool
}

type artistAcc struct {
	id        string
	nameVotes voteMap
	mbidVotes voteMap
	tracks    int
	albums    map[string]int
	addedAt   int64
}

type axisAcc struct {
	id          string
	nameVotes   voteMap
	tracks      int
	albums      map[string]int
	rawVariants map[string]struct{}
}

// New returns an empty Builder.
func New() *Builder {
	return &Builder{
		albums:       map[string]*albumAcc{},
		artists:      map[string]*artistAcc{},
		genres:       map[string]*axisAcc{},
		composers:    map[string]*axisAcc{},
		sourceTracks: map[string]int{},
		witnesses:    witnesses{},
		doubtful:     map[doubtfulVote]int{},
	}
}

// Add folds one row in. Order-independent: every tie-break resolves on
// values, never on arrival, which TestFoldIsInputOrderIndependent pins.
func (b *Builder) Add(r Row) {
	res := dupes.Resolve(r.dupeRow())
	albumID := dupes.AlbumIDOf(res)

	b.stats.Tracks++
	sourceID := LocalSourceID
	if r.RoutedUDN != "" {
		b.stats.RoutedTracks++
		sourceID = SourceID(r.RoutedUDN)
	}
	b.sourceTracks[sourceID]++

	a := b.albums[albumID]
	if a == nil {
		a = &albumAcc{
			id: albumID, titleVotes: voteMap{}, artistVotes: voteMap{},
			yearVotes: map[int]int{}, coverVotes: voteMap{}, versionVotes: voteMap{},
			releaseVotes: voteMap{}, qualityVotes: map[QualityBucket]int{},
			rateVotes: map[int]int{}, bitsVotes: map[int]int{},
			discs: map[int]struct{}{}, udns: map[string]struct{}{},
			routedAll: true, addedAt: r.IndexedAt, updatedAt: r.IndexedAt,
		}
		b.albums[albumID] = a
	}
	// Title votes use the CLEANED display form, matching iOS
	// Album.displayName — the routed library's folder names carry
	// bracket cruft like "[A] What's Up- [134283123] [2019]".
	a.titleVotes.add(dupes.CleanDisplayName(res.Album))
	a.artistVotes.add(res.AlbumArtist)
	if res.Year > 0 {
		a.yearVotes[res.Year]++
	}
	a.coverVotes.add(r.ArtworkMBID)
	a.versionVotes.add(r.ArtworkVersion)
	a.releaseVotes.add(r.ReleaseMBID)

	q := Classify(r.Codec, r.SampleRate, r.BitsPerSample, r.IsDSD)
	a.qualityVotes[q]++
	a.mask.add(q)
	if IsKnownPCM(r.Codec, r.IsDSD) {
		a.anyPCM = true
	}
	if r.SampleRate > 0 {
		a.rateVotes[r.SampleRate]++
	}
	if r.BitsPerSample > 0 {
		a.bitsVotes[r.BitsPerSample]++
	}
	a.discs[res.Disc] = struct{}{}
	if r.RoutedUDN != "" {
		a.udns[r.RoutedUDN] = struct{}{}
	} else {
		a.routedAll = false
	}
	a.tracks = append(a.tracks, albumTrack{path: r.Path, disc: res.Disc, track: res.Track, routed: r.RoutedUDN != ""})
	a.duration += r.Duration
	a.size += r.Size
	if r.IndexedAt > 0 {
		if a.addedAt == 0 || r.IndexedAt < a.addedAt {
			a.addedAt = r.IndexedAt
		}
		if r.IndexedAt > a.updatedAt {
			a.updatedAt = r.IndexedAt
		}
	}
	a.dirs = append(a.dirs, path.Dir(r.Path))

	// Artists: every segment of BOTH credits, so a featured artist is
	// findable without owning album identity. The row's one artist id is
	// a vote for the names it was looked up for, never for a guest.
	idOwners := artistIDOwners(r, res)
	albumArtist := ""
	if r.ArtistMBID != "" {
		albumArtist = soleCredit(r.AlbumArtist)
		b.witnesses.note(r, albumArtist)
	}
	for _, name := range artistSegmentsFor(res) {
		key := dupes.Normalize(name)
		if key == "" {
			continue
		}
		ar := b.artists[key]
		if ar == nil {
			ar = &artistAcc{id: key, nameVotes: voteMap{}, mbidVotes: voteMap{},
				albums: map[string]int{}, addedAt: r.IndexedAt}
			b.artists[key] = ar
		}
		ar.nameVotes.add(name)
		if slices.Contains(idOwners, key) {
			b.voteForID(ar, name, albumArtist, r.ArtistMBID)
		}
		ar.tracks++
		ar.albums[albumID]++
		if r.IndexedAt > 0 && (ar.addedAt == 0 || r.IndexedAt < ar.addedAt) {
			ar.addedAt = r.IndexedAt
		}
	}

	addAxis(b.genres, genreSegments(r.Genre), albumID)
	addAxis(b.composers, composerSegments(r.Composer), albumID)
}

// artistIDOwners returns the keys of the names a row's artist id was
// looked up for, or none where the row does not say whose it is. The
// picture and the biography follow the id: given to every name on the
// row, it put the main artist's on a guest's page and on "Various
// Artists" (backlog B1800).
//
// The enricher looked the artist tag up AS WRITTEN, so r.Artist decides
// and never res.Artist: dupes.Resolve fills an empty tag from the path.
//
//   - The tag names somebody: the first of its "; " segments, and its
//     lead credit as the lookup narrows it, where the row names that one
//     too. In practice it is the album artist: "Band feat. Guest" is one
//     segment, and on an album by Band whose every track has a guest,
//     nothing else gives Band's own row an id.
//   - It is a placeholder the lookup never asks for ("CD 01"): the id is
//     the album artist's, so they take it, being one credit and no
//     placeholder themselves.
//   - It is empty, or any other placeholder ("Unknown", "Various
//     Artists"): nobody. The id may come from a fingerprint, from a real
//     entry of that name or from the album artist.
//
// Accepted: the lookup stops at the first name that matches, and the row
// does not say which one did. Where MusicBrainz knows an artist by the
// whole tag, "Band feat. Guest", Band gets a vote for that artist. Before
// B1800 every name on the row got it. Band shows the id most of its tracks
// vote for, so other tracks of Band's, where there are any, outvote it.
func artistIDOwners(r Row, res dupes.Resolved) []string {
	if r.ArtistMBID == "" || strings.TrimSpace(r.Artist) == "" {
		return nil
	}
	if !enrich.IsPlaceholderArtist(r.Artist) {
		return []string{dupes.ArtistID(res.Artist), leadCreditKey(r.Artist)}
	}
	if !enrich.IsUnsearchableArtist(r.Artist) ||
		strings.TrimSpace(r.AlbumArtist) == "" || enrich.IsPlaceholderArtist(r.AlbumArtist) {
		return nil
	}
	credits := dupes.SplitArtistDisplayName(res.AlbumArtist)
	if len(credits) != 1 {
		return nil
	}
	return []string{dupes.Normalize(credits[0])}
}

// leadCreditKey returns the key of an artist tag's lead credit, or "", which
// is no artist row's key, where that credit is a placeholder.
//
// Narrowed as the tag is written, which is what the lookup does, and cleaned
// after, as every name here is: "Band* feat. Guest" and "Band [123] feat.
// Guest" both give "band". Either form can be the one that shows a
// placeholder: "CD [01]" as written, "Unknown [12]" once cleaned.
func leadCreditKey(artist string) string {
	lead := enrich.LeadCredit(artist)
	name := dupes.CleanArtistName(lead)
	if enrich.IsPlaceholderArtist(lead) || enrich.IsPlaceholderArtist(name) {
		return ""
	}
	return dupes.Normalize(name)
}

// voteForID gives ar its row's artist id: as a vote, or as a doubtful one.
func (b *Builder) voteForID(ar *artistAcc, name, albumArtist, id string) {
	if v, doubtful := doubtfulVoteOf(ar.id, name, albumArtist, id); doubtful {
		b.doubtful[v]++
		return
	}
	ar.mbidVotes.add(id)
}

// doubtfulVoteOf returns the vote for id of the performer with that key, where it
// is a doubtful one: albumArtist, the row's soleCredit, is another artist by name.
// name is the performer's one credit, never the whole artist tag: "Obscure
// Soprano; Karajan" matches Karajan.
func doubtfulVoteOf(performer, name, albumArtist, id string) (v doubtfulVote, doubtful bool) {
	key := dupes.Normalize(albumArtist)
	if key == "" || key == performer || enrich.MayBeOneArtist(name, albumArtist) {
		return doubtfulVote{}, false
	}
	return doubtfulVote{performer: performer, albumArtist: key, id: id}, true
}

// note takes in the id of r, where r is an artist's own track. albumArtist is the
// album artist tag's soleCredit.
func (w witnesses) note(r Row, albumArtist string) {
	key := witnessKey(r, albumArtist)
	if key == "" {
		return
	}
	if w[key] == nil {
		w[key] = map[string]struct{}{}
	}
	w[key][strings.ToLower(r.ArtistMBID)] = struct{}{}
}

// witnessKey returns the key of the artist whose own track a row with an id is,
// or "": the artist tag names one artist, the album artist tag is blank or names
// the same one, and there is an album tag. All as the row has them, never as
// dupes.Resolve fills them in from the path. The scanner stores a folder's name for
// a file without tags, and that counts: it is the name the id was looked up for.
// albumArtist is the album artist tag's soleCredit.
func witnessKey(r Row, albumArtist string) string {
	artist := albumArtist
	if r.Artist != r.AlbumArtist {
		artist = soleCredit(r.Artist)
	}
	key := dupes.Normalize(artist)
	if strings.TrimSpace(r.Album) == "" ||
		(strings.TrimSpace(r.AlbumArtist) != "" && dupes.Normalize(albumArtist) != key) {
		return ""
	}
	return key
}

// soleCredit returns the one artist a tag names, as the catalog shows the name.
// It is "" where the tag is blank, names several, or is a placeholder, as
// written ("CD [01]") or once cleaned ("Unknown [12]").
func soleCredit(tag string) string {
	credits := dupes.SplitArtistDisplayName(dupes.CleanArtistName(tag))
	if len(credits) != 1 || enrich.IsPlaceholderArtist(tag) ||
		(credits[0] != tag && enrich.IsPlaceholderArtist(credits[0])) {
		return ""
	}
	return credits[0]
}

// disprove reports whether v is a vote for the album artist's id: that artist's own
// tracks hold it and no other, and the performer's own do not hold it. No artist id
// is read from a file's tags: one is stored as the service that gave it wrote it, so
// ids are compared in one letter case.
func (w witnesses) disprove(v doubtfulVote) bool {
	id := strings.ToLower(v.id)
	_, theirs := w[v.albumArtist][id]
	_, own := w[v.performer][id]
	return theirs && !own && len(w[v.albumArtist]) == 1
}

// settleDoubtfulVotes counts the doubtful votes, once every row is in, except
// those the witnesses disprove.
func (b *Builder) settleDoubtfulVotes() {
	for v, n := range b.doubtful {
		if !b.witnesses.disprove(v) {
			b.artists[v.performer].mbidVotes[v.id] += n
		}
	}
}

// WrongArtistIDs finds the rows whose stored artist id the library proves wrong, for
// the enricher to look up once more (backlog B1911b). It reads the evidence by which
// Build settles an artist's id, and nothing else of a row: a row is wrong where the
// catalog leaves out every vote it gives its id. One vote that counts keeps it off
// the list. Not safe for concurrent use.
type WrongArtistIDs struct {
	witnesses witnesses
	doubtful  []doubtfulRow
}

// doubtfulRow is a row whose every vote for its id is a doubtful one.
type doubtfulRow struct {
	row   enrich.StoredArtistID
	votes []doubtfulVote
}

// NewWrongArtistIDs returns a WrongArtistIDs with no row in it.
func NewWrongArtistIDs() *WrongArtistIDs { return &WrongArtistIDs{witnesses: witnesses{}} }

// Add takes one row in. The order of the rows makes no difference.
func (w *WrongArtistIDs) Add(r Row) {
	if r.ArtistMBID == "" {
		return
	}
	albumArtist := soleCredit(r.AlbumArtist)
	w.witnesses.note(r, albumArtist)
	res := dupes.Resolve(r.dupeRow())
	idOwners := artistIDOwners(r, res)
	var votes []doubtfulVote
	for _, name := range artistSegmentsFor(res) {
		key := dupes.Normalize(name)
		if !slices.Contains(idOwners, key) {
			continue
		}
		v, doubtful := doubtfulVoteOf(key, name, albumArtist, r.ArtistMBID)
		if !doubtful {
			return
		}
		votes = append(votes, v)
	}
	if len(votes) > 0 {
		row := enrich.StoredArtistID{Path: r.Path, IndexedAt: r.IndexedAt, ArtistMBID: r.ArtistMBID}
		w.doubtful = append(w.doubtful, doubtfulRow{row: row, votes: votes})
	}
}

// Rows returns the wrong rows among those taken in, by path.
func (w *WrongArtistIDs) Rows() []enrich.StoredArtistID {
	var rows []enrich.StoredArtistID
	for _, d := range w.doubtful {
		if !slices.ContainsFunc(d.votes, func(v doubtfulVote) bool { return !w.witnesses.disprove(v) }) {
			rows = append(rows, d.row)
		}
	}
	slices.SortFunc(rows, func(a, b enrich.StoredArtistID) int { return strings.Compare(a.Path, b.Path) })
	return rows
}

// artistSegmentsFor returns the deduped credit segments for one row —
// album artist first so it wins the display vote on ties.
func artistSegmentsFor(res dupes.Resolved) []string {
	segs := dupes.SplitArtistDisplayName(res.AlbumArtist)
	segs = append(segs, dupes.SplitArtistDisplayName(res.Artist)...)
	seen := map[string]struct{}{}
	out := segs[:0]
	for _, s := range segs {
		k := dupes.Normalize(s)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}

func addAxis(dst map[string]*axisAcc, segs []Segment, albumID string) {
	for _, seg := range segs {
		e := dst[seg.Key]
		if e == nil {
			e = &axisAcc{id: seg.Key, nameVotes: voteMap{},
				albums: map[string]int{}, rawVariants: map[string]struct{}{}}
			dst[seg.Key] = e
		}
		e.nameVotes.add(seg.Display)
		e.rawVariants[seg.Display] = struct{}{}
		e.tracks++
		e.albums[albumID]++
	}
}

// Build finalises the snapshot. Every ordering below is total, so two
// builds from the same rows in any order are DeepEqual.
func (b *Builder) Build(now time.Time) *Catalog {
	c := &Catalog{
		BuiltAt: now,
		// Handed over, not copied: the Builder is single-use and is
		// dropped by its caller once Build returns, so nothing can write
		// through the old reference afterwards.
		SourceTracks: b.sourceTracks,
		albumIndex:   make(map[string]int, len(b.albums)),
		artistIndex:  make(map[string]int, len(b.artists)),
		genreIndex:   make(map[string]int, len(b.genres)),
		compIndex:    make(map[string]int, len(b.composers)),
		trackAlbum:   make(map[string]string, b.stats.Tracks),
	}

	c.Albums = make([]Album, 0, len(b.albums))
	for _, a := range b.albums {
		c.Albums = append(c.Albums, a.finish(c.trackAlbum))
	}
	sort.Slice(c.Albums, func(i, j int) bool {
		x, y := c.Albums[i], c.Albums[j]
		if cmp := naturalCompare(x.SortArtist, y.SortArtist); cmp != 0 {
			return cmp < 0
		}
		if cmp := naturalCompare(x.SortTitle, y.SortTitle); cmp != 0 {
			return cmp < 0
		}
		return x.ID < y.ID
	})
	for i, a := range c.Albums {
		c.albumIndex[a.ID] = i
	}

	b.settleDoubtfulVotes()
	c.Artists = make([]Artist, 0, len(b.artists))
	for _, ar := range b.artists {
		c.Artists = append(c.Artists, ar.finish())
	}
	sort.Slice(c.Artists, func(i, j int) bool {
		x, y := c.Artists[i], c.Artists[j]
		if cmp := naturalCompare(x.SortName, y.SortName); cmp != 0 {
			return cmp < 0
		}
		return x.ID < y.ID
	})
	for i, ar := range c.Artists {
		c.artistIndex[ar.ID] = i
	}

	// Genres order by track count desc then name — the iOS convention;
	// composers order alphabetically by surname-first sort name.
	c.Genres = finishAxis(b.genres, false)
	for i, g := range c.Genres {
		c.genreIndex[g.ID] = i
	}
	c.Composers = finishAxis(b.composers, true)
	for i, cp := range c.Composers {
		c.compIndex[cp.ID] = i
	}

	b.stats.Albums = len(c.Albums)
	b.stats.Artists = len(c.Artists)
	c.Stats = b.stats
	return c
}

func (a *albumAcc) finish(trackAlbum map[string]string) Album {
	title := a.titleVotes.pick()
	albumArtist := a.artistVotes.pick()

	sort.Slice(a.tracks, func(i, j int) bool {
		x, y := a.tracks[i], a.tracks[j]
		if x.disc != y.disc {
			return x.disc < y.disc
		}
		if x.track != y.track {
			return x.track < y.track
		}
		return x.path < y.path
	})
	// The index publishes the HASHED id, not the natural key: every
	// other public surface (Album.ID, AlbumIDs, the route parameter)
	// is the hash, and a lookup that returned the natural key would
	// resolve against nothing.
	publicID := HashID(a.id)
	paths := make([]string, len(a.tracks))
	for i, t := range a.tracks {
		paths[i] = t.path
		trackAlbum[t.path] = publicID
	}
	local := paths
	if len(a.udns) > 0 {
		local = nil
		for _, t := range a.tracks {
			if !t.routed {
				local = append(local, t.path)
			}
		}
	}

	udns := make([]string, 0, len(a.udns))
	// routedAll starts true and is cleared by the first filesystem
	// track, so it is exactly "no local track here".
	sourceIDs := make([]string, 0, len(a.udns)+1)
	if !a.routedAll {
		sourceIDs = append(sourceIDs, LocalSourceID)
	}
	for u := range a.udns {
		udns = append(udns, u)
		sourceIDs = append(sourceIDs, SourceID(u))
	}
	sort.Strings(udns)
	sort.Strings(sourceIDs)

	sortArtist := sortKey(albumArtist)
	return Album{
		ID:          publicID,
		Title:       title,
		AlbumArtist: albumArtist,
		ArtistID:    HashID(dupes.ArtistID(albumArtist)),
		Year:        pickModalInt(a.yearVotes),
		TrackCount:  len(a.tracks),
		DiscCount:   len(a.discs),
		Duration:    a.duration,
		SizeBytes:   a.size,

		Quality:     pickQuality(a.qualityVotes),
		QualityMask: a.mask,
		AnyPCM:      a.anyPCM,
		RateHz:      pickModalInt(a.rateVotes),
		Bits:        pickModalInt(a.bitsVotes),

		ArtworkMBID:    pickCoverRef(a.coverVotes),
		ArtworkVersion: a.versionVotes.pick(),
		ReleaseMBID:    a.releaseVotes.pick(),
		FolderPath:     commonDir(a.dirs),

		AddedAt:   a.addedAt,
		UpdatedAt: a.updatedAt,

		SortTitle:  sortKey(title),
		SortArtist: sortArtist,
		Bucket:     bucket(sortArtist),

		Routed:     a.routedAll && len(a.udns) > 0,
		RoutedUDNs: udns,
		SourceIDs:  sourceIDs,
		TrackPaths: paths,
		LocalPaths: local,
	}
}

func (ar *artistAcc) finish() Artist {
	name := ar.nameVotes.pick()
	albumIDs, albumTracks := rankAlbums(ar.albums)
	sn := sortKey(name)
	return Artist{
		ID:          HashID(ar.id),
		Name:        name,
		SortName:    sn,
		Bucket:      bucket(sn),
		TrackCount:  ar.tracks,
		AlbumCount:  len(albumIDs),
		AlbumIDs:    albumIDs,
		AlbumTracks: albumTracks,
		ArtistMBID:  ar.mbidVotes.pick(),
		AddedAt:     ar.addedAt,
	}
}

func finishAxis(src map[string]*axisAcc, composer bool) []AxisEntry {
	out := make([]AxisEntry, 0, len(src))
	for _, e := range src {
		display := e.nameVotes.pick()
		variants := make([]string, 0, len(e.rawVariants))
		for v := range e.rawVariants {
			variants = append(variants, v)
		}
		// Sorted so composerSortName's "first comma-form variant wins"
		// pick is deterministic — the Swift docstring requires it.
		sort.Strings(variants)
		sn := display
		if composer {
			sn = composerSortName(display, variants)
		}
		key := sortKey(sn)
		albumIDs, albumTracks := rankAlbums(e.albums)
		out = append(out, AxisEntry{
			ID:          HashID(e.id),
			DisplayName: display,
			SortName:    key,
			Bucket:      bucket(key),
			TrackCount:  e.tracks,
			AlbumIDs:    albumIDs,
			AlbumTracks: albumTracks,
			RawVariants: variants,
		})
	}
	if composer {
		sort.Slice(out, func(i, j int) bool {
			if cmp := naturalCompare(out[i].SortName, out[j].SortName); cmp != 0 {
				return cmp < 0
			}
			return out[i].ID < out[j].ID
		})
		return out
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TrackCount != out[j].TrackCount {
			return out[i].TrackCount > out[j].TrackCount
		}
		if cmp := naturalCompare(out[i].SortName, out[j].SortName); cmp != 0 {
			return cmp < 0
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// rankAlbums orders an axis/artist's albums by in-group track count
// desc, then album key asc. albumIDs[0] is the group's primary tile
// cover, so a Set-order fold would reshuffle it on every rebuild —
// this ordering is what makes it stable.
// Returns the in-group track counts alongside, aligned index for
// index, so a caller narrowing the list can restate the total from the
// albums that survived. Emitting them together is what keeps the two
// slices aligned; nothing else may write either.
func rankAlbums(counts map[string]int) ([]string, []int) {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	tracks := make([]int, len(keys))
	for i, k := range keys {
		tracks[i] = counts[k]
		keys[i] = HashID(k)
	}
	return keys, tracks
}

func pickModalInt(votes map[int]int) int {
	best, bestN := 0, 0
	for v, n := range votes {
		if n > bestN || (n == bestN && v < best) {
			best, bestN = v, n
		}
	}
	return best
}

func pickQuality(votes map[QualityBucket]int) QualityBucket {
	best, bestN := QualityUnknown, -1
	for q, n := range votes {
		if n > bestN || (n == bestN && qualityRank(q) > qualityRank(best)) {
			best, bestN = q, n
		}
	}
	return best
}

// pickCoverRef mirrors the rule the Library Inspector already uses
// (moved here so the album grid and the inspector tiles cannot drift
// on which cover represents a group): most votes wins; a UUID outranks
// a local-<sha> sentinel at equal votes; lexicographic tie-break for
// determinism.
func pickCoverRef(votes voteMap) string {
	best, bestVotes, bestLocal := "", -1, true
	for m, n := range votes {
		isLocal := strings.HasPrefix(m, "local-")
		switch {
		case n > bestVotes:
		case n == bestVotes && bestLocal && !isLocal:
		case n == bestVotes && bestLocal == isLocal && m < best:
		default:
			continue
		}
		best, bestVotes, bestLocal = m, n, isLocal
	}
	return best
}

// commonDir is the longest shared directory prefix of the members —
// the album's folder, used for booklet lookup and "reveal in browse".
// Compares whole segments so two sibling directories that merely share
// a name prefix ("Live" and "Live Deluxe") don't produce a path that
// exists on neither.
func commonDir(dirs []string) string {
	if len(dirs) == 0 {
		return ""
	}
	common := strings.Split(dirs[0], "/")
	for _, d := range dirs[1:] {
		segs := strings.Split(d, "/")
		n := len(common)
		if len(segs) < n {
			n = len(segs)
		}
		i := 0
		for i < n && common[i] == segs[i] {
			i++
		}
		common = common[:i]
		if len(common) == 0 {
			return ""
		}
	}
	return strings.Join(common, "/")
}

// SearchHit is one catalog-side match — an album or an artist.
type SearchHit struct {
	ID     string
	Name   string
	Detail string // album artist, or "N albums · M tracks" for an artist
	Album  *Album // set for album hits so the caller can render a cover
}

// Search matches albums and artists against a query.
//
// Runs against the in-memory snapshot, so it is a map-free linear scan
// over a few thousand entries — microseconds, and no SQL. Tracks are
// NOT searched here: they live in the FTS5 index, which is the right
// tool for a 25k-row full-text match and already exists.
//
// Matching is on the SORT KEY, not the display name, which is what
// makes it behave the way a listener expects: the key is
// diacritic-folded, punctuation-stripped and article-stripped, so
// "beatles" finds "The Beatles", "eric" finds "Éric Serra", and "aha"
// finds "a-ha". A display-name substring match would find none of them.
//
// Results are ordered by match quality — prefix beats interior — then
// by the catalog's own order, so repeated searches are stable.
func (c *Catalog) Search(query string, limit int) (albums, artists []SearchHit) {
	key := sortKey(query)
	if key == "" || limit <= 0 {
		return nil, nil
	}
	albums = searchRanked(len(c.Albums), limit, func(i int) (string, bool) {
		a := c.Albums[i]
		if strings.Contains(a.SortTitle, key) {
			return a.SortTitle, true
		}
		// An album also matches on its artist, so "krall" surfaces her
		// records rather than only an album literally titled Krall.
		return a.SortArtist, strings.Contains(a.SortArtist, key)
	}, func(i int) SearchHit {
		a := c.Albums[i]
		return SearchHit{ID: a.ID, Name: a.Title, Detail: a.AlbumArtist, Album: &c.Albums[i]}
	}, key)
	artists = searchRanked(len(c.Artists), limit, func(i int) (string, bool) {
		return c.Artists[i].SortName, strings.Contains(c.Artists[i].SortName, key)
	}, func(i int) SearchHit {
		ar := c.Artists[i]
		return SearchHit{ID: ar.ID, Name: ar.Name,
			Detail: plural(ar.AlbumCount, "album") + " · " + plural(ar.TrackCount, "track")}
	}, key)
	return albums, artists
}

// searchRanked collects matches, preferring prefix hits, and stops once
// it has `limit` of them at the best available rank.
func searchRanked(n, limit int, match func(int) (string, bool),
	build func(int) SearchHit, key string) []SearchHit {
	var prefix, interior []SearchHit
	for i := 0; i < n; i++ {
		field, ok := match(i)
		if !ok {
			continue
		}
		if strings.HasPrefix(field, key) {
			if len(prefix) < limit {
				prefix = append(prefix, build(i))
			}
			continue
		}
		if len(interior) < limit {
			interior = append(interior, build(i))
		}
	}
	out := prefix
	for _, h := range interior {
		if len(out) >= limit {
			break
		}
		out = append(out, h)
	}
	return out
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
