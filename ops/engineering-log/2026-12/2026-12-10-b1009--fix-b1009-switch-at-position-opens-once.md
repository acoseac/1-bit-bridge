## 2026-12-10 — B1009: a switch to the bridge at a position opens the DAC once

Branch `fix/b1009-switch-at-position-opens-once`. Its base is main's `bc1b7c27` (B1321, #1669): the
branch was made there, one commit past the brief's `bd47783f` (LOWS30, #1667), and that one commit's
seven files (the DAC catalog's row, its tests, its log entry, `ops/History-rules-dac-catalog.md`)
touch nothing this change reads or writes; every fact the brief cites was checked at `bc1b7c27`.
Commits: `a8008925`, the room in `.claude/rules/player.md`; `138fc6ae`, the tests over a names-only
shim; `4bd6b4ce`, the change; and this record's. Every run: Linux amd64, Go 1.27.5 (go.mod's), the tags
`ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk unless said.

### What changed and why

The console's switch to the bridge at the browser's position sent PlayID and then SeekAbsolute: the
session started at frame 0 opened the DAC, the seek released it, and a second session opened it again
at the target, two `player: the DAC is opened` lines for one switch. It now sends `PlayIDAt`, and one
session starts at the position.

- Since B1275 the backend reports a session's first occurrence's Details, of any content kind, before
  Start returns, and the owner takes them before that Start's answer (both come on its one message
  channel), so the engine decides the frame with the function the backend applies to the same Details,
  `StartFrame` over `detailsOf`, and needs no event of its own.
- B1275's seek mark fails a Start whose content differs in kind or rate, so a play at a position starts
  with From 0, no mark and its position in whole seconds (`StartRequest.FromSeconds`).
- B634's rule gave the control no engine command of its own, and no fix exists within an OpenHome
  controller's commands (a seek needs a session that already holds the track; PlayID answers only after
  its Start), so the decision taken before dispatch narrows that rule to admit `PlayIDAt`, in
  `.claude/rules/player.md` and its long form, in the change's commit.
- The backend's real-path tests live in the guarded `internal/alsapcm`, so the qualification version
  moves from 69 to 70 with its runbook.

The engine: `PlayIDAt` is PlayID's command and rule (`policy` and its table unchanged) carrying
`command.seconds`, 0 being PlayID; negative seconds are refused `seek_out_of_range` beside the ID check.
Its position (`owner.at`) is set past every refusal and dropped wherever a seek's target would be: by
every transport command but Play, Pause and Stop, and after every step by `settleAt`, which asks
`pendingAt` (`seekPending`'s predicate, now shared) for its entry. `startSession` takes it for its own
entry with no seek target handed off, as `FromSeconds`, and records it on the session; any other start
drops it. `onDetails` decides it once, on the first occurrence's Details before the Start answers: the
occurrence's `from` and `rate` take `StartFrame`'s frame, and the reason goes to the session's PlayIDAt
waiters for that entry and those seconds; `startDone` ends a record no Details decided, `carry` clears a
reason it hands on, and `settleWaiters` answers `seek_unavailable` where no reason was written. The
backend positions a PCM first occurrence with `FromSeconds` and no From or mark at `StartFrame` of
`detailsOf(pcm)` before its first read; its DSD branch reads no seconds. The console's step 3 sends
`PlayIDAt` where its row is PCM of known length, and records `dsd_or_unknown_length`,
`another_entry_plays` or the reason's word; its step 4, `seekTo` and `controlSeekTries` are gone.

### The room

`player.md` stood at 99,168 bytes; with both rule edits it would be 100,390. `move_entry.py --largest`
listed two entries that cannot move (their Don'ts outgrow a pointer) and then the serial bullet (L94,
"Player output binding"), moved by `--line 94` (99,168 to 98,391 bytes). `verify_moves.py --base
bd47783f` failed on B1321's two edited blocks of `ops/History-rules-dac-catalog.md` alone, and `--base
bc1b7c27`, the branch's base, passed (one block moved); `make docs-check` passed. With the edits the file
is 99,613 bytes.

### Red first

Written before the run (the scratch file `predictions.md`): every test red under the shim but
`TestTheStateCommandTable`, the console's skip test and its two kept tests; `TestARefusedPlayAtAPositionChangesNothing`
red on its -1 row alone; `TestPlaybackStartsAPositionItCannotTakeFromItsStart` red on its PCM rows'
reason alone; and `TestAPlayAtAPositionIsItsEntrysAlone` red on six rows (play, pause, the two other
positions, the two refused rows) and green on its six drop rows. The brief predicted its refused rows
green: they also require that b's refused session carried the 30 s, which the shim never sets.

The run (`go test -race -count=1` of the three packages over the brief's twelve tests, at `138fc6ae`)
matched every prediction: StartFrame's 10 rows, StartsOneSessionThere's 3 and ContentDoesNotTake's 6 red
(the no-Details row on its FromSeconds 0); IsItsEntrysAlone red on exactly those six rows; the refused
test red on -1 alone; the table's 63 cells green; alsapcm's three containers red on their answer, its
PCM rows red on the reason alone and its native row green; the console's one-open test red on both rows
("2 more Starts and 2 more opens"), and its skip test and both kept tests green; no SKIP. At `4bd6b4ce`
the same run was green, 107 PASS lines.

### Controls

On `4bd6b4ce`, one at a time: the anchor counted once, the mutation written, the twelve tests run (-v,
no -race), the file restored by `git checkout`, the tree clean after each; each built. Predicted in
writing first; every red as predicted.

| | File | Mutation | Red |
|---|---|---|---|
| C1 | `serve_player_control.go` | `PlayIDAt(ctx, ids[k], 0)` | OpensTheDACOnce (2 rows), the skip test, PCMRowOverNativeDetails |
| C2 | `transport.go` | `... && sk == nil && false {` in `startSession` | StartsOneSession (30 s rows), ContentDoesNotTake (6), IsItsEntrysAlone (6), InOneOpen (3), CannotTake (PCM 2), OpensTheDACOnce (2), HandoverSeeksPCM, PCMRowOverNativeDetails |
| C3 | `transport.go` | `_ = frame` for `from`, `rate` | StartsOneSession (30 s rows), OpensTheDACOnce (2), on the position |
| C4 | `transport.go` | the drop's `&& c.op != opPlayID` | IsItsEntrysAlone/play id b |
| C5 | `owner.go` | `e.settleAt()` removed | IsItsEntrysAlone/stop and /maintenance |
| C6 | `open.go` | `_ = frame` for `o.from` | InOneOpen (3), at the DAC's first frames |
| C7 | `owner.go` | `r.at = ""` | IsItsEntrysAlone (next, play id b, b at 40, c at 30, refused x2), ContentDoesNotTake/no Details, the skip test |
| C8 | `transport.go` | waiters by seconds alone | IsItsEntrysAlone/play id c at 30 s |
| C9 | `transport.go` | `carry` keeps the reason | IsItsEntrysAlone/b refused after its Details |

Beyond the brief's lists, each in the written prediction with its cause: C1's skip and PCM-row tests (0 s
answers "", never `seek_unavailable` or a decision); C2's nine further tests (no record, no decision);
C3's console test (its stand-in reports no position, so the engine's reads the occurrence's `from`); C7's
next and play-id-b rows (a drop row requires an error or `seek_unavailable`, never "").

### The gate

One build-slot session on `4bd6b4ce`, the slot free at once (19:19:39 to 19:59:10):

- `gofmt -l .`, with go.mod's toolchain: nothing listed.
- `make fmt vet test build-all` (P=4): exit 0, 96 packages ok, no FAIL; cmd/bridge 2,205.8 s of its 45 m,
  admin 1,689.0 s, manifest 1,522.7 s, alsapcm 199.9 s, openhome 37.9 s, the engine 35.0 s, playback
  12.8 s, qualification 3.9 s; build-all built every target.
- `git status --porcelain` after it: empty, so `make fmt` rewrote nothing.
- `GOOS=linux GOARCH=386 make vet` and `GOOS=linux GOARCH=arm make vet`: exit 0.
- `make docs-check`: ok.
- `qualification-version -base bd47783f -head HEAD`: "qualification version OK", and from `bc1b7c27`
  too.
- CI's two native-integration overlay suites under `-race` (`./cmd/bridge` with `-watchdog 10s`, and
  `./internal/player/playback`): exit 0, every PASS line CI's job requires present, no SKIP.
- The twelve tests under `-race -count=5` over the engine, alsapcm and cmd/bridge: ok (19.9 s, 6.2 s,
  23.8 s).

Before it, outside the build slot: the engine, playback, alsapcm (187.8 s), openhome (37.1 s) under
`-race` and api (44.7 s), whole; cmd/bridge's four source guards.

### What stays open

- An OpenHome controller's SeekId then SeekSecondAbsolute still opens the DAC twice: no OpenHome action
  plays at a position.
- A positioned DSD start stays out: DSD, native or converted, plays from its start with
  `seek_unsupported` (the console sends no position for it at all).
- The journal check after a deploy, one `player: the DAC is opened` line per such switch, is the
  operator's.
- The item's timings (the release about 28 ms after the open, about 0.45 s more silence) were not
  measured again; nothing here depends on them.
