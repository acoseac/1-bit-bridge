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
// the generation while the same choices, reconfirmed or resent, do not; that
// a writer whose choices are not bound there stays qualified, reads no choices
// and has no protected write admitted, and learns from that status neither
// the set last accepted for it nor that it may write; that a stale
// submission is discarded, its choices changed or reconfirmed only with the
// user's fresh consent; and its two recoveries, each pinned on its own. A writer
// that cannot know which set the bridge accepted last holds every automatic
// write and submission until the user consents afresh, reconfirming without
// asking only a set it knows was accepted, with no submission of its own
// unanswered or refused since. A refused protected write is never resent
// with its header replaced or its stamps changed, and is written anew only
// where its choice stands; and a refused withdrawal holds every automatic
// submission and upload until fresh consent, even where the writer knows
// its set, that consent enabling only the withdrawn choice's work captured
// after it. Before protection begins, every writer the bridge keeps a token
// for, offline ones included, qualifies or is revoked with its removal
// verified, keeping its ordinary service until then, and one its expiry
// bars from qualifying is revoked and paired anew.
func TestTheSectionStatesASendersAcceptedChoicesAndItsRecovery(t *testing.T) {
	_, lines := sharedStateSpec(t)
	requireRows(t, lines, "| `SenderStatus` | `status` string, `supported` [string], `routingGeneration` integer | "+
		"`choices` SenderChoices, `dispositions` DispositionPage |")
	qualification := sectionLine(t, lines, "**Sender qualification.**")
	requireSays(t, "the sender qualification paragraph", qualification, []string{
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
		"A status `qualified` without `choices` tells a writer neither the set last accepted for it nor that it may write.",
		"A client whose submission is refused `403` `backup_routing_stale` discards it, never sending it again with another " +
			"generation, and changes or reconfirms its choices only with the user's fresh consent against the generation it " +
			"read; neither a read, a delayed answer, a choice the client remembers nor a generation it newly sees is consent, " +
			"so a withdrawn choice is never restored by sending it at another generation.",
	}, []string{
		"A change advances the generation; an identical resend at the current generation answers the choices accepted and the generation;",
		"and sends a change, or reconfirms its choices where it must, only with the user's fresh consent",
		"neither that read nor a delayed answer is consent",
	})
	requireSays(t, "the recovery of a writer unsure which set was accepted", qualification, []string{
		"A writer reconfirms its choices without asking the user only where it knows the set the bridge accepted for it " +
			"last, with no later submission of its own unanswered or refused; one that cannot know which set the bridge " +
			"accepted last keeps its work and its unresolved choice, suspends every automatic protected write and every " +
			"automatic submission to change or reconfirm its choices, shows the user the destination, what it has already " +
			"shared there and its choices, and submits a set only with the user's fresh explicit consent against the " +
			"generation it read, recovering by the same rules if routing moves again.",
	}, nil)
	requireSays(t, "the writers' transition to protection", qualification, []string{
		"Before protection begins (Protected writes, below), every writer the bridge keeps a token for, offline writers " +
			"included, either qualifies or is revoked explicitly with its removal verified, keeping its ordinary service " +
			"until that transition; a writer whose expiry bars it from qualifying is revoked and paired anew, since an " +
			"operator's edit of a token's expiry that would give it back its access needs its current bearer qualified " +
			"(Operator: Token lifecycle, below).",
	}, []string{
		"needs its current bearer qualified, and a token its expiry bars is revoked and paired anew",
	})
	writes := sectionLine(t, lines, "The header is sent once,")
	requireSays(t, "the protected writes' paragraph", writes, []string{
		"the same on every resend of the write",
		"The client never sends a write refused so again with its header replaced or its capture stamps changed: it keeps " +
			"the work it meant to write, reruns its qualification by the rules above, reconciles the work's eligibility and " +
			"the user's consent, and makes a new write of the work at the current generation only where the choices bound " +
			"there enable it and the work is still eligible.",
		"Each write keeps its own validators and answers",
	}, []string{
		"requalifies and resends it at the new generation",
		"reconfirms the choices last accepted for it, unchanged, at the generation it read",
	})
	requireSays(t, "the recovery of a refused withdrawal", writes, []string{
		"A refused write gives no leave to settle an unanswered or refused submission of choices without the user, and a " +
			"withdrawal that was refused holds every automatic submission and upload until the user consents afresh, even " +
			"where the client knows the set the bridge accepted last; consent then given to the withdrawn choice enables " +
			"only work of that choice captured after the consent, and work whose choice was withdrawn, or that is no longer " +
			"eligible, is never sent.",
	}, nil)
}

// TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset: the section
// gives an operation the generation of its category when its action was made,
// fixed across every resend and never taken from anything later, and checks
// an operation's ID before its category's generation, in an order each step
// of which is pinned on its own: other bytes under a bound ID conflict; a
// committed receipt kept is answered as it was once its commit's publication
// is verified; pending work still at the generation that admitted it is
// answered pending; pending work whose generation is gone is reconciled with
// the authority by its ID first, held while anything is uncertain, and reset
// only where it never committed; an ID a stale answer bound with no receipt is
// reset where the generation bound or the one carried is not current, as an
// unseen ID is where the one carried is not, its binding unchanged; and a
// receipt past the days it is kept is neither. It requires the generations
// from admission to commit, adds no receipt state for publication, keeps the
// client's recovery from a reset and its one resend after a stale answer; and
// the error table's rows say each reset beside the linked cursors it scopes,
// and a conflict under a bound ID alone.
func TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset(t *testing.T) {
	spec, lines := sharedStateSpec(t)
	requireRows(t, lines, "| `Operation` | `operationId` uuid, `origin` uuid, `linkGeneration` integer, `categoryGeneration` integer, "+
		"`epoch` epoch, `scope` string, `intent` base64url, `bases` Bases | `candidates` Candidates |")
	operations := sectionLine(t, lines, "**Operations.**")
	requireSays(t, "the operations paragraph", operations, []string{
		"the `origin`, the `linkGeneration`, `categoryGeneration` and `epoch` it was made at,",
		"`categoryGeneration` is the generation the category its `scope` names had when the action was made, fixed then " +
			"and the same on every resend; it is never taken from a later membership, a revision, the link's generation or " +
			"a refreshed base.",
		"Once the caller is authorized, the bridge checks the `operationId` within the link's generation before it " +
			"resolves an alias, compares a revision or compares a category's generation, in this order.",
		"The bridge requires the caller's authorization and a matching link generation, `epoch`, `scope` and category " +
			"generation from an operation's admission to its commit.",
		"A receipt is `pending`, or `committed` at a revision and a `sequence` of the changes feed, and never goes back " +
			"from `committed`; publication decides only when a commit is disclosed, and adds no state or field to a receipt.",
		"On `410` `state_reset` the client stops writing that category, rereads the membership, fetches a fresh baseline " +
			"and reconciles its unfinished work by `operationId`, reviewing what is uncertain before it submits anything " +
			"new and never restamping an old action.",
		"with its bases refreshed and the same `operationId`, `categoryGeneration` and intent bytes; stale again, it " +
			"keeps the operation pending.",
	}, []string{
		"with its bases refreshed and the same `operationId` and intent bytes",
		"other intent bytes under an `operationId` already sent are",
		"the same intent bytes are answered from the receipt the bridge kept alone, `202` pending or the original `200` committed",
		"An `operationId` not seen before whose `categoryGeneration` is not its category's generation now is `410`",
		"a resend answers the original receipt",
		"reconciles its pending work against a fresh baseline, never restamping an old action to make it current",
	})
	for _, step := range []struct{ what, says string }{
		{"a conflict under a bound ID", "Other intent bytes under an `operationId` the bridge has bound are `409` " +
			"`operation_id_conflict` and change nothing, even where they decode to an equivalent intent."},
		{"a committed receipt's answer", "The same intent bytes under one whose committed receipt the bridge keeps are " +
			"answered with that original `200` receipt, its revision and `sequence` unchanged whatever `categoryGeneration` " +
			"they carry, once the commit's publication is verified;"},
		{"current pending work's answer", "under one still pending at the category generation that admitted it, `202` " +
			"pending, neither applied nor bound again."},
		{"reconciliation before a reset", "Work pending since a category generation that is gone is reconciled by its " +
			"`operationId` with the authority first, whatever generation the resend carries: a commit stands and is " +
			"answered as above, nothing is disclosed, reset or committed again while its outcome or its publication is " +
			"uncertain, and only work shown never committed is `410` `state_reset`, which ends its pending path."},
		{"a stale answer's binding", "A `409` `stale` binds the `operationId` to its intent bytes and its " +
			"`categoryGeneration` without a receipt."},
		{"the two generations a stale-bound ID is checked by", "A resend of those bytes where the generation bound or " +
			"the one it carries is not its category's generation now, like an `operationId` not seen before whose " +
			"`categoryGeneration` is not, is `410` `state_reset`, before an alias is resolved or a revision compared: " +
			"the binding stays as it was, an unseen `operationId` stays unbound, and nothing is written, no receipt, " +
			"document, changes feed entry or outbox entry; otherwise the ordinary alias, revision and operation rules " +
			"decide it."},
		{"a changed envelope", "A resend whose envelope differs, its `categoryGeneration` included, never binds the " +
			"`operationId` again, makes pending work current or makes a stale action new."},
		{"an expired receipt", "An `operationId` whose committed receipt is past the days it is answered again is " +
			"neither unseen nor bound by a `stale`, and a resend never applies it again: its origin adopts a fresh " +
			"baseline and reconciles it by `operationId`, reviewing what is uncertain before it sends anything again."},
	} {
		requireSays(t, "the operations paragraph on "+step.what, operations, []string{step.says}, nil)
	}
	requireRows(t, strings.Split(spec, "\n"), "|    410 | `state_reset`            | Shared listening state v1: a linked cursor, "+
		"a batch or an operation made at a generation the link no longer has; an operation not seen before, or bound by a "+
		"`409` `stale` with no receipt, whose category's generation is no longer the one it was bound at or carries; or "+
		"work pending since a category generation that is gone, once reconciling it by its `operationId` shows it never "+
		"committed; reread the membership (reserved; no route sends it) |",
		"|    409 | `operation_id_conflict`  | Shared listening state v1: other intent bytes under an `operationId` the "+
			"bridge has bound; nothing changes (reserved; no route sends it) |")
}

