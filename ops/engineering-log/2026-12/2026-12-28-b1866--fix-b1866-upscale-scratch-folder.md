## 2026-12-28 — B1866: an upscale asked for uses the chosen scratch folder and needs room for it

An owner turns upscaling on and sets `upscale.tempDir` to a roomy disk, because `/tmp` is small. On the phone they ask
for a five-minute track at 192 kHz. The bridge took the request, and sox wrote a scratch file of about 460 MB to the
system's temporary folder, not to the chosen one. On a small `/tmp` the job failed later, and nobody told the phone.
The rule is in `.claude/rules/jobs.md`, beside the entry of B270, and the reasoning in its long form,
`ops/History-rules-jobs.md`.

### On 99bbc566, which this builds on

- **A request for an upscale built its job by hand.** `EnqueueOne` left out three fields that `renditionSpec` fills for
  the other two kinds: the temp folder, the duration and the channels.
- **Without the folder**, sox kept its file in the system's temporary folder, whatever the owner had chosen.
- **Without the duration**, `TempVolumeBytes` answered 0, so nobody asked whether that file had room, with a folder
  chosen or without one. The job's time limit stayed at the pool's ten minutes too, however long the track.
- **The repair of a stale upscale**, which a download asks for, goes through the same `EnqueueOne`.
- **`bridge upscale` lost the folder alone.** It did not hand it to the code that it shares with `bridge optimize` and
  `bridge render`, which both did.
- The batches, the sweep that makes copies ahead, and a request for one of the other two kinds had all three.

### Settled

- **`EnqueueOne` uses `renditionSpec`, with no kind.** There is no second constructor and no copy of the three fields: a
  job made by hand is what went wrong here.
- **No kind means an upscale**: to the rendition's name, to the queue's lane and to the switch that stops a waiting job.
  `JobKindUpscale` would show in the console's list of running jobs, which names no kind for an upscale, a batch's
  included.
- **`bridge upscale` passes the folder.** It gets no check for room of its own: it has none for the other kinds either.
- **A request whose scratch has no room is refused as one whose copy has none**: nothing is queued, it counts under
  `rejected`, and one warning names the folder by its role, never by its path.
- **A row with no duration** has the output folder alone asked, as before, since nobody can say how large its scratch
  will be. The scratch goes to the chosen folder now.
- **A row with no channels is counted as stereo**, as for the other kinds. The FLAC reader records no channels, so a
  FLAC with six is counted at a third of what its scratch takes.
- **After a refused repair the next request may try at once**, as before, and the refusal is a line at Debug.

### What else is different

- An upscale is now asked for room as the other kinds are. It is also refused where the two volumes cannot be compared
  or the scratch's cannot be read.
- An upscale of a track longer than five minutes may now run for twice the track's length, up to four hours.

### Known and left open

- A second request for a song while the first one's scratch fills the disk is refused. `PROTOCOL.md` counts a duplicate
  under `enqueued`. The room is asked for before the queue is, for every kind, so this is not the upscale's alone.
- `PROTOCOL.md` does not name a lack of room among the reasons for `rejected`. That was so for the other kinds too.
- The room is asked for and not reserved: two jobs at once can each find it.

### Tests

Eleven new cases: three new tests, seven rows of an older one and one subtest. They came first, in a commit of their
own, and all eleven were red on it:

- `TestAnOnDemandRenditionIsQueuedOnlyWhereItHasRoom`, seven new rows: no room for the scratch on a volume of its own;
  one volume with room for either file and not for both, and with room for both; no duration; no channels, with room for
  a mono scratch and for a stereo one; and no folder chosen;
- `TestAnUpscaleRequestQueuesAWholeJob`, which compares the whole job caught at the queue, for a track of six channels,
  and changes the setting between two requests;
- `TestAStaleUpscaleIsRepairedOnlyWithRoomForItsScratch`, through the real download handler;
- `TestARenditionTheVolumesRefuseNamesNoDirectory`, one new subtest, through the real `POST /v1/upscale`;
- `TestBridgeUpscaleKeepsItsScratchInTheChosenFolder`, which reads the arguments that a stand-in for sox was given.

What had to stay held on that commit already: the rendition's name and the switch that stops a waiting job. Three older
tests changed. The first of the list has a stand-in for the queue now, and all of its rows also say which folder the
queued job names. The fourth got its subtest. The script that stands in for sox in
`TestTheCLIRendersNothingFromAFileThatChangedDuringItsRun` is made by a function now, and is the same script byte for
byte.

### Controls

Five controls, each one change to a copy of the committed file that go's `-overlay` put in its place, so the tree never
held one. Their red cases were written down by name before the first of them ran. Each ran over the five tests above and
`TestTheCLIRendersNothingFromAFileThatChangedDuringItsRun`, 31 cases. The predicted ones were red, each time, and no
other:

- the duration set to 0: eight cases, in the first four tests. Nobody asked for the scratch's room;
- the folder emptied: eight cases, in the same four. The system's temporary folder was asked for room, or the queued job
  named no folder;
- the channels set to 0: `TestAnUpscaleRequestQueuesAWholeJob`;
- the folder read once and kept: the same test, at its second request alone;
- the folder not handed on by the command: `TestBridgeUpscaleKeepsItsScratchInTheChosenFolder`.

### Not verified

A volume that is really full, and a run with the real sox: the tests answer for the free space and stand in for sox and
for the queue. Nothing was run on macOS or on Windows, and no phone asked for anything.
