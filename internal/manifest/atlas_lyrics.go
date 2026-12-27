package manifest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/lyrics"
)

// The verdicts atlas_lyrics_attempt records. These are Atlas's own
// `lyrics_status` values plus one of ours for a track we could not turn into a
// recording MBID at all — a distinction Atlas cannot make because it never saw
// the question.
const (
	AtlasLyricsAvailable    = "available"
	AtlasLyricsInstrumental = "instrumental"
	AtlasLyricsUnavailable  = "unavailable"
	AtlasLyricsPending      = "pending"
	AtlasLyricsUnresolved   = "unresolved"
)

// AtlasLyricsCandidate is one track the network tier may be able to fill, with
// everything the matcher needs to find it in a release listing.
type AtlasLyricsCandidate struct {
	Path        string
	AlbumMBID   string
	TrackMBID   string // the track's OWN recording MBID from tags, if it has one
	CachedMBID  string // a recording MBID an attempt about this track resolved
	Title       string
	TrackNumber int
	DiscNumber  int
	DurationMS  int64
	Attempts    int
}

// atlasLyricsCandidateSQL selects tracks the network lyrics tier should try.
//
// The gate is the lyrics row, never the attempt's verdict, and that is what
// makes the tier self-healing. A track whose Atlas document was later displaced
// by a local one — or whose local one was deleted by its owner — reappears here
// the moment it has no row, and the cached recording_mbid makes the re-fetch a
// single call. Gating on the verdict instead would strand it: `available` would
// read as "done" about a track that visibly has no lyrics.
//
// `instrumental` is the one verdict that must exclude by STATUS, because it is
// a success that correctly leaves no row behind — without this arm the query
// would re-offer every instrumental track on every sweep forever.
//
// The join asks more than the path: is the attempt ABOUT this track as it is
// tagged now (backlog B1796)? A track that names a recording is answered only
// by an attempt that resolved to that recording, on whatever album; one that
// names none, by an attempt made for its album while it named none. An attempt
// about anything else counts as no attempt at all, because its recording, its
// backoff and its terminal `instrumental` are another song's.
//
// So a network document stays for as long as an attempt vouches for it: one
// that is about the track and names the recording the words are of. A document
// nothing vouches for has its track offered again, and the answer replaces it
// or removes it (writeAtlasVerdict). A track left with neither id is offered
// for that too, but only once the enricher has been there. A scan of a changed
// file takes away the ids that were looked up for it, and while enriched_at is
// 0 they are still on their way back.
//
// Routed and suppressed rows are excluded. A UPnP-routed path does not resolve
// on this filesystem, so /v1/lyrics could never serve what we fetched for it;
// a dupe-suppressed row is not served either, and its winner is a candidate in
// its own right. NOT EXISTS rather than NOT IN, keyed on the routing table's
// PRIMARY KEY, matching every other anti-join in this file.
const atlasLyricsCandidateSQL = `
	SELECT t.path,
	       COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), ''),
	       COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), ''),
	       COALESCE(a.recording_mbid, ''),
	       COALESCE(json_extract(t.tags_json, '$.title'), ''),
	       COALESCE(json_extract(t.tags_json, '$.trackNumber'), 0),
	       COALESCE(json_extract(t.tags_json, '$.discNumber'), 0),
	       CAST(COALESCE(json_extract(t.tags_json, '$.duration'), 0) * 1000 AS INTEGER),
	       COALESCE(a.attempts, 0)
	  FROM tracks t
	  LEFT JOIN track_lyrics l ON l.source_path = t.path
	  LEFT JOIN atlas_lyrics_attempt a
	    ON a.source_path = t.path
	   AND CASE WHEN COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), '') != ''
	            THEN a.recording_mbid = json_extract(t.tags_json, '$.musicBrainzTrackID') COLLATE NOCASE
	            ELSE a.recording_mbid_at_attempt = ''
	             AND a.album_mbid = COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), '') COLLATE NOCASE END
	 WHERE NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)
	   AND t.dupe_suppressed = 0
	   AND (l.source_path IS NULL OR l.source IN ('atlas-lrc', 'atlas'))
	   AND (COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), '') != ''
	     OR COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), '') != ''
	     OR (l.source_path IS NOT NULL AND t.enriched_at != 0))
	   AND (a.source_path IS NULL
	     OR CASE WHEN l.source_path IS NULL
	             THEN a.status != 'instrumental' AND a.next_attempt_at <= ?
	             ELSE a.recording_mbid = '' END)
	 ORDER BY COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), ''), t.path
	 LIMIT ?`

