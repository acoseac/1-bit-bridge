package statewire_test

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

var generations = statewire.Generations{Link: 7, History: 3, Mapping: 9, Routing: big3}

func enrollment(scope statewire.Scope, state string, generation, consentedAt int64, enrolled bool) statewire.Enrollment {
	e := statewire.Enrollment{Scope: scope, State: state, Generation: generation, Enrolled: enrolled}
	if consentedAt != 0 {
		e.ConsentedAt = i64(consentedAt)
	}
	return e
}

// TestTheMembershipGoldenIsItsTypes: membership.json's cases, both ways.
func TestTheMembershipGoldenIsItsTypes(t *testing.T) {
	hosted := generations
	hosted.Routing = big4
	checkGolden(t, "membership.json", map[string]any{
		"the home member answers a linked client": statewire.Membership{LinkID: linkID, MemberID: homeID,
			Role: statewire.RoleHome, Authority: statewire.AuthorityLinked, Epoch: epoch, TenantIncarnation: tenantID,
			Generations: generations, Categories: []statewire.Enrollment{
				enrollment(statewire.ScopeFavorites, statewire.EnrollmentActive, 5, t1, true),
				enrollment(statewire.ScopePlaylists, statewire.EnrollmentActive, 4, t2, true),
				enrollment(statewire.ScopeHistory, statewire.EnrollmentPaused, 6, t3, false)}},
		"the hosted member answers its state authority": statewire.Membership{LinkID: linkID, MemberID: hostedID,
			Role: statewire.RoleHosted, Authority: statewire.AuthorityState, Epoch: epoch, TenantIncarnation: tenantID,
			Generations: hosted, Categories: []statewire.Enrollment{
				enrollment(statewire.ScopeFavorites, statewire.EnrollmentActive, 5, t1, true),
				enrollment(statewire.ScopePlaylists, statewire.EnrollmentPending, 1, 0, false),
				enrollment(statewire.ScopeHistory, statewire.EnrollmentPending, 1, 0, false)}},
	})
}

// TestEachCategoryIsEnrolledOnlyWhileActive: every membership of the
// goldens lists each scope once; a category's consent stamp is there once it
// was ever activated, never while it is pending; and it is enrolled only
// while active.
func TestEachCategoryIsEnrolledOnlyWhileActive(t *testing.T) {
	checked := 0
	for _, file := range []string{"membership.json", "operations.json", "publication.json"} {
		for _, c := range loadCases(t, file) {
			if c.Type != "Membership" {
				continue
			}
			var m statewire.Membership
			if err := json.Unmarshal(c.JSON, &m); err != nil {
				t.Fatal(err)
			}
			var scopes []statewire.Scope
			for _, e := range m.Categories {
				scopes = append(scopes, e.Scope)
				if (e.ConsentedAt == nil) != (e.State == statewire.EnrollmentPending) || (e.Enrolled && e.State != statewire.EnrollmentActive) {
					t.Errorf("%s: %s: %s is %+v", file, c.Name, e.Scope, e)
				}
			}
			if !slices.Equal(scopes, []statewire.Scope{statewire.ScopeFavorites, statewire.ScopePlaylists, statewire.ScopeHistory}) {
				t.Errorf("%s: %s: scopes %v", file, c.Name, scopes)
			}
			checked++
		}
	}
	if checked != 6 {
		t.Fatalf("checked %d memberships, want the goldens' 6", checked)
	}
}

