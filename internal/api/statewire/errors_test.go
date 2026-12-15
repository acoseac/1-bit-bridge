package statewire_test

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
)

// TestTheErrorsGoldenIsItsTypes: errors.json's cases, both ways; the
// resent intent's bytes are written here as the client sent them.
func TestTheErrorsGoldenIsItsTypes(t *testing.T) {
	alt := base64.RawURLEncoding.EncodeToString([]byte(`{"evidence":{"actedAt":1765800000123456001,"revision":9007199254740993},` +
		`"keys":{"recordingKey":"1b3d5f7a-9c1e-4a3b-8d5f-7a9c1e3b5d7f"},"action":"favorite"}`))
	checkGolden(t, "errors.json", map[string]any{
		"a pending bearer asks for anything else": envelope{statewire.CodeSenderQualificationRequired,
			"this token must qualify as a sender first: read and answer /v1/backup/sender"},
		"a protected write without the current routing generation": envelope{statewire.CodeBackupRoutingStale,
			"X-Backup-Routing-Generation is missing, malformed, repeated or not current; read /v1/backup/sender and resend"},
		"a favorite against a stale base": statewire.Stale[statewire.Favorites]{Error: "stale",
			Message: "baseRevision is not the favorites' current revision; merge server and resend",
			Server: statewire.Favorites{Revision: big2, Tracks: []statewire.FavoriteTrack{{RecordingKey: keyA, FavoritedAt: t1}},
				Albums: []statewire.FavoriteAlbum{{AlbumKey: spaces, FavoritedAt: t1}}, Tombstones: []statewire.TrackRemoval{},
				AlbumTombstones: []statewire.AlbumRemoval{}}},
		"a playlist edit against a stale base": statewire.Stale[statewire.Playlist]{Error: "stale",
			Message: "the bases are not the playlist's current revisions; merge server and resend",
			Server: statewire.Playlist{PlaylistSummary: statewire.PlaylistSummary{ID: plP, Name: "Night drive", ContentRevision: 16,
				LifecycleRevision: 3}, Slots: []statewire.Slot{slot(s1, keyA), slot(s3, keyB)}}},
		"the malformed operation is a bad request": envelope{"bad_request", "intent must be the unpadded base64url of one JSON object"},
		"a request past its limit":                 envelope{statewire.CodeRequestTooLarge, "an identified batch holds at most 200 events and 4 MiB"},
		"an operation": op(op1, hostedID, statewire.ScopeFavorites,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyA, evidence(big1, t1))), baseRevision(big1)),
		"its ID resent with equivalent but other intent bytes": op(op1, hostedID, statewire.ScopeFavorites, alt, baseRevision(big1)),
		"other intent bytes under the same ID are refused": envelope{statewire.CodeOperationIDConflict,
			"this operationId was sent before with other intent bytes"},
		"a cursor, batch or operation whose generation is gone": envelope{statewire.CodeStateReset,
			"the link's state was reset: read membership and start again"},
	})
}

// routingGenerationAdmits is the rule PROTOCOL.md states for
// X-Backup-Routing-Generation on a protected write: exactly one header
// line, whose whole value is the current routing generation in decimal,
// with no sign, space, leading zero, fraction or exponent.
func routingGenerationAdmits(lines []string, current int64) bool {
	return len(lines) == 1 && lines[0] == strconv.FormatInt(current, 10)
}

// TestTheRoutingHeaderIsOneLineNamingTheCurrentGeneration: errors.json's
// header values are admitted or refused as its lists say, and the refused
// ones include values a lenient integer parser reads as the current
// generation, so the rule pins the value's form and not a parse of it.
func TestTheRoutingHeaderIsOneLineNamingTheCurrentGeneration(t *testing.T) {
	var f struct {
		RoutingHeaders struct {
			Current  int64      `json:"current"`
			Accepted [][]string `json:"accepted"`
			Refused  [][]string `json:"refused"`
		} `json:"routingHeaders"`
	}
	if err := json.Unmarshal(readGolden(t, "errors.json"), &f); err != nil {
		t.Fatal(err)
	}
	h := f.RoutingHeaders
	if h.Current != big3 || len(h.Accepted) != 1 || len(h.Refused) != 13 {
		t.Fatalf("errors.json's header lists: %+v", h)
	}
	for _, lines := range h.Accepted {
		if !routingGenerationAdmits(lines, h.Current) {
			t.Errorf("%q is refused", lines)
		}
	}
	lenient := 0
	for _, lines := range h.Refused {
		if routingGenerationAdmits(lines, h.Current) {
			t.Errorf("%q is admitted", lines)
		}
		if len(lines) == 1 {
			if v, err := strconv.ParseInt(lines[0], 10, 64); err == nil && v == h.Current {
				lenient++
			}
		}
	}
	if lenient < 2 {
		t.Errorf("only %d refused values parse as the current generation", lenient)
	}
}
