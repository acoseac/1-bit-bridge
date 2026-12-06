## 2026-12-06 — B767: a WavPack reference corpus, the PCM its reference decodes make, and the bridge's reading of it

Branch `test/b767-lossless-reference-samples`, from main `68ad2ed5` (#1632's merge). Commits:
`c6892f2a`, the corpus, its README, its generator, the `.gitattributes` lines that keep its
files binary and its README LF, and the four tests over it, committed before any control;
`e9324656`, this record, with the WavPack/APE line of `.claude/rules/scanner.md` and its long
form in `ops/History-rules-scanner.md`, and the README's paragraph on the failed decode reworded
to the block counts measured; `f04ba7e6`, from the self-review, the corpus test's unread `flags`
field dropped and the README's extraction and comparison by hand; `f9eaf000`, the gate's
results. Then the length-only swap, below: `f031fb88`, its pair, the generator's checks and
pins, the README's tables and the tests, committed before its controls; the WavPack/APE line,
its long form and this entry brought to it in one commit; and that gate's results, added once
they had run. No production file changes, and neither does `ExtractorVersion`: the bridge read
every reference file as the hand-built fixtures had pinned. Every run here: Linux amd64 as a
non-root user, Go 1.27.3, `-count=1`.

### The encoder, the decoder and the sources

`/usr/bin/wavpack` and `/usr/bin/wvunpack` of Ubuntu 26.04's package `wavpack 5.9.0-1` (amd64,
beside `libwavpack1 5.9.0-1`), installed from the Ubuntu archive through apt's signed index:
`apt-cache policy wavpack` gives 5.9.0-1 installed and the candidate, from `resolute/universe
amd64`, and `dpkg --verify wavpack libwavpack1` reports no file changed. `wavpack --version`
prints `wavpack 5.9.0` and `libwavpack 5.9.0`, `wvunpack --version` `wvunpack 5.9.0` and
`libwavpack 5.9.0`, `dpkg-query -W wavpack` `wavpack 5.9.0-1` (a tab between the two). Nothing
was downloaded, built or installed for this. No Monkey's Audio encoder from a verified source
was at hand, so no APE reference file was made.

The sources are synthetic: two channels of signed 16-bit little-endian PCM at 48,000 Hz, each
channel an xorshift32 generator (`x ^= x << 13; x ^= x >> 17; x ^= x << 5`, on 32 bits) from a
seed of its own, a channel's sample n the top 16 bits of the state after n + 1 steps, frame n
the left sample then the right. The first source is 6,000 frames (0.125 s, 24,000 bytes), seeds
`0x9E3779B9` and `0x7F4A7C15`; the donor 6,001 frames (24,004 bytes), seeds `0x85EBCA6B` and
`0xC2B2AE35`. The generator (`internal/manifest/testdata/gen/wavpack_reference_fixtures.py`,
standard library alone) writes each as a WAV file with the canonical 44-byte header in a
temporary directory it removes (SHA-256 `c2b14608…` and `26c57c55…`), and refuses any
`wavpack` or `wvunpack` but 5.9.0.

The encodes, in that directory:

- `wavpack first.wav -o first-lossless.wv`: 24,622 bytes, one block of 6,000 samples,
  "lossless, -2.59%" (the noise does not compress);
- `wavpack -b2.25 -c first.wav -o first-hybrid.wv`: 4,316 bytes and a `.wvc` of 21,656, nine
  blocks of 387, 173, 103, 143, 312, 839, 410, 634 and 2,999 samples;
- `wavpack -b2.25 -c donor.wav -o donor-hybrid.wv`: 4,508 bytes and a `.wvc` of 21,750, eleven
  blocks, the first of 252 samples.

Every block is both initial and final (one stereo stream), 16 bits stored, the rate's index 48
kHz's; the hybrid blocks' flags are `0x353c1e59`, and each `.wvc` block's header is its `.wv`
block's but for its size and CRC.

### The PCM comparison