// TestTheInventoryGoldenIsItsTypes: inventory.json's case, both ways, and
// a range only where a category holds something, its start not after its end.
func TestTheInventoryGoldenIsItsTypes(t *testing.T) {
	cases := checkGolden(t, "inventory.json", map[string]any{
		"the preview of what the link holds": statewire.Inventory{LinkGeneration: 7, Categories: []statewire.CategoryCount{
			{Scope: statewire.ScopeFavorites, Count: 4, Bytes: 1840, Range: &statewire.Range{From: t1, To: t2}},
			{Scope: statewire.ScopePlaylists, Count: 3, Bytes: 9216, Conflicts: 1, Range: &statewire.Range{From: t2, To: t6}},
			{Scope: statewire.ScopeHistory}}},
	})
	var inv statewire.Inventory
	if err := json.Unmarshal(cases[0].JSON, &inv); err != nil {
		t.Fatal(err)
	}
	for _, c := range inv.Categories {
		if (c.Range != nil) != (c.Count > 0) || (c.Range != nil && c.Range.From > c.Range.To) {
			t.Errorf("%s: count %d beside range %+v", c.Scope, c.Count, c.Range)
		}
	}
}

// TestTheMappingsGoldenIsItsTypes: mappings.json's case, both ways; a
// mapping's state is what its copies say (none missing, one confirmed,
// more multiple), and an alias names another recording of the list.
func TestTheMappingsGoldenIsItsTypes(t *testing.T) {
	cases := checkGolden(t, "mappings.json", map[string]any{
		"missing, multiple, confirmed and aliased copies": statewire.Mappings{MappingGeneration: 9, Mappings: []statewire.Mapping{
			{RecordingKey: keyA, Version: 3, State: statewire.MappingConfirmed, Copies: 1,
				Metadata: &statewire.Metadata{Title: "Says", Artist: "Nils Frahm", Album: "Spaces"}},
			{RecordingKey: keyB, Version: 1, State: statewire.MappingMultiple, Copies: 2,
				Metadata: &statewire.Metadata{Title: "Glass", Artist: "Hania Rani"}},
			{RecordingKey: keyX, Version: 2, State: statewire.MappingMissing},
			{RecordingKey: keyL, Version: 1, State: statewire.MappingConfirmed, Copies: 1, AliasOf: keyA, Override: true}}},
	})
	var ms statewire.Mappings
	if err := json.Unmarshal(cases[0].JSON, &ms); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range ms.Mappings {
		keys[m.RecordingKey] = true
	}
	for _, m := range ms.Mappings {
		state := statewire.MappingConfirmed
		switch {
		case m.Copies == 0:
			state = statewire.MappingMissing
		case m.Copies > 1:
			state = statewire.MappingMultiple
		}
		if m.State != state || (m.AliasOf != "" && (m.AliasOf == m.RecordingKey || !keys[m.AliasOf])) {
			t.Errorf("%s: %+v", m.RecordingKey, m)
		}
	}
}

func removal(key string, removedAt, revision int64, operation string) statewire.TrackRemoval {
	r := statewire.TrackRemoval{RecordingKey: key, Removal: statewire.Removal{RemovedAt: removedAt, Operation: operation}}
	if revision != 0 {
		r.RemovalRevision = i64(revision)
	}
	return r
}

func albumRemoval(album statewire.AlbumKey, removedAt, revision int64, operation string) statewire.AlbumRemoval {
	return statewire.AlbumRemoval{AlbumKey: album, Removal: statewire.Removal{RemovedAt: removedAt, RemovalRevision: i64(revision), Operation: operation}}
}

