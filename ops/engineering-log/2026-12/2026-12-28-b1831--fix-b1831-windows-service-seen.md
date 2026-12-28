## 2026-12-28 — B1831: on Windows the menu sees the installed service, and never offers the wipe beside it

An owner installs the bridge as a Windows service from an administrator's terminal, and later runs `bridge` in an
ordinary one. The menu did not see the service there, and offered to delete the settings it runs on. The rule is in
`.claude/rules/config-lifecycle.md`, in the entry on `Uninstall`.

### On 4387394e, which this builds on

- **The menu said "not installed" beside a registered service.** `InstalledKind` asked the service manager for all
  access, which Windows grants to an administrator's terminal alone, and took the refusal for no service. "Uninstall
  (clean local state)" then went straight to the offer of the wipe, and WIPE deleted the settings, certificates and
  pairings of a service that was still registered.
- **With an older Startup launcher beside the service it said "auto-start (Startup folder)".** The uninstall removed the
  launcher, was refused the service, took that for nothing to remove, said "service uninstalled." and made the same
  offer.
- **`UninstallWindowsService` took every failed open for "already removed"**, a refused one too, and took a deletion it
  had only asked for as done.
- **An error was lost on the way.** A launcher or a unit file whose look failed for any reason was "not there", and
  `Uninstall`, `Stop`, `Start`, `Restart`, the menu and `bridge update` dropped the error that `InstalledKind` did give.

The archive's record of 2026-09-23, "Uninstall no-opped on a system install and the menu wiped anyway"
(`ops/engineering-log.md:10387`), says that the Windows arm already kept a service left behind from reading as a clean
uninstall. It did for a stop or a deletion that failed, and not for a refusal.

### Settled

- **The kind comes from the check `bridge logs` has used since B618** (`CheckWindowsInstall`), with that check's two
  rights, which a standard user holds. A registered service is the kind, whatever lies beside it. Only where the service
  manager says that there is no such service does the launcher count.
- **What could not be told is an error, never "not installed".** That is a service manager or a service that refuses or
  does not answer, a check that ran nothing, and a launcher or a unit file whose look fails for another reason than its
  absence. `Uninstall`, `Stop`, `Start` and `Restart` answer with that error, and `Uninstall` then removes nothing.
- **The service is removed where it is the kind found, the launcher always, and both errors are answered.** Only a
  service that does not exist is nothing to remove. The removal opens it, stops it, asks for its deletion, closes its
  own handle, which holds the deletion up, and waits up to ten seconds until the service is gone. One that is still
  there then is an error, and so is any step that fails, but for a deletion asked for before, which is waited for in the
  same way.
- **The menu asks again before it offers the wipe, and once more after WIPE was read, directly before the deletion.** A
  service that is there, or a check that could not tell, withholds the wipe. So does an uninstall that was declined or
  that failed, whatever a check says. Each says why, and ends with 1. "service uninstalled." is said once the first of
  the two checks has found none.
- **The reason says what is known.** After a removal that failed it does not call the service installed, since it can
  be the launcher alone that is left. Where the kind found last is the Windows service and the terminal is not an
  administrator's, it adds what the removal takes.
- **Neither "running" nor elevation decides, nor whose settings the service uses.** One by the bridge's name is enough.
- **Each decision about Windows is made in a file that builds on every host** (`internal/packaging/windows_install.go`)
  and is handed Windows's calls, with the rights they ask for, so that a test anywhere runs the path from the question
  to the kind. A function that is handed the finished answer could not have shown this fault.

### What else is different

- In an ordinary Windows terminal beside a service the menu has the service's rows, and no longer offers to start a
  second bridge or to install one. Its start, stop and restart, and `bridge start`, `stop` and `restart`, are refused by
  Windows and say so with "(need admin?)". The three commands used to say that no service was installed.
- `bridge update` there, once it has installed a version, offers the restart; with `--yes`, or a yes to its question, it
  tries it and ends with 1 and that refusal. It used to end with 0 and "no service unit installed". The version stays
  installed, as before.
- A check that could not tell leaves the menu the rows of a bridge with no service, as before.
- On macOS and Linux the first unit file that cannot be checked, the user's and then the system's, decides, even where
  the system's is there. With no home folder known, `bridge start`, `stop` and `restart` say that they could not tell
  what is installed.

### Tests

Fifteen new tests have 92 cases. A first commit only put in the seams, with the old behaviour behind them, so that a
case fails for what the bridge does and not for a missing name. On it 54 of the cases were red, in 13 of the tests:

