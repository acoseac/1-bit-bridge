package upnp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Walked is a single track yielded by a Browse-Folders walk. Path is the
// stable, filesystem-derived form the bridge persists as identity (the
// SHA-256 trackID hashes on it); ObjectID + Res are the volatile locators
// the file proxy re-resolves at fetch time.
type Walked struct {
	// Path is the stable identity: pathPrefix + joined directory chain +
	// "<NN - Title>.<ext>". Directory titles come from the actual
	// filesystem tree (MiniDLNA's Browse Folders view); track filename
	// is synthesized from the metadata-title + the <res> file extension
	// (the upstream's DIDL never exposes the source filename). Stable
	// across MiniDLNA DB rebuilds + reboots; CHANGES when the user
	// edits a title tag (rare, acceptable per the plan).
	//
	// Different songs of one folder can come out alike. Each has a Path of
	// its own all the same: the plain one, then "<NN - Title> (2).<ext>" and
	// so on, and a song keeps the one its stored row has (nameSongs, backlog
	// B1823).
	Path string

	// ObjectID is the ContentDirectory item id at walk time. VOLATILE
	// (position-based on MiniDLNA) — stored as a Tier-2 resolution
	// hint, NOT identity.
	ObjectID string

	// ParentObjectID is the container the item lives under. Powers the
	// "amortized parent re-resolution" cache-heal path.
	ParentObjectID string

	// Res is the upstream HTTP URL captured at walk time. VOLATILE
	// (host:port can float on a Wi-Fi/hotspot swap, numeric file id
	// renumbers on a full DB rebuild). The file proxy reconstructs
	// host:port from the live SSDP registry + re-Browses on 404.
	Res           string
	ProtocolInfo  string
	Size          int64
	Duration      string // raw "H:MM:SS.mmm"
	SampleRate    int
	BitsPerSample int
	Channels      int

	// Metadata fields populated from DIDL.
	Title       string
	Artist      string
	AlbumArtist string // "" when the server names none
	Album       string
	Genre       string
	Date        string
	TrackNumber int
	AlbumArtURI string

	// AlbumPath is the parent-folder Path of this item (the album
	// container's stable path). Lets the proxy's parent-re-Browse heal
	// every sibling track in one round-trip on a global id scramble.
	AlbumPath string
}

// WalkOptions configures BrowseFoldersWalk.
type WalkOptions struct {
	// RootObjectID is the ContentDirectory id whose subtree is walked.
	// MiniDLNA exposes the filesystem view under id "64" ("Browse
	// Folders"); other servers may differ. Caller picks the right id
	// by inspecting the root Browse (id "0").
	RootObjectID string

	// PathPrefix is prepended to every yielded Path so multi-server
	// setups can't collide (e.g. "Chord 2Go" + "/Music/Artist/...").
	// Trimmed of surrounding slashes; "" allowed.
	PathPrefix string

	// MaxItems caps the total tracks yielded as a defense-in-depth
	// against a runaway server. Defaults to 50_000.
	MaxItems int

	// MaxDepth caps recursion. Defaults to 12 — deep enough for any
	// realistic library hierarchy; shallow enough to fail loudly on a
	// pathological/cyclic server.
	MaxDepth int

	// MaxContainers caps the containers the walk Browses (backlog B164).
	// MaxItems counts audio items only, so a tree of empty containers —
	// from a hostile, broken or spoofed upstream — never met it, and
	// MaxDepth bounds a chain, not a wide tree: four children a level is
	// 16.7M containers by depth 12. Defaults to defaultMaxContainers.
	// Reaching it ends the walk with ErrWalkContainerBudget, an
	// ErrWalkTruncated, so the ingest reaps nothing and walks again on its
	// next tick.
	MaxContainers int

	// MaxDuration caps the walk's wall time (backlog B164): an upstream that
	// answers each Browse just inside its request timeout is bounded by no
	// count. Defaults to defaultMaxDuration. Checked between Browse calls;
	// reaching it ends the walk with ErrWalkTimeBudget, an ErrWalkTruncated.
	MaxDuration time.Duration

	// now is the walk's clock, for tests; nil is time.Now.
	now func() time.Time

	// SkipContainerTitles is an optional set of (case-insensitive) folder
	// titles to skip at the TOP LEVEL of the walk — MiniDLNA exposes
	// `System Volume Information` alongside `Music` and we don't want
	// to walk it. Matched only against direct children of RootObjectID.
	SkipContainerTitles []string

	// Stored answers for the songs an earlier import stored, so that each
	// keeps its path (nameSongs). Optional: nil says there are none.
	Stored StoredSongs
}

