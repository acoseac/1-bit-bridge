package statewire_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
		"a protected write without the current routing generation": envelope{statewire.CodeBackupRoutingStale, keepTheWork},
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
		"an operation": op(op1, hostedID, statewire.ScopeFavorites, big1,
			intentOf(t, trackIntent(statewire.ActionFavorite, keyA, evidence(big1, t1))), baseRevision(big1)),
		"its ID resent with equivalent but other intent bytes": op(op1, hostedID, statewire.ScopeFavorites, big1, alt, baseRevision(big1)),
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

// The instruction a refused protected write carries, the one this contract
// replaces and its correction: the first has a client read the status and
// send the write again, the generation it read in its header.
const (
	resendTheWrite = "X-Backup-Routing-Generation is missing, malformed, repeated or not current; read /v1/backup/sender and resend"
	keepTheWork    = "X-Backup-Routing-Generation is missing, malformed, repeated or not current; keep the work, " +
		"rerun qualification at /v1/backup/sender and write it again only where its choice is still enabled"
)

// protectedWrite is a protected write as its client keeps it: the choice it
// belongs to, the routing generation its header names, and its body.
type protectedWrite struct {
	choice statewire.Choice
	header int64
	body   string
}

// writeAgain is what a client sends, following instruction, once its kept
// writes were refused: the replaced instruction has it send every write
// again, the generation the status names in its header; its correction has
// it keep the work as it is, rerun its qualification (its accepted choices
// sent again unchanged where they are not bound at the current generation,
// which needs no new consent), and write again, at the current generation,
// only what the choices bound there enable.
func writeAgain(t *testing.T, b *senderBridge, instruction string, accepted statewire.SenderChoices, kept []protectedWrite) []protectedWrite {
	t.Helper()
	var out []protectedWrite
	switch instruction {
	case resendTheWrite:
		for _, w := range kept {
			w.header = b.gen
			out = append(out, w)
		}
	case keepTheWork:
		if _, choices := b.status("A"); choices == nil {
			if _, ok := b.choose("A", statewire.SenderChoice{RoutingGeneration: b.gen, Choices: accepted}); !ok {
				t.Fatal("the unchanged choices were refused at the current generation")
			}
		}
		_, choices := b.status("A")
		for _, w := range kept {
			if choices != nil && enabled(*choices, w.choice) {
				w.header = b.gen
				out = append(out, w)
			}
		}
	default:
		t.Fatalf("the refusal's instruction is neither the one this contract replaces nor its correction: %q", instruction)
	}
	return out
}

// TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands: a
// sender captures a favorites write and a history upload while both its
// choices are enabled, and both, sent with the generation they were
// captured at, are refused once routing moved: by a later choice of the
// sender's that disables history, or by another sender's first choices.
// Following the refusal's instruction (errors.json's), the client keeps the
// work as it is, reruns its qualification and writes again, each body as it
// was captured, only what its choices bound at the current generation
// enable: after the disable the favorites write alone, the history upload
// never sent; after the other sender's choices both, once its unchanged
// choices are bound again; and every write it sends is admitted. The
// instruction this contract replaces sends the withdrawn upload, and sends
// both writes before the sender's choices are bound again.
func TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands(t *testing.T) {
	var instruction string
	for _, c := range loadCases(t, "errors.json") {
		if c.Name == "a protected write without the current routing generation" {
			var env envelope
			if err := json.Unmarshal(c.JSON, &env); err != nil {
				t.Fatal(err)
			}
			instruction = env.Message
		}
	}
	both, favoritesAlone := senderChoices(true, false, true), senderChoices(true, false, false)
	for _, tc := range []struct {
		name     string
		mover    string
		moved    statewire.SenderChoices
		accepted statewire.SenderChoices
		want     []statewire.Choice
	}{
		{"a later choice of the sender's disables history", "A", favoritesAlone, favoritesAlone, []statewire.Choice{statewire.ChoiceFavorites}},
		{"another sender's first choices move the generation", "B", senderChoices(false, true, false), both,
			[]statewire.Choice{statewire.ChoiceFavorites, statewire.ChoiceHistory}},
	} {
		run := func(t *testing.T, instruction string) []string {
			b := &senderBridge{gen: big1, supported: allChoices, bound: map[string]binding{}}
			if _, ok := b.choose("A", statewire.SenderChoice{RoutingGeneration: big1, Choices: both}); !ok {
				t.Fatal("the first choices were refused")
			}
			captured := []protectedWrite{{statewire.ChoiceFavorites, b.gen, "the favorites document as captured"},
				{statewire.ChoiceHistory, b.gen, "the history events as captured"}}
			if _, ok := b.choose(tc.mover, statewire.SenderChoice{RoutingGeneration: b.gen, Choices: tc.moved}); !ok {
				t.Fatal("the choices that move routing were refused")
			}
			for _, w := range captured {
				if b.admits("A", w.header, w.choice) {
					t.Fatalf("the %s write captured at %d is admitted once routing moved", w.choice, w.header)
				}
			}
			var problems []string
			var written []statewire.Choice
			for _, w := range writeAgain(t, b, instruction, tc.accepted, captured) {
				written = append(written, w.choice)
				if !b.admits("A", w.header, w.choice) {
					problems = append(problems, fmt.Sprintf("its %s write at %d is not admitted", w.choice, w.header))
				}
				if i := slices.IndexFunc(captured, func(c protectedWrite) bool { return c.choice == w.choice }); captured[i].body != w.body {
					problems = append(problems, fmt.Sprintf("its %s write's body changed", w.choice))
				}
			}
			if !slices.Equal(written, tc.want) {
				problems = append(problems, fmt.Sprintf("it wrote %v again, want %v", written, tc.want))
			}
			return problems
		}
		t.Run(tc.name, func(t *testing.T) {
			if problems := run(t, instruction); len(problems) != 0 {
				t.Errorf("following the refusal's instruction %q: %s", instruction, strings.Join(problems, "; "))
			}
			t.Run("the instruction this contract replaces", func(t *testing.T) {
				if problems := run(t, resendTheWrite); len(problems) == 0 {
					t.Error("the replaced instruction writes what its correction writes, so it shows nothing")
				}
			})
		})
	}
}
