## 2026-12-01 — Bridge lows 20: the console fixture's one history, finished

### What

Follow-ups to this branch's first entry
(`ops/engineering-log/2026-12/2026-12-01-bridge-lows-20--fix-lows20.md`), tests and records only:
the console fixture B1015's switch cases share now answers GET now and the queue from what it
publishes, from the first document's start to the last reload; the start's publication carries
the barrier it completes; the console's playback around the switch is the one serve's switch
reads; the three-document case reads 09.flac's path against the handover; and two corrections
to the first entry.

The commits: `f4bcfbd9` (the checks, red at the fixture as it stood), `85a582cc` (the fixture),
`a84f1dc8` (the path), `993bb79f` (a barrier after the bridge plays again), `0acfa6b9` (the
first entry's corrections), then this entry.

### The start's publication, and GET now before the console

gatedPlaying answered every barrier with a publication of `pub()`'s defaults, its operations
empty, so the start's, at revision 4, left out the barrier it completed, whose record reached a
publication only through the console fixture, which seeded it among its own; and pageRig's GET
now and queue routes went on answering the first document's first state, revision 3, after
that answer.

Serve's control puts each operation's record among the eight most recent that every publication
carries (`recentRecords` in `cmd/bridge/serve_player_control.go`) and publishes an answer's
capture under the next revision, the record final within it. gatedPlaying's answers now carry
its records so (`summariesOf`, the eight most recent, handovers left out, which the console
fixture shares), and its GET now and queue routes answer its latest publication
(`r.published`). A published record settles nothing of the operation whose answer carries it:
output.js's `noteRecord` acts only on an operation lost, inherited or still in flight, and
`send` takes that operation's record from the answer.

### One state for GET now and the queue

The console fixture put its queue route on every connection and no GET now, so a connection's
GET now answered the state that connection was opened with while its queue route read the
console's state as it stood: on the first document's connection GET now said revision 3, its
queue empty, while the queue route said entry 9 at 38. Its routes now answer GET now from
`k.pub()`, the state its queue route and its publications read, with the connection's clock
(`server`'s `clock`), and a reload's own GET now, of the state it was opened with, gives way to
it; `reloaded` keeps its own for the cases whose routes answer none.

Its history now runs as serve's control would: 09.flac put in its queue and played by another
controller at 37, which GET now answers until the row's barrier is admitted at a revision of
its own, 38, the bridge still playing, the barrier's pause not sent; the switch reads whether
the bridge plays as it begins, as `runSwitchOut` does, pauses it and hands its queue over with
that, playing; at 40 the bridge is paused on 09.flac, the switch's record done, the row's
barrier cancelled. It had published 38 before the barrier's admission and the barrier's running
record later under the same revision, and the bridge stopped and silent before a switch that
handed it over playing.

`k.playsAgain()` now puts the bridge's playing into the state (`plays()`), so GET now answers
the publication its frame carried, where a GET now saying paused at that revision would not
have shown on the bar, which takes no revision it holds; and a later barrier pauses the bridge
again (`pauses()`). The switch's answer, held until the case lets it go, still carries the
publication of its own silence, 40, read before the hold.

In the three-document case the first document keeps the empty queue it read at revision 3: it
samples GET now as its stream opens and, in none of the switch cases, after the console's routes
go on, and that case hands it no publication of the console's before it reads that queue, so its
queue check fails where it does (a control below). Other cases hand it one first, and it then
reads the console's queue: the frame of the bridge playing again, at 41, before the switch's
answer, and a later barrier's answer.

### What the cases check

Every case over the switch's fixture, sixteen, counts three checks of that history, read from
GET now as the fixture goes (two in the case that picks this browser itself, after the
fixture): the start's barrier at revision 4, its publication the same in the first document's
state and in GET now, its record done with silence 4, the queue read at it; the bridge playing
09.flac at 37, and the row's barrier first published at 38, running; the switch's silence, 40,
the bridge paused on 09.flac, the switch's record done, the row's barrier cancelled and the
handover playing. The case where the bridge plays again reads GET now after that frame and
requires the frame's publication, byte for byte; the switch's held answer, the publication at
40, paused; and, over a connection of its own, another tab's barrier pausing the bridge, GET
now answering its silence. The three-document case's check that the reload reads 09.flac alone
now requires the queue's paths to be the paths the switch handed over, the entry the queue
selects to carry the path of the track the handover selects, and that path to be Album/09.flac.
Each Go wrapper asks for the count its case now makes, as each did before.

Red first, at `f4bcfbd9`, the fixture as it stood: the sixteen cases fail their history checks,
two or three each, and the case where the bridge plays again its GET now check too, GET now
answering revision 3, stopped, throughout; the held answer's check passes there. All 225
scenarios pass at `85a582cc`. The path check and the later barrier's passed as the fixture
stood when each was added; their controls below show each failing.

No verdict moves: with the harness before these changes (`8e09b579`) and after them (`0acfa6b9`),
every scenario at the branch's modules (none failing), at main's (`12b38fb5`: 1, the end-of-queue
case) and at those of `4a7fb4ef` (58), `4eb68e7f` (60), `a353c9f8` (71) and `10987990` (81) fails
by the same names and the same checks: the new checks hold at every one of them.

### The controls

Each a mutation of a copy of the harness at `0acfa6b9`, every scenario run (225) over the tree's
modules, no tracked file written, each prediction written before its run, all as predicted:

- gatedPlaying's answers carrying no records: the sixteen, each at its revision-4 check alone;
  the three-document case's check of the first completed barrier in a later publication stays
  green, the console seeding it.
- gatedPlaying's GET now and queue routes left off, pageRig answering revision 3: the sixteen,
  each at its revision-4 check alone.
- the console fixture's GET now left off: the sixteen at their check at 37, the fifteen whose
  fixture sends the switch at their check at 40 too, and the case where the bridge plays again
  at its GET now and later-barrier checks.
- the row's barrier admitted under 38, published before it: the sixteen, each at its check at 37
  alone.
- the bridge stopped and silent before the switch, the handover's playing a constant: the
  sixteen, each at its check at 37 alone.
- `k.playsAgain()` returning its frame without putting it in the state: the case where the
  bridge plays again alone, at its GET now check.
- the switch's held answer read after its hold: that case at its held-answer check, and
  `TestTheSwitchsLateAnswerLeavesThePhaseARowsLostBarrierSet` at its phase check, the answer
  then carrying the lost row's record, done, which settles it.
- a later barrier leaving the bridge playing: the case where the bridge plays again alone, at
  its later-barrier check.
- the first document sampling GET now once the console's routes are on: the three-document case
  alone, at its queue check.
- entry 9's path changed in the fixture: the three-document case alone, at its queue check; the
  same mutation at `85a582cc`, before the path check: green, 15 checks passed.

Deleting the revision-4 check leaves each of the sixteen one check short of its wrapper's count,
and deleting the later barrier's leaves its case 11 of the 12 its wrapper asks for.

### The first entry's corrections

- Its harnesses' arithmetic: compared by name, `4eb68e7f`'s harness and `0ca3cf71`'s differ by
  six names new and one gone, five cases added and the code-4 case renamed, 160 to 165; the entry
  said six added beside the rename. Its other steps hold by the same comparison: 15, 8, 1 and 2
  added, none gone.
- Its list of the console's source guards names the guard of the output tests' one lookup by
  what it checks.

### Runs

On the pinned toolchain, offline:

- The bar harness, every scenario: at `f4bcfbd9` 225 run and 16 failing, the switch cases, each
  at its new checks alone; at `85a582cc`, and at `993bb79f`, whose harness `0acfa6b9` keeps, 225
  run, none failing, each switch case making the count its wrapper asks for.
- The verdicts above: each harness's 225 scenarios over each of the six module sets.
- At `0acfa6b9`, every Go test of the files that run the two harnesses' scenarios and the rail's
  (`player_output_bar_test.go`, `player_output_list_test.go`, `player_rail_test.go`), by name,
  uncached: 261 passed, none failing or skipped, every scenario of both harnesses, 225 and 34,
  among them through its wrapper.
- With this entry staged, `cmd/bridge`'s source guards by name, each passed:
  `TestNoDocblockNamesAnotherDeclaration`, `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`
  and `TestEveryBackgroundGoroutineDrainsOnCleanup`.
- At `7133ea05`, the full build-and-test target (formatting, the vets, the race-checked suite
  with every package run again uncached, the six release builds and the doc checks) in one
  session holding the build slot: exit 0 in 2,116 s. The formatting step rewrote nothing; the
  race-checked suite ran 94 packages, none failing, 16 more with no tests, `cmd/bridge` in
  2,058 s and `internal/admin` in 1,587 s; in the same session the release-tag vets for
  linux/arm64, darwin/arm64, darwin/amd64, windows/amd64, windows/arm64, linux/arm and
  linux/386, each exit 0; the doc checks counted 99 entries since the archive, this one among
  them.