// atlasLyricsAddressableSQL counts the tracks the tier could still act on: the
// set atlasLyricsCandidateSQL offers, without its due time.
//
// It carries the SAME instrumental arm as atlasLyricsCandidateSQL, and that is
// the whole reason it is a named const beside it rather than an inline query
// forty lines away. `instrumental` is the one verdict that is a SUCCESS while
// leaving no `track_lyrics` row behind — so without this arm every instrumental
// track satisfies "no lyrics, has an MBID" forever. On Atlas's own measured mix
// that is a quarter of the addressable set, and the operator's remaining-work
// number floors there and never reaches zero: a tier that has finished reads as
// a stalled job.
//
// The join is the candidate query's too, not decoration: a retag has to
// invalidate a stale verdict here for the same reason it does there, or a track
// whose recording changed would be excluded on the strength of an answer about
// a different one. And a track whose words no attempt vouches for is work left
// to do here as it is there.
const atlasLyricsAddressableSQL = `
	SELECT COUNT(*)
	  FROM tracks t
	  LEFT JOIN track_lyrics l ON l.source_path = t.path
	  LEFT JOIN atlas_lyrics_attempt a
	    ON a.source_path = t.path
	   AND CASE WHEN COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), '') != ''
	            THEN a.recording_mbid = json_extract(t.tags_json, '$.musicBrainzTrackID') COLLATE NOCASE
	            ELSE a.recording_mbid_at_attempt = ''
	             AND a.album_mbid = COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), '') COLLATE NOCASE END
	 WHERE NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)
	   AND t.dupe_suppressed = 0
	   AND (l.source_path IS NULL OR l.source IN ('atlas-lrc', 'atlas'))
	   AND (COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), '') != ''
	     OR COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), '') != ''
	     OR (l.source_path IS NOT NULL AND t.enriched_at != 0))
	   AND (a.source_path IS NULL
	     OR CASE WHEN l.source_path IS NULL
	             THEN a.status != 'instrumental'
	             ELSE a.recording_mbid = '' END)`