Each decode ran in a directory of its own holding only its inputs, under the names it was handed.
The extraction takes the restored WAV file's data chunk as it stands, once its fmt chunk reads
16-bit PCM, two channels, 48,000 Hz; the comparison holds it against the source's PCM byte for
byte and frame for frame.

| Decode | Exit | What it gave |
|---|---:|---|
| `wvunpack first-lossless.wv` | 0 | 6,000 frames, the first source byte for byte, no frame or sample different; the restored WAV file is the source's (`c2b14608…`) |
| `wvunpack first-hybrid.wv`, its `.wvc` beside it | 0 | the same, "lossless, -8.22%" |
| `wvunpack donor-hybrid.wv`, its `.wvc` beside it | 0 | 6,001 frames, the donor source byte for byte; its WAV file the source's (`26c57c55…`) |
| `wvunpack -i first-hybrid.wv`, its `.wvc` beside it | 0 | "lossy, 276 kbps": 6,000 frames, 11,999 of the 12,000 samples different, in all 6,000 frames |
| `wvunpack first-hybrid.wv`, `donor-hybrid.wvc` beside it as `first-hybrid.wvc` | 1 | "missing data or crc errors detected in 9 block(s)!", and a 24,044-byte WAV file left behind, neither kept nor compared: only a decode that succeeded is compared |

The saved decodes: `first.pcm` (`90789ec0…`, the lossless file's and the first pair's, one file
for the two), `donor.pcm` (`73889d29…`) and `first-hybrid-lossy.pcm` (`df40e68e…`); the README
maps each decode, by the SHA-256 of each input, to these. Apart from the generator's own
extraction, `wvunpack -m -v` printed the unpacked MD5 `f6f15ac7…` for the lossless file and the
first pair, `0aa4bab4…` for the donor pair and `671f3d8b…` for `-i`, each the MD5 of the `.pcm`
saved for it, and `wvunpack --raw` wrote each saved `.pcm` byte for byte. Four runs of the
generator, the third into the tree and the others into scratch folders, gave the same eight
files. On the fourth, made with `--keep`, the README's commands by hand gave each decode that
succeeded its saved `.pcm` (`tail -c +45` of its restored WAV file, whose header is the source's
44 bytes), and `cmp` against the source's WAV file was silent for the three lossless decodes and
stopped at byte 45 for `-i`.

### The correction swap

The extractor and the scanner index the first hybrid file beside the donor's correction file
under its stem as `WAVPACK-LOSSY` with no depth, sample kind or correction file; the scanner
records the key `!`, says `msgCorrectionMismatch` once across the index and the scan after, and
reads nothing at the scan after. The donor's `.wvc` differs from the first stream in three things
`correctionMatches` asks: its first block's samples (252 against 387), its total (6,001 against
6,000) and its end (6,001 against 6,000). A probe test added through `go test -overlay` alone,
never committed, read both `.wvc` files through `readWavPackCorrection`: the first pair's own
matched; the donor's was refused with each of the three left as the only difference, and matched
with none left. So what the corpus shows of correction files is these pairs alone: each genuine
pair matches, and a correction file of the same stem from a stream of another length is
rejected. It bears on no other mismatch and no stream whose header states no length. Because
the donor's opening block differs too, its swap is refused there whatever its length, and so
showed nothing of the two length comparisons alone: the length-only swap, below, does.

### The length-only swap

The longer source is the first source's seeds at 6,001 frames, so its first 6,000 frames are
the first source's (the generator requires it, and so does
`TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone`, regenerating both), and
one frame follows. It is encoded as the other hybrid pairs are, `wavpack -b2.25 -c longer.wav
-o longer-hybrid.wv`: `longer-hybrid.wv` (4,318 bytes, `cf7314f3…`) and `longer-hybrid.wvc`
(21,658 bytes, `07bbf78a…`), and its decode is `longer.pcm` (24,004 bytes, `9ef151dd…`). The
donor stays as it was.

Measured from the files' blocks, as the generator now checks at every run:

