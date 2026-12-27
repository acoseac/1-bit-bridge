## 2026-12-27 — B1878: nine more commands refuse an argument they would not have read

`flag` stops at the first word that is not a flag, and leaves it and everything after it unread. B1282 and B1868 made
six commands refuse what is left. These nine went on without it, so a flag typed after a word was dropped without a
sound. The rule is in `.claude/rules/cli-serve.md`.

### On 48b91f49, which this builds on

- **Five take flags only**: `artwork`, `init`, `scan`, `tsnet logout` and `variants move`. With `word --dry-run` at
  their end, `artwork --gc` removed the cover it should have listed and `variants move` moved the file. With `word
  --config OTHER`, `scan` scanned the install found without `--config`, and `tsnet logout` asked to wipe the tailnet
  state of that one, and wiped it once confirmed.
- **Four take one word**: `restore`, `token rotate`, `token expire` and `token revoke`. `restore --yes SNAPSHOT
  --config OTHER` restored over the install found without `--config`. `token revoke A B` revoked A alone and said so
  for A alone, so the device behind B kept its access.

### Settled

- **The five call `refuseStrayArgument`** right after `fs.Parse` and return 2: `artwork` before its usage lines, which
  stay for a call with no word, and `tsnet logout` too, which still returns 1 for a flag it does not know.
- **The four have a helper of their own, `refuseSecondArgument`**, since "takes flags only" is not true of them. It
  names the second argument, and says that the command takes one word, that its flags go before it, that a path with a
  space is quoted and that nothing was done. A call with no word is answered as before, word for word.
- **`token expire` asks before its rules for `--in` and `--clear`**: `token expire ID --in 24h` was told to give
  `--in`, and is now told where it goes.
- **Nothing in the repository used a form that is now refused, and no text showed one**: the installer, the setup and
  deploy scripts, the service files, the launcher menu, the console's help, the processes the bridge starts of itself,
  the workflows, the documents and the tests were read for it. One hint is the exception, and an old one: `bridge
  doctor` prints the folder of `variants move --to` without quotes. For a folder with a space in its path that command
  was refused before, as if its `--confirm` were missing, and is now told to quote the path.

### Left for a follow-up

`pair`, `token list`, `tsnet auth`, `tsnet status`, `status`, `health` and `logs` still leave an argument unread, and
so do `start`, `stop` and `restart`, which have no flags. The doctor's hint above still lacks its quotes.

### Tests and controls

B1282's tests take the five, and no longer count the commands in their names. Their launchers' test takes the three
lines of the repository that run `init`. `TestARefusedArgumentChangesNeitherInstall` makes 14 calls, each over two
throwaway installs that hold the same two tokens, one found without `--config` and one that `--config` names: every
file of both stays byte for byte as it was, none is new, and both tokens still open both. Where the command opens the
library database, a track names a cover and a rendition, no track names a second cover, and a snapshot is older than
the live config and database. `TestFlagsBeforeTheWordReachTheInstallTheyName` is its guard: with their flags first, the
nine do their work on the install they name and on no other. `TestACallWithNoWordIsAnsweredByItsCommand` holds what the
four, and `artwork` without `--gc`, say when they are handed no word.
`TestEachOneWordCommandCallsTheSecondArgumentRefusal` pins the new helper's place. On 48b91f49's code 31 of the 83
cases of `cli_stray_argument_test.go`'s nine tests were red, the files really gone or rewritten; the other 52 hold what
has to keep working.

Five controls, each one change to a file, were red where predicted and nowhere else:

- the call taken out of `token revoke`: its two cases over the installs and its row in the source check;
- the call taken out of `scan`: its row in the list, its case over the installs and its row in the source check;
- `restore`'s call moved below the config's load: its row in the source check alone, since what it prints and leaves
  is the same;
- `token expire`'s call moved below its rules for `--in` and `--clear`: the case with `--in` after the ID, and its row
  in the source check;
- the new helper made to refuse a call with no word too: the four commands' cases of the test that hands them none.
