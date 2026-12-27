// Candidate selection for the serve-side auto-optimize sweeper — the
// background pre-generation of CarPlay `optimized-*` variants.
//
// Deliberately NOT ListTrackProjectionsUnderPrefix. That query backs
// the admin Library Inspector's pre-flight and the batch walks, where
// the operator wants to see EVERYTHING under a path (operator truth, the
// served-population rule's admin-side exception), and its `HasVariant`
// is "a fresh variant of the family, of any schema version" (backlog
// B100). A write path that spends disk and CPU on its own schedule needs
// three things it doesn't offer:
//
//  1. UPnP-routed rows EXCLUDED. A routed row has no local file, so
//     `ResolveChecked` cannot resolve it by construction. Measured on
//     the author's hybrid fixture: 1,559 optimize-eligible rows, 1,525
//     of them routed from a Chord 2Go — a sweeper walking those pays
//     1,525 futile resolve failures per tick and logs a warning for
//     each. Exactly the shape `Store.TrackPathsLocal` fixed for the
//     analysis sweeper.
//  2. Duplicate-suppressed rows EXCLUDED. A suppressed row is never
//     served (`/v1/manifest` filters it), so its variant could never
//     be requested — pure wasted disk.
//  3. STALE variants selected, not just missing ones, and for a DSD
//     source anything short of the CURRENT DSD schema. A bare existence
//     check meant a re-encoded or re-tagged source kept its old sidecar
//     forever: `serveVariant` answers `410 variant_stale`, iOS silently
//     falls back to the source, and nothing ever regenerated it. The
//     sweeper was the natural place to close that; since B100 the
//     projection's `HasVariant` is freshness-aware too, so a batch
//     renders a stale variant as well, but it stays version-agnostic
//     (the DSD-schema rule is the sweeper's alone, below).

package manifest

import (
	"context"
	"fmt"
	"math"
)

// AutoOptimizeCandidate is one track the auto-optimize sweeper should
// generate (or regenerate) an `optimized-*` variant for. Slim by
// design — the fields are exactly what `transcode.JobSpec` construction
// and the Go-side eligibility re-check need.
type AutoOptimizeCandidate struct {
	Path          string
	Size          int64
	MTimeNS       int64
	SampleRate    int
	BitsPerSample int
	// Codec is the upper-case canonical codec string, empty on legacy
	// pre-codec-column rows. Carried so the caller can re-run
	// `transcode.OptimizeEligibleFor` — the SQL below is a MIRROR of that
	// gate, and on a write path the Go gate stays authoritative.
	Codec string
	// IsDSD / Compression are the DSD-render gate's inputs (the v25
	// is_dsd column and the v43 compression accelerator), so the caller
	// can re-run transcode.DSDRenderEligible on the row.
	IsDSD       bool
	Compression string
	// DurationSec / Channels feed the job's geometry: the DSD render's
	// completeness check and timeout, and the PCM gain-guard budget
	// (transcode.JobSpec.SourceDurationSec / SourceChannels). Read from
	// tags_json for every row — the two json_extract calls run per
	// returned candidate, never in the WHERE — and 0 when the tag is
	// absent ("unknown", which the consumers treat as "fall back").
	DurationSec float64
	Channels    int
	// StaleVariantID is non-empty when the candidate already holds SOME
	// `optimized-*` variant — i.e. this is a REGENERATION, not a first
	// generation. A candidate by definition has no FRESH variant (see
	// autoOptimizeCandidateSQL), so any row it does hold is stale or
	// superseded; the subquery picks one deterministically for the log
	// line rather than claiming to identify "the" stale row.
	//
	// Logging-only. The write path needs no special case: `UpsertVariant`
	// is keyed on (source_path, variant_id) and a family-preserving
	// target rate is stable for a given source, so the replacement lands
	// on the same row and the same sidecar path. A SUPERSEDED row (older
	// schema version, or a pre-re-rip target rate) is left alone. This
	// said the orphan-sidecar GC reaps it; it does not — the GC's known
	// set is every row, and only a row whose FILE is missing is reaped. The
	// DSD v1 → v2 move relies on exactly that: a phone that downloaded a v1
	// rendition finds its id, and its gain, still in the manifest.
	StaleVariantID string
	// IndexedAt is the row's stamp, the first term of the list's order. With
	// Path it is the row's place in the list (Position).
	IndexedAt int64
}