// StoredSongs is what a walk asks the import about the rows it stored.
type StoredSongs interface {
	// Names returns the stored paths that belong to a plain one: that path
	// and its numbered forms (PlainPath), in the order of their numbers,
	// whichever are missing between. known is false where the rows could not
	// be read, which is another answer than none.
	Names(plain string) (names []StoredName, known bool)
	// Details is all the import stores of a song, as one comparable value: a
	// StoredName's is equal where its row shows that song already.
	Details(w Walked) any
}

// StoredName is a stored path with what its row says of the song.
type StoredName struct {
	Path    string
	Size    int64
	Details any
}

// WalkStats is the post-walk summary (logging + telemetry).
type WalkStats struct {
	Containers int // total containers visited (incl. RootObjectID)
	Items      int // total tracks yielded
	Truncated  bool
	// CyclesSkipped counts child containers not walked because they are an
	// ancestor of the container that lists them (backlog B164). Skipping one
	// loses nothing: its subtree is the one being walked already.
	CyclesSkipped int
}

// defaultMaxContainers is the container budget of a walk whose caller sets
// none: a Browse per container, as many as the default MaxItems allows tracks.
// A real folder view holds an album or so per folder, so it never comes near.
const defaultMaxContainers = 50_000

// defaultMaxDuration is the time budget of a walk whose caller sets none.
const defaultMaxDuration = 4 * time.Hour

// ErrWalkTruncated is returned when MaxItems is hit before EOF — the
// partial results MUST NOT be treated as authoritative (a sync-style
// ingest would otherwise misread the truncation as "every track past N
// was deleted"). Mirrors ErrBrowseLimit's contract.
var ErrWalkTruncated = errors.New("upnp: Browse Folders walk hit MaxItems ceiling")

// ErrWalkContainerBudget and ErrWalkTimeBudget end a walk that reached
// MaxContainers or MaxDuration (backlog B164). Each is an ErrWalkTruncated to
// errors.Is, so every guard that refuses to reap a truncated walk refuses
// these too, with a message that names the budget rather than MaxItems.
var (
	ErrWalkContainerBudget error = walkBudgetError("upnp: Browse Folders walk hit its container budget (MaxContainers)")
	ErrWalkTimeBudget      error = walkBudgetError("upnp: Browse Folders walk ran past its time budget (MaxDuration)")
)

type walkBudgetError string

func (e walkBudgetError) Error() string { return string(e) }

// Is makes a budget error an ErrWalkTruncated.
func (e walkBudgetError) Is(target error) bool { return target == ErrWalkTruncated }

