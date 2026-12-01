## 2026-12-01 — Bridge lows 20: the fixture's second tab and held answers, made reachable

### What

Follow-ups to this branch's entries (`2026-12-01-bridge-lows-20--fix-lows20.md` and
`2026-12-01-bridge-lows-20-one-history--fix-lows20.md`, beside this one), tests and records
only: the later barrier the bridge-plays-again case sent as another tab was one the console
refuses, so the transition it checked could not happen; a held answer of gatedPlaying carried
what happened during its hold; the console fixture's held switch answer read a record a second
switch could replace; the history checks took their revisions from the fixture's own counters;
and the second entry's claim of the first document's empty queue reached past the case it holds
for.

The commits: `61fde7a8` (the checks, red at the fixture as it stood), `4ddc9b09` (the fixture),
then the second entry's correction and this entry.

### The second tab, as the console admits it

The case sent its later barrier as tab `another`, with no Content-Type. The admin guard refuses
a body not labelled JSON with 415 (`csrfGuard` in `internal/admin/admin.go`), and the switch-out
route an operation whose tab is not 32 lower-case hexadecimal digits with 400 `bad_operation`
(`tabPattern` and `opOf` in `internal/admin/handlers_player_control.go`), each before anything
runs; the fixture took it and ran it. Both switch-out routes of the fixtures now refuse those
two before they run anything (`refusedAtAdmission`, the fake console logging each request's
headers), and the case sends three: the malformed tab with the JSON Content-Type, refused 400
`bad_operation`, GET now still the bridge playing at 41 with the same records; a valid tab with
no Content-Type, refused 415, GET now as it was; then the barrier as the shipped client sends
it, 200, its record naming that tab and count 1, done, GET now at its silence, 42, the bridge
paused.

### A held answer is its revision's publication

gatedPlaying took a barrier's record, and the records its publication carries, after the hold:
a barrier run to done during the hold landed in the held answer, and GET now answered the
revision before until the hold ended. It now runs the barrier to done and publishes it as it
comes, and a hold delays only the answer, which carries that publication.
`TestAHeldBarriersAnswerCarriesOnlyWhatItsRevisionPublished`: the browser's own resume run to
done at revision 5, its answer held, GET now and the queue at 5 with its record; another tab's
barrier at 6, its answer carrying the record of 5 and its own, in that order; the answer of 5,
let go after that, the publication of 5, its own record and nothing of 6's; GET now and the
queue staying at 6. Each record is told by its request's tab and count, so an empty list of
records fails each check that names one.

### Each switch answers its own record

The console fixture's switch that takes the bridge's queue took its publication before it
waited and read the shared `k.switched` after, which a second switch replaced, and every switch
set the revision to 40. Its answer is now its own record and publication, both taken before it
waits, and its admission and its silence are each a revision of their own: 40 for the first
switch, as before, and above it for a later one.
`TestTwoSwitchesHeldTogetherAnswerEachWithItsOwnRecord`: another tab's switch, admitted after
this one's, runs to done at 42 while both answers are held; each answer, let go, then carries
its own request's record and the publication of its own silence, 40 and 42.

### Revisions as literals

The switch cases' history checks, the three-document case's queueRev and the bridge-plays-again
case's revisions are 37, 38, 40, 41 and 42 written out, never the fixture's own counters, which
moved with the fixture: a switch's silence moved to 39 passed them.

### Red first, and the verdicts