| | `first-hybrid` | `longer-hybrid` |
|---|---|---|
| blocks in the `.wv` and in the `.wvc` | 9 and 9 | 9 and 9 |
| the eight complete opening blocks, samples 0 to 3,000 | indexes 0, 387, 560, 663, 806, 1,118, 1,957 and 2,367; samples 387, 173, 103, 143, 312, 839, 410 and 634; flags `0x353c1e59` | the same block for block, `.wv` to `.wv` and `.wvc` to `.wvc`, with the header's audio CRC and the bitstream's payload bytes (240 and 1,346 in the opening blocks) |
| the declared total, in every header | 6,000 | 6,001 |
| the block checksum sub-block | | differs in every block |
| the RIFF header in the `.wv`'s opening block | RIFF size 24,036, data size 24,000 | 24,040 and 24,004 |
| the last block | index 3,001, 2,999 samples | index 3,001, 3,000 samples, its bitstream another |

So for `first-hybrid.wv` beside `longer-hybrid.wvc` under its stem, what `correctionMatches`
compares: the `.wvc`'s opening block holds a correction bitstream, a final block ends the file,
and the opening block's index (0), samples (387) and flags are the stream's; its declared total
is 6,001 against the stream's 6,000, which `correctionTotalAgrees` refuses, and its end is
sample 6,001 against 6,000. Those two comparisons are the only ones it fails. A probe test added
through `go test -overlay` alone read those values through the package's own readers before
any test was written; `TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone`
holds them now, with the donor's opening block's 252 samples and the first pair's own match. A
common PCM prefix would not have shown this: the decision is the block structure's, and the
encoder kept it the same up to the last block.

The decodes, each in a directory of its own: `wvunpack longer-hybrid.wv -o longer-hybrid.wav`
beside its own `.wvc`, exit 0, 6,001 frames, the longer source byte for byte, its restored WAV
file the source's (`36a612eb…`); and `wvunpack first-hybrid.wv -o first-hybrid.wav` beside
`longer-hybrid.wvc` under the name `first-hybrid.wvc`, exit 1, "missing data or crc errors
detected in 1 block(s)!", nothing saved or compared. The bridge, unchanged, reads the longer
pair as `WAVPACK`, 16-bit integer, 6,001 / 48,000 s, its correction file on the wire with its
key `+`; and both swaps as `WAVPACK-LOSSY`, 48 kHz, two channels, 0.125 s, `IsDSD` present
and false, with no depth, sample kind or correction file, the scanner's key `!` and one
`msgCorrectionMismatch` across the index and the scan after for each: a mismatch it does not
name the cause of, which the fixture and the control below establish.

The generator now makes the pair, checks the blocks and the predicates above (a failure, and
nothing written, if one does not hold), pins each swap's result (`PINNED_SWAPS`: exit 1 and
its last line, so the donor's swap must exit exactly 1), and says, rather than raises, that it
cannot run a tool. `--summary FILE` replaces FILE once the run has validated its fixtures,
passing or failing, and the tool preflight and the setup exit before that, leaving FILE. With a
report already at FILE: a stand-in `wvunpack` adding `-i` to every decode gave exit 1, five
gathered failures (the three pairs' decodes and the two swaps' pins) in a report that replaced
it, and nothing in `--out`; a stand-in answering version 5.8.0, and a tool path that does not
exist, each gave exit 1 and left the report as it was. Two runs into fresh `--out` folders gave
the same eleven files, the earlier eight byte for byte the committed ones, and a third, into the
tree, changed none of the eight.

The README's decodes table gives each decode's replay command, each file handed as "local
name: corpus file SHA-256", the exit, the output saved with its SHA-256 or "none saved", and
the frames; `TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords` reads the files table and
the decodes table apart, row by row, and checks each against the record in its test.

### The length-only swap's controls

The predictions were written to a file before any control ran, by subtest and assertion. The
controls ran from `f031fb88`, the overlays touching no tracked file and each README mutation
put back from memory and checked against HEAD, and every outcome came as predicted. No
production file differs from `f9eaf000`'s.

