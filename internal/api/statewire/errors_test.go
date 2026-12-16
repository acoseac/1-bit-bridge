package statewire_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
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

// The instructions a refused protected write has carried, the two this
// contract replaces and its correction: the first has a client read the
// status and send the write again, the generation it read in its header;
// the second has it rerun its qualification, sending the choices last
// accepted for it where its status shows none, and write again only where
// its choice is enabled; the third adds that it sends nothing without the
// user's fresh consent where it cannot know which set was accepted for it
// last, or a choice of its was refused.
const (
	resendTheWrite    = "X-Backup-Routing-Generation is missing, malformed, repeated or not current; read /v1/backup/sender and resend"
	writeWhereEnabled = "X-Backup-Routing-Generation is missing, malformed, repeated or not current; keep the work, " +
		"rerun qualification at /v1/backup/sender and write it again only where its choice is still enabled"
	keepTheWork = "X-Backup-Routing-Generation is missing, malformed, repeated or not current; keep the work, " +
		"rerun qualification at /v1/backup/sender and write it again only where its choice is still enabled; " +
		"obtain the user's fresh consent before sending anything where acceptance is uncertain or a choice was refused"
)

// goldenMessage is the message of the envelope a golden's case names.
func goldenMessage(t *testing.T, file, name string) string {
	t.Helper()
	for _, c := range loadCases(t, file) {
		if c.Name == name {
			var env envelope
			if err := json.Unmarshal(c.JSON, &env); err != nil {
				t.Fatal(err)
			}
			return env.Message
		}
	}
	t.Fatalf("%s holds no case %q", file, name)
	return ""
}

// protectedWrite is a protected write as its client keeps it: the choice it
// belongs to, the routing generation its header names, its body, and
// whether the user has withdrawn its choice since it was captured.
type protectedWrite struct {
	choice    statewire.Choice
	header    int64
	body      string
	withdrawn bool
}

// writer is a sender as its client knows itself, apart from the bridge: the
// choices the last answer it received accepted, whether a submission of its
// own since is unanswered or was refused, the writes it keeps, and each
// submission and write it sends, counted as it sends it, before the bridge
// answers.
type writer struct {
	name       string
	acked      statewire.SenderChoices
	unanswered bool
	refused    bool
	kept       []protectedWrite
	posts      []statewire.SenderChoice
	writes     []protectedWrite
}

// fresh is a copy of w with its own kept writes and nothing sent yet, so what
// a recovery sends is counted alone.
func (w writer) fresh() *writer {
	w.kept, w.posts, w.writes = slices.Clone(w.kept), nil, nil
	return &w
}

// submit sends choices at generation at.
func (w *writer) submit(b *senderBridge, at int64, choices statewire.SenderChoices) (statewire.SenderChoice, bool) {
	req := statewire.SenderChoice{RoutingGeneration: at, Choices: choices}
	w.posts = append(w.posts, req)
	return b.choose(w.name, req)
}

// choose sends choices at the bridge's current generation, the one a status
// read answers, and takes the answer, which must accept them.
func (w *writer) choose(t *testing.T, b *senderBridge, choices statewire.SenderChoices) {
	t.Helper()
	answer, ok := w.submit(b, b.gen, choices)
	if !ok {
		t.Fatalf("%s's choices %+v were refused at the current generation", w.name, choices)
	}
	w.acked, w.unanswered, w.refused = answer.Choices, false, false
}

// send sends a protected write.
func (w *writer) send(b *senderBridge, pw protectedWrite) bool {
	w.writes = append(w.writes, pw)
	return b.admits(w.name, pw.header, pw.choice)
}

// withdraw is the user's withdrawal of a choice: each write kept of it is
// withdrawn.
func (w *writer) withdraw(choice statewire.Choice) {
	for i := range w.kept {
		if w.kept[i].choice == choice {
			w.kept[i].withdrawn = true
		}
	}
}