At `61fde7a8`, the checks over the fixture as it stood: 227 scenarios run, 3 failing, each at
three checks: the bridge-plays-again case at its admission checks (the malformed tab and the
unlabelled body run as barriers, the valid one at 44), the held-answer case (GET now at 4 during
the hold, the answer of 6 without the record of 5, the answer of 5 carrying the record of 6) and
the two-switch case (GET now at 40, this switch's answer carrying the other tab's record, the
other's silence 40). The literals passed there. At `4ddc9b09` all 227 pass, each case at its
wrapper's count, and every other scenario makes the checks it made at `03191c49`; the two-switch
case makes ten checks, the nine its wrapper asked for at `61fde7a8` one short, and its wrapper
asks for ten since.

No verdict moves: over the 225 scenarios both harnesses define, the harness at `03191c49` and the
one at `4ddc9b09` fail by the same names and the same checks at the branch's modules (none), at
main's (`12b38fb5`: 1, the end-of-queue case) and at those of `4a7fb4ef` (58), `4eb68e7f` (60),
`a353c9f8` (71) and `10987990` (81); the two new cases pass at all six, as they pin the fixture.

### The controls

Each a mutation of a copy of the harness at `4ddc9b09`, every scenario run (227) over the tree's
modules, no tracked file written, each prediction written before its run, all as predicted:

- the console fixture's admission check removed: the bridge-plays-again case alone, at its
  three admission checks; its tab check alone removed: the same three, GET now moved by the
  malformed barrier before the unlabelled one; its Content-Type check alone removed: that case
  alone, at the 415 check and the barrier sent as the client sends it.
- gatedPlaying taking the record and the records after the hold, as before: the held-answer case
  alone, at its checks of 5 during the hold, of 6's answer and of 5's answer; gatedPlaying
  publishing no records: the held-answer case at the same three, and the seventeen cases over
  the switch's fixture at their revision-4 check.
- the switch's answer reading the shared record after its wait: the two-switch case alone, at
  its check of this switch's answer; every switch setting its silence to 40: that case alone,
  at GET now at 42 and the other tab's answer; the switch's answer taking its publication after
  its wait: that case at its check of this switch's answer, the bridge-plays-again case at its
  held answer, and `TestTheSwitchsLateAnswerLeavesThePhaseARowsLostBarrierSet` at its phase.
- the switch's silence at 39: the sixteen cases whose fixture sends the switch at their check at
  40, the bridge-plays-again case at its GET now check, its held answer, its malformed tab's
  (GET now at 40) and its barrier as the client sends it too, and the two-switch case at its
  three own checks too.

Deleting the 415 check leaves the bridge-plays-again case 13 of the 14 checks its wrapper asks
for, the held-answer case's last check 4 of 5, and the two-switch case's check of this switch's
answer 9 of 10.

### The second entry's correction

Its claim that the switch cases' first document keeps the empty queue it read at revision 3,
taking no publication of the console's before the switch's answer, holds for the
three-document case alone: the bridge-plays-again case's frame at 41 and a later barrier's
answer reach the first document before the switch's answer, and it then reads the console's
queue. Corrected in place, scoped to that case.

### Runs

On the pinned toolchain, offline:

- The bar harness, every scenario: at `61fde7a8` 227 run and 3 failing, as above; at `4ddc9b09`
  227 run, none failing, each case at its wrapper's count.
- The verdicts above: each harness's scenarios over each of the six module sets.
- At `4ddc9b09`, every Go test of the files that run the two harnesses' scenarios and the rail's
  (`player_output_bar_test.go`, `player_output_list_test.go`, `player_rail_test.go`), by name,
  uncached: 263 passed, none failing or skipped, every scenario of both harnesses, 227 and 34,
  among them through its wrapper.
- With this entry staged, `cmd/bridge`'s source guards by name, each passed:
  `TestNoDocblockNamesAnotherDeclaration`, `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`
  and `TestEveryBackgroundGoroutineDrainsOnCleanup`.
- At `72d5797c`, the full build-and-test target (formatting, the vets, the race-checked suite
  with every package run again uncached, the six release builds and the doc checks) in one
  session holding the build slot: exit 0 in 2,120 s. The formatting step rewrote nothing; the
  race-checked suite ran 94 packages, none failing, 16 more with no tests, `cmd/bridge` in
  2,061 s and `internal/admin` in 1,586 s; in the same session the release-tag vets for
  linux/arm64, darwin/arm64, darwin/amd64, windows/amd64, windows/arm64, linux/arm and
  linux/386, each exit 0; the doc checks counted 100 entries since the archive, this one among
  them.
