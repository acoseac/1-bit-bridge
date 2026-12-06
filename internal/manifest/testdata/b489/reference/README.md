# WavPack reference corpus (backlog B767)

The bridge indexes a WavPack file from its headers and decodes nothing (backlog B489),
and its other WavPack tests read headers built by hand from the format's definition.
These files are what the reference encoder writes from synthetic PCM, with what the
reference decoder makes of them, so that the bridge's reading of a file is held to what
decoding it establishes. `../../gen/wavpack_reference_fixtures.py` makes every file
here but this README. The tests read the committed files alone, with no decoder, no
network and no skip (`wavpack_reference_test.go`, `extractors_wavpack_ape_test.go` and
`scanner_wavpack_correction_test.go`); replaying a decode needs `wvunpack`.

Monkey's Audio reference files remain open in B767 until a verified encoder source
exists: no Monkey's Audio encoder from a verified source was at hand, so the APE tests
stay on their hand-built headers.

## The files

| File | Bytes | SHA-256 | What it is |
|---|---:|---|---|
| `first-lossless.wv` | 24,622 | `8997895910034cdde809e374a6679905b8a3878eef2307bc4818f6fdae0f3484` | the first source, encoded lossless |
| `first-hybrid.wv` | 4,316 | `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b` | the first source, encoded hybrid at 2.25 bits a sample |
| `first-hybrid.wvc` | 21,656 | `1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0` | the first hybrid file's correction file |
| `donor-hybrid.wv` | 4,508 | `d4e874a864a92e24f0a19305f06acaa85d8b228bdc03425860299942cee97ebb` | the donor source, encoded the same way |
| `donor-hybrid.wvc` | 21,750 | `82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06` | the donor hybrid file's correction file |
| `longer-hybrid.wv` | 4,318 | `cf7314f39315b3004e584ec05fd7cb2df9780ff0d4b9153c5c1c5dc1a5947d69` | the longer source, encoded the same way |
| `longer-hybrid.wvc` | 21,658 | `07bbf78aab6eb8c747bb00b4b6ed8c1d37df1c56bec3a31360cbd7e52ba2fc2f` | the longer hybrid file's correction file |
| `first.pcm` | 24,000 | `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | the decode of `first-lossless.wv`, and of the first pair |
| `donor.pcm` | 24,004 | `73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b` | the decode of the donor pair |
| `longer.pcm` | 24,004 | `9ef151dd42494aa88a3cd327a3a20c68afb08829501dc4784cb8579d8e86c2a0` | the decode of the longer pair |
| `first-hybrid-lossy.pcm` | 24,000 | `df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7` | the decode of `first-hybrid.wv` with its correction file ignored |

A pair is a hybrid `.wv` and the `.wvc` of the same stem beside it. A `.pcm` file is the
data chunk of the WAV file `wvunpack` restored, as it stands: signed 16-bit
little-endian, two channels interleaved, 48,000 Hz, no header. The two decodes that give
the first source's PCM share `first.pcm`. The eleven files hold 198,836 bytes, the
largest 24,622 (none may pass 64 KiB); with this README and the four golden manifests of
5,879 bytes beside the folder, `testdata/b489` holds under 222,000 bytes, its budget
512 KiB.

## The sources

Three sources of signed 16-bit little-endian PCM, two channels interleaved, at 48,000
Hz. Each channel is a xorshift32 generator of its own on 32 bits, started at its seed;
one step is

```text
x ^= x << 13
x ^= x >> 17
x ^= x << 5
```

A channel's sample n is the top 16 bits of its generator's state after n + 1 steps, read
as a two's complement value; frame n is the left sample, then the right, each
little-endian.

| Source | Frames | Left seed | Right seed | Its PCM |
|---|---:|---|---|---|
| first | 6,000 | `0x9E3779B9` | `0x7F4A7C15` | the bytes `first.pcm` holds |
| donor | 6,001 | `0x85EBCA6B` | `0xC2B2AE35` | the bytes `donor.pcm` holds |
| longer | 6,001 | `0x9E3779B9` | `0x7F4A7C15` | the bytes `longer.pcm` holds |

The longer source has the first source's seeds, so its first 6,000 frames are the first
source's, and one frame follows. The generator writes each source as a canonical
44-byte-header WAV file (RIFF, WAVE, a 16-byte PCM fmt chunk, data) in a temporary
directory that the run removes: no WAV file is kept. The first source's WAV file has the
SHA-256 `c2b146080398471daa2411880364288f4025818c49cbb4d6e4a6d32c660536e4`, the donor's
`26c57c553cdd1e01982472789974dabeabfcfd988e76bec25e7f01ac91ecf425`, the longer source's
`36a612eba662fac1e8c432da259a1b57d8461286994b63fbb711648f6697860c`.

## The encoder and the decoder

`/usr/bin/wavpack` and `/usr/bin/wvunpack` of Ubuntu 26.04's package `wavpack 5.9.0-1`
(amd64, with `libwavpack1 5.9.0-1`), installed from the Ubuntu archive through apt's
signed index; `dpkg --verify wavpack libwavpack1` reports no installed file changed.

```text
$ wavpack --version
wavpack 5.9.0
libwavpack 5.9.0
$ wvunpack --version
wvunpack 5.9.0
libwavpack 5.9.0
$ dpkg-query -W wavpack libwavpack1
libwavpack1:amd64	5.9.0-1
wavpack	5.9.0-1
```

The generator refuses any other version: another may write other bytes.

## How the files were made

From `internal/manifest/testdata/gen`, with `wavpack` and `wvunpack` on the path (or named
by `--wavpack` and `--wvunpack`):

```text
python3 wavpack_reference_fixtures.py
```

It writes `first.wav`, `donor.wav` and `longer.wav` into a temporary directory and
encodes them there:

```text
wavpack first.wav -o first-lossless.wv
wavpack -b2.25 -c first.wav -o first-hybrid.wv
wavpack -b2.25 -c donor.wav -o donor-hybrid.wv
wavpack -b2.25 -c longer.wav -o longer-hybrid.wv
```

Each hybrid encode writes its `.wvc` beside its `.wv`. Each decode then runs in a
directory of its own that holds only the files its row below hands it, under the local
names the row gives, by the replay command in that row.

The extraction (`data_payload`) reads a restored WAV file's chunks, checks that its fmt
chunk is 16-bit PCM, two channels, 48,000 Hz, and takes its data chunk's bytes as they
stand. The comparison (`compare`) holds them against the source's PCM byte for byte and
frame for frame, counting the frames and the samples that differ. Every restored WAV
file here keeps the source's 44-byte header, so the same can be done by hand in a decode's
directory of a run made with `--keep`, which keeps the temporary directory, the source's
WAV file one level up:

```text
tail -c +45 first-lossless.wav > first.pcm
cmp first-lossless.wav ../first.wav
```

The first gives each decode that succeeded its saved file (`first.pcm` here); the
second is silent for each lossless decode, and for the `-i` one stops at the first byte
that differs.

A run checks every expected value before it writes anything here: every lossless decode
is its source byte for byte; the `-i` decode succeeds with 6,000 frames and a sample at
least that differs; the longer source's first 6,000 frames are the first source's; each
swap gives the result pinned for it in `PINNED_SWAPS`, its exit status and last line,
the donor's swap exit status 1 among them; and the length-only swap holds, below. A run
gathers every failure, writes nothing here when there is any, keeps its temporary
directory and exits 1. It prints a JSON report; `--summary FILE` writes the report to
FILE, replacing what FILE held, once the run has validated its fixtures, whether they
passed or not (a failed run's report names each failure). The tool preflight (a missing
tool, or a version but 5.9.0) and the setup come first and exit at once, leaving FILE as
it was. Two runs into fresh `--out` folders gave these bytes, each the same, the eight
files that came before the longer pair unchanged.

## What each decode gave

| Decode | Replay command | Handed: local name, corpus file, SHA-256 | Exit | Saved output, SHA-256 | Frames | Against its source |
|---|---|---|---:|---|---:|---|
| the lossless file | `wvunpack first-lossless.wv -o first-lossless.wav` | `first-lossless.wv`: `first-lossless.wv` `8997895910034cdde809e374a6679905b8a3878eef2307bc4818f6fdae0f3484` | 0 | `first.pcm` `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | 6,000 | the first source byte for byte; the restored WAV file is the source's |
| the first pair | `wvunpack first-hybrid.wv -o first-hybrid.wav` | `first-hybrid.wv`: `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`; `first-hybrid.wvc`: `first-hybrid.wvc` `1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0` | 0 | `first.pcm` `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | 6,000 | the first source byte for byte; the restored WAV file is the source's |
| the donor pair | `wvunpack donor-hybrid.wv -o donor-hybrid.wav` | `donor-hybrid.wv`: `donor-hybrid.wv` `d4e874a864a92e24f0a19305f06acaa85d8b228bdc03425860299942cee97ebb`; `donor-hybrid.wvc`: `donor-hybrid.wvc` `82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06` | 0 | `donor.pcm` `73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b` | 6,001 | the donor source byte for byte; the restored WAV file is the source's |
| the first hybrid file, its correction file ignored | `wvunpack -i first-hybrid.wv -o first-hybrid.wav` | `first-hybrid.wv`: `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`; `first-hybrid.wvc`: `first-hybrid.wvc` `1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0` | 0 | `first-hybrid-lossy.pcm` `df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7` | 6,000 | lossy: 11,999 of the 12,000 samples differ, in all 6,000 frames |
| the first hybrid file beside the donor correction file under its stem | `wvunpack first-hybrid.wv -o first-hybrid.wav` | `first-hybrid.wv`: `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`; `first-hybrid.wvc`: `donor-hybrid.wvc` `82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06` | 1 | none saved |  | not compared, the decode failed: `missing data or crc errors detected in 9 block(s)!` |
| the longer pair | `wvunpack longer-hybrid.wv -o longer-hybrid.wav` | `longer-hybrid.wv`: `longer-hybrid.wv` `cf7314f39315b3004e584ec05fd7cb2df9780ff0d4b9153c5c1c5dc1a5947d69`; `longer-hybrid.wvc`: `longer-hybrid.wvc` `07bbf78aab6eb8c747bb00b4b6ed8c1d37df1c56bec3a31360cbd7e52ba2fc2f` | 0 | `longer.pcm` `9ef151dd42494aa88a3cd327a3a20c68afb08829501dc4784cb8579d8e86c2a0` | 6,001 | the longer source byte for byte, its first 6,000 frames the first source's; the restored WAV file is the source's |
| the first hybrid file beside the longer correction file under its stem | `wvunpack first-hybrid.wv -o first-hybrid.wav` | `first-hybrid.wv`: `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`; `first-hybrid.wvc`: `longer-hybrid.wvc` `07bbf78aab6eb8c747bb00b4b6ed8c1d37df1c56bec3a31360cbd7e52ba2fc2f` | 1 | none saved |  | not compared, the decode failed: `missing data or crc errors detected in 1 block(s)!` |

A decode that fails leaves a WAV file behind, which the run neither keeps nor compares.
The first hybrid file holds nine blocks, the first of 387 samples; the donor's correction
file holds eleven, the first of 252.

## The length-only swap

The longer pair is the first pair's stream and one frame more, so the longer correction
file beside `first-hybrid.wv` differs from that stream in its length and in nothing else
the bridge compares. Measured from the files' blocks, and checked by every run:

- Both hybrid files and both correction files hold nine blocks. Their eight complete
  opening blocks, samples 0 to 3,000, are the same block for block, `.wv` to `.wv` and
  `.wvc` to `.wvc`: the index, the sample counts (387, 173, 103, 143, 312, 839, 410 and
  634), the flags (`0x353c1e59`), the header's audio CRC, and the bitstream's payload
  bytes (in the opening block, 240 bytes of the `.wv`'s bitstream and 1,346 of the
  `.wvc`'s correction bitstream).
- What else differs in those blocks: every header's declared total (6,000 against
  6,001), every block's checksum sub-block, and in each `.wv`'s opening block the RIFF
  header it carries (its RIFF size 24,036 against 24,040, its data size 24,000 against
  24,004).
- The last blocks both start at sample 3,001, with 2,999 samples against 3,000; their
  bitstreams differ.

So of what `correctionMatches` compares for `first-hybrid.wv` beside `longer-hybrid.wvc`,
the opening block's index (0), samples (387) and flags agree, the opening block holds a
correction bitstream and a final block ends the file; the declared totals (6,000 and
6,001) and the end (sample 6,001 against the stream's 6,000) differ, and those two
comparisons alone refuse the swap. The donor's correction file differs in its opening
block's samples too (252 against 387), so its swap is refused there whatever the length.

## What the bridge is held to

`TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords` holds each file to its SHA-256
and length on its row of the files table, and each decode's row of the decodes table to
the decode its test records: the replay command and its flags, the files handed under
their local names with their SHA-256, the exit status, the output saved or none, and the
frames. `TestTheSavedWavPackDecodesAreTheirSourcesPCM` holds each saved decode to its
source, regenerated from the formula above and asking no hash: `first.pcm`, `donor.pcm`
and `longer.pcm` are their sources byte for byte, and `first-hybrid-lossy.pcm` holds the
first source's 6,000 frames and differs from it.
`TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone` reads what
`correctionMatches` compares for the first hybrid file beside each correction file.
`TestTheReferenceEncodesExtractAsTheirDecodesEstablish` (the extractor) and
`TestTheReferenceEncodesIndexAsTheirDecodesEstablish` (the scanner) read the encoded
files as a library's: `first-lossless.wv` and each of the three pairs are `WAVPACK`, 16
bits, integer samples, 48,000 Hz, two channels, their source's length (0.125 s, or
6,001 / 48,000 s), and only the pairs carry their correction file; `first-hybrid.wv`
alone, and beside the donor's or the longer correction file under the name
`first-hybrid.wvc`, is `WAVPACK-LOSSY`, 0.125 s, with no depth, no sample kind and no
correction file. The scanner records the correction key `+` for each pair, `!` for
each swap, said once, and `-` for none.

What this shows of correction files is these pairs alone: each genuine pair matches, and
a correction file of the same stem from a stream of a different length is rejected, the
longer source's swap showing that its length alone refuses it. Nothing here bears on
another kind of mismatch, on a stream whose header states no length, on DSD, on float or
32-bit streams, on APEv1 tags or a leading ID3v2 tag, or on Monkey's Audio.
