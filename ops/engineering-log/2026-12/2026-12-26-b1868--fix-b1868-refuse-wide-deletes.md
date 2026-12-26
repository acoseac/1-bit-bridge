## 2026-12-26 — B1868 and B1872: two commands stop removing more than was asked

`bridge manifest clear-missing`, and the `--gc` of four commands, could remove more than they were asked to. The
music files were never at risk: the first removes rows, with the converted files and waveforms of their tracks, and
the second orphaned converted files and waveforms, and rows. The rules are in `.claude/rules/cli-serve.md`.

### On 6dbc8ba4, which this builds on

- **`manifest clear-missing --yes FOLDER` purged every row marked missing in the library.** `flag` stops at the
  first word that is not a flag, and the command never looked at what was left. With `--yes stray --config OTHER` the
  `--config` went unread too, so the purge ran on the install found from the folder it was run in.
- **`upscale`, `optimize`, `render` and `analyze` removed the orphans under `--gc --dry-run`**: each takes its
  `--gc` branch before it reads `--dry-run`.

### Settled

- **clear-missing joins B1282's commands**: `refuseStrayArgument` right after `fs.Parse` and before the config is
  read, exit 2. A folder scope for it would be a feature, not this fix.
- **The pair is refused in `parseTranscodeArgs`**, which these four parse through and nothing else does, before a
  config is read, exit 2 (`refuseGCDryRun`). Its one line names both flags and says that `--gc` has no preview and
  that nothing was removed. No preview is built.
- **The check reads the values parsed**, so `--dry-run=false` and `--gc=false` are no conflict, and a command that
  defines only one of the two flags has none. A stray word is answered first, and alone.
- **`bridge artwork --gc --dry-run` is a real preview** and stays as it was.
- **Nothing in the repository used a form that is now refused, and no text advised one**: the service files, the
  launcher menu, the console, the setup and deploy scripts, the workflows and the documents were read for it.

### Tests and controls

B1282's tests take clear-missing as their sixth command and are renamed for it. Their fixture's admin port is now
ephemeral, since clear-missing asks a fixed one, the default included, whether a bridge runs, and one on the host
would have answered. `TestClearMissingRefusesAWordAfterItsFlags` runs the command beside two installs,
`TestGCWithDryRunIsRefused` each of the four over orphans old enough to go beside a file a row names, and
`TestParseTranscodeArgsRefusesOnlyGCWithDryRun` the parser alone, since a whole dry run needs sox or ffmpeg. On
6dbc8ba4's code 13 of their 51 subtests were red, the rows and the files really gone, and so were the parser's two
rows for the pair; the other 38 hold what has to keep working.

Six controls, each one change to a committed file, were red where predicted and nowhere else:

- the call taken out of clear-missing: its three refused cases, its row in the list and its row in the source check;
- the new check taken out of `parseTranscodeArgs`: the pair in both orders for all four, and the parser's two rows;
- clear-missing's call moved below the config's load: the case whose config is not there, and, once the file
  itself holds the change, its row in the source check (the first run used an overlay, which that check does not
  read);
- the pair's check put before the stray word's: the parser's row that has one;
- a check of whether a flag was given, not of its value: every `=false` case;
- no check that a flag is defined: a panic in the parser's test.