// BrowseFoldersWalk recursively walks a ContentDirectory subtree
// SERIALLY (one Browse at a time — MiniDLNA's libmicrohttpd pool is
// tiny; parallel Browse bursts cause socket timeouts).
//
// For each track item it builds a stable Path from the directory chain
// + a synthesized filename (NN - Title.ext). Child containers recurse
// with their title appended to the chain, and those of one parent whose
// titles come out alike are one folder: their songs share its path, so
// they are gathered and named together (nameSongs). ctx cancellation is
// honored between every Browse call.
//
// Pure-data callback (yield), a folder at a time, so the ingest layer can
// stream upserts to the manifest store without buffering the whole
// library in RAM.
func BrowseFoldersWalk(
	ctx context.Context,
	client *ContentDirectoryClient,
	controlURL string,
	opts WalkOptions,
	yield func(Walked) error,
) (WalkStats, error) {
	if client == nil {
		return WalkStats{}, errors.New("upnp: nil client")
	}
	if controlURL == "" {
		return WalkStats{}, errors.New("upnp: empty controlURL")
	}
	if opts.RootObjectID == "" {
		return WalkStats{}, errors.New("upnp: RootObjectID is required")
	}
	if yield == nil {
		return WalkStats{}, errors.New("upnp: yield function is required")
	}
	if opts.MaxItems <= 0 {
		opts.MaxItems = 50_000
	}
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 12
	}
	if opts.MaxContainers <= 0 {
		opts.MaxContainers = defaultMaxContainers
	}
	if opts.MaxDuration <= 0 {
		opts.MaxDuration = defaultMaxDuration
	}
	now := opts.now
	if now == nil {
		now = time.Now
	}
	skip := make(map[string]struct{}, len(opts.SkipContainerTitles))
	for _, t := range opts.SkipContainerTitles {
		// Drop empty/whitespace-only entries — an empty key would skip
		// any container whose title trims to "". The admin API sanitises
		// this list, but a hand-edited bridge.yaml reaches the walker raw
		// (ingest passes srv.SkipTopLevelContainers directly).
		if key := strings.ToLower(strings.TrimSpace(t)); key != "" {
			skip[key] = struct{}{}
		}
	}
	prefix := strings.Trim(strings.TrimSpace(opts.PathPrefix), "/")

	stats := WalkStats{}
	w := &walker{
		client:     client,
		controlURL: controlURL,
		opts:       opts,
		skip:       skip,
		yield:      yield,
		stats:      &stats,
		now:        now,
		deadline:   now().Add(opts.MaxDuration),
	}
	// The time budget also bounds a single container's pages: BrowseAll
	// follows one container's pages until the server says it is done (up to
	// MaxBrowseAllItems), checking only its context between them, so a
	// deadline checked only between containers let one container's one-item
	// pages run past it (CodeRabbit on #1241). The context's deadline is the
	// wall clock's; the check between containers keeps w.now, so a test can
	// drive it.
	walkCtx, cancelWalk := context.WithDeadline(ctx, time.Now().Add(opts.MaxDuration))
	defer cancelWalk()
	w.parent = ctx
	if err := w.recurse(walkCtx, &folder{path: prefix, containers: [][]string{{opts.RootObjectID}}}, 0); err != nil {
		if errors.Is(err, ErrWalkTruncated) {
			stats.Truncated = true
			return stats, err
		}
		return stats, err
	}
	return stats, nil
}

type walker struct {
	client     *ContentDirectoryClient
	controlURL string
	opts       WalkOptions
	skip       map[string]struct{}
	yield      func(Walked) error
	stats      *WalkStats
	now        func() time.Time
	deadline   time.Time
	// parent is the caller's context: the walk's own (recurse's) is the
	// caller's with the time budget's deadline, and only an expiry the
	// caller's does not share is the budget's (timeBudgetSpent).
	parent context.Context
}

// folder is a path of the walk and the containers that make it up: those of one
// parent folder whose titles come out as one path component.
type folder struct {
	path string // the joined directory chain (no leading /)
	// containers holds each container's own id last, behind the ids of those
	// it was reached through: its ancestors (backlog B164). The others of its
	// folder are none, so each has a chain of its own.
	containers [][]string
}

// listing is what the containers of one folder list.
type listing struct {
	songs    []Walked
	seen     map[[3]string]bool // what addSong knows each song by
	folders  []*folder          // in the order they were first listed
	byPath   map[string]*folder
	children int // the containers in folders
}

