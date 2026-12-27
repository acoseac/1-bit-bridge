## 2026-12-27 — B1873, B1874: the Windows scripts keep what the owner saved, and say which step failed

`setup-bridge-windows.ps1` wrote its own folder for converted files over the one the owner had chosen, or left a config
no bridge loads. And neither it nor `update-bridge-windows.ps1` nor `rotate-cert-windows.ps1` looked at how the programs
they run had ended. The rule and its reasons are in `ops/History-rules-build-ci-tests.md`.

### On 04bac710, which this builds on

- **Setup wrote `E:\temp`, or the folder `BRIDGE_VARIANTS` names, over a saved one** at every run, so new conversions
  went to the wrong disk. The runbook promised that it adds only what is missing.
- **With the default folder and any other `upscale` setting saved, it put a line at two spaces above lines at four.**
  That is no valid YAML: setup said "Done", and the bridge did not start again.
- **Read through a pipe, it glued what it added to the config's last line**, since a here-string loses its empty lines
  there. A fresh install made that way had a config the bridge refuses.
- **After a failed `go build`, update started the old program again and gave the new version as running.** It had
  stopped the bridge before it built. Setup went on to "Done".
- **After a failed `cert rotate`, rotate said that the fingerprint had changed** and asked for every device to be paired
  again.

### Settled

- **Each script keeps its steps in one function, called on its last line.** A failure ends it with exit code 1 and an
  error that names the step, run from a file or through a pipe.
- **Setup adds a folder only where none is saved**, on a fresh install or when `BRIDGE_VARIANTS` is set. It asks the
  program it has just built whether the new text loads before it writes it, and writes nothing when nothing changed.
- **Update builds beside the running program, and only then stops the task.** Where Windows does not let go of the old
  program, that one stays and is started again, and the error says that the update was not installed.
- **Rotate starts the bridge again whatever failed, and names every step that did.** `cert info` runs after a failed
  rotation too, since the owner then has to compare the fingerprint.

### What a host may already have

- A folder that setup wrote over stays as the config has it now: the owner chooses the right one again in the console.
- A config that setup broke is not repaired. Setup now ends there with an error and the bridge's own reason ("yaml: line
  8: did not find expected key"), and the line at two spaces has to be taken out by hand.

### Tests and controls

`deploy/windows/scripts_test.go` runs the three real scripts with `pwsh` in a throwaway install folder, both ways.
Stand-ins for git, go, `bridge.exe`, the scheduled task and the processes note every call in order. A step told to fail
leaves a believable result behind, so that only its exit code can stop the script. A real bridge answers the check of
the settings. Without PowerShell 7 the cases skip, and on CI they fail.

Of the 58 cases in 13 tests, 52 were red on 04bac710's scripts, which had been given `BRIDGE_ROOT` and nothing else. The
other six hold what has to keep working.

31 controls, each one change to a script, were red where predicted:

- one check of an exit code taken out, 13 times over: each time the case in which that program fails;
- the folder written always: a saved folder, and a config where no folder is asked for;
- two spaces always, and the folder's name put into the text of `-replace`: a block at four spaces, and a name with a
  quote and dollar signs;
- the new text written without asking the bridge, the bridge asked about the old file, and the file beside the config
  left there: both cases of a text that is refused;
- the config's file replaced instead of written: the config that is a link;
- setup's and update's steps taken out of their function: a build that leaves no program, and the script cut off on its
  way through the pipe.

The same change to rotate turned nothing red at first, since each of its steps catches its own failure. What its
function prevents is a script cut off on its way: the old update, cut off right after its stop, left the bridge stopped,
said nothing and ended with 0. `TestAScriptCutOffOnItsWayDoesNothing` came after the fix for that, red on the old
scripts and under this control.

Not checked: Windows itself, with a real scheduled task and a program that Windows still holds. All runs were on Linux
with PowerShell 7.7.1. CI runs the same cases on Windows, with the task and the processes stood in for there too.