1. An overlay of `wavpack.go` in which `correctionMatches`, for a stream that states its length
   from its start (`statesItsLength`), asks no `correctionTotalAgrees` and answers the end
   comparison true, every other opening-block check, `finalFound`, the path for a stream that
   states no length and the scanner as they were. `go test -count=1 -v -overlay … -run
   '^TestTheReferenceEncodes(Extract|Index)AsTheirDecodesEstablish$' ./internal/manifest`: two
   subtests red, the length-only swap once in each table. The extractor's gave the facts
   `{codec:WAVPACK rate:48000 bits:16 channels:2 dsd:false kind:integer duration:0.125}` where
   `{codec:WAVPACK-LOSSY rate:48000 bits:0 channels:2 dsd:false kind: duration:0.125}` was
   wanted, "bitsPerSample 16, want none: a lossy stream states no depth" and "correction
   {Path:first-hybrid.wvc Size:21658 ModTime:2026-09-01 12:01:00 +0000 UTC}, want none". The
   scanner's gave the row the same way, `codec "WAVPACK", want "WAVPACK-LOSSY"`, the depth,
   `Reference/first-hybrid.wv: sample_format = "integer", want ""`, the correction file on the
   wire, "correction_key state '+', want '!'" and "mismatch lines [] across the index and the
   scan after, want 1". The other twelve subtests passed, the donor's swap in both tables among
   them. Under the same overlay `TestAHybridWavPacksCorrectionFileDecidesItsCodec`'s case "its
   own, its length stated in the .wvc alone" passed, and
   `TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone` failed at its one
   assertion, "longer-hybrid.wvc matches first-hybrid.wv: a stream of another length is taken".
   With no overlay, the same selection, uncached: 16 passed.
2. The totals' comparison bypassed alone, and then the end's alone: the same selection passed
   whole each time, 16 each, so either comparison alone refuses the swap.
3. The README, each mutation alone, then put back and the identical command run green (21
   passed each), with `go test -count=1 -v -run
   '^TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords$' ./internal/manifest`:
   - the length-only swap's correction file handed under its own stem, `longer-hybrid.wvc`:
     red in `decodes/the_first_hybrid_file_beside_the_longer_correction_file_under_its_stem`
     alone, "handed map[first-hybrid.wv:first-hybrid.wv longer-hybrid.wvc:longer-hybrid.wvc],
     want map[first-hybrid.wv:first-hybrid.wv first-hybrid.wvc:longer-hybrid.wvc]";
   - exit 2 for 1 in that row: red in the same subtest alone, "exit 2, want 1";
   - the files table's SHA-256 of `first-hybrid.wvc` ending `c1` for `c0`, the decodes table
     untouched: red in `files/first-hybrid.wvc` alone, "the files table gives first-hybrid.wvc
     the SHA-256 ["1995c125…c1"], want 1995c125…c0";
   - `-i` taken out of the ignored-correction replay command: red in
     `decodes/the_first_hybrid_file,_its_correction_file_ignored` alone, "replay command
     ["wvunpack first-hybrid.wv -o first-hybrid.wav"], want "wvunpack -i first-hybrid.wv -o
     first-hybrid.wav"".

### Measured bytes

| File | Bytes |
|---|---:|
| `first-lossless.wv` | 24,622 |
| `first-hybrid.wv` | 4,316 |
| `first-hybrid.wvc` | 21,656 |
| `donor-hybrid.wv` | 4,508 |
| `donor-hybrid.wvc` | 21,750 |
| `first.pcm` | 24,000 |
| `donor.pcm` | 24,004 |
| `first-hybrid-lossy.pcm` | 24,000 |
| `README.md` | 10,063 |

The eight corpus files hold 148,856 bytes, the largest 24,622, under the 65,536 a file may take.
With the README and the four golden manifests (5,879 bytes), `internal/manifest/testdata/b489`
holds 164,798 bytes by summed file length, of its 524,288. The generator, outside that folder, is
13,662 bytes.

