## 2026-12-04 — B1033: serve closes the tones before it ends the console's requests

Branch `fix/b1033-tones-close-before-console`, from main 0489a264. Commit 6e5ce67d changes
`cmd/bridge/serve_player_tone_test.go` alone (55 lines added): the tone stand-in answers its first
cause, and `TestServesStopClosesTonesFirst`'s console case holds the stop's first close and the
tone's read of its end. Commit 5a40a024 is the fix, in `cmd/bridge/main.go` and
`cmd/bridge/serve_player.go` (13 lines added, comments included). The commit after it holds this
record, the cli-serve rules line on the tones and its long form, and the move of the B989 entry's
long form out of `cli-serve.md`, which made room for them.

### The defect

`TestServesStopClosesTonesFirst/through_the_console` got `200 {"outcome":"request_ended",...}`
where it wants `serve_stopping`: once in a local `make test`, once on CI's macOS leg. Twenty runs
alone and fifty under load passed: a window, which only a goroutine parked in it reproduces.

### The cause

Production has the race. Serve's stop closes the tones on a goroutine nothing joins,
`context.AfterFunc(ctx, player.closeTones)`; `stopTones` only unregisters it. Every console
request's context is `adminCtx`, the console's `BaseContext` (`internal/admin/admin.go`), cancelled
by `defer adminCancel()`, its one call, registered after the teardown that closes the tones
synchronously (`player.closeTones()` before `refuseOpenHome`), and so run before it: deferred calls
run last-registered-first. The backend's tone answers its first cause: its context is a
cancel-cause child of the request's (`reserveTone`, `internal/player/playback/tone.go`),
`CloseTones` ends it `serve_stopping`, and the request's end, when it comes first, is
`request_ended`, which the console answers 200 as a tone admitted. A late close words the tone at
the stop as the request's own end: cosmetic, since the page loses the console either way.

The stand-in added a window of the test's own: its `Tone` waited in a `select` on its end and on the
request's context, and Go picks at random among the ready cases, so a tone that reached it with both
in answered either, though `endLocked`'s doc said the first cause stands.

Not the test's alone: the test stops serve as SIGINT does (`cmd/bridge/main_test.go`), through
production's own order. Nothing else answers `request_ended` there: the client's timeout is a
minute; net/http clears the read deadline before a handler's background read
(`connReader.startBackgroundRead`, go1.27.3), so the console's `ReadTimeout` cannot; and a gate's
shut answers its own word.

### The test (6e5ce67d)

The stand-in's tone answers as the backend's does: a cancel-cause context derived from the
request's, which `endLocked` ends with its word (`toneEnd`), the answer that word, and
`request_ended` for the request's own end, with no `select` between two ends. Its refusals take,
last, a request whose context has already ended: `request_ended`, not admitted, as `reserveTone`
refuses it. A seam, `onAdmit`, set and read under `tmu` as `holdStart` is, runs once a tone is
admitted, before it reads its end. In the console case the first `CloseTones` waits in `onClose`,
holding no lock, until a second has begun, as a close on a goroutine the scheduler runs late would
(the hook counts the entries itself: `closes` counts a close only once `onClose` has returned); and
through the seam the tone reads its end only once its request's context has ended, so both ends are
in as it looks. Each hold waits on an event and gives up at `serveGiveUp` with `t.Errorf`, never
`t.Fatalf`, since neither runs on the test's goroutine. The case's three assertions are unchanged.

The red first, at 6e5ce67d, on the Linux host with go1.27.3:
`go test -race -count=20 -run '^TestServesStopClosesTonesFirst$/^through_the_console$' ./cmd/bridge`
(with `-tags ts_omit_webclient,ts_omit_debugeventbus -timeout 45m`) failed 20 of 20, each at
`serve_player_tone_test.go:940: the tone at serve's stop = 200: {"outcome":"request_ended",...}; want 200 serve_stopping`,
and no other assertion failed.

### The fix (5a40a024)

Right after `defer adminCancel()`, `defer player.closeTones()`: registered after it, it runs before
it. The same line again right below `defer ml.Close()`, so the close also comes before the mDNS
responder stops: once it has, a tick of the console's home-network loop reads the `.local` name gone
(`cmd/bridge/serve_console_lan.go`, `internal/admin/console_lan.go`) and retires that socket, ending
its requests, before `adminCancel`. `stopTones` stays: the close as the stop begins is still made.
The comments that stated the order (the `AfterFunc`'s, the teardown's and `closeTones`') say what
orders it now. The outcome is not reworded: answering `serve_stopping` for a request that ended
first would break the first-cause rule. The order is the claim, not the word: a tone in the slot
answers its first cause, `serve_stopping` for a live tone whose stop is confirmed, as the
stand-in's is; the backend's can answer `stop_unconfirmed` past `ToneStopWait`, or
`release_unconfirmed`, and an earlier cause stands.

### The two windows it leaves

- The console retires its home-network socket itself when its loopback socket stops serving
  (`admin.Server.ServeListener`, `AbortConsoleLAN`), before `runServe` hears of it through
  `adminErr`, and on the production path `admin.Serve` binds that loopback socket itself, so no line
  in `main.go` or `serve_player.go` can close the tones first there.
- `closeTones` does nothing for a player not ready yet: its supervisor runs on a context of its own
  and can publish its backend and readiness after the last close before `adminCancel`, a window only
  a fence at readiness shuts.

### The controls

Both by `go test -overlay` over 5a40a024's Go files, nothing tracked written, with the red first's
command (`-count=20`, the console case alone), each predicted in writing before it ran:

- The fix reverted with the reproduction kept (both `defer player.closeTones()` lines deleted, two
  matches asserted): the console case red in 20 of 20, each `"outcome":"request_ended"` at the
  `serve_stopping` assertion, nothing else failing (43 s).
- A random pick put back at the one site where the tone reads its end, after the seam (a two-case
  `select` between the tone's own context's end, answering its cause, and its request's context's
  end, answering `request_ended`, one site asserted): the same red in 10 of 20 (43 s), some but not
  all, as a pick between two ready cases gives; 0 or 20 would have been about two in a million.

The runs on the branch's head are in its report: this record's own commit cannot hold them.
