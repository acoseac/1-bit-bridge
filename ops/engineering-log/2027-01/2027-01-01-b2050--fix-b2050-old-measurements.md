## 2027-01-01 — A replaced song that can't be measured loses the old recording's values (backlog B2050)

The analysis keeps a song's loudness, tempo, key, true peak, dynamic range, MD5 verdict, bandwidth and waveform tag in
one `track_analysis` row. Where the song's file was replaced and the decoders refused the new one, cut off in an upload,
say, `RecordAnalysisFailure` counted a strike and left that row. `/v1/waveform` and `/v1/spectrum` refuse a row of
another file, but the song list for the phones, the mixes, the console's key views and the coverage count read it by
path alone. They gave another recording's values for as long as the new file could not be read.

The third refusal in a row now drops the row, where it is of neither the track's version nor the version just refused. A
wrong refusal would then cost right values, so the ffmpeg path no longer refuses a whole file for what stands beside its
audio.

### Measured

A track moved from 4,096 to 9,001 bytes and refused three times, before the change:

- `ListTracks` gave the old waveform tag and the seven other values, and `TrackFeaturesForPaths` the old tempo, key and
  loudness.
- The coverage count had the song as analysed, and not as unreadable.
- A list since the song's last stamp did not hold it, so a phone that was up to date heard nothing.

The ffmpeg path, on Linux, with a stand-in sox that refuses every file. "Cut" is the first 60% of the bytes, the index
in front.

| file | ffprobe: first audio stream | ffprobe: file | ffmpeg decodes | before | now |
|---|---|---|---|---|---|
| `.mp4`, 5 s of audio beside 10 s of video | 5.000 s | 10.000 s | 5.016 s | refused | accepted |
| the same, cut | 5.000 s | 10.000 s | 2.856 s | refused | refused |
| `.m4a`, a first track of 5 s beside a second of 10 s | 5.000 s | 10.000 s | 5.016 s | refused | accepted |
| the same, cut | 5.000 s | 10.000 s | 4.365 s | refused | refused |
| a recording that joined a stream of 20 s at 12 s | 20.016 s, from 12.005 s | 20.016 s | 8.011 s | refused | refused |
| 20 s in fragments with no index of them, cut | 12.121 s | 12.121 s | all of it | accepted | accepted |
| 20 s in fragments with an index of them, cut | 20.023 s | 20.023 s | 12.005 s | refused | refused |

### What was decided

- **The drop sits at the strike, not in the readers.** A test of freshness in each of them would hide right values from
  a whole library whose dates moved, after a copy or a restore.
- **A row goes only where three things hold**, because a value that is gone comes back only when the song is measured
  again, and one the decoders refuse never is. Fewer than three refusals can be the host's fault. A row of the track's
  own version is right. So is a row of the file just refused: a walk measures the file on disk, so while the scanner is
  behind, the analysis row can be of that file already and the track's row still of the one before. The pool hands over
  its job's version for that last question alone. The strike is stamped from the track's row, as before.
- **Two versions differ by any amount of size or date.** That is `analysisRowFresh`'s comparison, which decides whether
  a song is measured again. `analysisSourceDrifted`, the one of `/v1/waveform`, forgives two seconds.
- **At least three refusals, not exactly three.** A song given up on before this change has its three strikes already,
  and its old row goes at the next one, after the seven days.
- **The strike, the read of its count and the drop are one transaction.** A fault leaves neither a strike its caller is
  not told of nor a row gone without its stamp. Only the drop moves `indexed_at`, once, and the library notice follows
  the commit.
- **Each decoder has a length of its own.** The ffmpeg path always decodes the first audio stream (`-map 0:a:0`), so a
  second one makes nothing uncertain there. A sox that runs ffmpeg decodes the one ffmpeg prefers, so B1990's limit to
  one stream stays on the sox path.
- **The shorter of the two lengths is taken**, so no file accepted before can be refused.

### Left as it was

- The old values are still given until the third refusal.
- A song that was only retagged, and that the decoders refuse since, loses its old values too, though they were right. A
  song replaced by an empty file keeps them: an empty file is never offered to the decoders.
- The curve's file stays on the disk until `bridge analyze --gc`, as after every dropped row.
- The joined recording of the table has no certain length, so the ffmpeg path still holds it to the file's and refuses
  it whole.

### Tests

Red before the change: `TestAReplacedSongThatCannotBeReadLosesTheOldRecordingsMeasurements`,
`TestARowOfAnotherVersionGoesAtTheThirdRefusal`, `TestASongGivenUpOnBeforeThisIsClearedAtItsNextRefusal`,
`TestAValueOfTheFilesOwnTagsOutlivesTheDrop`, `TestTheStrikeTheDropAndTheStampAreOneWrite`, the replaced file of
`TestThePoolDropsTheRowOfARecordingItsSourceReplaced`, the two whole files of
`TestTheFFmpegPathRefusesNoWholeFileForWhatStandsBesideItsAudio`, and the cases "one track" and "the first of two
tracks" of `TestTheFFmpegPathTakesTheAudiosLengthOnlyWhereItIsCertainAndShorter`.

Green before and after: the other cases of the last three, `TestTwoRefusalsLeaveTheOldRecordingsMeasurements`,
`TestARefusedSongKeepsTheMeasurementsOfItsOwnVersion`, `TestOnlyTheRefusalThatDropsTheRowMovesTheStamp` and
`TestAScannerThatIsBehindDropsNothing`. Each of them went red with one thing broken: the drop at the first refusal; no
comparison of the versions, or one with the track's alone; a stamp at every strike; and on the ffmpeg path no check at
all, a length of 0 taken for one, the format or the late start not asked, the longer of the two lengths, or the DSD
header's not first.

The tests of whole and cut files skip where sox or ffmpeg is missing, and in CI only the job `dsd-measure` installs
both. It now runs four of them, and fails unless all four pass.