// recoverFrom is what w sends once its kept writes were refused, following
// instruction, consent the set its user consented to afresh at the
// generation it read, or nil. It reads its status, never the bridge's
// binding. The first instruction this contract replaces sends every kept
// write again, the generation read in its header; the second, where the
// status shows no choices, sends the set last answered accepted, unasked,
// and then writes again what the choices bound enable. The correction sends
// that set unasked only where w knows it was accepted last, with no
// submission of its own unanswered or refused since; otherwise, while the
// status shows no choices or after a refused choice, it sends nothing at all
// without consent; and it never sends work whose choice was withdrawn.
func (w *writer) recoverFrom(t *testing.T, b *senderBridge, instruction string, consent *statewire.SenderChoices) {
	t.Helper()
	_, choices := b.status(w.name)
	switch instruction {
	case resendTheWrite:
		for _, pw := range w.kept {
			pw.header = b.gen
			w.send(b, pw)
		}
		return
	case writeWhereEnabled:
		if choices == nil {
			w.choose(t, b, w.acked)
		}
	case keepTheWork:
		switch {
		case consent != nil:
			w.choose(t, b, *consent)
		case w.refused:
			return
		case choices != nil:
		case !w.unanswered:
			w.choose(t, b, w.acked)
		default:
			return
		}
	default:
		t.Fatalf("the refusal's instruction is none this contract states or replaces: %q", instruction)
	}
	_, choices = b.status(w.name)
	for _, pw := range w.kept {
		if choices != nil && enabled(*choices, pw.choice) && (instruction == writeWhereEnabled || !pw.withdrawn) {
			pw.header = b.gen
			w.send(b, pw)
		}
	}
}

// sentText says what w sent, for a failure: each submission's choices and
// generation, and each write's choice, header and body.
func (w *writer) sentText() string {
	var posts, writes []string
	for _, p := range w.posts {
		posts = append(posts, fmt.Sprintf("%s at %d", choicesText(p.Choices), p.RoutingGeneration))
	}
	for _, pw := range w.writes {
		writes = append(writes, fmt.Sprintf("%s at %d (%s)", pw.choice, pw.header, pw.body))
	}
	return fmt.Sprintf("%d submissions %v and %d writes %v", len(posts), posts, len(writes), writes)
}

// choicesText names the choices a set holds true.
func choicesText(c statewire.SenderChoices) string {
	var on []string
	for _, choice := range allChoices {
		if enabled(c, choice) {
			on = append(on, string(choice))
		}
	}
	return "{" + strings.Join(on, ", ") + "}"
}

// bridgeText says where a bridge's routing stands and A's binding, for a
// failure.
func bridgeText(b *senderBridge) string {
	return fmt.Sprintf("the bridge is at %d, A's choices %s bound at %d", b.gen, choicesText(b.bound["A"].choices), b.bound["A"].at)
}

// sameSenders says whether two bridges hold the same routing generation and
// the same bindings.
func sameSenders(a, b *senderBridge) bool {
	return a.gen == b.gen && reflect.DeepEqual(a.bound, b.bound)
}

// TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands: a
// sender captures a favorites write and a history upload while both its
// choices are enabled, and both, sent with the generation they were
// captured at, are refused once routing moved: by a later choice of the
// sender's that disables history, its answer received, or by another
// sender's first choices. Either way the sender knows the set accepted for
// it last, with no submission of its own unanswered or refused since.
// Following the refusal's instruction (errors.json's), the client keeps the
// work as it is, reruns its qualification and writes again, each body as it
// was captured, only what its choices bound at the current generation
// enable: after the disable the favorites write alone, the history upload
// never sent; after the other sender's choices both, once its unchanged
// choices are bound again without advancing the generation; and every write
// it sends is admitted. The first instruction this contract replaces sends
// the withdrawn upload, and sends both writes before the sender's choices
// are bound again.
func TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands(t *testing.T) {
	instruction := goldenMessage(t, "errors.json", "a protected write without the current routing generation")
	both, favoritesAlone := senderChoices(true, false, true), senderChoices(true, false, false)
	for _, tc := range []struct {
		name  string
		mover string
		moved statewire.SenderChoices
		want  []statewire.Choice
	}{
		{"a later choice of the sender's disables history", "A", favoritesAlone, []statewire.Choice{statewire.ChoiceFavorites}},
		{"another sender's first choices move the generation", "B", senderChoices(false, true, false),
			[]statewire.Choice{statewire.ChoiceFavorites, statewire.ChoiceHistory}},
	} {
		run := func(t *testing.T, instruction string) []string {
			b := &senderBridge{gen: big1, supported: allChoices, bound: map[string]binding{}}
			a := &writer{name: "A"}
			a.choose(t, b, both)
			a.kept = []protectedWrite{{choice: statewire.ChoiceFavorites, header: b.gen, body: "the favorites document as captured"},
				{choice: statewire.ChoiceHistory, header: b.gen, body: "the history events as captured"}}
			if tc.mover == "A" {
				a.withdraw(statewire.ChoiceHistory)
				a.choose(t, b, tc.moved)
			} else {
				(&writer{name: tc.mover}).choose(t, b, tc.moved)
			}
			for _, w := range a.kept {
				if b.admits("A", w.header, w.choice) {
					t.Fatalf("the %s write captured at %d is admitted once routing moved", w.choice, w.header)
				}
			}
			moved := b.gen
			a = a.fresh()
			a.recoverFrom(t, b, instruction, nil)
			var problems []string
			var written []statewire.Choice
			for _, w := range a.writes {
				written = append(written, w.choice)
				if !b.admits("A", w.header, w.choice) {
					problems = append(problems, fmt.Sprintf("its %s write at %d is not admitted", w.choice, w.header))
				}
				if i := slices.IndexFunc(a.kept, func(c protectedWrite) bool { return c.choice == w.choice }); a.kept[i].body != w.body {
					problems = append(problems, fmt.Sprintf("its %s write's body changed", w.choice))
				}
			}
			if !slices.Equal(written, tc.want) {
				problems = append(problems, fmt.Sprintf("it wrote %v again, want %v", written, tc.want))
			}
			if b.gen != moved {
				problems = append(problems, fmt.Sprintf("its qualification moved the generation from %d to %d", moved, b.gen))
			}
			return problems
		}
		t.Run(tc.name, func(t *testing.T) {
			if problems := run(t, instruction); len(problems) != 0 {
				t.Errorf("following the refusal's instruction %q: %s", instruction, strings.Join(problems, "; "))
			}
			t.Run("the first instruction this contract replaces", func(t *testing.T) {
				if problems := run(t, resendTheWrite); len(problems) == 0 {
					t.Error("the replaced instruction writes what its correction writes, so it shows nothing")
				}
			})
		})
	}
}

