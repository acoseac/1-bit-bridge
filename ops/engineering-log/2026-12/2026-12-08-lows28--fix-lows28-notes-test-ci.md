## 2026-12-08 — LOWS28: B1240's and B1251's Lows, and the Windows runner's CPU

Branch `fix/lows28-notes-test-ci` from main e6f56961 (local `main`: no remote here); no production line changed. Every
run: Linux amd64, Go 1.27.3, the release tags, TMPDIR on disk, no `BRIDGE_` or `CMDBRIDGE_TEST_` variable inherited.

*Withdrawn in round 4, below: the README and `docs/docker.md` text this paragraph describes is no longer in this PR.*

Upgrade step 3 (README, `docs/docker.md`): the key checks named their paths bare (`-in <cert>`, `-in <key>`), in double
quotes (`dd "if=<key>"`), which the host's shell expands, or in single quotes with no rule for a `'` in the path
(`cat '<key>'`); each path is single-quoted now, each `'` in it written `'\''`. In `sh`, `cat` and `dd` of a scratch
`o'n$x.key` so written exit 0 (the old `cat '<key>'` is a syntax error, the old `dd` opens `o'n.key`), and both
`openssl` commands, on a pair `openssl req -x509` made so named, print one key. On Windows the step runs in a new
PowerShell session as the bridge's account (LocalSystem's through PsExec), drops the two variables in a command of its
own (as a prefix, `Remove-Item` took `bridge …` as its arguments), and runs the bridge's own binary on the config it
starts with, both full paths as `sc.exe qc` or the launcher's `start` line names them; step 4 runs where the service's
variables are set, not in that session. No PowerShell ran here, so that sequence is unchecked.

`TestServeTLSPathEnvironment` asked only that no `pair/` stood beside the config, while its decoy rows name
`$dir/decoy.crt` and `$dir/decoy.key`: each row now requires the config's directory to list `Music` and `bridge.yaml`
alone, after the check and after serve. K1, overlays on 80d71089, predicted in writing: `serveConfigRefusal` first
writing an empty `stray` beside its path failed all 13 leaves, after the check and after serve, naming `stray` (the
linked rows through their link); the same write in `runServe` just before that call failed all 13 after serve alone.
With main's test overlaid, both passed all 13; with no overlay, all 13 pass.

The B1251 intros (`backup.md`, `History-rules-cli-serve.md`) now say `cli-serve.md` keeps its other backup and restore
entries, the shared data-dir and config lock-order rules among them: a moved entry binds `bridge doctor` and serve's
start. `gate.yml`'s `cross-platform` job logs the runner's processor first, before checkout, on Windows alone and unable
to fail the job: golang/go#81238 (exception recovery on windows/amd64 corrupting the Go heap; its report names AMX) is
the likely cause of backlog B1182's two crashes. The step's output is CI's: nothing here runs it.

On 86d09112, this entry's parent, the census and qualification tests (`-count=1`), `-race -count=3` (three passes for
each of the 13 TLS and six settings-check leaves, 57, no skip or fail), the four source guards, `make docs-check`,
both test compiles, the YAML and `git diff --check` passed; `make fmt vet test build-all` on the final head is the PR's.

### Round 2

*Withdrawn in round 4, below: the README and `docs/docker.md` text this section describes is no longer in this PR.*

On 837a8ccb: b35ea51c (README, `docs/docker.md`), then this section and the corrections above. Steps 1, 3 and 4 wrote
`--config <your bridge.yaml>` bare, which splits at a space such as macOS's `Application Support`: each command then
takes the path's first word as its config and drops the rest, failing where that word names no file and going on with a
config it does name. Each is `--config '<your bridge.yaml>'` now. One rule stands above the steps, in place of step 3's
three: each `<…>` of steps 1, 3 and 4 is the file's absolute path in its single quotes, where a `~` is not expanded,
each `'` written `'\''` in sh or `''` in PowerShell (the `openssl` rule had named sh's alone, steps 1 and 4 had none,
and nothing asked for the Windows key's full path, though `ReadAllBytes` resolves a relative one against the process's
working folder). Step 3's Windows sentence shows `& '<bridge.exe>' cert info --config '<your bridge.yaml>'`, with both
paths from `sc.exe qc` or the launcher's `start` line without their double quotes and each `%%` there one `%`.
`docs/docker.md` names both shells. The test is unchanged: both linked rows link the config's directory
(`cmd/bridge/main_test.go` 372-376).

On b35ea51c, this entry's parent, `make docs-check`, the census test (`-count=1`) and `git diff --check` passed. In
`sh`, `serve --validate-config` exited 0 on a scratch config whose path holds a space, a `'` and a `$`, `--config`
written as the rule says; written bare on a spaced path, it exited 1 where the first word names no file and 0, on the
wrong file, where it names another config. No Go file changed.