// TestTheFavoritesGoldenIsItsTypes: favorites.json's cases, both ways.
func TestTheFavoritesGoldenIsItsTypes(t *testing.T) {
	esjaGone := albumRemoval(esja, t3, 100, op9)
	before := []statewire.TrackRemoval{removal(keyX, t3, 101, op7), removal(keyM, t4, 0, op8)}
	checkGolden(t, "favorites.json", map[string]any{
		"the favorites": statewire.Favorites{Revision: 101,
			Tracks:          []statewire.FavoriteTrack{{RecordingKey: keyA, FavoritedAt: t1}, {RecordingKey: keyB, FavoritedAt: t2}},
			Albums:          []statewire.FavoriteAlbum{{AlbumKey: spaces, FavoritedAt: t1}, {AlbumKey: field, FavoritedAt: t2}},
			Tombstones:      before,
			AlbumTombstones: []statewire.AlbumRemoval{esjaGone}},
		"a track removed offline": op(op10, homeID, statewire.ScopeFavorites, 5,
			intentOf(t, trackIntent(statewire.ActionUnfavorite, keyA, evidence(101, t5))), baseRevision(101)),
		"an album removed offline after it": op(op11, homeID, statewire.ScopeFavorites, 5,
			intentOf(t, albumIntent(statewire.ActionUnfavorite, spaces, evidence(101, t6))), baseRevision(101)),
		"the track's removal is committed":                      committed(op10, 102, 70),
		"the album's removal is committed in the same revision": committed(op11, 102, 71),
		"the favorites after both removals": statewire.Favorites{Revision: 102,
			Tracks:          []statewire.FavoriteTrack{{RecordingKey: keyB, FavoritedAt: t2}},
			Albums:          []statewire.FavoriteAlbum{{AlbumKey: field, FavoritedAt: t2}},
			Tombstones:      append(slices.Clone(before), removal(keyA, t5, 102, op10)),
			AlbumTombstones: []statewire.AlbumRemoval{esjaGone, albumRemoval(spaces, t6, 102, op11)}},
		"a fresh reversal observing the combined revision": op(op12, hostedID, statewire.ScopeFavorites, 5,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyA, evidence(102, t7))), baseRevision(102)),
		"the reversal is committed": committed(op12, 103, 72),
		"the favorites after the reversal": statewire.Favorites{Revision: 103,
			Tracks:          []statewire.FavoriteTrack{{RecordingKey: keyA, FavoritedAt: t7}, {RecordingKey: keyB, FavoritedAt: t2}},
			Albums:          []statewire.FavoriteAlbum{{AlbumKey: field, FavoritedAt: t2}},
			Tombstones:      before,
			AlbumTombstones: []statewire.AlbumRemoval{esjaGone, albumRemoval(spaces, t6, 102, op11)}},
	})
}

func albumName(a statewire.AlbumKey) string {
	return fmt.Sprintf("%q/%q/%d", a.AlbumArtist, a.Album, a.Year)
}

// applyFavorite is the rule PROTOCOL.md states for a committed favorites
// operation: an unfavorite moves its track or album to the tombstones,
// removed at the intent's actedAt, at the receipt's revision and by the
// operation; a favorite lifts the key's tombstone and favorites it at the
// intent's actedAt; and the document takes the receipt's revision.
func applyFavorite(t *testing.T, doc statewire.Favorites, o statewire.Operation, r statewire.Receipt) statewire.Favorites {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(o.Intent)
	if err != nil {
		t.Fatal(err)
	}
	var in statewire.Intent
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	gone := statewire.Removal{RemovedAt: in.Evidence.ActedAt, RemovalRevision: r.Revision, Operation: o.OperationID}
	k := in.Keys
	isTrack := func(key string) bool { return key == k.RecordingKey }
	isAlbum := func(a statewire.AlbumKey) bool { return k.Album != nil && a == *k.Album }
	doc.Tracks = slices.DeleteFunc(slices.Clone(doc.Tracks), func(f statewire.FavoriteTrack) bool { return isTrack(f.RecordingKey) })
	doc.Albums = slices.DeleteFunc(slices.Clone(doc.Albums), func(f statewire.FavoriteAlbum) bool { return isAlbum(f.AlbumKey) })
	doc.Tombstones = slices.DeleteFunc(slices.Clone(doc.Tombstones), func(f statewire.TrackRemoval) bool { return isTrack(f.RecordingKey) })
	doc.AlbumTombstones = slices.DeleteFunc(slices.Clone(doc.AlbumTombstones), func(f statewire.AlbumRemoval) bool { return isAlbum(f.AlbumKey) })
	switch {
	case in.Action == statewire.ActionFavorite && k.Album == nil:
		doc.Tracks = append(doc.Tracks, statewire.FavoriteTrack{RecordingKey: k.RecordingKey, FavoritedAt: in.Evidence.ActedAt})
	case in.Action == statewire.ActionFavorite:
		doc.Albums = append(doc.Albums, statewire.FavoriteAlbum{AlbumKey: *k.Album, FavoritedAt: in.Evidence.ActedAt})
	case k.Album == nil:
		doc.Tombstones = append(doc.Tombstones, statewire.TrackRemoval{RecordingKey: k.RecordingKey, Removal: gone})
	default:
		doc.AlbumTombstones = append(doc.AlbumTombstones, statewire.AlbumRemoval{AlbumKey: *k.Album, Removal: gone})
	}
	doc.Revision = *r.Revision
	return doc
}