// recurse walks one folder: its containers are Browsed, their songs named and
// yielded, then the folders in it walked.
func (w *walker) recurse(ctx context.Context, f *folder, depth int) error {
	l := &listing{seen: map[[3]string]bool{}, byPath: map[string]*folder{}}
	for _, chain := range f.containers {
		// A folder's songs are held until its last container is read, so it may
		// gather no more than the walk could still use.
		if len(l.songs) > w.opts.MaxItems-w.stats.Items {
			return ErrWalkTruncated
		}
		if l.children > w.opts.MaxContainers-w.stats.Containers {
			return ErrWalkContainerBudget
		}
		if err := w.browse(ctx, f, chain, depth, l); err != nil {
			return err
		}
	}
	// Yield items first so the parent re-resolution path can heal
	// sibling tracks in one round-trip after a DB rebuild.
	for _, song := range w.nameSongs(l.songs) {
		if w.stats.Items >= w.opts.MaxItems {
			return ErrWalkTruncated
		}
		if err := w.yield(song); err != nil {
			return fmt.Errorf("upnp: yield: %w", err)
		}
		w.stats.Items++
	}
	for _, child := range l.folders {
		if err := w.recurse(ctx, child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// browse reads one container of f, the last of chain, into l.
func (w *walker) browse(ctx context.Context, f *folder, chain []string, depth int, l *listing) error {
	if err := ctx.Err(); err != nil {
		if w.timeBudgetSpent(ctx) {
			return ErrWalkTimeBudget
		}
		return err
	}
	if depth > w.opts.MaxDepth {
		return fmt.Errorf("upnp: walk exceeded MaxDepth=%d at %q", w.opts.MaxDepth, f.path)
	}
	if w.stats.Containers >= w.opts.MaxContainers {
		return ErrWalkContainerBudget
	}
	if !w.now().Before(w.deadline) {
		return ErrWalkTimeBudget
	}
	w.stats.Containers++

	objectID := chain[len(chain)-1]
	containers, items, err := w.client.BrowseAll(ctx, w.controlURL, objectID)
	if err != nil && w.timeBudgetSpent(ctx) {
		return ErrWalkTimeBudget
	}
	if err != nil && !errors.Is(err, ErrBrowseLimit) {
		// Real error — propagate. (ErrBrowseLimit is per-container;
		// keep going with what we got but mark truncated.)
		return fmt.Errorf("upnp: BrowseAll %q: %w", objectID, err)
	}
	if errors.Is(err, ErrBrowseLimit) {
		w.stats.Truncated = true
	}
	for _, it := range items {
		l.addSong(f.path, it)
	}
	w.addFolders(l, f.path, chain, containers, depth == 0)
	return nil
}

// addSong adds an item to the songs of the folder at pathSoFar, under its plain
// path, unless it is none or is there already. A server that counts its rows
// wrong lists some on two pages, and with a number of its own such a repeat
// would be a song nobody has. An object ID makes a repeat only under the same
// name, and an empty one never: some servers send none, or one for two songs.
func (l *listing) addSong(pathSoFar string, it Object) {
	if !looksLikeAudioItem(it) {
		return
	}
	filename := synthesizeFilename(it)
	if filename == "" {
		return
	}
	trackPath := joinPath(pathSoFar, filename)
	byRes, byID := [3]string{trackPath, it.Res}, [3]string{trackPath, "", it.ID}
	repeat := l.seen[byRes] || l.seen[byID]
	l.seen[byRes], l.seen[byID] = true, it.ID != ""
	if repeat {
		return
	}
	l.songs = append(l.songs, Walked{
		Path:           trackPath,
		ObjectID:       it.ID,
		ParentObjectID: it.ParentID,
		Res:            it.Res,
		ProtocolInfo:   it.ProtocolInfo,
		Size:           it.Size,
		Duration:       it.Duration,
		SampleRate:     it.SampleRate,
		BitsPerSample:  it.BitsPerSample,
		Channels:       it.Channels,
		Title:          it.Title,
		Artist:         it.Artist,
		AlbumArtist:    it.AlbumArtist,
		Album:          it.Album,
		Genre:          it.Genre,
		Date:           it.Date,
		TrackNumber:    it.TrackNumber,
		AlbumArtURI:    it.AlbumArtURI,
		AlbumPath:      pathSoFar,
	})
}

// addFolders adds the containers that the last one of chain lists to the
// folders below pathSoFar. `atRoot` flips the SkipContainerTitles gate on/off.
func (w *walker) addFolders(l *listing, pathSoFar string, chain []string, containers []Container, atRoot bool) {
	listed := map[[2]string]bool{}
	for _, ct := range containers {
		if atRoot {
			if _, drop := w.skip[strings.ToLower(strings.TrimSpace(ct.Title))]; drop {
				continue
			}
		}
		// A container that lists one of its own ancestors is a cycle: walking
		// into it would Browse the same subtree again until MaxDepth, and a
		// cycle with two ways round multiplies at every level. The same
		// container under two different parents is not a cycle and is still
		// walked under each (backlog B164).
		if slices.Contains(chain, ct.ID) {
			w.stats.CyclesSkipped++
			continue
		}
		// One container listed twice is one, as one song is (addSong).
		childPath := joinPath(pathSoFar, containerPathComponent(ct.Title, ct.ID))
		byID := [2]string{childPath, ct.ID}
		if listed[byID] {
			continue
		}
		listed[byID] = ct.ID != ""
		child := l.byPath[childPath]
		if child == nil {
			child = &folder{path: childPath}
			l.byPath[childPath], l.folders = child, append(l.folders, child)
		}
		child.containers = append(child.containers, append(slices.Clip(chain), ct.ID))
		l.children++
	}
}

// nameSongs gives each song of one folder a Path of its own, the same at every
// import (backlog B1823). They come with the plain one, which synthesizeFilename
// makes of a title and a number, so that a genre view with the first song
// "Intro" of two albums has one path for both. The first song keeps that, and
// the others get a number before the extension. In this order, each step for the
// whole folder before the next:
//
//  1. A song whose details are those of a stored row keeps that row's path, also
//     one that is alone now. So a short listing moves nothing by itself, and a
//     new song that is really called "Intro (2)" pushes no other out. The
//     details decide and never the stored route: such a path once stood for both
//     songs, and its row can show the one and play the other.
//  2. Then the same by the size alone, since the tags of a whole library change
//     at once with an update of the server, or of how the bridge reads it.
//  3. The first song left takes the plain path, if that is free.
//  4. The others take the lowest number from 2 that is free and that no other
//     song of the folder is really called.
//
// Where several songs could have a path, bySize says which one is first, never
// the listing. Two songs whose size and details are all equal can trade places
// when the server rebuilds its database: nothing tells them apart, and they are
// nearly always copies of one file.
//
// The songs askStored leaves out are missing from the answer.
func (w *walker) nameSongs(songs []Walked) []Walked {
	n := &naming{w.opts.Stored, map[string][]*Walked{}, map[string][]StoredName{}, map[string]bool{}}
	for i := range songs {
		n.songs[songs[i].Path] = append(n.songs[songs[i].Path], &songs[i])
	}
	inTurn := slices.Sorted(maps.Keys(n.songs))
	for _, step := range []func(plain string){n.askStored, n.keepByDetails, n.keepBySize, n.takePlain, n.takeNumbers} {
		for _, plain := range inTurn {
			step(plain)
		}
	}
	return slices.DeleteFunc(songs, func(song Walked) bool { return song.Path == "" })
}

// naming is nameSongs' work on one folder.
type naming struct {
	stored StoredSongs
	songs  map[string][]*Walked    // by plain path, those without a path of their own yet
	names  map[string][]StoredName // by plain path, the stored ones that belong to it
	taken  map[string]bool         // the paths given so far
}

// askStored puts the songs of one plain path in order and gets the stored paths
// they may keep. While the stored rows can't be read, it leaves out of the walk,
// with no Path, songs that share a plain one: named without a look at their
// rows, two of them could trade those for good. So could a song whose plain path
// is a number of another's.
func (n *naming) askStored(plain string) {
	slices.SortFunc(n.songs[plain], bySize)
	known := true
	if n.stored != nil {
		n.names[plain], known = n.stored.Names(plain)
	}
	_, another := n.songs[PlainPath(plain)]
	if known || len(n.songs[plain]) == 1 && !another {
		return
	}
	for _, song := range n.songs[plain] {
		song.Path = ""
	}
	n.songs[plain] = nil
}

func (n *naming) keepByDetails(plain string) {
	n.keep(plain, func(name StoredName) any { return name.Details }, func(song *Walked) any { return n.stored.Details(*song) })
}

func (n *naming) keepBySize(plain string) {
	n.keep(plain, func(name StoredName) any { return name.Size }, func(song *Walked) any { return song.Size })
}

// keep gives each song of one plain path the first free stored one whose row has
// the same key. A size of zero is no key: the server sent none.
func (n *naming) keep(plain string, ofName func(StoredName) any, ofSong func(*Walked) any) {
	free := map[any][]string{}
	for _, name := range n.names[plain] {
		if key := ofName(name); !n.taken[name.Path] && key != any(int64(0)) {
			free[key] = append(free[key], name.Path)
		}
	}
	if len(free) == 0 {
		return
	}
	var left []*Walked
	for _, song := range n.songs[plain] {
		key := ofSong(song)
		if len(free[key]) == 0 {
			left = append(left, song)
			continue
		}
		song.Path, free[key] = free[key][0], free[key][1:]
		n.taken[song.Path] = true
	}
	n.songs[plain] = left
}

func (n *naming) takePlain(plain string) {
	if left := n.songs[plain]; len(left) > 0 && !n.taken[plain] {
		n.taken[plain], n.songs[plain] = true, left[1:] // the first has it already
	}
}

func (n *naming) takeNumbers(plain string) {
	left := n.songs[plain]
	for number := 2; len(left) > 0; number++ {
		p := numberedPath(plain, number)
		if _, another := n.songs[p]; !another && !n.taken[p] {
			n.taken[p], left[0].Path = true, p
			left = left[1:]
		}
	}
}

// bySize orders songs of one plain path by their files, then by what is left to
// tell them apart: never by the listing. The duration is the server's own text,
// which will do, since the order has only to be the same each time.
func bySize(a, b *Walked) int {
	return cmp.Or(cmp.Compare(a.Size, b.Size), strings.Compare(a.Duration, b.Duration),
		strings.Compare(a.ObjectID, b.ObjectID), strings.Compare(a.Res, b.Res))
}

// numberedPath is the path of another song of a plain one: "Intro (2).flac".
func numberedPath(plain string, number int) string {
	ext := path.Ext(plain)
	return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(plain, ext), number, ext)
}

// PlainPath reads numberedPath back: it returns the plain path that p is a
// numbered one of, and "" where p is none.
func PlainPath(p string) string {
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	at := max(strings.LastIndex(stem, " ("), 0)
	plain := stem[:at] + ext
	number, _ := strconv.Atoi(strings.Trim(stem[at:], " ()"))
	if number < 2 || numberedPath(plain, number) != p {
		return ""
	}
	return plain
}

// timeBudgetSpent reports whether the walk's context has expired while the
// caller's has not: the time budget, not the caller, ended it. Decided from
// the two contexts rather than the error chain, since a Browse cut short
// mid-request may report its cancellation in a form errors.Is cannot see.
func (w *walker) timeBudgetSpent(ctx context.Context) bool {
	return ctx.Err() != nil && (w.parent == nil || w.parent.Err() == nil)
}

// looksLikeAudioItem filters out non-audio items (the 2Go's MediaServer
// also serves Pictures + Video). We can't fully trust upnp:class — some
// servers leave it blank — so also accept items whose protocolInfo
// claims an audio MIME or whose res URL ends with a known audio ext.
func looksLikeAudioItem(it Object) bool {
	if it.Res == "" {
		return false
	}
	// A WavPack correction file is never a track, here as in the scanner's
	// walk (backlog B489): it carries the difference a hybrid .wv needs to
	// be lossless, and nothing plays it alone. A routed .wv is never paired
	// with one either; it is whatever its own bytes are.
	if isWavPackCorrection(it) {
		return false
	}
	// class / protocolInfo are overwhelmingly already-lowercase in the
	// wild, so match the raw string first and only pay the
	// strings.ToLower allocation on a miss — this runs per item across
	// the whole walk. Gemini r4.
	if classIsAudioItem(it.Class) {
		return true
	}
	if protocolInfoIsAudio(it.ProtocolInfo) {
		return true
	}
	return isKnownAudioExt(extFromURL(it.Res))
}

// classIsAudioItem reports whether class names an audioItem
// (case-insensitive), allocation-free for ALL inputs: strings.EqualFold
// on the leading len(want) bytes avoids the strings.ToLower copy a
// mixed-case input would otherwise trigger (Gemini r4 round 1). `want`
// is pure ASCII, so the byte-length prefix slice is rune-safe — a
// multi-byte rune in those bytes can't equal-fold the ASCII target and
// correctly returns false.
func classIsAudioItem(class string) bool {
	const want = "object.item.audioitem"
	if len(class) < len(want) {
		return false
	}
	return strings.EqualFold(class[:len(want)], want)
}

// protocolInfoIsAudio reports whether pi carries an ":audio/" MIME token
// (case-insensitive), allocation-free on the common all-lowercase input.
func protocolInfoIsAudio(pi string) bool {
	if strings.Contains(pi, ":audio/") {
		return true
	}
	return strings.Contains(strings.ToLower(pi), ":audio/")
}

// synthesizeFilename builds the leaf component of a track's stable Path.
// MiniDLNA's DIDL doesn't expose the source filename, so we synthesize
// "NN - Title.ext" — stable so long as the metadata title doesn't change.
// Falls back to "<ObjectID>.<ext>" when Title is empty so we never lose
// the track entirely.
func synthesizeFilename(it Object) string {
	ext := strings.ToLower(strings.TrimPrefix(extFromURL(it.Res), "."))
	if ext == "" {
		ext = extFromProtocolInfo(it.ProtocolInfo)
	}
	// A WavPack or Monkey's Audio item takes its format's extension from its
	// protocolInfo whatever its URL's says (a server that names its files
	// .dat): the client format gate holds a routed row by its path's
	// extension alone (formatgate, backlog B489), so an app that plays
	// neither format is never handed one under another name.
	if g := extFromProtocolInfo(it.ProtocolInfo); g == "wv" || g == "ape" {
		ext = g
	}
	title := strings.TrimSpace(it.Title)
	if title == "" {
		title = strings.TrimSpace(it.ID)
	}
	if title == "" {
		return ""
	}
	// Sanitize, and if the title had nothing to keep, take the ID form the
	// empty-title branch takes — the same fallback for the same fact,
	// applied AFTER the sanitizer as well as before it, so the stem is
	// never empty (".flac", "01 - .flac") or the bare floor when an ID is
	// there to name the track.
	if stem := sanitizePathComponentOrEmpty(title); stem != "" {
		title = stem
	} else {
		title = sanitizePathComponent("_" + strings.TrimSpace(it.ID))
	}
	if it.TrackNumber > 0 {
		return fmt.Sprintf("%02d - %s%s", it.TrackNumber, title, dotIfExt(ext))
	}
	return title + dotIfExt(ext)
}

func dotIfExt(ext string) string {
	if ext == "" {
		return ""
	}
	return "." + ext
}

// pathComponentNeedsSanitize reports whether s carries a byte that
// sanitizePathComponent must rewrite: a path separator ('/' or '\\') or
// a control char (< 0x20). Allocation-free; safe on UTF-8 because
// multi-byte runes are all >= 0x80 and never collide with these ASCII
// targets. Extracted from sanitizePathComponent to keep that function
// under the cognitive-complexity ceiling (Sonar S3776).
func pathComponentNeedsSanitize(s string) bool {
	for i := 0; i < len(s); i++ {
		if b := s[i]; b == '/' || b == '\\' || b < 0x20 {
			return true
		}
	}
	return false
}

// sanitizePathComponent strips '/' and '\\' (path separators on POSIX +
// Windows) + control chars from a directory or filename component so the
// joined Path never breaks the path.Clean invariant we rely on.
// ASCII-conservative: anything else (Unicode letters, spaces, punctuation
// in titles) is preserved.
func sanitizePathComponent(s string) string {
	if out := sanitizePathComponentOrEmpty(s); out != "" {
		return out
	}
	if strings.TrimSpace(s) == "" {
		return ""
	}
	// A non-empty input that was nothing but the bytes the sanitizer drops
	// used to come back "", which joinPath then skipped — a child folder
	// whose path was its PARENT's. Unreachable through the DIDL walk
	// (encoding/xml refuses every dropped byte except the whitespace
	// TrimSpace removes first), but this is a plain function and the next
	// caller may not parse XML; a non-empty input never sanitizes to
	// nothing. Callers that can do better take the OrEmpty form and fall
	// back to the ObjectID, which is unique where this floor is not.
	return "_"
}

// sanitizePathComponentOrEmpty is sanitizePathComponent without the floor:
// "" when nothing survives, so a caller holding a better fallback (the
// ObjectID) can tell "nothing to keep" from a title that IS "_".
func sanitizePathComponentOrEmpty(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Fast path: clean components — the overwhelming majority across a
	// full library walk — return the (already-trimmed) string without
	// allocating a Builder. The dirty-byte scan lives in a helper so
	// this function stays under the cognitive-complexity ceiling
	// (Gemini r4 fast-path; Sonar S3776 round 1).
	if !pathComponentNeedsSanitize(s) {
		// Still neutralize the two path.Clean-special segments (see below).
		if s == "." || s == ".." {
			return "_"
		}
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '/' || r == '\\':
			// '\\' too: the bridge ships for Windows, where a backslash
			// is a path separator — a "..\\.." title would otherwise
			// survive the "."/".." check below and traverse (Gemini
			// security-high on PR #359).
			b.WriteByte('-')
		case r == 0x00 || r < 0x20:
			// drop control chars silently
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	// Neutralize the two segments path.Clean treats specially: a
	// container title of "." or ".." is attacker-controllable (a
	// malicious or misconfigured upstream MediaServer) and would
	// otherwise survive into the joined Path as a traversal segment,
	// breaking the path.Clean invariant this sanitizer exists to protect.
	if out == "." || out == ".." {
		return "_"
	}
	return out
}

// containerPathComponent is the path segment a container contributes: its
// sanitized title, or — when the title is empty or has nothing the sanitizer
// keeps — the volatile ObjectID in the `_<id>` form. A folder with no usable
// title would collide with its siblings, or worse collapse onto its PARENT's
// path when joinPath skipped an empty component; the ObjectID is unique where
// the sanitizer's "_" floor is not. Decided AFTER sanitizing, so a title that
// only looked non-empty takes the same fallback the empty one does.
func containerPathComponent(title, id string) string {
	if name := sanitizePathComponentOrEmpty(title); name != "" {
		return name
	}
	return sanitizePathComponent("_" + id)
}

// joinPath joins path components with '/'. Empty components are skipped.
func joinPath(parts ...string) string {
	var nonEmpty []string
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, "/")
}

// extFromURL returns the lowercased extension WITHOUT the leading dot
// from the URL's path. Empty string if absent.
func extFromURL(u string) string {
	if u == "" {
		return ""
	}
	// Trim query/fragment so "?id=..." doesn't bleed into the ext.
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	e := strings.TrimPrefix(strings.ToLower(path.Ext(u)), ".")
	return e
}

// extFromProtocolInfo gives a fallback ext from a DLNA protocolInfo
// string (e.g. "http-get:*:audio/x-flac:*" → "flac"). Covers the cases
// where the upstream's URL omits the extension (rare with MiniDLNA, but
// observed on other servers).
func extFromProtocolInfo(pi string) string {
	// protocolInfo MIME tokens are overwhelmingly already lowercase;
	// match the raw string first and only pay the strings.ToLower
	// allocation on a miss. Gemini r4.
	if ext := matchProtocolInfoExt(pi); ext != "" {
		return ext
	}
	return matchProtocolInfoExt(strings.ToLower(pi))
}

func matchProtocolInfoExt(pi string) string {
	switch {
	case strings.Contains(pi, "audio/x-flac"), strings.Contains(pi, "audio/flac"):
		return "flac"
	case strings.Contains(pi, "wavpack-correction"):
		// Before WavPack's own, whose names it contains.
		return "wvc"
	case strings.Contains(pi, "audio/x-wavpack"), strings.Contains(pi, "audio/wavpack"):
		// WavPack and Monkey's Audio name their extension so a row the
		// walk synthesizes from a URL that has none still carries it:
		// the client format gate holds a routed row by its path's
		// extension (formatgate, backlog B489), and an upstream row has
		// no header the bridge parsed to name its format otherwise.
		return "wv"
	case strings.Contains(pi, "audio/x-ape"), strings.Contains(pi, "audio/ape"),
		strings.Contains(pi, "audio/x-monkeys-audio"):
		return "ape"
	case strings.Contains(pi, "audio/x-dsf"):
		return "dsf"
	case strings.Contains(pi, "audio/x-dff"), strings.Contains(pi, "audio/dsdiff"):
		return "dff"
	case strings.Contains(pi, "audio/wav"), strings.Contains(pi, "audio/x-wav"):
		return "wav"
	case strings.Contains(pi, "audio/aiff"), strings.Contains(pi, "audio/x-aiff"):
		return "aiff"
	case strings.Contains(pi, "audio/mp4"), strings.Contains(pi, "audio/m4a"), strings.Contains(pi, "audio/x-m4a"):
		return "m4a"
	case strings.Contains(pi, "audio/mpeg"), strings.Contains(pi, "audio/mp3"):
		return "mp3"
	case strings.Contains(pi, "audio/ogg"):
		return "ogg"
	}
	return ""
}

// isWavPackCorrection reports whether it is a WavPack correction file: its
// URL's extension is .wvc, or its protocolInfo names one.
func isWavPackCorrection(it Object) bool {
	return extFromURL(it.Res) == "wvc" || extFromProtocolInfo(it.ProtocolInfo) == "wvc"
}

// isKnownAudioExt is a tight allowlist of audio extensions the bridge's
// downstream pipeline already handles bit-exact.
func isKnownAudioExt(ext string) bool {
	switch strings.ToLower(ext) {
	case "flac", "dsf", "dff", "wav", "aiff", "aif", "aifc", "m4a", "mp3", "mp4", "ogg", "opus":
		return true
	}
	return false
}