// TestAWriterUnsureWhichChoicesWereAcceptedSendsNothingWithoutFreshConsent:
// a writer enables history and captures an upload; its user withdraws
// history, and the bridge accepts the withdrawal, but its answer is lost;
// another sender's first choices then move routing. The upload, sent with
// the header it was captured under, is refused and changes nothing, and the
// writer reads its status qualified without choices, as sender.json's first
// sender does at that generation. It cannot know which set the bridge
// accepted last: the set it was last answered enables history, the bridge's
// binding does not. Following the refusal's instruction (errors.json's), it
// sends no submission and no write, counted as it would send them, and the
// routing generation, both bindings and its kept work stay as they were,
// its binding's history false; with its user's fresh consent to the set
// without history, that set is bound at the generation it read without
// advancing it, and the upload stays unsent. The instruction this contract
// replaces sends the set last answered, unasked, which enables history
// again, and then the withdrawn upload.
func TestAWriterUnsureWhichChoicesWereAcceptedSendsNothingWithoutFreshConsent(t *testing.T) {
	instruction := goldenMessage(t, "errors.json", "a protected write without the current routing generation")
	mixed, favorites := senderChoices(true, false, true), senderChoices(true, false, false)
	b := &senderBridge{gen: big2, supported: allChoices, bound: map[string]binding{}}
	a := &writer{name: "A"}
	a.choose(t, b, mixed)
	a.kept = []protectedWrite{{choice: statewire.ChoiceHistory, header: b.gen, body: "the history events as captured"}}
	a.withdraw(statewire.ChoiceHistory)
	if _, ok := a.submit(b, b.gen, favorites); !ok {
		t.Fatal("the withdrawal was refused")
	}
	a.unanswered = true
	(&writer{name: "B"}).choose(t, b, senderChoices(false, true, false))
	moved, kept := b.clone(), slices.Clone(a.kept)
	if a.send(b, a.kept[0]) || !sameSenders(b, moved) {
		t.Fatal("the upload sent with the header it was captured under was admitted, or changed the bridge")
	}
	var golden statewire.SenderStatus
	for _, c := range loadCases(t, "sender.json") {
		if c.Name == "the first sender's choices are not bound at the new generation" {
			if err := json.Unmarshal(c.JSON, &golden); err != nil {
				t.Fatal(err)
			}
		}
	}
	if status, choices := b.status("A"); status != golden.Status || choices != nil || golden.Choices != nil ||
		b.gen != golden.RoutingGeneration || b.gen != big5 {
		t.Fatalf("the writer reads %s at %d, choices %+v; sender.json's first sender reads %+v", status, b.gen, choices, golden)
	}
	following := func(t *testing.T, instruction string, consent *statewire.SenderChoices) (*writer, *senderBridge) {
		w, b := a.fresh(), moved.clone()
		w.recoverFrom(t, b, instruction, consent)
		return w, b
	}
	if w, b := following(t, instruction, nil); len(w.posts) != 0 || len(w.writes) != 0 || !sameSenders(b, moved) ||
		enabled(b.bound["A"].choices, statewire.ChoiceHistory) || !reflect.DeepEqual(w.kept, kept) {
		t.Errorf("following the refusal's instruction %q, it sent %s; %s", instruction, w.sentText(), bridgeText(b))
	}
	t.Run("the instruction this contract replaces enables history again and sends the upload", func(t *testing.T) {
		w, b := following(t, writeWhereEnabled, nil)
		if len(w.posts) != 1 || !reflect.DeepEqual(w.posts[0].Choices, mixed) || len(w.writes) != 1 ||
			w.writes[0].body != kept[0].body || !b.admits("A", w.writes[0].header, statewire.ChoiceHistory) {
			t.Errorf("the replaced instruction sent %s, so it shows nothing; %s", w.sentText(), bridgeText(b))
		}
	})
	t.Run("with the user's fresh consent the set without history is bound where it was read", func(t *testing.T) {
		w, b := following(t, instruction, &favorites)
		want := statewire.SenderChoice{RoutingGeneration: moved.gen, Choices: favorites}
		if len(w.posts) != 1 || !reflect.DeepEqual(w.posts[0], want) || b.gen != moved.gen ||
			!reflect.DeepEqual(b.bound["A"], binding{at: moved.gen, choices: favorites}) || len(w.writes) != 0 {
			t.Errorf("with consent it sent %s; %s", w.sentText(), bridgeText(b))
		}
	})
}

