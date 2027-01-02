## 2027-01-02 — Runs as root, free space and two limits

`bridge doctor` probes a directory with a file of its own. `bridge update`, run by root, works in a folder that is root's
alone. A conversion leaves a set amount of each disk free, as far as its size can be told beforehand. And two limits
cover every form of what they limit. The long forms are in `ops/History-rules-cli-serve.md`,
`ops/History-rules-config-lifecycle.md` and `ops/History-rules-jobs.md`.

### What changed

- **The doctor's two write probes** make a file with a new name each time and remove that one alone, so whatever stands
  in the directory stays as it is. Their verdicts and sentences are the same.
- **`bridge update`, run by root,** works in a folder beside the program, `.bridge-install-` and a number, where the data
  folder belongs to somebody else or others may write to it. For everybody else, in root's own data folder and on Windows,
  the folder is where it was. The archive stays open from the check of its sum to the unpacking.
- **A conversion leaves `upscale.minFreeBytes` free**, 1 GiB unless set, on the disk of the copies and on the one of its
  temporary files. A batch, a phone's request and the console's projection ask one function for it. The worker that takes
  the conversion asks again as it starts, and counts what the conversions beside it were granted. So do the workers of
  `bridge upscale`, `optimize` and `render`.
- **Two limits.** `customEndpoints` in `deployment.managedSettings` covers the setting's text form too. A cover is judged
  by the bytes its decode takes: eight a pixel where a channel has 16 bits, where every picture counted four.

### What was decided

- **A grant counts in full until its conversion ends.** What is written by then counts twice, as granted and as no longer
  free. The price is a wait where there would have been room.
- **The disks are read with the lock released.** A network disk can take its time, and the conversions beside have to be
  able to end meanwhile. A reading from before one of them ended is taken again.
- **A conversion waits only while others run.** A smaller one that was queued later can start before one that waits, so on
  a disk that is nearly full a large one can wait as long as smaller ones keep coming.
- **A wait holds its worker and is no part of the job's time.**
- **A refusal is the host's fault.** It strikes no source and is one warning for the whole outage, and its batch counts it
  as failed. A conversion whose batch is cancelled while it waits is counted nowhere, unless somebody else asked for it
  too: a phone that was told it is on its way still gets it.
- **The switch is asked again after a wait.** A conversion whose kind was turned off meanwhile is dropped, as one that is
  still queued is.
- **16-bit grey counts eight bytes**: with a transparent shade it decodes to four channels, and the header doesn't say so.
- **A data folder root cannot look at counts as not root's alone, and there is no way back to it.** Where no folder can be
  made beside the program, the update ends before it downloads anything. Nothing beside the program is ever swept, since a
  name doesn't show whose a folder is.

### A small temporary disk

The floor holds on the disk of the temporary files too. Many systems keep `/tmp` in memory and give it half of that, and
so does the compose file in `docs/docker.md`. On a host with 2 GB, less than 1 GiB is free there, so nearly every
conversion is refused until `upscale.tempDir` names a folder on a disk, or the number is lowered. The automatic sweep has
asked 5 GiB of that disk all along. The example file and the Docker page say so.

### Left as it was

- The console's projection asks of the copies' disk alone.
- What other programs write isn't counted, another bridge's conversions among them.
- A release from before this one refuses a settings file that has the new key. The variable
  `BRIDGE_UPSCALE_MIN_FREE_BYTES` costs no rollback.
- A cover in the cache stays. A PNG with 16 bits a channel and more than 24 megapixels is no longer taken.
- The console's own covers, at most 4096 × 4096 pixels, stay under the limit at eight bytes too.

### Tests and controls

- 61 new test functions. Jobs are held and let go by the test, never by a time. Large pictures are headers alone.
- 29 controls, each one broken line of the committed code, with the tests it should turn red written down before. All 29
  turned tests red, 26 of them exactly those. Two older tests saw the update's folder left behind as well, and one more
  saw the temporary files' disk called by the other one's name. A refusal that isn't marked as the host's fault was seen by
  one test and not by the two others that were named, which look for a strike: no refusal writes one. The last control
  has a refusal strike its source, and they see that.
- Small breaks of every changed line, 316 of them, showed what no test saw, and nine more tests closed it. The breaks still
  unseen are in what no test here brings about or can tell apart: a second close, a line of the debug log, a value beside
  an error, a pool that isn't there, a file that won't go back to its start.
- Seven more controls, for the two repairs made after the review, each turned exactly the one test red that it should.
- Root is simulated in the tests. Nothing here ran as root, on macOS or on Windows, nor filled a real disk.
