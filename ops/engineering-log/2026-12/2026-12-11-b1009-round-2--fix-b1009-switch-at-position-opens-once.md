## 2026-12-11 — B1009 round 2: a positioned start frame 0 refuses too is skipped; the seek word is the final capture's

From `61b37d8d`. Main `b181e329`, its qualification version 69: no merge, N = 70 kept. Commits `b8fb0f93` (A), `65df006f` (B), `a71d40cd` (C) and this record's. Every run: Linux amd64, Go 1.27.5, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### The parts
- A: where a play at a position's own frame fails the open (the decoder's Seek, or nothing read there), the open reads frame 0 before the DAC opens (`readAtZero`: its Seek to 0, else the content opened again, `o.dec` set only once that open succeeds); content giving nothing there is refused and skipped as at a PlayID, where `61b37d8d` failed the Start and stopped the queue; frame 0 readable keeps that failure, the known limit the long form states; a seek's continuation is as it was.
- B: `settleOn`'s eval gives a replace's `seek` beside its status, set in that locked step and never through `o.set` inside the capture; the separate snapshot is gone; `controlSeams.beforeFinish`, nil in production, runs just before the capture.
- C: the file's introduction and `Replace`'s comment name both play paths; `output.js` words `another_entry_plays` anew and the engine's three seek reasons, and drops `the_state_kept_changing`, which nothing writes; the native case plays a 2 s DSF from a Start at 1 s and compares the whole run from byte 0.

### Predictions against observed
- Written before any run; every red at `61b37d8d` came as predicted, B's with the seam placed before the separate snapshot: A1 and A2 red at their first assertion, each answered `backend_error` (A1 at its Seek, "FLAC frame decode failed", flac.go:432; A2 "nothing of the content follows frame 1323000", pcm_region.go:119); A3, A4 and A5 green; B1 `seek_out_of_range` and B2 `another_entry_plays` where `another_entry_plays` and `seek_unavailable` were wanted; B3 and the preservation tests green.
- A2's refusal is `truncated_or_corrupt`, the WAV region's early end, not the empty-content word the brief named; the test asserts the code's.
- After each part: the playback and alsapcm packages, the 94 console-control tests, cmd/bridge's four source guards, the admin tests that read `output.js` (259, none skipped) and the tests that parse playback's source, all green.

### Controls, on `a71d40cd`, each restored and `git diff --exit-code` clean
Each `go test -count=1 -tags ts_omit_webclient,ts_omit_debugeventbus <package> -run '<the part's tests>' -v`, red exactly as predicted:
- K1, open.go's `if !positioned {` made `if !positioned || true {`: A1 and A2 red at their first assertion.
- K2, `positioned := false` made `positioned := o.from != 0`: A5 red, "could not continue its occurrence from frame 1323000: truncated_or_corrupt …".
- K3, `pre := eng.Snapshot()` before `beforeFinish` and the word's case read from it: B1 red, `seek_out_of_range`.
- K4, the word's case made `why != "" && s != nil && s.State() != engine.Playing`: B1, B2 and `TestASwitchWhoseEntryIsRefusedAtItsStartSaysAnotherEntryPlays` red.

### Gates
On `a71d40cd`, one session, 02:20 to 02:59: gofmt lists nothing; `make fmt vet test build-all` exit 0, 96 packages `ok`, none `FAIL`, fmt changing nothing; `make vet` for linux/386 and linux/arm exit 0; `make docs-check` ok; `qualification-version -base b181e329… -head HEAD` OK; both overlay runs pass, no CI PASS line missing, no SKIP; the new and changed tests at `-race -count=5` ok; `TestEveryCitedTestNameExists` ok; `git diff --check b181e329… HEAD` empty.