// TestARefusedWithdrawalHoldsEverySubmissionAndUploadUntilFreshConsent: a
// writer enables history and captures an upload, and its user withdraws
// history; another sender's first choices move routing before the
// withdrawal arrives, so the withdrawal is refused and changes nothing, as
// does the upload sent with the header it was captured under. The writer
// knows the set accepted for it last still enables history, and reads its
// status qualified without choices. Following the two refusals'
// instructions (sender.json's and errors.json's), it discards the refused
// submission, keeps the withdrawal, and sends no submission and no write,
// counted as it would send them, the routing generation, both bindings and
// its kept work as they were; with its user's fresh consent to enable
// history at the generation it read, its unchanged set is bound there
// without advancing it, and of the upload and an event captured after the
// consent, the event alone is sent. The instructions this contract replaces
// send the set last accepted, unasked, and then the withdrawn upload.
func TestARefusedWithdrawalHoldsEverySubmissionAndUploadUntilFreshConsent(t *testing.T) {
	writeRefused := goldenMessage(t, "errors.json", "a protected write without the current routing generation")
	choiceRefused := goldenMessage(t, "sender.json", "the older submission is refused")
	mixed, favorites := senderChoices(true, false, true), senderChoices(true, false, false)
	b := &senderBridge{gen: big2, supported: allChoices, bound: map[string]binding{}}
	a := &writer{name: "A"}
	a.choose(t, b, mixed)
	captured := b.gen
	a.kept = []protectedWrite{{choice: statewire.ChoiceHistory, header: captured, body: "the history events as captured"}}
	a.withdraw(statewire.ChoiceHistory)
	(&writer{name: "B"}).choose(t, b, senderChoices(false, true, false))
	moved, kept := b.clone(), slices.Clone(a.kept)
	withdrawal, ok := a.submit(b, captured, favorites)
	if ok || withdrawal != (statewire.SenderChoice{}) || !sameSenders(b, moved) {
		t.Fatal("the withdrawal sent at the generation it was made at was accepted, or changed the bridge")
	}
	a.refused = true
	if a.send(b, a.kept[0]) || !sameSenders(b, moved) {
		t.Fatal("the upload sent with the header it was captured under was admitted, or changed the bridge")
	}
	if status, choices := b.status("A"); status != statewire.SenderQualified || choices != nil || !enabled(a.acked, statewire.ChoiceHistory) {
		t.Fatalf("the writer reads %s, choices %+v, and was last answered %+v", status, choices, a.acked)
	}
	following := func(t *testing.T, choiceInstruction, writeInstruction string, consent *statewire.SenderChoices) (*writer, *senderBridge) {
		w, b := a.fresh(), moved.clone()
		if resendsTheChoices(t, choiceInstruction) {
			w.submit(b, b.gen, favorites)
		}
		w.recoverFrom(t, b, writeInstruction, consent)
		return w, b
	}
	if w, b := following(t, choiceRefused, writeRefused, nil); len(w.posts) != 0 || len(w.writes) != 0 || !sameSenders(b, moved) ||
		!reflect.DeepEqual(w.kept, kept) {
		t.Errorf("following the refusals' instructions %q and %q, it sent %s; %s", choiceRefused, writeRefused, w.sentText(), bridgeText(b))
	}
	t.Run("the instructions this contract replaces send the set last accepted and the withdrawn upload", func(t *testing.T) {
		w, b := following(t, sendAChangeWithConsent, writeWhereEnabled, nil)
		if len(w.posts) != 1 || !reflect.DeepEqual(w.posts[0].Choices, mixed) || len(w.writes) != 1 ||
			w.writes[0].body != kept[0].body || !b.admits("A", w.writes[0].header, statewire.ChoiceHistory) {
			t.Errorf("the replaced instructions sent %s, so they show nothing; %s", w.sentText(), bridgeText(b))
		}
	})
	t.Run("with the user's fresh consent only an event captured after it is sent", func(t *testing.T) {
		w, b := following(t, choiceRefused, writeRefused, &mixed)
		want := statewire.SenderChoice{RoutingGeneration: moved.gen, Choices: mixed}
		if len(w.posts) != 1 || !reflect.DeepEqual(w.posts[0], want) || b.gen != moved.gen ||
			!reflect.DeepEqual(b.bound["A"], binding{at: moved.gen, choices: mixed}) {
			t.Fatalf("with consent it sent %s; %s", w.sentText(), bridgeText(b))
		}
		event := protectedWrite{choice: statewire.ChoiceHistory, header: b.gen, body: "an event captured after the consent"}
		if !w.send(b, event) {
			t.Errorf("the event captured after the consent is refused")
		}
		if len(w.writes) != 1 || w.writes[0] != event {
			t.Errorf("it sent %s; want the event captured after the consent alone", w.sentText())
		}
	})
}