// Position is the candidate's place in the list it came from. The next page
// begins after the position of the last row of the one before.
func (c AutoOptimizeCandidate) Position() CandidatePosition {
	return CandidatePosition{IndexedAt: c.IndexedAt, Path: c.Path}
}

// CandidatePosition is a place in the two candidate lists of the auto-optimize
// sweep, whose order is indexed_at descending and then path. The zero value is
// the top of a list.
//
// A list is read by position and not by offset, because it moves while it is
// read: a job that finishes takes its row out (the rendition now exists) and
// moves the row's stamp forward (UpsertVariant), and a scan moves stamps too.
// By offset, each row gone from the pages already read would hide one row
// nobody has looked at. By position a row that moves goes ahead of the reader,
// who meets it at the next sweep, and never twice in one.
type CandidatePosition struct {
	IndexedAt int64
	Path      string
}

// binds lays the position out for afterPositionSQL. The top is the largest
// stamp the column can hold and a path before every other, so it leaves no row
// out.
func (p CandidatePosition) binds() []any {
	if p == (CandidatePosition{}) {
		p.IndexedAt = math.MaxInt64
	}
	return []any{p.IndexedAt, p.IndexedAt, p.Path}
}

// afterPositionSQL keeps the rows that come after a position in the candidate
// lists' order: those of an older stamp, and those of its stamp with a later
// path.
//
// The stamp stands alone in a plain range term, beside the tie-break, and that
// is what keeps a sweep over many pages linear: SQLite serves the term from
// idx_tracks_indexed, so a page begins where the last one ended. The same rows
// asked for in one condition, `indexed_at < ? OR (indexed_at = ? AND path > ?)`,
// have the planner read and sort everything after the position on every page,
// and a sweep costs the square of its pages (backlog B1861: 3.4 s over 25,000
// rows and 12.7 s over 50,000, where this takes 0.2 and 0.4).
// TestCandidatePagesSearchTheStampsIndex holds the plan.
//
// The index holds the stamp alone. Rows of one stamp are sorted by path as they
// are read, and a page that ends among them reads that stamp's rows again.
//
// BINDS (CandidatePosition.binds): the stamp twice, then the path.
const afterPositionSQL = `t.indexed_at <= ? AND (t.indexed_at < ? OR t.path > ?)`

// candidateBinds lays out the seven binds of the two candidate statements in
// their textual order: the position's three (afterPositionSQL), the two
// DSD-render ones (EligibilityOpts.binds: dsdRender, dst), the
// transcode-failure suppression's cutoff and the LIMIT. A list and the count
// that wraps it both take them from here, so a bind added to the statements is
// added in one place.
func (s *Store) candidateBinds(after CandidatePosition, opts EligibilityOpts, limit int) []any {
	binds := append(after.binds(), opts.binds()...)
	return append(binds, s.VariantFailureCutoff(), limit)
}

