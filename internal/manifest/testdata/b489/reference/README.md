# WavPack reference corpus (backlog B767)

The bridge indexes a WavPack file from its headers and decodes nothing (backlog B489),
and its other WavPack tests read headers built by hand from the format's definition.
These files are what the reference encoder writes from synthetic PCM, with what the
reference decoder makes of them, so that the bridge's reading of a file is held to what
decoding it establishes. `../../gen/wavpack_reference_fixtures.py` makes every file
here but this README. The tests read the committed files alone, with no decoder, no
network and no skip
(`wavpack_reference_test.go`, `extractors_wavpack_ape_test.go` and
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
| `first.pcm` | 24,000 | `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | the decode of `first-lossless.wv`, and of the first pair |
| `donor.pcm` | 24,004 | `73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b` | the decode of the donor pair |
| `first-hybrid-lossy.pcm` | 24,000 | `df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7` | the decode of `first-hybrid.wv` with its correction file ignored |

A pair is a hybrid `.wv` and the `.wvc` of the same stem beside it. A `.pcm` file is the
data chunk of the WAV file `wvunpack` restored, as it stands: signed 16-bit
little-endian, two channels interleaved, 48,000 Hz, no header. The two decodes that give
the first source's PCM share `first.pcm`. The eight files hold 148,856 bytes, the largest
24,622 (none may pass 64 KiB); with this README and the four golden manifests of 5,879
bytes beside the folder, `testdata/b489` holds under 165,000 bytes, its budget 512 KiB.

## The sources

Two sources of signed 16-bit little-endian PCM, two channels interleaved, at 48,000 Hz:
the first, 6,000 frames (0.125 s, 24,000 bytes), and the donor, 6,001 frames (24,004
bytes). Each channel is a xorshift32 generator of its own on 32 bits, started at its seed;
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

The generator writes each source as a canonical 44-byte-header WAV file (RIFF, WAVE, a
16-byte PCM fmt chunk, data) in a temporary directory that the run removes: no WAV file
is kept. The first source's WAV file has the SHA-256
`c2b146080398471daa2411880364288f4025818c49cbb4d6e4a6d32c660536e4`, the donor's
`26c57c553cdd1e01982472789974dabeabfcfd988e76bec25e7f01ac91ecf425`.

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
$ dpkg-query -W wavpack
wavpack	5.9.0-1
```

The generator refuses any other version: another may write other bytes.

## How the files were made

From `internal/manifest/testdata/gen`, with `wavpack` and `wvunpack` on the path (or named
by `--wavpack` and `--wvunpack`):

```text
python3 wavpack_reference_fixtures.py
```

It writes `first.wav` and `donor.wav` into a temporary directory and encodes them there:

```text
wavpack first.wav -o first-lossless.wv
wavpack -b2.25 -c first.wav -o first-hybrid.wv
wavpack -b2.25 -c donor.wav -o donor-hybrid.wv
```

Each hybrid encode writes its `.wvc` beside its `.wv`. Each decode then runs in a
directory of its own that holds only the files its row below names, under the names it
gives:

```text
wvunpack first-lossless.wv -o first-lossless.wav
wvunpack first-hybrid.wv -o first-hybrid.wav
wvunpack donor-hybrid.wv -o donor-hybrid.wav
wvunpack -i first-hybrid.wv -o first-hybrid.wav
wvunpack first-hybrid.wv -o first-hybrid.wav
```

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
that differs. A run writes nothing
here unless every lossless decode is its source byte for byte and the `-i` decode
succeeds with 6,000 frames and a sample at least that differs; a run that fails keeps
its temporary directory and exits 1. Four runs gave these bytes, each the same.

## What each decode gave

| Decode | Handed, by SHA-256 | Exit | Output, by SHA-256 | Frames | Against its source |
|---|---|---:|---|---:|---|
| `wvunpack`, lossless | `first-lossless.wv` `8997895910034cdde809e374a6679905b8a3878eef2307bc4818f6fdae0f3484` | 0 | `first.pcm` `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | 6,000 | the first source byte for byte; the restored WAV file is the source's |
| `wvunpack`, the first pair | `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`, `first-hybrid.wvc` `1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0` | 0 | `first.pcm` `90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57` | 6,000 | the first source byte for byte; the restored WAV file is the source's |
| `wvunpack`, the donor pair | `donor-hybrid.wv` `d4e874a864a92e24f0a19305f06acaa85d8b228bdc03425860299942cee97ebb`, `donor-hybrid.wvc` `82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06` | 0 | `donor.pcm` `73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b` | 6,001 | the donor source byte for byte; the restored WAV file is the source's |
| `wvunpack -i`, the first pair, its correction file ignored | `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`, `first-hybrid.wvc` `1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0` | 0 | `first-hybrid-lossy.pcm` `df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7` | 6,000 | lossy: 11,999 of the 12,000 samples differ, in all 6,000 frames |
| `wvunpack`, the first hybrid file beside the donor's correction file under its stem | `first-hybrid.wv` `a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b`, and `donor-hybrid.wvc` `82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06` as `first-hybrid.wvc` | 1 | none saved | | not compared: the decode did not succeed |

The last decode ends with `missing data or crc errors detected in 9 block(s)!`. The
first hybrid file holds nine blocks, the first of 387 samples, and the donor's correction
file eleven, the first of 252. The decode leaves a WAV file behind, which the run neither
keeps nor compares.

## What the bridge is held to

`TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords` holds each file to its SHA-256
on its line of the first table. `TestTheSavedWavPackDecodesAreTheirSourcesPCM` holds each
saved decode to its source, regenerated from the formula above and asking no hash:
`first.pcm` and `donor.pcm` are their sources byte for byte, and `first-hybrid-lossy.pcm`
holds the first source's 6,000 frames and differs from it.
`TestTheReferenceEncodesExtractAsTheirDecodesEstablish` (the extractor) and
`TestTheReferenceEncodesIndexAsTheirDecodesEstablish` (the scanner) read the encoded
files as a library's: `first-lossless.wv` and each pair are `WAVPACK`, 16 bits, integer
samples, 48,000 Hz, two channels, 0.125 s (the donor 6,001 / 48,000 s), and only the
pairs carry their correction file; `first-hybrid.wv` alone, and beside the donor's
correction file under the name `first-hybrid.wvc`, is `WAVPACK-LOSSY`, with no depth, no
sample kind and no correction file. The scanner records the correction key `+` for each
pair, `!` for the donor's file beside the first hybrid file, said once, and `-` for none.

What this shows of correction files is these pairs alone: each genuine pair matches, and
a correction file of the same stem from a stream of a different length (the donor's, of
6,001 frames, beside the first's 6,000) is rejected. Nothing here bears on another kind
of mismatch, on a stream whose header states no length, on DSD, on float or 32-bit
streams, on APEv1 tags or a leading ID3v2 tag, or on Monkey's Audio.