// TestTheSectionStatesASendersOwnDispositionRead: the sender's read is one
// cell, its query optional, answering 403 forbidden for another sender's
// cursor; its page and entry are shapes of their own, after the sender's
// choice, their words the linked feed's where they agree and the entry's kind
// disposition or reset alone; the linked feed's paging, high-water and reset
// rules are scoped to linked state; and the dispositions paragraph states
// the read with no query, with an empty cursor and with a page's cursor, any
// other query refused by its form before a cursor is looked up, the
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
		"The query's form is checked before any cursor is looked up: a query that is not absent, `cursor=` with no " +
			"value or `cursor=` with one value and no `&` (a bare `cursor` without `=`, another parameter or a second " +
			"`cursor`, for instance) is `400` `bad_request`, refused before a cursor issued to another sender could be " +
			"`403` `forbidden`.",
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

// TestHistoryAdmissionRules pins PROTOCOL.md's identified history source/ID,
// exact comparison, evidence retention after pruning, refusal precedence,
// platform-neutral refusal and post-write resend rules, and explicit
// reservation; and, against the whole protocol, the ordinary feed's
// attribution: an uploaded event's to the device that uploaded it, and an
// event the player's local history records to a reserved attribution no
// device token can take, that opt-in inactive in this release, an event's
// ID optional and absent on a legacy row, and the section's own words on the
// field and on the renderer's key.
func TestHistoryAdmissionRules(t *testing.T) {
	spec, lines := sharedStateSpec(t)
	all := strings.Split(spec, "\n")
	requireSays(t, "the playback history paragraph", sectionLine(t, all, "Opt-in, owner-visible playback telemetry."), []string{
		"Uploads require the `X-Device-Token` header; each event is attributed to the uploading device.",
	}, nil)
	const local = "bridge:engine"
	if validDeviceToken(local) {
		t.Errorf("%q is a valid device token, so an upload could take the player's attribution", local)
	}
	feed := sectionLine(t, all, "`deviceId` / `deviceName` attribute the event to the **playing device**")
	requireSays(t, "the history feed's attribution paragraph", feed, []string{
		"(`outputTarget.deviceName` remains the output hardware). For an uploaded event, that is the uploading device " +
			"the attribution above names: `deviceId` is the first 16 lowercase-hex chars of `SHA-256(deviceToken)`",
		"An event the bridge's own player records has no uploading device and is attributed to the player's reserved " +
			"local attribution, `" + local + "`, which no device token can be and no device registers: its `deviceId` is `" +
			historyDeviceID(local) + "`, the same hash of `" + local + "`, and its `deviceName` is empty.",
		"The player records such events only where the operator opts in to its local history " +
			"(`output.player.localHistory`, off by default), and records none in this release, where that opt-in is inactive.",
		"`historyEventId` is optional: present where an event was recorded with one, and absent on a legacy row, " +
			"recorded without one, as every event `POST /v1/history/batch` stores is.",
		"returns its last event's id as `nextCursor`, never `0`, even when no event lies beyond it",
		"`400 bad_request` on a non-positive `limit` or negative/non-integer `after`; " +
			"`404 playback_history_not_supported` when the feature is off.",
	}, []string{
		"remains the output hardware). `deviceId` is the first 16",
	})
	requireSays(t, "the section's opening paragraph", sectionLine(t, lines, "Shared listening state v1 links"), []string{
		"**Nothing in this section is served yet**",
		"and no answer carries anything it adds. The optional `historyEventId` of `GET /v1/history`'s events is the " +
			"ordinary feed's own field (Playback history, above), not a part of this contract served early.",
	}, nil)
	requireRows(t, lines, "| `rendererHistory` | the bridge's own player records what it plays as history; it says "+
		"nothing of sharing, and, reserved with this section, it is not advertised for the player's local history "+
		"(Playback history, above) |")
	upload := sectionLine(t, lines, "**Identified history upload.**")
	requireSays(t, "the identified history upload paragraph", upload, []string{
		"each a lowercase UUID",
		"The 4 MiB byte cap takes priority, then the 200-event count on a syntactically valid `events` array, then request shape",
		"malformed `sourceIncarnation` or `producerBinding`",
		"neither writes anything",
		"On a platform without a directory barrier or a store whose file system keeps no locks, the bridge refuses before writing anything with `500` `internal` and no acknowledgement, while `POST /v1/history/batch` and `GET /v1/history` keep working; any other `500` `internal` error after a write may still have stored the events, and an identical resend is safe and answers the stored outcome.",
	}, []string{
		"only Linux is proven",
	})
	conflict := sectionLine(t, lines, "| `id_conflict` |")
	requireSays(t, "the id_conflict row", conflict, []string{
		"keyed by `(sourceIncarnation, historyEventId)` with independent sources",
		"all normalized fields including `producerBinding`, device attribution, path, `startedAt`, exact `durationUsed`, codec, variant and output target",
		"ordinary history pruning keeps retry evidence so a pruned event's identical resend answers its original outcome without reinserting it and a changed resend still answers `id_conflict`",
	}, nil)
	tail := sectionLine(t, lines, "A client that has sent an event here")
	requireSays(t, "the identified history retention and reservation paragraph", tail, []string{
		"`GET /v1/history`'s events carry the optional `historyEventId` when one is recorded in the store, while " +
			"`POST /v1/history/identified-batch` stays reserved (404) and the bridge's own player records an event only " +
			"where the operator opts in to its local history (`output.player.localHistory`, off by default), an opt-in " +
			"inactive in this release.",
	}, []string{
		"nothing stores one yet",
		"local capture stays off",
	})
}
