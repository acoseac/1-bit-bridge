## 2026-12-09 — B1282: five commands stop ignoring a stray argument

### The failure

Go's `flag` stops at the first argument that is not a flag and leaves it, and everything after it, unread, and
`cert info`, `cert rotate`, `doctor`, `serve` and `update` never looked at what was left. A config path that reached
the bridge split in two (PowerShell reads the typographic quotes ’ and ‘ as single quotes, so
`--config 'C:\Users\O’Brien’s Dir\bridge.yaml'` arrives as `--config C:\Users\O` plus `Briens Dir\bridge.yaml`; any
shell's mis-quoting does the same) was read at the shortened path, the tail dropped without a word and every flag
after it unparsed. On a fixture of two configs that load, `D/O` with certificate pair A and the intended
`D/O’Brien’s Dir/bridge.yaml` with pair B, update checks off in both, at bc7d4d39: `cert info` printed pair A's
fingerprint, exit 0; `cert rotate` left the `--yes` after the tail unparsed and asked, exit 1 at the declined prompt;
`doctor` graded `D/O`, exit 0; `serve --validate-config` said "config ok" of `D/O`, exit 0; `update` read `D/O`'s
switch with its `--check` unparsed, exit 1; plain `serve` reads the shortened path (with no file there: exit 2 and
one `config load failed: no config at <path>` line).

### The change

`refuseStrayArgument` (`cmd/bridge/configpath.go`), called right after each command's `fs.Parse` and before any
config read, prints `<command>: unexpected argument "<arg>"` and `<command> takes flags only. If "<arg>" is part of a
path, quote the whole path so it arrives as one argument; nothing after it was read.` for the first argument left.
`cert info`, `cert rotate`, `doctor`, `update` and `serve --validate-config` then return 2, before any config is read.
Plain `serve` prints the same two lines and goes on exactly as before: the same config read, exit code and output.

### Why a new helper

`backup.go`'s refusal and `refusePositionalScope` / `refuseFilterPositional` (`upscale.go`) go on to tell the
operator to give the scope with `--filter` or `--path`, and that an empty scope is the whole library: false for the
five, which take no scope. They are not reused and not changed.

### Why plain serve warns and goes on

A running service must not be stopped by this change. An invoker the repository cannot see (a hand-written unit, a
scheduled task, a user's wrapper) may pass `serve` a stray word, and a refusal would sit in `serveCmd`, before
`runServe`, where the crashed-install and probation rollbacks live; the updater's candidate check runs its own argv
(`serve --validate-config --config <path>`), not the unit's, so a unit with a harmless trailing word would pass the
check, install, and then exit 2 at every start with no rollback. The harm this closes is in the verification
commands (a wrong fingerprint, a wrong "all clear", a wrong "config ok"), and `serve --validate-config` refuses.
Plain `serve` still reads a split path at its shortened form, as before, and now says so on stderr, where the
journal or the log keeps it. Where `--validate-config` itself comes after the split it is unparsed, and the command
is plain `serve`, which warns.

### The census

At bc7d4d39 no invoker in the repository passes one of the five a positional argument: the systemd unit
(`internal/packaging/systemd.service.tmpl:8`, `serve --config "<path>"`), the launchd plist (`launchd.plist.tmpl:8-14`,
three strings), the Windows Startup launcher (`startup.cmd.tmpl:6`), the detached start `bridge init --start-now`
makes on Windows (`spawn_windows.go:35`, `serve --config "%s"`), the Windows service (`service_windows.go:93-94`), the
image (`Dockerfile:211-212`, `serve --config /data/bridge.yaml --init-if-missing`), the updater's candidate check
(`internal/updater/configcheck.go:113`), the installer (`scripts/install.sh:1445`,
`update --yes --config "$ru_config"`) and its fake, the Makefile's `run`, the Windows deploy scripts, the test that runs a built binary
(`serve_probation_kill_unix_test.go:41`), every test call of the five (`certInfoCmd` 6, `certRotateCmd` 5, `certCmd`
1, `doctorCmd` 19, `updateCmd` 2, `run(` with the five 14, `runCapture` 9, `runCLI` 5, `runDoctor` 5,
`runSecondServe` 2, `runSettingsCheck` 8, `bootServe` 41), and the 660 commands of the five in the tracked Markdown's
code, 16 of them not plain flags and none a positional (a trailing `&`, usage brackets, prose). `compose.yaml`, the
workflows and the Linux deploy script run none of the five. It cannot see units and tasks written by hand on a host,
the hosted tenants' units or a user's wrapper. `TestInRepoLaunchersPassNoPositionalArgument` holds the eight
launchers this repository writes to flags alone from now on, the config's value in double quotes in the four lines a
shell or systemd splits into words.

### Left for a follow-up

The other commands that take flags only and leave what follows them unread: `pair`, `scan`, `status`, `health`,
`token list`, `artwork`, `manifest`, `tsnet`, `variants move`, `init`, `start`, `stop`, `restart`, `logs`.

### Red first and the controls

Linux amd64, Go 1.27.3, the release tags, `-race -count=1 -v`, each run predicted in writing. On bc7d4d39's production
code (the tests' commit, 4145131c): `TestFlagsOnlyCommandsRefuseAStrayArgument` red in its nine rows (`cert info`,
`doctor`, `serve --validate-config` and `doctor` after `--` exit 0 where 2 is wanted; `cert rotate`, `update` and
`update` with two strays exit 1; plain `serve` and `cert info` with the argument first fail at the stderr comparison
alone), `TestEachFlagsOnlyCommandCallsTheStrayArgumentRefusal` red in its five (no call), and
`TestFlagsOnlyCommandsTakeAPathWithASpaceAsOneArgument` (6) and the launchers' test (8) green. At the fix (9b0f70f8) all
32 green, and the 56 tests of the eight files that drive the five green. Eight controls, each an unstaged mutation of
the fix restored from HEAD, the tree checked clean after each: C1, the call out of `doctorCmd`, reddened the two
`doctor` rows and the pin's `doctor`; C2, out of `serveCmd`, `serve --validate-config` (exit 0) and plain `serve` (at
stderr) and the pin's `serve`; C3, an inline check in `certInfoCmd` printing the same words, the pin's `cert info`
alone; C4, `updateCmd`'s call moved below its config load, the pin's `update` alone, by order; C5, the helper testing
`fs.NArg() <= 1`, the five rows that leave one argument unread; C6, `now` after `serve` in the systemd unit, that
launcher's row alone; C7, the operands swapped, plain `serve` alone, at stderr; C8, ` && *validateConfig` removed,
plain `serve` alone, at stderr (its reference exits 2, so the exit and stdout checks pass).

Since 8ec688c9 the three rows of `TestFlagsOnlyCommandsTakeAPathWithASpaceAsOneArgument` that passed for either config tell B from A, and none stopped: `cert rotate` asks for B's fingerprint before its prompt, none of A's, and the declined prompt's whole `Aborted.` line; `doctor` asks for the ok badge on its `config-file` line naming B's path and on its `data-dir` line naming B's data dir, exit 0 or 1; and `serve --validate-config` first makes A refuse (a key the decoder does not know: exit 78 and that reason) and then takes B, exit 0; four controls, `cert rotate` and `serve --validate-config` handed A's path and `doctor` given A's settings, or settings that do not load, at B's path, left 7b54b7bf's rows green and turned these red at the fingerprint, exit-0, `data-dir` and `config-file` assertions respectively.
