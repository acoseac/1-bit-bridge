package api

import (
	"slices"
	"strings"
	"testing"
)

// The tests in this file hold PROTOCOL.md's shared listening state section to
// rows and sentences written here as literals, apart from statewire's
// declarations and goldens, so each says what the section must state whatever
// the types and the fixtures say.

// sectionLine is the one line of lines that begins with lead, failing the test
// where none or several do.
func sectionLine(t *testing.T, lines []string, lead string) string {
	t.Helper()
	var found []string
	for _, l := range lines {
		if strings.HasPrefix(l, lead) {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d lines begin %q, want one", len(found), lead)
	}
	return found[0]
}

// requireSays fails the test for each of says that line does not hold, and
// for each of gone that it holds still.
func requireSays(t *testing.T, what, line string, says, gone []string) {
	t.Helper()
	for _, s := range says {
		if !strings.Contains(line, s) {
			t.Errorf("%s does not say %q", what, s)
		}
	}
	for _, s := range gone {
		if strings.Contains(line, s) {
			t.Errorf("%s still says %q", what, s)
		}
	}
}

// requireRows fails the test for each of rows that is not exactly one line of
// lines, whole.
func requireRows(t *testing.T, lines []string, rows ...string) {
	t.Helper()
	for _, r := range rows {
		n := 0
		for _, l := range lines {
			if l == r {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d lines are the row %q, want one", n, r)
		}
	}
}

// TestTheSectionStatesASendersAcceptedChoicesAndItsRecovery: the section
// says that the status read carries the set of choices accepted for this
// bearer on this device only while that set is bound at the current routing
// generation, never an earlier one; that a first choice or a change advances
// the generation while the same choices reconfirmed or resent do not; that
// a writer whose choices are not bound there stays qualified, reads no choices
// and has no protected write admitted; and the two recoveries: a stale
// submission discarded, a change or a reconfirmation sent only with the user's
// fresh consent, and a refused protected write never resent with its header
// replaced but written anew only where its choice stands, its capture stamps
// as they were.
func TestTheSectionStatesASendersAcceptedChoicesAndItsRecovery(t *testing.T) {
	_, lines := sharedStateSpec(t)
	requireRows(t, lines, "| `SenderStatus` | `status` string, `supported` [string], `routingGeneration` integer | "+
		"`choices` SenderChoices, `dispositions` DispositionPage |")
	requireSays(t, "the sender qualification paragraph", sectionLine(t, lines, "**Sender qualification.**"), []string{
		"`GET /v1/backup/sender` answers the bearer's `status`, the ordinary backups this bridge supports (`supported`), " +
			"the `routingGeneration` a choice is made against and `choices`, the whole set the bridge accepted for this bearer " +
			"on this device, only while that set is bound at that generation: `choices` is absent where none is, a pending " +
			"bearer's included, and never shows a set bound at an earlier generation as current.",
		"A bearer's first choices and a change of them advance the generation; its unchanged choices sent at the current " +
			"generation, whether a writer reconfirms them or resends them, are bound there without advancing it and answer " +
			"the choices accepted and the generation; a submission at any other generation, a delayed older one included, " +
			"is `403` `backup_routing_stale` and changes nothing.",
		"A change of routing asks every writer to reconfirm its choices, expired and offline writers included: until it " +
			"sends them at the new generation, a writer stays `qualified`, its status carries no `choices`, and none of its " +
			"protected writes is admitted, whatever its header.",
		"A client whose submission is refused so discards it, never sending it again with another generation: it reads " +
			"the status, and sends a change, or reconfirms its choices where it must, only with the user's fresh consent " +
			"against the generation it read; neither that read nor a delayed answer is consent, so consent a later choice " +
			"withdrew is never restored.",
	}, []string{
		"A change advances the generation; an identical resend at the current generation answers the choices accepted and the generation;",
	})
	requireSays(t, "the protected writes' paragraph", sectionLine(t, lines, "The header is sent once,"), []string{
		"the same on every resend of the write",
		"The client never sends a write refused so again with its header replaced: it keeps the work it meant to write, " +
			"reruns its qualification (it reads the status and, where its choices are not bound at the current generation, " +
			"reconfirms the choices last accepted for it, unchanged, at the generation it read), and makes a new write of the " +
			"work at the current generation only where its choice is still enabled and the work still eligible, its capture " +
			"stamps as they were; work whose choice was withdrawn is never sent.",
		"Each write keeps its own validators and answers",
	}, []string{
		"requalifies and resends it at the new generation",
	})
}

// TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset: the section
// gives an operation the generation of its category when its action was made,
// fixed across every resend and never taken from anything later; it checks an
// operation's ID before its category's generation, so a resend of an ID it
// kept is answered from the receipt it kept alone, whatever generation it
// carries; an ID not seen before at a category's generation that is gone is
// 410 state_reset before anything is written; and the error table's row says
// so beside the linked cursors it scopes.
func TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset(t *testing.T) {
	spec, lines := sharedStateSpec(t)
	requireRows(t, lines, "| `Operation` | `operationId` uuid, `origin` uuid, `linkGeneration` integer, `categoryGeneration` integer, "+
		"`epoch` epoch, `scope` string, `intent` base64url, `bases` Bases | `candidates` Candidates |")
	requireSays(t, "the operations paragraph", sectionLine(t, lines, "**Operations.**"), []string{
		"the `origin`, the `linkGeneration`, `categoryGeneration` and `epoch` it was made at,",
		"`categoryGeneration` is the generation the category its `scope` names had when the action was made, fixed then " +
			"and the same on every resend; it is never taken from a later membership, a revision, the link's generation or " +
			"a refreshed base.",
		"Once the caller is authorized, the bridge checks the `operationId` within the link's generation before it " +
			"resolves an alias, compares a revision or compares a category's generation: other intent bytes under an " +
			"`operationId` already sent are `409` `operation_id_conflict`, even where they decode to an equivalent intent, " +
			"and the same intent bytes are answered from the receipt the bridge kept alone, `202` pending or the original " +
			"`200` committed, whatever `categoryGeneration` they carry, which neither binds the `operationId` again nor " +
			"makes pending work current.",
		"An `operationId` not seen before whose `categoryGeneration` is not its category's generation now is `410` " +
			"`state_reset`, before an alias is resolved or a revision compared, and writes nothing: no receipt, document, " +
			"changes feed entry or outbox entry. The client then stops writing that category, rereads the membership and " +
			"reconciles its pending work against a fresh baseline, never restamping an old action to make it current.",
		"The bridge requires the caller's authorization and a matching link generation, `epoch`, `scope` and category " +
			"generation from an operation's admission to its commit.",
		"with its bases refreshed and the same `operationId`, `categoryGeneration` and intent bytes",
	}, []string{
		"with its bases refreshed and the same `operationId` and intent bytes",
	})
	requireRows(t, strings.Split(spec, "\n"), "|    410 | `state_reset`            | Shared listening state v1: a linked cursor, "+
		"a batch or an operation made at a generation the link no longer has, or an operation not seen before made at a "+
		"generation its category no longer has; reread the membership (reserved; no route sends it) |")
}

// TestTheSectionStatesASendersOwnDispositionRead: the sender's read is one
// cell, its query optional, answering 403 forbidden for another sender's
// cursor; its page and entry are shapes of their own, after the sender's
// choice, their words the linked feed's where they agree and the entry's kind
// disposition or reset alone; the linked feed's paging, high-water and reset
// rules are scoped to linked state; and the dispositions paragraph states
// the read with no query, with an empty cursor and with a page's cursor, the
// page's order and its empty answer, its reading on through a lost
// enrollment, its binding to the bearer and device that sent the event, the
// linked feed beside it, and an erasure's reset alone.
func TestTheSectionStatesASendersOwnDispositionRead(t *testing.T) {
	_, lines := sharedStateSpec(t)
	requireRows(t, lines,
		"| `GET /v1/backup/sender?cursor=` | `ordinary` | `X-Client-Version` | none | `200` `SenderStatus`; `403` `forbidden` |",
		"| `DispositionChange` | `sequence` integer, `kind` string | `historyEventId` uuid, `disposition` string, `reason` string |",
		"| `DispositionPage` | `changes` [DispositionChange], `highWater` integer, `nextCursor` cursor, `exhausted` boolean |  |",
		"| `EventResult.reason`, `Change.reason` and `DispositionChange.reason` | `not_shared`, `sharing_generation_mismatch` |",
		"| `DispositionChange.kind` | `disposition`, `reset` |",
		"| `Change.disposition` and `DispositionChange.disposition` | `pending`, `published`, `ordinary_only` |",
	)
	for _, l := range lines {
		if strings.HasPrefix(l, "| `GET /v1/backup/sender` |") {
			t.Errorf("the routes still list the sender's read without its query: %q", l)
		}
	}
	shapes := []string{}
	for _, l := range lines {
		if name, ok := strings.CutPrefix(l, "| `"); ok && strings.Contains(l, "` | ") {
			shapes = append(shapes, name[:strings.Index(name, "`")])
		}
	}
	if i := slices.Index(shapes, "SenderChoice"); i < 0 || i+2 >= len(shapes) ||
		shapes[i+1] != "DispositionChange" || shapes[i+2] != "DispositionPage" {
		t.Errorf("the rows after SenderChoice's are not DispositionChange's and DispositionPage's: %v", shapes)
	}
	requireSays(t, "the paragraph on the routes' refusals and cursors", sectionLine(t, lines, "Beside its own answers,"), []string{
		"In linked state, a changes page lists entries in rising `sequence`",
		"A linked cursor is bound to the member, the scope, the generation, the high-water and the last sequence it read;",
		"No linked read shows a change before the heads the two bridges hold durable agree on it.",
		"A linked cursor, a batch or an operation made at a generation the link no longer has is `410` `state_reset`: " +
			"the client rereads the membership and starts over.",
		"A sender's own page of dispositions pages by rules of its own (Dispositions, below).",
	}, nil)
	requireSays(t, "the dispositions paragraph", sectionLine(t, lines, "**Dispositions.**"), []string{
		"What becomes of a `queued` event reaches the sender that sent it, keyed by its `historyEventId` and ordered by " +
			"when its disposition changed, so a later change to an old event comes after the cursor the sender holds:",
		"on the sender's next authorized read, even once its delivery has cleared.",
		"The sender reads them on its own status read, before, during and after a link, its enrollment lost included, " +
			"where the `cursor` query is optional: with no query `GET /v1/backup/sender` is the qualification read and " +
			"carries no page; `?cursor=` with no value answers the sender's first page of dispositions (`dispositions`), " +
			"and with a page's `nextCursor` as the value, the page after it, a convention of this read alone.",
		"A sender's page holds the dispositions of the events its bearer sent from its device, nothing of another " +
			"sender's, each entry of kind `disposition` or `reset`, in rising `sequence` of the sender's own up to a " +
			"`highWater` fixed for the read, through a loss of enrollment and a change of generation while its ordinary " +
			"authority holds; once a read is `exhausted`, its `nextCursor` reads on past that high-water, so a later change " +
			"to an older event is read too, and a read with nothing new answers `200` with `changes` `[]`, `exhausted` " +
			"`true`, the high-water and a usable `nextCursor`.",
		"Each disposition and each cursor is bound to the bearer and the device that sent the event, at the member that " +
			"holds it, and every page is reauthorized: a pending, rotated or replacement bearer, another bearer on the same " +
			"device or the same bearer on another device reads no other sender's entries, a cursor issued to another sender " +
			"is `403` `forbidden`, and neither a cursor nor an event's ID confers authority.",
		"An enrolled device also reads them as entries of kind `disposition` in `GET /v1/linked/changes?cursor=`, under " +
			"that feed's enrollment, publication and cursor rules; either read shows `published` only once the event is " +
			"published, and a sender never needs linked access, a new upload or a reread of its ordinary history to learn " +
			"its event's outcome.",
		"An erasure of the link's state is one entry of kind `reset`, its `sequence` and kind alone, alone on its page, " +
			"on either read, and no later read returns an entry it erased.",
		"How long a disposition is kept, and how many entries a page holds, are left to a later version of this contract.",
	}, []string{
		"reaches the device that sent it as entries of kind `disposition` in",
		"How long a disposition is kept, and how its entries page, are left to a later version of this contract.",
	})
}