// sortedFavorites orders a document's lists by key: the model says what a
// document holds, not the order it lists it in.
func sortedFavorites(d statewire.Favorites) statewire.Favorites {
	slices.SortFunc(d.Tracks, func(a, b statewire.FavoriteTrack) int { return cmp.Compare(a.RecordingKey, b.RecordingKey) })
	slices.SortFunc(d.Albums, func(a, b statewire.FavoriteAlbum) int {
		return cmp.Compare(albumName(a.AlbumKey), albumName(b.AlbumKey))
	})
	slices.SortFunc(d.Tombstones, func(a, b statewire.TrackRemoval) int { return cmp.Compare(a.RecordingKey, b.RecordingKey) })
	slices.SortFunc(d.AlbumTombstones, func(a, b statewire.AlbumRemoval) int {
		return cmp.Compare(albumName(a.AlbumKey), albumName(b.AlbumKey))
	})
	return d
}

// TestCoalescedRemovalsAndAFreshReversalAreTheDocuments runs
// favorites.json's committed operations, each with its receipt, over the
// document before them: two removals made offline against revision 101
// land in one revision, and a reversal that observed it lifts the track's
// tombstone and keeps the album's.
func TestCoalescedRemovalsAndAFreshReversalAreTheDocuments(t *testing.T) {
	var doc *statewire.Favorites
	ops := map[string]statewire.Operation{}
	applied := 0
	for _, c := range loadCases(t, "favorites.json") {
		switch c.Type {
		case "Operation":
			var o statewire.Operation
			if err := json.Unmarshal(c.JSON, &o); err != nil {
				t.Fatal(err)
			}
			if o.Bases.BaseRevision == nil || *o.Bases.BaseRevision != doc.Revision {
				t.Errorf("%s: based on %v, the document is at %d", c.Name, o.Bases.BaseRevision, doc.Revision)
			}
			ops[o.OperationID] = o
		case "Receipt":
			var r statewire.Receipt
			if err := json.Unmarshal(c.JSON, &r); err != nil {
				t.Fatal(err)
			}
			next := applyFavorite(t, *doc, ops[r.OperationID], r)
			doc = &next
			applied++
		case "Favorites":
			var got statewire.Favorites
			if err := json.Unmarshal(c.JSON, &got); err != nil {
				t.Fatal(err)
			}
			if doc != nil && !reflect.DeepEqual(sortedFavorites(got), sortedFavorites(*doc)) {
				t.Errorf("%s:\n got %+v\nwant %+v", c.Name, got, *doc)
			}
			doc = &got
		}
	}
	if applied != 3 {
		t.Fatalf("applied %d operations, want the golden's 3", applied)
	}
}