// AtlasLyricsCandidates returns the tracks the network tier is due to ask
// about, those with no lyrics and those whose network document no attempt
// vouches for, ordered by album so a caller can serve a whole release from one
// listing fetch — 9,454 candidates spanned 1,088 releases when this was
// measured, so the grouping is most of the cost.
func (s *Store) AtlasLyricsCandidates(ctx context.Context, now int64, limit int) ([]AtlasLyricsCandidate, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, atlasLyricsCandidateSQL, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	capHint := limit
	if capHint > 1000 {
		capHint = 1000
	}
	out := make([]AtlasLyricsCandidate, 0, capHint)
	for rows.Next() {
		var c AtlasLyricsCandidate
		if err := rows.Scan(&c.Path, &c.AlbumMBID, &c.TrackMBID, &c.CachedMBID,
			&c.Title, &c.TrackNumber, &c.DiscNumber, &c.DurationMS, &c.Attempts); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkAtlasLyricsAttempt records an answer that brought no document, and
// removes the words the track holds where they are of another recording
// (writeAtlasVerdict). It reports whether it removed any.
//
// `albumMBID` and `trackMBID` are the identity the attempt was made AGAINST —
// the track's tags at the time — beside the recording that was resolved from
// them. Storing the answer alone would leave a retag invisible, and the
// negative verdict from a wrong MBID would outlive the correction.
func (s *Store) MarkAtlasLyricsAttempt(ctx context.Context, path, albumMBID, trackMBID,
	resolvedMBID, status string, nextAttemptAt int64) (bool, error) {
	if path == "" {
		return false, errors.New("manifest: atlas lyrics attempt needs a path")
	}
	return s.writeAtlasVerdict(ctx, atlasVerdict{
		path: path, albumMBID: albumMBID, trackMBID: trackMBID, recordingMBID: resolvedMBID,
		status: status, nextAttemptAt: nextAttemptAt,
	})
}

// UpsertAtlasLyrics writes a network-sourced document for one track, together
// with the `available` verdict it came under (writeAtlasVerdict). It reports
// whether the document was taken.
//
// It refuses to demote: over a local document, or a network one of the same
// recording, the row is only taken when the incoming source OUTRANKS what is
// already stored, so a sweep can never displace the operator's own sidecar, and
// two sweeps cannot alternate a track between two documents — every write here
// strict-advances indexed_at, and a flap would put the track in every paired
// device's delta on every cycle. A network document of ANOTHER recording has no
// rank to defend: it is replaced whatever the two sources are.
func (s *Store) UpsertAtlasLyrics(ctx context.Context, path, albumMBID, trackMBID, resolvedMBID string,
	doc lyrics.Doc, source lyrics.Source) (bool, error) {
	if path == "" {
		return false, errors.New("manifest: atlas lyrics needs a path")
	}
	if resolvedMBID == "" {
		return false, errors.New("manifest: atlas lyrics needs the recording they are of")
	}
	if !source.IsNetwork() {
		return false, fmt.Errorf("manifest: %q is not a network lyrics source", source)
	}
	if doc.Body == "" {
		return false, errors.New("manifest: refusing to store an empty lyrics body")
	}
	return s.writeAtlasVerdict(ctx, atlasVerdict{
		path: path, albumMBID: albumMBID, trackMBID: trackMBID, recordingMBID: resolvedMBID,
		status: AtlasLyricsAvailable, doc: &doc, source: source, tag: lyrics.Tag(doc),
	})
}

// atlasVerdict is one answer of the network tier: the track and the ids it
// carried when it was asked about, the recording those led to, what Atlas said
// of it, and the document the answer brought, if it brought one.
type atlasVerdict struct {
	path          string
	albumMBID     string
	trackMBID     string
	recordingMBID string // empty when the ids led to no recording
	status        string
	nextAttemptAt int64

	doc    *lyrics.Doc
	source lyrics.Source
	tag    string
}

// atlasTrackState is the track as an answer about it finds it.
type atlasTrackState struct {
	albumMBID     string
	trackMBID     string
	enrichedAt    int64
	hasDoc        bool
	source        lyrics.Source
	tag           string
	recordingMBID string // what the stored attempt resolved, empty without one
}

// asks reports whether the track still asks the question v answers, which it
// does while it carries the ids it was asked about with, in either case. One
// with neither id asks nothing before the enricher has been there: the ids a
// scan took away may still come back.
func (st atlasTrackState) asks(v atlasVerdict) bool {
	if !strings.EqualFold(st.albumMBID, v.albumMBID) || !strings.EqualFold(st.trackMBID, v.trackMBID) {
		return false
	}
	return st.albumMBID != "" || st.trackMBID != "" || st.enrichedAt != 0
}

// holdsOtherWords reports whether the stored document is a network one that is
// not known to be of the recording v names. That is so for every network
// document under an answer that names no recording. An id is the same id in
// either case, here as in the queries' NOCASE.
func (st atlasTrackState) holdsOtherWords(v atlasVerdict) bool {
	return st.source.IsNetwork() &&
		(st.recordingMBID == "" || !strings.EqualFold(st.recordingMBID, v.recordingMBID))
}

// atlasTrackStateSQL reads an atlasTrackState. It joins the attempt on the path
// alone, on purpose: the question here is which recording the stored words are
// of, not whether the attempt is about the track as it is tagged now.
const atlasTrackStateSQL = `
	SELECT COALESCE(json_extract(t.tags_json, '$.musicBrainzAlbumID'), ''),
	       COALESCE(json_extract(t.tags_json, '$.musicBrainzTrackID'), ''),
	       t.enriched_at,
	       l.source_path IS NOT NULL,
	       COALESCE(l.source, ''),
	       COALESCE(l.tag, ''),
	       COALESCE(a.recording_mbid, '')
	  FROM tracks t
	  LEFT JOIN track_lyrics l ON l.source_path = t.path
	  LEFT JOIN atlas_lyrics_attempt a ON a.source_path = t.path
	 WHERE t.path = ?`

// readAtlasTrackState answers false for a track that is gone.
func readAtlasTrackState(ctx context.Context, tx dbTx, path string) (atlasTrackState, bool, error) {
	var st atlasTrackState
	err := tx.QueryRowContext(ctx, atlasTrackStateSQL, path).Scan(&st.albumMBID, &st.trackMBID,
		&st.enrichedAt, &st.hasDoc, &st.source, &st.tag, &st.recordingMBID)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	return st, err == nil, err
}

// atlasLyricsAttemptUpsertSQL records an attempt. `attempts` counts the answers
// to ONE question, so it starts again when the stored attempt was about another
// one, and it tells that as atlasLyricsCandidateSQL's join does, with the new
// attempt's ids in the place of the track's.
const atlasLyricsAttemptUpsertSQL = `
	INSERT INTO atlas_lyrics_attempt(source_path, album_mbid, recording_mbid_at_attempt,
		recording_mbid, status, attempts, attempted_at, next_attempt_at)
	VALUES (?, ?, ?, ?, ?, 1, ?, ?)
	ON CONFLICT(source_path) DO UPDATE SET
		album_mbid = excluded.album_mbid,
		recording_mbid_at_attempt = excluded.recording_mbid_at_attempt,
		recording_mbid = excluded.recording_mbid,
		status = excluded.status,
		attempts = CASE
			WHEN CASE WHEN excluded.recording_mbid_at_attempt != ''
			          THEN atlas_lyrics_attempt.recording_mbid = excluded.recording_mbid_at_attempt COLLATE NOCASE
			          ELSE atlas_lyrics_attempt.recording_mbid_at_attempt = ''
			           AND atlas_lyrics_attempt.album_mbid = excluded.album_mbid COLLATE NOCASE END
			THEN atlas_lyrics_attempt.attempts + 1
			ELSE 1 END,
		attempted_at = excluded.attempted_at,
		next_attempt_at = excluded.next_attempt_at`

// writeAtlasVerdict writes one answer and what follows from it for the track's
// document, in one transaction (backlog B1796): an attempt that landed without
// its consequence would vouch for the words of another recording. It reports
// whether the document was written or removed.
//
// It writes nothing at all where the track no longer asks that question: its
// ids changed while Atlas was being asked, and the next sweep asks about the
// new ones.
//
// The attempt is written in every other case, also where the stored document
// stays, since the attempt is what says which recording the words are of. A
// network document that stays is of the recording this answer names, so the
// attempt stays `available`, whatever Atlas said of that recording this time.
func (s *Store) writeAtlasVerdict(ctx context.Context, v atlasVerdict) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.beginImmediate(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	st, found, err := readAtlasTrackState(ctx, tx, v.path)
	if err != nil {
		return false, err
	}
	if !found || !st.asks(v) {
		return false, nil
	}
	now := s.now().UnixNano()
	took, visible, err := settleAtlasDocTx(ctx, tx, v, st, now)
	if err != nil {
		return false, err
	}
	if st.source.IsNetwork() && !took {
		v.status, v.nextAttemptAt = AtlasLyricsAvailable, 0
	}
	if _, err := tx.ExecContext(ctx, atlasLyricsAttemptUpsertSQL, v.path, v.albumMBID, v.trackMBID,
		v.recordingMBID, v.status, now, v.nextAttemptAt); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if visible {
		s.noteLibrary(ctx)
	}
	return took, nil
}

// settleAtlasDocTx writes, removes or keeps the track's document. It reports
// whether it wrote or removed one, and whether a client can see that.
//
// A network document of another recording goes, whatever its rank and whatever
// the answer: the new document takes its place, or none does. Over any other
// document a new one is taken by rank, and an answer without one changes
// nothing. A local document is never removed here.
func settleAtlasDocTx(ctx context.Context, tx dbTx, v atlasVerdict, st atlasTrackState,
	now int64) (took, visible bool, err error) {
	stale := st.holdsOtherWords(v)
	switch {
	case v.doc != nil && (!st.hasDoc || stale || st.source.Rank() > v.source.Rank()):
		visible = st.tag != v.tag
		err = storeAtlasDocTx(ctx, tx, v, visible, now)
	case v.doc == nil && stale:
		visible = true
		_, err = tx.ExecContext(ctx, `DELETE FROM track_lyrics WHERE source_path = ?`, v.path)
	default:
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if visible {
		// The SHARED bump statement, never a hand-rolled CASE — the trap PR #840
		// fell into in this very table, where a per-batch `now` landed every
		// changed row on a cursor clients already held and the track never
		// reached the phone.
		if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, v.path); err != nil {
			return false, false, err
		}
	}
	if stale && st.source == lyrics.SourceAtlasLRC && v.source != lyrics.SourceAtlasLRC {
		if err := reReadFileTx(ctx, tx, v.path); err != nil {
			return false, false, err
		}
	}
	return true, visible, nil
}

// storeAtlasDocTx puts v's document in the track's row. Where a client cannot
// see the change, it is the document it has already, arriving under another
// source: the row is taken so the source column tells the truth.
//
// The provenance columns are deliberately ZERO. They exist for the 410
// staleness check, which stats the LYRICS SOURCE — a sidecar, else the audio
// file — and a network document has neither. Binding it to the audio file's
// mtime would make an unrelated tag edit answer 410 for a document that never
// came from that file; lyricsSourceDrifted skips network rows instead.
func storeAtlasDocTx(ctx context.Context, tx dbTx, v atlasVerdict, visible bool, now int64) error {
	if !visible {
		_, err := tx.ExecContext(ctx, `UPDATE track_lyrics
			SET format = ?, synced = ?, body = ?, language = ?, source = ?,
			    sidecar_name = '', source_mtime_ns = 0, source_size = 0
			WHERE source_path = ?`,
			v.doc.Format, boolToInt(v.doc.Synced), v.doc.Body, v.doc.Language, string(v.source), v.path)
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO track_lyrics(source_path, format, synced, body, language, source, sidecar_name, tag,
		                         source_mtime_ns, source_size, indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, 0, 0, ?)
		ON CONFLICT(source_path) DO UPDATE SET
			format = excluded.format, synced = excluded.synced, body = excluded.body,
			language = excluded.language, source = excluded.source, sidecar_name = '',
			tag = excluded.tag, source_mtime_ns = 0, source_size = 0,
			indexed_at = excluded.indexed_at`,
		v.path, v.doc.Format, boolToInt(v.doc.Synced), v.doc.Body, v.doc.Language, string(v.source), v.tag, now)
	return err
}

// reReadFileTx makes the next scan read the track's file again. Timed words
// from the network outrank the untimed ones a file carries, so while they stood
// the file's own were not stored, and only a scan can bring those back. It
// skips a file whose row is current, and an extractor version of 0 never is.
//
// The virtual tracks of an SACD image are left as they are. The scan takes no
// words from an image, and it judges the whole image by its first track's row:
// a 0 there would expand it again for nothing, and one on another track would
// stay.
func reReadFileTx(ctx context.Context, tx dbTx, path string) error {
	if IsSACDVirtualPath(path) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE tracks SET extractor_version = 0 WHERE path = ?`, path)
	return err
}

// AtlasLyricsStats is the operator-facing rollup of the network tier.
type AtlasLyricsStats struct {
	// Rows currently served from each network source.
	SyncedRows int64
	PlainRows  int64
	// Attempt verdicts, whether or not they left a row.
	ByStatus map[string]int64
	// Tracks the tier could still act on (atlasLyricsAddressableSQL): with no
	// lyrics and an MBID we could work from, or with network lyrics that no
	// attempt vouches for.
	Addressable int64
}

// AtlasLyricsStats reports what the network tier has done and has left to do.
func (s *Store) AtlasLyricsStats(ctx context.Context) (AtlasLyricsStats, error) {
	out := AtlasLyricsStats{ByStatus: map[string]int64{}}
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(source = ?), 0), COALESCE(SUM(source = ?), 0) FROM track_lyrics`,
		string(lyrics.SourceAtlasLRC), string(lyrics.SourceAtlas)).Scan(&out.SyncedRows, &out.PlainRows)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM atlas_lyrics_attempt GROUP BY status`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return out, err
		}
		out.ByStatus[st] = n
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, atlasLyricsAddressableSQL).Scan(&out.Addressable)
	return out, err
}
