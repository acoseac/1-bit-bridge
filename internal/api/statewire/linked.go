package statewire

// Generations are a link's counters, each moved by the bridge alone: the
// link's, its history's, its mappings' and its senders' routing.
type Generations struct {
	Link    int64 `json:"link"`
	History int64 `json:"history"`
	Mapping int64 `json:"mapping"`
	Routing int64 `json:"routing"`
}

// Enrollment is a category of a membership: its state and the generation
// that set it, when it was first activated (never while pending), and
// whether it is enrolled, which it is only while active.
type Enrollment struct {
	Scope       Scope  `json:"scope"`
	State       string `json:"state"`
	Generation  int64  `json:"generation"`
	ConsentedAt *int64 `json:"consentedAt,omitempty"`
	Enrolled    bool   `json:"enrolled"`
}

// Membership answers GET membership: the link, the member answering and
// its role, the caller's authority, the epoch, the tenant's incarnation,
// the generations, and an enrollment for each scope in Scope order.
type Membership struct {
	LinkID            string       `json:"linkId"`
	MemberID          string       `json:"memberId"`
	Role              string       `json:"role"`
	Authority         string       `json:"authority"`
	Epoch             string       `json:"epoch"`
	TenantIncarnation string       `json:"tenantIncarnation"`
	Generations       Generations  `json:"generations"`
	Categories        []Enrollment `json:"categories"`
}

// The roles of a link's members, and the states of an enrollment: pending
// until the owner enrolls the category, then active or paused.
const (
	RoleHome          = "home"
	RoleHosted        = "hosted"
	EnrollmentPending = "pending"
	EnrollmentActive  = "active"
	EnrollmentPaused  = "paused"
)

// Range is the span of UnixNano times a category's entries cover.
type Range struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// CategoryCount is what a category of the link holds, and its range while
// it holds anything.
type CategoryCount struct {
	Scope     Scope  `json:"scope"`
	Count     int64  `json:"count"`
	Bytes     int64  `json:"bytes"`
	Conflicts int64  `json:"conflicts"`
	Range     *Range `json:"range,omitempty"`
}

// Inventory answers GET inventory, the preview an owner approves before a
// link activates, counted at its link generation.
type Inventory struct {
	LinkGeneration int64           `json:"linkGeneration"`
	Categories     []CategoryCount `json:"categories"`
}

// Metadata is the text a mapping shows a person, never a path or text
// derived from one.
type Metadata struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album,omitempty"`
}

// Mapping is a recording's mapping to this bridge's copies: its state is
// what its count of copies says, and an alias names another recording of
// the list.
type Mapping struct {
	RecordingKey string    `json:"recordingKey"`
	Version      int64     `json:"version"`
	State        string    `json:"state"`
	Copies       int       `json:"copies"`
	AliasOf      string    `json:"aliasOf,omitempty"`
	Override     bool      `json:"override"`
	Metadata     *Metadata `json:"metadata,omitempty"`
}

// Mappings answers GET mappings at its mapping generation.
type Mappings struct {
	MappingGeneration int64     `json:"mappingGeneration"`
	Mappings          []Mapping `json:"mappings"`
}

// The states of a mapping: no copy, more than one, or one.
const (
	MappingMissing   = "missing"
	MappingMultiple  = "multiple"
	MappingConfirmed = "confirmed"
)

// AlbumKey names an album by its text, compared with ==: the album, and an
// album artist and a year, each optional, a year of 0 none.
type AlbumKey struct {
	AlbumArtist string `json:"albumArtist,omitempty"`
	Album       string `json:"album"`
	Year        int    `json:"year,omitempty"`
}

// FavoriteTrack is a favorited recording and when it was favorited.
type FavoriteTrack struct {
	RecordingKey string `json:"recordingKey"`
	FavoritedAt  int64  `json:"favoritedAt"`
}

// FavoriteAlbum is a favorited album and when it was favorited.
type FavoriteAlbum struct {
	AlbumKey
	FavoritedAt int64 `json:"favoritedAt"`
}

// Removal is when a favorite was removed, the revision that removed it
// where one did, and the operation.
type Removal struct {
	RemovedAt       int64  `json:"removedAt"`
	RemovalRevision *int64 `json:"removalRevision,omitempty"`
	Operation       string `json:"operation"`
}

// TrackRemoval is a recording's tombstone.
type TrackRemoval struct {
	RecordingKey string `json:"recordingKey"`
	Removal
}

// AlbumRemoval is an album's tombstone.
type AlbumRemoval struct {
	AlbumKey
	Removal
}

// Favorites is the favorites document at its revision, which GET favorites
// answers and a stale answer carries.
type Favorites struct {
	Revision        int64           `json:"revision"`
	Tracks          []FavoriteTrack `json:"tracks"`
	Albums          []FavoriteAlbum `json:"albums"`
	Tombstones      []TrackRemoval  `json:"tombstones"`
	AlbumTombstones []AlbumRemoval  `json:"albumTombstones"`
}

// PlaylistSummary names a playlist and its content and lifecycle
// revisions, compared with ==.
type PlaylistSummary struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	ContentRevision   int64  `json:"contentRevision"`
	LifecycleRevision int64  `json:"lifecycleRevision"`
}

// Slot is a place in a playlist: a recording under a slot ID of its own,
// so a recording may repeat and a missing one keeps its place.
type Slot struct {
	SlotID       string `json:"slotId"`
	RecordingKey string `json:"recordingKey"`
}

// Playlist answers GET playlists/{id}: its slots in order, whether it is
// deleted (a deleted one keeps them), and the playlist a losing edit's
// conflict copy lost on.
type Playlist struct {
	PlaylistSummary
	Slots      []Slot `json:"slots"`
	Deleted    bool   `json:"deleted"`
	ConflictOf string `json:"conflictOf,omitempty"`
}