// TestThePlaylistsGoldenIsItsTypes: playlists.json's cases, both ways.
func TestThePlaylistsGoldenIsItsTypes(t *testing.T) {
	night := statewire.PlaylistSummary{ID: plP, Name: "Night drive", ContentRevision: 15, LifecycleRevision: 3}
	lost := []statewire.Slot{slot(s1, keyA), slot(s2, keyX), slot(s3, keyB)}
	copyOf := statewire.PlaylistSummary{ID: op14, Name: "Night drive", ContentRevision: 1, LifecycleRevision: 1}
	checkGolden(t, "playlists.json", map[string]any{
		"the summaries": statewire.Playlists{Revision: 27, Playlists: []statewire.PlaylistSummary{night, copyOf}, DeletedIDs: []string{plD}},
		"a playlist with missing and repeated recordings": statewire.Playlist{PlaylistSummary: night,
			Slots: []statewire.Slot{slot(s1, keyA), slot(s2, keyX), slot(s3, keyB), slot(s4, keyX)}},
		"an edit made against both bases": op(op13, homeID, statewire.ScopePlaylists, 4, intentOf(t, playlistIntent(statewire.ActionEditPlaylist,
			plP, "", evidence(15, t5), slot(s1, keyL), slot(s3, keyB))), playlistBases(15, 3), slot(s1, keyA), slot(s3, keyB)),
		"the edit is committed": committed(op13, 16, 80),
		"an edit that loses to it": op(op14, hostedID, statewire.ScopePlaylists, 4, intentOf(t, playlistIntent(statewire.ActionEditPlaylist,
			plP, "", evidence(14, t4), lost...)), playlistBases(14, 3), lost...),
		"the losing edit's conflict copy": statewire.Playlist{PlaylistSummary: copyOf, Slots: lost, ConflictOf: plP},
		"a deleted playlist keeps its slots": statewire.Playlist{PlaylistSummary: statewire.PlaylistSummary{ID: plD, Name: "Late",
			ContentRevision: 4, LifecycleRevision: 2}, Slots: []statewire.Slot{slot(s5, keyB)}, Deleted: true},
		"an explicit restore": op(op15, homeID, statewire.ScopePlaylists, 4, intentOf(t, playlistIntent(statewire.ActionRestorePlaylist,
			plD, "", evidence(27, t6))), statewire.Bases{BaseLifecycleRevision: i64(2)}),
		"the restore is committed": committed(op15, 3, 81),
	})
}

// TestAPlaylistsETagNamesItsCategoryGenerationAndRevisions: the summaries'
// ETag is the playlists category's generation and the list's revision, a
// playlist's the generation and its content and lifecycle revisions, each
// quoted and joined by dots.
func TestAPlaylistsETagNamesItsCategoryGenerationAndRevisions(t *testing.T) {
	var file struct {
		CategoryGeneration int64 `json:"categoryGeneration"`
	}
	if err := json.Unmarshal(readGolden(t, "playlists.json"), &file); err != nil || file.CategoryGeneration == 0 {
		t.Fatalf("playlists.json names no category generation: %v", err)
	}
	checked := 0
	for _, c := range loadCases(t, "playlists.json") {
		var want string
		switch c.Type {
		case "Playlists":
			var p statewire.Playlists
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			want = fmt.Sprintf(`"%d.%d"`, file.CategoryGeneration, p.Revision)
		case "Playlist":
			var p statewire.Playlist
			if err := json.Unmarshal(c.JSON, &p); err != nil {
				t.Fatal(err)
			}
			want = fmt.Sprintf(`"%d.%d.%d"`, file.CategoryGeneration, p.ContentRevision, p.LifecycleRevision)
		default:
			continue
		}
		if c.Headers["ETag"] != want {
			t.Errorf("%s: ETag %s, want %s", c.Name, c.Headers["ETag"], want)
		}
		checked++
	}
	if checked != 4 {
		t.Fatalf("checked %d ETags, want the golden's 4", checked)
	}
}