- the detection: `TestAStandardUserIsToldOfTheService`, `TestAServiceThatCannotBeCheckedIsNotNoService`,
  `TestALauncherThatCannotBeCheckedIsNotNoLauncher`, `TestAUnitFileThatCannotBeCheckedIsNotNoUnit`, and
  `TestInstalledKindReadsTheUsersUnit`, which runs `InstalledKind` itself over a home folder of its own;
- the removal and the other calls: `TestEachWindowsKindIsRemovedAsWhatItIs`,
  `TestUninstallRemovesNothingItCouldNotTell`, `TestTheServicesRemovalSaysWhatItDid` and
  `TestALifecycleCallOverAKindItCouldNotTellIsAnError`;
- the menu: `TestTheWipeIsWithheldWhereAServiceCanBeThere`, where WIPE waits in the input behind every answer and four
  files of the settings are compared byte for byte, `TestAWindowsServiceLeftThereAsksForAnAdministrator` and
  `TestAnUntoldServiceIsNotShownAsNotInstalled`;
- `bridge update`: `TestAnUpdatesRestartSaysWhatItFound`.

The other two hold what has to stay: `TestTheWipeIsCarriedOutWhereNoServiceIsThere`, and
`TestDecliningTheUninstallSaysWhatItDid`, which pins every word a declined uninstall prints.

Two more run on Windows alone: `TestOnlyDoesNotExistIsAMissingService`, and `TestInstalledKindAsksWindowsItself`, which
asks the real service manager and changes nothing.

Three older tests of the menu now stand in for the check, which would have read the host: the one that a true removal
still wipes, the one on the words of the offer, and the prompt's. `TestBothInstallArtifactsAreReported` expects the
error of a launcher whose path cannot be made.

### Controls

Eighteen controls, each one change to the code with its red cases predicted by name before the run, ran over 669 cases
of the two packages. Each was a changed copy of one file that go's `-overlay` put in its place, so the tree never held
one. The predicted cases were red, each time, and no other:

- the launcher put before a registered service: the two cases with both;
- all access asked for again: the standard user's four, and the four of a launcher that cannot be checked, which ask as
  that user too;
- the detection's error dropped: on Windows the ten cases of a service that could not be told and the two of a launcher
  with no service beside it, and of the unit files the four that could not be checked and the test over a home folder;
- the menu's error dropped: the status line, and the six cases in which a check cannot tell;
- the error of the service's removal dropped: the two in which it is refused; a refused open taken for a missing
  service: that one; the wait left out: the four that reach it;
- no check before the offer: the seven cases where that check finds a service or cannot tell; no check after WIPE, and
  that check made before the line is read: the five where the answer changes in between, each time; "service
  uninstalled." said before the check: the three where a service is found, or cannot be told, after a removal;
- a removal that failed goes on to the check, and so does a declined one: three cases and four, with the older test of
  each among them;
- the detection's error dropped by `Uninstall`, by `Stop`, `Start` and `Restart`, and by the update's hint: one case,
  three and one;
- the kind that the check before the offer or after WIPE found not kept: the three it adds the administrator's sentence
  to.

One prediction was two cases short on its first run. A declined removal that goes on also reddens the cases of
`TestEveryQuestionIsAskedWithItsOwnSignals` which hold that it asks nothing more. And in one run of that control
`TestMenuDoctorPreviewsSetupOverAnInstallThisUserCannotRead` failed too: another test process beside it had the default
ports. Run by itself the control reddens its four cases alone.

### After the review

Windows answers a network folder it cannot reach with an error that Go counts as "does not exist". So a Startup folder on
a share that is away read as no launcher, and the wipe was offered. The check and the launcher's removal now ask
`fsutil.NotThere`, which knows that error. Two cases more in `TestALauncherThatCannotBeCheckedIsNotNoLauncher` and one
new test, `TestALauncherOutOfReachIsNotRemoved`, hold it; with the old question put back, the case without a service and
the new test failed, and nothing else in the package. `TestLifecycleNoService` now simulates its check, where it had
taken a check that could not tell for no service.

### Checks

The numbers here are from before the review's change.

On go1.27.5, linux/amd64, with the release tags and `-race`: the new tests twenty times over, all of
`internal/packaging` (47 pass) and all of `cmd/bridge` (2,018 pass; 9 skip, for want of root, of a volume that folds
case, of sox, or of ports handed out in order). The tests ran in parallel processes, each test once. `go vet ./...` is
clean, and so are `go vet` of both packages for macOS and Windows, gofmt and `make docs-check`. `make test` and
`make build-all` were not run.

Nothing was run on Windows or macOS, and no real service was installed or removed.
