## 2026-12-30 — B2023, part 1: a token that can only add music

One bridge is to receive music that another bridge of the same owner sends it. The sending bridge needs a credential for
that. The only kind there was is a paired device's token, and that one reads the whole library, the playlists and the
listening history. A machine that only ever adds files should not hold it. So there is a second kind, made with
`bridge pair --upload-only --grant ID --name NAME`, and listed and revoked on the command line and in the console. No
route takes one yet: that comes with the part that receives the music.

The hazard was a token that opens more than it says, or one that goes on working once it is revoked.

### What was rejected

- **A field in `tokens.json` that says "upload only".** A bridge that does not know the field takes the row for a whole
  device: an older program put back on the machine, or one that restores the backup. The tokens have a file of their own,
  which such a program never opens, and a row there needs an id that begins with `up_`.
- **A mode of `auth.Store`.** That store answers from memory, reads its file again only when the size or the time moved,
  keeps the last good copy while the file does not read, and writes when a token is used. For a phone each of these is
  right: a file that a root command left unreadable unpairs nobody. Here each lets a revoked token go on. The new store
  keeps nothing in memory, and a file it cannot read or judge refuses every token.
- **A bad row passed over.** The next write would drop it in silence, or carry it along. The file is judged whole before
  every look-up and every change, and nothing rewrites one that fails.
- **Going on without the file's lock**, as the console's own store does on storage that keeps none. Two writers without a
  lock can put a revoked token back. A make or a revoke fails there and says why.
- **A date of last use.** It would be a third writer. The lists show a dash.
- **The file in a snapshot.** Restored, it would bring back a token that was revoked since. A machine built anew makes its
  tokens anew, and a restore leaves the ones that stand (`docs/backup.md`).

### What the code needed for it

- The bounded wait for a file lock moved from `internal/adminauth` to `fsutil.WaitLock`, and both stores use it. What a
  write does without the lock stays each store's own.
- `bridge pair` and `bridge token` opened `tokens.json` for each of their commands. Now the config and the check of the
  data directory come first, and then the one store that is asked for is opened. With a damaged `tokens.json` a token of
  the new kind can still be made and revoked, and that file stays as it is to the byte.
- `bridge pair` passed over a stray word. `bridge pair --name iPad upload-only` made a whole device's token and answered
  0. It refuses any word left after its flags now, before it reads a config.
- `--grant` without `--upload-only` is refused, also when it is given empty. Passed over, it would make a whole device's
  token for a script whose variable for the other flag was never set.
- One call takes one `--grant`. Of two, Go's flag package keeps the last, so `bridge token revoke` would have left the
  first one's token in place and answered 0. `pair` and `token revoke` refuse a second one, the same word twice included:
  exit 2 and one line, before a config is read. The same call made again later still answers 0.
- Serve made the retention's sweeper inside the goroutine that runs it. It makes it before that now, so a test can ask the
  very function that serve goes by for the paired devices' ids.

### How it was checked

The tests of the command line and of the console were written first and run on code that had the store and not the
feature: all 13 of the command line's and 8 of the console's 9 failed, and so did the new cases for `pair` in the tests of
stray words. The ninth holds the Devices page to what it was while there is no such token. The cases of
`TestTokenListShowsBothKinds` that hold `bridge token list` to the letter passed as well. The two tests of a second
`--grant` ran on code that kept the last one, and failed.

The rest guards something the bridge already did not do, so each was shown red by a break of its own, and the refusal of
a second `--grant` was too. Each break was made alone on a copy built in through `go test -overlay`:

| Break | Test |
|---|---|
| a check answers from the copy of its first read | `TestEveryCheckReadsTheUploadTokensFile` |
| a file that does not read is answered from the last good copy | `TestAnUploadTokensFileThatCannotBeReadRefusesEveryToken`, in each of its cases |
| a read is skipped while the size and the time agree | `TestEveryCheckReadsTheUploadTokensFile` |
| a repeat for a grant adds a row | `TestATokenForAGrantThatHasOneReplacesIt` |
| the lock is taken after the read | `TestTwoWritersOfTheUploadTokensLoseNothing` |
| the id's prefix is not looked at | `TestAnUploadTokensFileIsJudgedWhole` |
| a second `--grant` is let through | `TestTokenRevokeTakesOneGrantACall` and `TestPairUploadOnlyTakesOneGrantACall`, and nothing else in `cmd/bridge` |
| the devices' check takes the tokens of the file beside it too | `TestNoRouteTakesATokenThatCanOnlyAddMusic` |
| `GET /v1/events` alone takes such a token | `TestNoRouteTakesATokenThatCanOnlyAddMusic`, once the request's own limit ends the stream |
| the poll of a pairing request compares no secret | `TestNoPairingTakesATokenThatCanOnlyAddMusic` |
| the checklist, the retention or the updater's gate gets both kinds | `TestWhatReadsTheDevicesHearsOfNoOtherToken` |
| a snapshot carries the file and a restore puts it back | `TestARestoreBringsBackNoRevokedUploadToken` |

The two tests of the `/v1/` routes ask a server that has the pairing links' codes and the event broker, as serve does.
Without them, redeem and the pairing events answer 404 before they look at what they are sent.

The Devices page was also rendered by the code before this change and by the new code, with no device and with three: the
bytes are the same.

One console is built by a test that only CI's `console-lan-routed` job runs, as root. `TestTheBoxsConsoleIsBuilt` builds
it through the same function without root, so what `admin.New` refuses there shows in every Linux run of the suite.

### Left open

- A field added to a row later is passed over by this version, and dropped at its next write. So a permission narrower
  than this one needs more than a field: this version has to refuse the row.
- On storage that grants no file locks such a token can be neither made nor revoked, and the message says so. Removing the
  file by hand ends every one of them at once.