The length-only pair added three files, 49,980 bytes: `longer-hybrid.wv` 4,318,
`longer-hybrid.wvc` 21,658 and `longer.pcm` 24,004 (no swap decode succeeded, so no swap PCM
was saved). The README grew to 14,729 bytes, so `testdata/b489` holds 219,444 bytes, 54,646
more than the 164,798 before, of its 524,288; the largest file is still 24,622 bytes. The
generator is 22,084 bytes.

### Red and green

The predictions were written to a file before the first control ran, by subtest and assertion,
and one of them corrected there before any run (C7's correction prints as a value, with no `&`).
Each control ran from `c6892f2a` with `git status` clean: its mutation computed in memory and
written, its subtest run uncached (`go test -count=1 -v -run …`), the committed bytes put back
and checked against `git show HEAD:`, and the identical command run again, green each time. The
tree was clean after all seven. All seven ran again from `f04ba7e6`, the self-review's commit,
with the same outcomes and diagnostics. Every outcome came as predicted; the diagnostics below
omit Go's file and line prefixes.

1. C1, the sidecar withheld from the corrected extractor setup (the first pair's case laid out
   with no `.wvc`): `TestTheReferenceEncodesExtractAsTheirDecodesEstablish/the_first_pair` red,
   "facts {codec:WAVPACK-LOSSY rate:48000 bits:0 channels:2 dsd:false kind: duration:0.125} want
   {codec:WAVPACK rate:48000 bits:16 channels:2 dsd:false kind:integer duration:0.125}" and
   "correction <nil>, want {Path:first-hybrid.wvc Size:21656 ModTime:2026-09-01 12:01:00 +0000
   UTC}".
2. C2, the genuine correction file substituted in the swapped scanner setup:
   `TestTheReferenceEncodesIndexAsTheirDecodesEstablish/the_first_hybrid_file_beside_the_donor_correction_file_under_its_stem`
   red with seven diagnostics: the row `WAVPACK`, 16 bits, `integer` where `WAVPACK-LOSSY` with
   neither was wanted; `codec "WAVPACK", want "WAVPACK-LOSSY"`; "bitsPerSample 16, want none: a
   lossy stream states no depth"; `Reference/first-hybrid.wv: sample_format = "integer", want ""`;
   the correction file `Reference/first-hybrid.wvc` (21,656 bytes) on the wire where none was
   wanted; "correction_key state '+', want '!'"; and "mismatch lines [] across the index and the
   scan after, want 1".
3. C3, byte 1000 of `first.pcm` flipped (sample 500, frame 250, the left channel):
   `TestTheSavedWavPackDecodesAreTheirSourcesPCM` red in `the_lossless_file` and
   `the_first_pair`, each "first.pcm differs from the first source in 1 of its 12000 samples, the
   first at frame 250, channel 0: a lossless decode is its source", the donor pair and the `-i`
   decode green. The test asks no hash, so its red is its own; run as well, the hash test was red
   in its `first.pcm` subtest alone (SHA-256 `89344f41…`, want `90789ec0…`).
4. C4, byte 5000 of `first-hybrid.wvc` flipped:
   `TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords/first-hybrid.wvc` red, "SHA-256
   26003aac…, want 1995c125…", the other seven files' subtests green.

Three more, beyond the brief's four, each for an assertion those leave unexercised:

5. C5, `first-hybrid-lossy.pcm` replaced by `first.pcm`'s bytes: the `-i` subtest of
   `TestTheSavedWavPackDecodesAreTheirSourcesPCM` red, "first-hybrid-lossy.pcm is the first
   source's PCM: the decode with the correction file ignored is lossy", the three lossless
   subtests green.
6. C6, the test's own xorshift32 changed (`x ^= x << 5` to `x ^= x << 6`): the three lossless
   subtests red, `first.pcm` differing in 11,999 of 12,000 samples and `donor.pcm` in 12,002 of
   12,002, each first at frame 0; the `-i` subtest green. The comparison regenerates its sources
   rather than trusting a saved file.