### Round 3

*Withdrawn in round 4, below: the README and `docs/docker.md` text this section describes is no longer in this PR.*

On cfb3e094, round 2's head with main merged into it, B1282 among what main brought: 34af1050 (README,
`docs/docker.md`), then this section. Step 4 left the new release's check to an installed 0.2.3 or later's own
`bridge update`. The `update` of 0.2.3 and 0.2.4 predates B1282: it reads a path the shell split at its shortened form
and hands the candidate that path (`<candidate> serve --validate-config --config <bridge.yaml>`,
`ops/deployment-runbook.md` 743-746), and the candidate, seeing no stray argument, checks that file, so the check can
pass on another config. Step 4 now has the operator run the check with the new release's binary at its absolute path,
since a bare `bridge` can run the installed release, and require exit 0 and the new version on its `config ok:` line
(`cmd/bridge/serve_check.go` 115), before an installed 0.2.0 to 0.2.4 runs
`bridge update --config '<your bridge.yaml>'`, whose `--config` stays because an updater without one takes a
`bridge.yaml` in its working directory first (`cmd/bridge/configpath.go` 47-52); from 0.2.5 on, `bridge update` makes
the check and refuses a stray argument. Step 5's snapshot came after that update before this round, as on main; step 4
now has it taken first, since the update's restart prompt defaults to yes (`cmd/bridge/update.go` 239-243) and the new
release may then migrate the library's database. The rule above the steps and its two copies in `docs/docker.md` add
that PowerShell reads `‘`, `’`, `‚` and `‛` as it reads `'`, each then written twice: two of them side by side read as
one, so the path arrives as one argument naming another file. Steps 1 and 3 still hand the path to the installed
release, which before B1282 reads a split path at its shortened form; written by the rule, the path stays whole, and
step 4's new binary refuses a split one. The pre-B1282 behaviour is B1282's record
(`ops/engineering-log/2026-12/2026-12-09-b1282--fix-b1282-stray-arguments.md` 5-15) and the updater's argv. The PR body
no longer says the steps fail closed through an older updater.

On 34af1050, this entry's parent, on Go 1.27.5, `make docs-check`, the census test (`-count=1`) and `git diff --check`
passed. Nothing ran the steps, PowerShell or an older updater here. No Go file changed.

### Round 4

On 4c407971, round 3's head: 808d8ca8 (README, `docs/docker.md`), then this section. The upgrade-section change left
this PR by 808d8ca8 and is an item of its own: README's upgrade intro and steps 1, 3 and 4, and `docs/docker.md`'s step
3, are back as they stand at e4a14da3, so this PR no longer changes either file, and the paragraph on upgrade step 3 and
the Round 2 and Round 3 sections above describe text no longer in it. What stays: the TLS path test's rows and the B1251
intros.

On 808d8ca8, this entry's parent, on Go 1.27.5, `make docs-check`, the cited-name guard (`-count=1`), the census tests
(`-count=1`) and `git diff --check` passed. No Go file changed.