// TestALosingEditIsKeptAsItsConflictCopy: the edit whose bases were behind
// the committed one is not lost: its copy takes the losing operation's ID,
// names the playlist it lost on, holds the edit's candidates in order
// under the playlist's name at the first revisions, and the summaries list
// it beside the playlist.
func TestALosingEditIsKeptAsItsConflictCopy(t *testing.T) {
	var loser statewire.Operation
	var summaries statewire.Playlists
	var copies []statewire.Playlist
	for _, c := range loadCases(t, "playlists.json") {
		switch c.Name {
		case "an edit that loses to it":
			if err := json.Unmarshal(c.JSON, &loser); err != nil {
				t.Fatal(err)
			}
		case "the summaries":
			if err := json.Unmarshal(c.JSON, &summaries); err != nil {
				t.Fatal(err)
			}
		}
		var p statewire.Playlist
		if c.Type == "Playlist" && json.Unmarshal(c.JSON, &p) == nil && p.ConflictOf != "" {
			copies = append(copies, p)
		}
	}
	if loser.Candidates == nil {
		t.Fatal("the losing edit carries no candidates")
	}
	want := statewire.Playlist{PlaylistSummary: statewire.PlaylistSummary{ID: loser.OperationID, Name: "Night drive",
		ContentRevision: 1, LifecycleRevision: 1}, Slots: loser.Candidates.Slots, ConflictOf: plP}
	if len(copies) != 1 || !reflect.DeepEqual(copies[0], want) {
		t.Errorf("conflict copies %+v, want %+v", copies, want)
	}
	if !slices.Contains(summaries.Playlists, want.PlaylistSummary) {
		t.Errorf("the summaries %+v do not list the copy", summaries.Playlists)
	}
}

// linkedRoots are the shapes a state or linked client reads or sends; the
// ordinary history upload and the sender's shapes are a device's own, and
// the publication contract is the hosted bridge's internal one.
var linkedRoots = []any{
	statewire.Membership{}, statewire.Inventory{}, statewire.Mappings{}, statewire.Favorites{},
	statewire.Playlists{}, statewire.Playlist{}, statewire.Operation{}, statewire.Intent{}, statewire.Receipt{},
	statewire.Stale[statewire.Favorites]{}, statewire.Stale[statewire.Playlist]{}, statewire.ChangesPage{},
	statewire.HistoryPage{}, statewire.StateHistoryBatch{}, statewire.BatchAnswer{},
}

// linkedKeys are every JSON key those shapes may carry, no more.
const linkedKeys = `accepted action actedAt album albumArtist albums albumTombstones aliasOf artist authority
bases baseContentRevision baseLifecycleRevision baseRevision bytes candidates categories categoryGeneration
changes conflictOf conflicts consentedAt contentRevision copies count deleted deletedIds dependsOn disposition
dropped durationUsed enrolled epoch error events evidence exhausted favoritedAt from generation generations
highWater history historyEventId historyGeneration id index intent key keys kind lifecycleRevision link
linkGeneration linkId mapping mappingGeneration mappings memberId message metadata name nextCursor operation
operationId origin outcome override playlistId playlists range reason recordingKey removalRevision removedAt
results revision role routing scope sequence server slotId slots startedAt state tenantIncarnation title to
tombstones tracks version year`

// jsonKeys walks a type's JSON keys, through embedded structs, pointers,
// slices and the structs they hold.
func jsonKeys(t reflect.Type, into map[string]bool) {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice:
		jsonKeys(t.Elem(), into)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.Anonymous || name != "" {
				into[name] = true
			}
			jsonKeys(f.Type, into)
		}
	}
}

// TestLinkedDataCarriesOnlyItsAllowlistedKeys: what crosses a link is the
// allowlist's keys, recursively, and none names a path, a file, a
// fingerprint or hash, hardware, a device or a credential: a new key is a
// change to this list, made where a review reads it.
func TestLinkedDataCarriesOnlyItsAllowlistedKeys(t *testing.T) {
	got := map[string]bool{}
	for _, root := range linkedRoots {
		jsonKeys(reflect.TypeOf(root), got)
	}
	want := strings.Fields(linkedKeys)
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
		t.Errorf("the linked shapes carry\n %v\nthe allowlist is\n %v", keys, want)
	}
	for _, k := range want {
		lower := strings.ToLower(k)
		for _, word := range []string{"path", "file", "finger", "hash", "hardware", "serial", "usb", "device", "token", "bearer", "credential", "secret", "password", "host"} {
			if strings.Contains(lower, word) {
				t.Errorf("the allowlist's %q names %s", k, word)
			}
		}
	}
}