// autoOptimizeCandidateSQL selects, newest-indexed-first, the tracks
// that want an `optimized-*` variant.
//
// Plain-column throughout (the migration-v25 accelerator columns) — no
// `json_extract` in the WHERE, so this stays cheap enough to run on
// every sweep tick (the two DSD-only extracts sit in the SELECT list and
// cost one call per RETURNED row). Reuses `optimizeEligibleSQL`, the
// lockstep SQL mirror of `transcode.OptimizeEligible`, OR-ed with
// `dsdRenderEligibleSQL` (the mirror of transcode.DSDRenderEligible,
// inert under a PCM-only EligibilityOpts) — together the mirror of
// `transcode.OptimizeEligibleFor`, pinned by
// `TestEligibilitySQLAgreesWithOptimizeEligible`.
//
// Both variant lookups are scoped to `optimized-%`: an upscaled variant
// must not read as coverage here (the same kind-scoping mistake
// `ListTrackProjectionsUnderPrefix`'s docblock records).
//
// **The coverage test is "NO FRESH variant exists", NOT "some variant
// row is stale" — and it must not be a JOIN.** `track_variants` is keyed
// on (source_path, variant_id) and an optimize id encodes the schema
// version AND the target rate, so one track can hold SEVERAL
// `optimized-%` rows: a `VariantSchemaVersion` bump leaves the old id
// behind (which is exactly why `ListTrackProjectionsUnderPrefix`'s LIKE
// is documented as "version-agnostic to cover both v1 and v2"), and so
// does a re-rip that moves the source between the 44.1k and 48k
// families. The sweeper only ever writes the CURRENT target's id, so a
// superseded row's recorded source facts never advance — it is stale
// forever. Asking "is some row stale" therefore re-selected the track on
// EVERY sweep and regenerated an already-fresh variant, and since
// `UpsertVariant` strict-advances `indexed_at`, every sweep pushed a
// delta row to every paired device: precisely the
// regenerate-every-sweep loop this design exists to avoid. A LEFT JOIN
// also multiplies the row — one track came back once per stale variant,
// double-spending `MaxPerSweep` and over-reporting the backlog — so the
// stale-id lookup is a single-row correlated subquery instead.
// Pinned by TestListAutoOptimizeCandidatesIgnoresSupersededVariantRows.
//
// **A DSD source is covered only by a fresh row of the CURRENT DSD schema**
// (`optimized-dsd-<DSDRenditionSchemaVersion>-%`), where a PCM source keeps
// the version-agnostic rule. A DSD schema bump changes what the rendition
// sounds like — v2 is the album-level gain — and nothing else would move the
// compact tier to it: a phone never requests a family it already holds, so
// counting a fresh v1 row as coverage would leave every rendered album on its
// per-track boosts forever. The loop the rule above guards against cannot
// return: the sweeper writes the current id, whose facts then match. Pinned
// by TestAutoOptimizeCandidatesMoveDSDToTheCurrentSchema.
//
// **Freshness compares the variant against the TRACK ROW, not against
// a fresh stat of the file.** That is deliberate and self-consistent:
// the sweeper stamps `JobSpec.SourceMTimeNS/SourceSize` from these same
// track-row values (matching `Coordinator.buildOptimizeCandidates`), so
// a freshly written variant necessarily satisfies this predicate and
// cannot be re-selected on the next tick. Stamping a live stat instead
// would leave the variant permanently "stale" by this query whenever
// the scanner hadn't caught up yet — a regenerate-every-sweep loop on
// exactly the files that changed most recently. The scanner remains the
// authority on what a file is; a drifted file heals on its next scan,
// which re-stamps `mtime_ns`/`size` and re-selects the row here.
//
// `t.size > 0` skips zero-byte sources (truncated / in-flight uploads):
// sox can't probe them, so they would fail on every sweep forever. The
// same reasoning as `collectAnalysisCandidates`' empty-file skip.
//
// ORDER BY indexed_at DESC puts newly indexed tracks first. That is
// both the literal ask ("automate this for new tracks") and the right
// spend order under a cap or a disk floor: the head of the queue is the
// music most likely to be reached for next.
//
// BINDS: candidateBinds, which both ListAutoOptimizeCandidates and the COUNT
// wrapper take them from.
const autoOptimizeCandidateSQL = `
	SELECT t.path, t.size, t.mtime_ns, t.indexed_at,
	       COALESCE(t.sample_rate, 0), COALESCE(t.bits_per_sample, 0),
	       COALESCE(t.codec, ''),
	       COALESCE(t.is_dsd, 0), COALESCE(t.compression, ''),
	       COALESCE(json_extract(t.tags_json, '$.duration'), 0),
	       COALESCE(json_extract(t.tags_json, '$.channels'), 0),
	       COALESCE((SELECT sv.variant_id FROM track_variants sv
	                  WHERE sv.source_path = t.path
	                    AND sv.variant_id LIKE 'optimized-%'
	                  ORDER BY sv.variant_id ASC
	                  LIMIT 1), '') AS stale_variant_id
	  FROM tracks t
	 WHERE ` + afterPositionSQL + `
	   AND t.size > 0
	   AND COALESCE(t.dupe_suppressed, 0) = 0
	   AND NOT EXISTS (SELECT 1 FROM upnp_track_routing u
	                    WHERE u.source_path = t.path)
	   AND (` + optimizeEligibleSQL + ` OR ` + dsdRenderEligibleSQL + `)
	   AND NOT EXISTS (SELECT 1 FROM track_variants fv
	                    WHERE fv.source_path     = t.path
	                      AND fv.variant_id      LIKE CASE WHEN COALESCE(t.is_dsd, 0) = 1
	                                                       THEN 'optimized-dsd-` + DSDRenditionSchemaVersion + `-%'
	                                                       ELSE 'optimized-%' END
	                      AND fv.source_mtime_ns = t.mtime_ns
	                      AND fv.source_size     = t.size)
	   -- Sources that have failed repeatedly on THIS version of the file are
	   -- suppressed, or the sweeper re-selects them every tick forever: a
	   -- failed job writes no variant row, so nothing else marks them done.
	   AND NOT ` + variantFailureSuppressedSQL + `
	 ORDER BY t.indexed_at DESC, t.path ASC
	 LIMIT ?`

