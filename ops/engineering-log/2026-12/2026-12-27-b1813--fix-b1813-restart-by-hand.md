## 2026-12-27 — B1813: a service manager's variable alone no longer makes a bridge a service

The console offers "Restart now" where something starts the bridge again after it exits, and "Stop now" where nothing
does. On macOS and Linux `supervision.IsSupervised` decided that by asking whether a variable of launchd or systemd was
set. Every child process inherits those, so a bridge started by hand in a terminal could be offered "Restart now": it
exited, and nothing brought it back.

### Measured

- **macOS**: a shell inside a desktop app has the app's own label in `XPC_SERVICE_NAME`
  (`application.com.example.app.314812687.314812694`), not `0`. A shell over SSH has none. The parent of a process that
  launchd started is PID 1.
- **systemd 259**: in a unit, the process that systemd started has a `SYSTEMD_EXEC_PID` equal to its own PID. A child of
  it has the same `INVOCATION_ID` and the same `SYSTEMD_EXEC_PID`, and another PID.

### Settled

`startedByServiceManager` holds each manager's variable to a PID as well:

- **launchd**: `XPC_SERVICE_NAME`, trimmed, is not empty, is not `0` and does not begin with `application.`, and the
  parent is PID 1. The label is not enough, since a job's children inherit it. Neither is the parent, which is PID 1 too
  for a bridge that a closed app window left running.
- **A systemd service**: `INVOCATION_ID` is set, and `SYSTEMD_EXEC_PID` is our own PID or is not there. systemd sets it
  since version 248 (systemd.exec(5)). One that is there but empty, or that is no number, is no match.
- **systemd socket activation**: as before, `LISTEN_FDS` above 0 and a `LISTEN_PID` that is our own PID.

An installed bridge is recognised as before. The unit and the plist that `bridge init` writes start the binary directly,
and so does the unit in `ops/deployment-runbook.md`. After an update or a rollback it is the manager that starts the
bridge again, never the process that exits.

### What still comes out wrong

- **"Stop now" where a restart would come**: a bridge that a wrapper script starts without `exec`, which used to be
  offered "Restart now", and, as before, one in a container, where none of the variables is set.
- **"Restart now" where none would**: a child on a systemd that sets no `SYSTEMD_EXEC_PID`, or whose wrapper removed it;
  on macOS a child with a job's label whose own parent has gone, so that PID 1 became its parent; and a unit or a job
  that is not set to start its process again, which nothing here asks.

### Left for a follow-up

The automatic installer of updates does not ask `IsSupervised`. Where it is on, which is not the default, a bridge
started by hand exits to be restarted all the same, and stays down until somebody starts it.

### Tests and controls

`TestStartedByServiceManager` has the 14 cases of the test it replaces, with their answers, and 12 new ones. It hands the
rule an environment, a PID and a parent's PID, so no answer depends on the runner, and every launchd case has PID 1 for
a parent but the two that are about the parent. With the old conditions in the new function 7 of the 26 were red: the
installed job's label in a child, a desktop app's label (three cases), and a `SYSTEMD_EXEC_PID` that is our parent's, no
number, or empty. `TestIsSupervisedAsksAboutThisProcess` calls `IsSupervised` with the real environment and the real
PIDs, and two of its four assertions were red.

Four controls, each one change to `supervision_unix.go`, were red where predicted and nowhere else:

- the test for `application.` taken out: a desktop app's label under PID 1, plain and in white space;
- the test for the parent taken out: the installed job's label in a child, in both tests;
- the comparison with our own PID taken out: the three cases of a `SYSTEMD_EXEC_PID` that is not ours, and the second
  test's one that is our parent's;
- one that is not there taken for a mismatch: the two cases with `INVOCATION_ID` alone, and the same in the second test.

### Checks

On go1.27.5, linux/amd64, with the release tags: `internal/supervision` passes, and `go vet` of it is clean for Linux,
macOS and Windows. So do the three tests of `internal/admin` that read the answer (they set it themselves) and
`make docs-check`. `make test` and `make build-all` were not run, and nothing was run on macOS or Windows.

The new code was not run under a real systemd or launchd. A shell that set the two variables as systemd.exec(5)
describes them stood in for systemd: the process it became by `exec` answered yes, and a child of it no.
