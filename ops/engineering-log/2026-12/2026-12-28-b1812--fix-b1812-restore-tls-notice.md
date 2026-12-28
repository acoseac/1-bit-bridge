## 2026-12-28 — B1812: a restore says when its settings look for the certificate somewhere else

`bridge restore` ended with "Start the bridge service." also where that start would have made or used another
certificate, which every paired phone refuses. Now it says so there, and how to keep the right one. The rule is in
`.claude/rules/backup.md`, after the line on the snapshot's database, and its reasons are in
`ops/History-rules-cli-serve.md`.

### On 71208d4e, which this builds on

The real program was taken through the whole story, on loopback, with the certificate a phone would pin read from the TLS
handshake: serve, take a snapshot, move that machine's folders away, `bridge init` in the same place, restore, start.

- **Paths of its own on the machine that is gone, ordinary settings here.** The restore said to start the bridge, and the
  start served a new certificate.
- **Ordinary settings there, paths of its own here.** The same words, and the start served the certificate that
  `bridge init` had left in the data directory.
- **Ordinary settings on both.** The start served the certificate the phone knew.

### Settled

- **The restore says it, and does nothing about it.** It refuses nothing new, writes no file where the snapshot's settings
  say, and leaves `bridge.yaml` alone. The long form has the reasons.
- **The look comes after the restore, in the command**, at the settings that are in place by then. So it needs no reading
  of the snapshot's own settings, and `internal/backup` did not change.
- **"Restore complete." is written before anything is read**, so a read that waits holds up the rest of the line alone.
- **With two files at the settings' paths, a start "uses" them "or fails if that key does not match that certificate".**
  The start refuses such a pair, and it does fail where one of the two settings names another machine's file.
- **The load of the settings has a bound as well**, since it can wait on a library folder.
- **The load is `loadCLIConfig`'s.** The first full run of `cmd/bridge` failed at
  `TestNoSubcommandTailBypassesLoadCLIConfig`, which refuses `config.Load` in a command's file. Its list of exceptions
  takes whole files, and this one has three commands with a `--config` flag.

### Tests

Seven tests have 22 cases. They run the command on an install with real pairs and compare everything it prints. Then they
follow its advice, and ask serve's own function which certificate a start uses, once so and once on the settings as
restored. A first commit holds the tests alone, and a second makes their old folder go away as on a new machine. On both,
12 cases were red, each for the missing words alone: the seven whose settings look elsewhere, a snapshot without a pair
on an install that has one, the two with a named pipe, the config given by a relative path, and the order of the two
halves of the line. Ten were green, since they hold what has to stay: the six whose settings lead to the pair, the three
with no whole pair here, and the refused restore.

No older test was changed.

### Controls

Nine, each one change to `cmd/bridge/backup.go`, over the 58 restore tests of `cmd/bridge`. They ran on the fix as first
committed, and again on the final code through go's `-overlay`, with the red cases written down by name. Red were exactly
these:

- a notice only where both paths differ: the four cases in which one does;
- no comparison of the files' bytes: the links to the pair, and the pair still in place;
- the pair here not asked for: the three cases with no whole pair, and one older row, "the data dir reached through a
  link" of `TestRestoreEffectiveDataDir`. That one was not foreseen in the first run. Its restored settings spell the data
  directory through a link, so the paths differ, and its install has no pair;
- the certificate here asked for alone, and the key alone: the one case each; either of them enough: both cases;
- always the old sentence: all 12;
- the settings in place before the restore asked for the paths: all 12;
- the look before "Restore complete.": the test of that order alone.

Two more were made for the bound. With a plain read in place of `readSmallFile`, which refuses a named pipe, the command
still ended, after seven seconds, and said that the file could not be read. With no bound either, it had not ended after a
minute. A case added after the review, a file of more than 1 MiB at the certificate's path, is red at once with that plain
read.

### Left as it is

- A question before the restore that a pair here will be replaced, half a pair in a snapshot, and a key that does not
  match its certificate.
- A warning that a load of the settings logs, about a variable that does not parse for instance, now comes up once more on
  stderr after the restore.

### Checks

The real program again, with the change: in the first two stories it printed the notice, and with both settings set as it
says the start served the certificate the phone knew. The command it gives ran in `sh` as printed, in a folder with a
space in its name. The third story ended as before.

On go1.27.5, linux/amd64, as an ordinary user and with the release tags, under `-race`, every listed test once, in shards:

| Package | Tests |
|---|---|
| `cmd/bridge` | 2,037 pass, 9 skip |
| `internal/backup` | 363 pass, 3 skip |
| `internal/tls` | 63 pass |

The skips are for want of root, of sox, of a volume that folds case, of a full one, or of ports handed out in order, and
two helper processes. The seven new tests also ran ten times over. `gofmt -l` lists nothing, `go vet ./...` is clean, and
so is `go vet` of `cmd/bridge` for Windows and macOS; `make docs-check` passes. Nothing was run on Windows or macOS.