// ListAutoOptimizeCandidates returns up to `limit` tracks needing an
// `optimized-*` variant, newest-indexed first: the page that begins after
// `after`, the zero position being the top of the list. A page shorter than
// `limit` is the list's last. See autoOptimizeCandidateSQL for the selection
// contract.
//
// A non-positive `limit` returns no rows and no error, so that an unset one
// never reads as "unbounded".
//
// Read-only, so no `s.mu` (WAL handles concurrent readers).
func (s *Store) ListAutoOptimizeCandidates(ctx context.Context, after CandidatePosition, limit int, opts EligibilityOpts) ([]AutoOptimizeCandidate, error) {
	if limit <= 0 {
		return nil, nil
	}
	return s.listRenditionCandidates(ctx, autoOptimizeCandidateSQL, "auto-optimize", after, limit, opts)
}

// listRenditionCandidates runs one of the two candidate statements that
// share autoOptimizeCandidateSQL's columns and its binds (candidateBinds) and
// scans the rows.
func (s *Store) listRenditionCandidates(ctx context.Context, query, what string, after CandidatePosition, limit int, opts EligibilityOpts) ([]AutoOptimizeCandidate, error) {
	rows, err := s.db.QueryContext(ctx, query, s.candidateBinds(after, opts, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list %s candidates: %w", what, err)
	}
	defer rows.Close()
	out := []AutoOptimizeCandidate{}
	for rows.Next() {
		var (
			c     AutoOptimizeCandidate
			isDSD int
		)
		if err := rows.Scan(&c.Path, &c.Size, &c.MTimeNS, &c.IndexedAt,
			&c.SampleRate, &c.BitsPerSample, &c.Codec,
			&isDSD, &c.Compression, &c.DurationSec, &c.Channels,
			&c.StaleVariantID); err != nil {
			return nil, fmt.Errorf("scan %s candidate: %w", what, err)
		}
		c.IsDSD = isDSD != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

// supersededPCMRenditionSQL selects the DSD tracks whose FAITHFUL rendition
// predates the current DSD schema: they hold a `pcm-%` row and no fresh
// `pcm-<DSDRenditionSchemaVersion>-%` one. The faithful tier is rendered on
// request only, and a phone that already holds a `pcm-` rendition never asks
// for another, so the sweeper re-renders exactly these — never a track that
// had none, which would render a 5 GB-an-hour tier nobody asked for. Same
// served / local / eligible / suppression rules, columns, order and binds as
// autoOptimizeCandidateSQL, so both scan into AutoOptimizeCandidate and are
// read by position alike.
const supersededPCMRenditionSQL = `
	SELECT t.path, t.size, t.mtime_ns, t.indexed_at,
	       COALESCE(t.sample_rate, 0), COALESCE(t.bits_per_sample, 0),
	       COALESCE(t.codec, ''),
	       COALESCE(t.is_dsd, 0), COALESCE(t.compression, ''),
	       COALESCE(json_extract(t.tags_json, '$.duration'), 0),
	       COALESCE(json_extract(t.tags_json, '$.channels'), 0),
	       COALESCE((SELECT sv.variant_id FROM track_variants sv
	                  WHERE sv.source_path = t.path
	                    AND sv.variant_id LIKE 'pcm-%'
	                  ORDER BY sv.variant_id ASC
	                  LIMIT 1), '') AS stale_variant_id
	  FROM tracks t
	 WHERE ` + afterPositionSQL + `
	   AND t.size > 0
	   AND COALESCE(t.dupe_suppressed, 0) = 0
	   AND NOT EXISTS (SELECT 1 FROM upnp_track_routing u
	                    WHERE u.source_path = t.path)
	   AND ` + dsdRenderEligibleSQL + `
	   AND EXISTS (SELECT 1 FROM track_variants sv
	                WHERE sv.source_path = t.path
	                  AND sv.variant_id LIKE 'pcm-%')
	   AND NOT EXISTS (SELECT 1 FROM track_variants fv
	                    WHERE fv.source_path     = t.path
	                      AND fv.variant_id      LIKE 'pcm-` + DSDRenditionSchemaVersion + `-%'
	                      AND fv.source_mtime_ns = t.mtime_ns
	                      AND fv.source_size     = t.size)
	   AND NOT ` + variantFailureSuppressedSQL + `
	 ORDER BY t.indexed_at DESC, t.path ASC
	 LIMIT ?`

// ListSupersededPCMRenditions returns up to `limit` DSD tracks whose
// faithful rendition should be rendered again on the current DSD schema,
// newest-indexed first. See supersededPCMRenditionSQL. The position and the
// limit are ListAutoOptimizeCandidates' own.
func (s *Store) ListSupersededPCMRenditions(ctx context.Context, after CandidatePosition, limit int, opts EligibilityOpts) ([]AutoOptimizeCandidate, error) {
	if limit <= 0 {
		return nil, nil
	}
	return s.listRenditionCandidates(ctx, supersededPCMRenditionSQL, "superseded pcm rendition", after, limit, opts)
}

// supersededPCMRenditionCountSQL is the faithful migration pass's count,
// built the way autoOptimizeCandidateCountSQL is: one copy of the predicate
// serves the listing and the sweep card's backlog, with the same binds.
const supersededPCMRenditionCountSQL = `SELECT COUNT(*) FROM (` + supersededPCMRenditionSQL + `)`

// CountSupersededPCMRenditions returns how many DSD tracks still hold a
// faithful rendition from an older DSD schema: the backlog
// ListSupersededPCMRenditions drains, without the cap. The sweep card adds
// it to "N remaining", since moving those renditions is the sweeper's work.
func (s *Store) CountSupersededPCMRenditions(ctx context.Context, opts EligibilityOpts) (int, error) {
	return s.countRenditionCandidates(ctx, supersededPCMRenditionCountSQL, "superseded pcm rendition", opts)
}

// autoOptimizeCandidateCountSQL wraps the listing statement so ONE copy
// of the predicate serves both. A true `const` (compile-time folded)
// rather than a concatenation at the call site — the shape that keeps
// SonarCloud `go:S2077` quiet, per the `trackFeatureSelect` precedent.
// The inner ORDER BY means nothing to a count, and SQLite keeps it all the
// same: it runs the listing as a co-routine, in the listing's order.
//
// Sharing the statement is what keeps the card's number and the sweeper's
// selection in agreement. The binds are shared with it: written out at both
// call sites, they are how this broke when the debounce landed, so both take
// them from candidateBinds, a count from the top of the list and with -1 for
// the inner LIMIT, SQLite's "no limit".
const autoOptimizeCandidateCountSQL = `SELECT COUNT(*) FROM (` + autoOptimizeCandidateSQL + `)`

// CountAutoOptimizeCandidates returns how many tracks currently want an
// `optimized-*` variant — the same predicate
// `ListAutoOptimizeCandidates` selects on, without the cap. Drives the
// admin sweep card's "N remaining" so the operator can see the backlog
// draining rather than only the current tick's enqueue count.
//
// Shares the predicate with the listing by construction (one const, two
// statements) so the number the card shows and the work the sweeper
// does cannot drift.
func (s *Store) CountAutoOptimizeCandidates(ctx context.Context, opts EligibilityOpts) (int, error) {
	return s.countRenditionCandidates(ctx, autoOptimizeCandidateCountSQL, "auto-optimize", opts)
}

// countRenditionCandidates runs one of the two count statements that wrap a
// candidate listing (autoOptimizeCandidateCountSQL,
// supersededPCMRenditionCountSQL), with the listing's binds from the top of the
// list and no limit (-1). It is listRenditionCandidates' twin. The statement
// arrives as a parameter, which also keeps SonarCloud's go:S2077 quiet: it
// follows a named const to its concatenation, and these statements are
// concatenations of shared predicates by design.
func (s *Store) countRenditionCandidates(ctx context.Context, query, what string, opts EligibilityOpts) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, query, s.candidateBinds(CandidatePosition{}, opts, -1)...).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count %s candidates: %w", what, err)
	}
	return n, nil
}