7. C7, the first hybrid file alone laid out with `first-hybrid.wvc` beside it:
   `TestTheReferenceEncodesExtractAsTheirDecodesEstablish/the_first_hybrid_file_alone` red, the
   facts `WAVPACK` 16-bit `integer` where `WAVPACK-LOSSY` was wanted, "bitsPerSample 16, want
   none: a lossy stream states no depth", and "correction {Path:first-hybrid.wvc Size:21656
   ModTime:2026-09-01 12:01:00 +0000 UTC}, want none".

### Runs

On `f04ba7e6`'s tree:

- `go run cmd/gofmt -l`, Go 1.27.3's own, over the three changed Go files: none listed (a
  misformatted probe file was listed);
- `go vet ./internal/manifest/`, natively and for `GOOS=windows`, `GOOS=darwin` and
  `GOARCH=386`: clean;
- the four new tests, uncached: 4 tests and 21 subtests pass;
- `go test -count=1 -race -timeout 45m ./internal/manifest`: ok, 1,525.3 s;
- `make fmt vet test build-all P=8 TEST_PKGS='-count=1 ./...'`: exit 0 in 2,208 s, `git status`
  clean after it, so `make fmt` rewrote nothing; `make test` (`go test -p 8 -race -timeout 45m
  -count=1 ./...` with the release tags): 95 packages ok, none failing, 16 with no test files,
  `cmd/bridge` 2,119.9 s, `internal/manifest` 1,667.1 s, `internal/admin` 1,518.6 s,
  `internal/backup` 766.0 s; `check-build-tags: OK`, then the six targets built.

The gate ran on `f04ba7e6` in two build-slot sessions, `make` first and the package's race run
after it; the commit after it changes this entry alone, bringing it up to `f04ba7e6`. On `e9324656`,
with this entry staged, `cmd/bridge`'s four source guards (`TestNoDocblockNamesAnotherDeclaration`,
`TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
`TestEveryBackgroundGoroutineDrainsOnCleanup`) and the build-site census
(`TestRealTreeBuildSiteCensus`) passed; a ghost test name planted in the corpus README and in this
entry turned the citation guard red naming both, a second `##` heading planted here turned the
log checker red, and a `go build ./cmd/bridge` fence planted in the README turned the census red
naming it, the bytes then put back.

On `e25d8d6a`, the length-only swap's head, in two build-slot sessions:

- `go run cmd/gofmt -l`, Go 1.27.3's own, over the three changed Go files: none listed;
- `make docs-check`: ok, the log checker counting 128 entries;
- `go test -count=1 -timeout 45m ./internal/manifest`: ok, 194.8 s;
- `go test -count=1 -race -timeout 45m ./internal/manifest`: ok, 1,528.2 s;
- `GOOS=linux GOARCH=386 make vet`: clean; it builds the 386 test binaries and runs none;
- `make fmt vet test build-all P=8 TEST_PKGS='-count=1 ./...'`: exit 0 in 2,145 s, `git status` clean after it; `make test` (`go test -p 8 -race -timeout
  45m -count=1 ./...` with the release tags): 95 packages ok, none failing, 16 with no test
  files, `cmd/bridge` 2,114.7 s, `internal/manifest` 1,667.8 s, `internal/admin` 1,517.3 s, `internal/backup`
  765.9 s; `check-build-tags: OK`, then the six targets built;
- `python3 scripts/rules-for.py --changed`: `.claude/rules/build-ci-tests.md` and
  `.claude/rules/scanner.md` for the tests, the generator, the fixtures and the README, CLAUDE.md
  alone for the rule, its long form and this entry.

On `f031fb88`, and again with this entry staged, `cmd/bridge`'s four source guards and the
build-site census passed. The commit after the gate changes this entry alone. The citation guard
and `make docs-check` run last, uncached, on this entry as it stands.

### What stays open

Monkey's Audio reference files stay open in B767 until a verified encoder source exists; the APE
tests keep their hand-built headers. Outside this change: production analysis, playback, DSD,
APEv1 tags, Monkey's Audio float, a leading ID3v2 tag, and correction files of a stream whose
length is unknown. The branch is committed for the integration workflow, which pushes it to
its PR.