// Playlists answers GET playlists at its revision: the live playlists and
// the deleted ones' IDs.
type Playlists struct {
	Revision   int64             `json:"revision"`
	Playlists  []PlaylistSummary `json:"playlists"`
	DeletedIDs []string          `json:"deletedIds"`
}

// Bases are the revisions an operation was made against, outside its
// intent: the favorites', or a playlist's content and lifecycle ones.
type Bases struct {
	BaseRevision          *int64 `json:"baseRevision,omitempty"`
	BaseContentRevision   *int64 `json:"baseContentRevision,omitempty"`
	BaseLifecycleRevision *int64 `json:"baseLifecycleRevision,omitempty"`
}

// Candidates are the slots an edit would leave, outside its intent, which
// a losing edit's conflict copy holds.
type Candidates struct {
	Slots []Slot `json:"slots"`
}

// Operation is POST operations' body. Intent is the unpadded base64url of
// one Intent object, bytes its origin encoded once and every resend
// repeats; CategoryGeneration is the generation the category Scope names
// had when the action was made, the same on every resend. The ID is
// checked first, in order: other bytes under a bound ID, equivalent or
// not, are 409 operation_id_conflict; the same bytes get the committed
// receipt kept, or 202 while pending at the category generation that
// admitted them; work pending since one that is gone is reconciled with
// the authority by its ID first, and is 410 state_reset only once shown
// never committed. A 409 stale binds the ID to its bytes and generation
// with no receipt; that ID, or one not seen before, is 410 state_reset
// where the generation bound or carried is not the category's now, before
// an alias is resolved or a revision compared, the binding unchanged and
// nothing written. On 409
// stale the client merges the server's document and resends once, with
// the bases refreshed and the same bytes and generations.
type Operation struct {
	OperationID        string      `json:"operationId"`
	Origin             string      `json:"origin"`
	LinkGeneration     int64       `json:"linkGeneration"`
	CategoryGeneration int64       `json:"categoryGeneration"`
	Epoch              string      `json:"epoch"`
	Scope              Scope       `json:"scope"`
	Intent             string      `json:"intent"`
	Bases              Bases       `json:"bases"`
	Candidates         *Candidates `json:"candidates,omitempty"`
}

// IntentKeys name what an intent acts on: a recording or an album, or a
// playlist with its name or its slots.
type IntentKeys struct {
	RecordingKey string    `json:"recordingKey,omitempty"`
	Album        *AlbumKey `json:"album,omitempty"`
	PlaylistID   string    `json:"playlistId,omitempty"`
	Name         string    `json:"name,omitempty"`
	Slots        []Slot    `json:"slots,omitempty"`
}

// Evidence is what an intent's origin observed: the revision it read, when
// it acted, and the operations sent before it that it depends on.
type Evidence struct {
	Revision  int64    `json:"revision"`
	ActedAt   int64    `json:"actedAt"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

// Intent is what an operation means, immutable once encoded.
type Intent struct {
	Action   string     `json:"action"`
	Keys     IntentKeys `json:"keys"`
	Evidence Evidence   `json:"evidence"`
}

// The actions of an intent.
const (
	ActionFavorite        = "favorite"
	ActionUnfavorite      = "unfavorite"
	ActionCreatePlaylist  = "create_playlist"
	ActionRenamePlaylist  = "rename_playlist"
	ActionEditPlaylist    = "edit_playlist"
	ActionDeletePlaylist  = "delete_playlist"
	ActionRestorePlaylist = "restore_playlist"
)

// Receipt answers an operation: pending, its ID and state alone, or
// committed at a revision and a sequence of the changes feed, never going
// back; a resend of its bytes gets a committed receipt kept once its
// publication is verified, publication adding no state or field.
type Receipt struct {
	OperationID string `json:"operationId"`
	State       string `json:"state"`
	Revision    *int64 `json:"revision,omitempty"`
	Sequence    *int64 `json:"sequence,omitempty"`
}

// The states of a receipt.
const (
	ReceiptPending   = "pending"
	ReceiptCommitted = "committed"
)

// Stale is 409 stale's body for a document of type D: the error envelope
// and the document as it stands, to merge before the resend.
type Stale[D any] struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Server  D      `json:"server"`
}

// Change is an entry of the changes feed, compared with ==: a document's
// change names its key, operation, origin and revision; a disposition, a
// history event by its ID and what became of it, a reason beside
// ordinary_only alone; a reset, an erasure, its sequence and kind alone.
type Change struct {
	Sequence       int64  `json:"sequence"`
	Kind           string `json:"kind"`
	Key            string `json:"key,omitempty"`
	Operation      string `json:"operation,omitempty"`
	Origin         string `json:"origin,omitempty"`
	Revision       *int64 `json:"revision,omitempty"`
	HistoryEventID string `json:"historyEventId,omitempty"`
	Disposition    string `json:"disposition,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// ChangesPage answers GET changes?cursor=: entries in rising sequence and
// none past its high-water mark, a reset alone on its page, and the
// cursor that reads on past it, exhausted or not.
type ChangesPage struct {
	Changes    []Change `json:"changes"`
	HighWater  int64    `json:"highWater"`
	NextCursor string   `json:"nextCursor"`
	Exhausted  bool     `json:"exhausted"`
}

// The kinds of a change, and the dispositions of a history event.
const (
	KindFavorites           = "favorites"
	KindPlaylist            = "playlist"
	KindMapping             = "mapping"
	KindDisposition         = "disposition"
	KindReset               = "reset"
	DispositionPending      = "pending"
	DispositionPublished    = "published"
	DispositionOrdinaryOnly = "ordinary_only"
)
