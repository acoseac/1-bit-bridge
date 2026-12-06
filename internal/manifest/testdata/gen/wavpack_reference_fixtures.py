#!/usr/bin/env python3
"""Generate B767's WavPack reference corpus in ../b489/reference/ (backlog B767).

The bridge reads WavPack headers and decodes nothing (backlog B489), so its
tests were written against hand-built headers. This corpus is what the
reference encoder writes, and the reference decoder establishes which of its
files reconstruct the known PCM they were made from:

  first-lossless.wv          the first source, encoded lossless (plain wavpack)
  first-hybrid.wv/.wvc       the first source, encoded hybrid with its
                             correction file (wavpack -b2.25 -c)
  donor-hybrid.wv/.wvc       the donor source, seeds of its own and one frame
                             longer, encoded the same way
  longer-hybrid.wv/.wvc      the longer source, the first source's seeds and
                             one frame longer, encoded the same way
  first.pcm                  the decode of first-lossless.wv, and of the pair
                             first-hybrid.wv + first-hybrid.wvc (one file: the
                             two decodes are byte for byte the same)
  donor.pcm                  the decode of the pair donor-hybrid.wv +
                             donor-hybrid.wvc
  longer.pcm                 the decode of the pair longer-hybrid.wv +
                             longer-hybrid.wvc
  first-hybrid-lossy.pcm     the decode of first-hybrid.wv with its correction
                             file ignored (wvunpack -i)

A decode's .pcm is the data chunk of the WAV file wvunpack restores, as it
stands: signed 16-bit little-endian, two channels interleaved, 48,000 Hz, no
header. Two decodes lay another stream's correction file beside
first-hybrid.wv under the name first-hybrid.wvc, each in a directory of its
own: the donor's, and the longer source's. Each one's result is pinned
(PINNED_SWAPS: its exit status and its last line), so a regeneration that
does not reproduce it fails, and nothing of either is saved.

THE LENGTH-ONLY SWAP. The longer source is the first source and one frame
more, so the longer pair's correction file differs from the first pair's in
its length alone. The run requires it, from the files' own blocks: every
block before each stream's last (its complete opening blocks) holds the same
index, sample count, flags and bitstream payload, .wv to .wv and .wvc to
.wvc; and of what the bridge's correctionMatches compares, first-hybrid.wv
and longer-hybrid.wvc differ in their declared totals and their ends alone
(their opening blocks' index, samples and flags equal, the .wvc's opening
block a correction bitstream, its last block final). It records what else
differs: the declared total in every header, the RIFF header's sizes, the
block checksums, the last blocks.

THE SOURCES. Two channels of xorshift32 (x ^= x << 13; x ^= x >> 17;
x ^= x << 5, on 32 bits), one generator a channel, each started at its seed;
a channel's sample n is the top 16 bits of its generator's state after n + 1
steps, read as a signed 16-bit two's complement value; frame n is the left
sample then the right, each little-endian. The first source is 6,000 frames
(0.125 s at 48 kHz, 24,000 bytes), the donor and the longer source 6,001.
Each is written as a 44-byte canonical WAV (RIFF, WAVE, a 16-byte PCM fmt
chunk, data) in a temporary directory, which the run removes.

Every expected value is checked before anything is written: a lossless
decode must be the source's PCM byte for byte and frame for frame, the -i
decode must succeed with exactly the first source's frames and at least one
sample that differs, the longer source's first 6,000 frames must be the
first source's, each swap must give its pinned result (the donor's, exit 1),
and the length-only swap must hold as above. Failures are gathered; a run
with any writes nothing to --out, keeps the temporary directory, and exits 1.

THE SUMMARY. The run prints a JSON report of every command, its exit status
and the SHA-256 of every input and output. --summary FILE writes that report
to FILE, replacing what FILE held, once the run has validated its fixtures:
when they passed, and when validation failed (the report then names each
failure). The tool preflight (a missing tool, or a version but 5.9.0) and
the setup run before that and exit at once, leaving FILE as it was.

Requires wavpack and wvunpack 5.9.0 (libwavpack 5.9.0): another version may
write other bytes, so the run refuses it. Made with Ubuntu 26.04's
wavpack 5.9.0-1 (/usr/bin/wavpack, /usr/bin/wvunpack).

Usage (from this directory):
    python3 wavpack_reference_fixtures.py [--out DIR] [--summary FILE]
        [--wavpack PATH] [--wvunpack PATH] [--keep]
"""
import argparse
import hashlib
import json
import os
import shutil
import struct
import subprocess
import sys
import tempfile

RATE = 48000
CHANNELS = 2
BYTES_PER_FRAME = 4

# name: (frames, left seed, right seed)
SOURCES = {
    "first": (6000, 0x9E3779B9, 0x7F4A7C15),
    "donor": (6001, 0x85EBCA6B, 0xC2B2AE35),
    "longer": (6001, 0x9E3779B9, 0x7F4A7C15),
}

VERSION = "5.9.0"

# The result each swap gave when measured, which a regeneration must give
# again: the exit status and the last line the decoder wrote.
PINNED_SWAPS = {
    "donor": {"exit": 1, "last": "missing data or crc errors detected in 9 block(s)!"},
    "longer": {"exit": 1, "last": "missing data or crc errors detected in 1 block(s)!"},
}

# WavPack's block header flag and metadata ids the length-only check reads
# (wavpack.h).
FINAL_BLOCK = 0x1000
ID_WV_BITSTREAM = 0xA
ID_WVC_BITSTREAM = 0xB
ID_RIFF_HEADER = 0x21
ID_BLOCK_CHECKSUM = 0x2F


def xorshift32(x):
    x ^= (x << 13) & 0xFFFFFFFF
    x ^= x >> 17
    x ^= (x << 5) & 0xFFFFFFFF
    return x


def channel(seed, frames):
    x, out = seed, []
    for _ in range(frames):
        x = xorshift32(x)
        out.append(x >> 16)
    return out


def source_pcm(name):
    frames, left, right = SOURCES[name]
    ls, rs = channel(left, frames), channel(right, frames)
    out = bytearray()
    for i in range(frames):
        out += struct.pack("<HH", ls[i], rs[i])
    return bytes(out)


def wav_file(data):
    fmt = struct.pack("<HHIIHH", 1, CHANNELS, RATE, RATE * BYTES_PER_FRAME, BYTES_PER_FRAME, 16)
    return (b"RIFF" + struct.pack("<I", 4 + 8 + len(fmt) + 8 + len(data)) + b"WAVE" +
            b"fmt " + struct.pack("<I", len(fmt)) + fmt +
            b"data" + struct.pack("<I", len(data)) + data)


def data_payload(path):
    """The data chunk of the WAV file at path, its fmt chunk checked."""
    with open(path, "rb") as f:
        b = f.read()
    if b[0:4] != b"RIFF" or b[8:12] != b"WAVE":
        raise ValueError("%s: not a RIFF WAVE file" % path)
    pos, fmt, data = 12, None, None
    while pos + 8 <= len(b):
        cid, size = b[pos:pos + 4], struct.unpack("<I", b[pos + 4:pos + 8])[0]
        body = b[pos + 8:pos + 8 + size]
        if len(body) != size:
            raise ValueError("%s: chunk %r cut short" % (path, cid))
        if cid == b"fmt ":
            fmt = body
        elif cid == b"data":
            data = body
        pos += 8 + size + (size & 1)
    if fmt is None or data is None:
        raise ValueError("%s: no fmt or no data chunk" % path)
    tag, channels, rate, _, align, bits = struct.unpack("<HHIIHH", fmt[:16])
    if (tag, channels, rate, align, bits) != (1, CHANNELS, RATE, BYTES_PER_FRAME, 16):
        raise ValueError("%s: fmt %r, want 16-bit PCM, 2 channels, 48000 Hz" % (path, fmt[:16]))
    if len(data) % BYTES_PER_FRAME:
        raise ValueError("%s: a data chunk of %d bytes is no whole frame" % (path, len(data)))
    return data


def compare(got, want):
    """How the PCM got compares with want: frames, the frames and samples
    that differ, and whether the two are the same bytes."""
    frames = len(got) // BYTES_PER_FRAME
    diff_frames = diff_samples = 0
    for i in range(min(frames, len(want) // BYTES_PER_FRAME)):
        a = got[i * 4:i * 4 + 4]
        b = want[i * 4:i * 4 + 4]
        if a != b:
            diff_frames += 1
            diff_samples += (a[0:2] != b[0:2]) + (a[2:4] != b[2:4])
    return {"frames": frames, "sourceFrames": len(want) // BYTES_PER_FRAME,
            "differingFrames": diff_frames, "differingSamples": diff_samples,
            "same": got == want}


def blocks(data):
    """The WavPack blocks of a file: each header's fields and its metadata
    sub-blocks by function id, in order. A file that is not a run of whole
    blocks is a ValueError."""
    out, pos = [], 0
    while pos < len(data):
        if data[pos:pos + 4] != b"wvpk" or pos + 32 > len(data):
            raise ValueError("no block header at byte %d" % pos)
        size = struct.unpack("<I", data[pos + 4:pos + 8])[0] + 8
        total_low, index_low, samples, flags, crc = struct.unpack("<IIIII", data[pos + 12:pos + 32])
        total = None if total_low == 0xFFFFFFFF else total_low + (data[pos + 11] << 32) - data[pos + 11]
        subs, p, end = [], pos + 32, pos + size
        while p < end:
            ident, words, head = data[p], data[p + 1], 2
            if ident & 0x80:
                words, head = data[p + 1] | data[p + 2] << 8 | data[p + 3] << 16, 4
            length = words * 2 - (1 if ident & 0x40 else 0)
            subs.append((ident & 0x3F, data[p + head:p + head + length]))
            p += head + words * 2
        if p != end or end > len(data):
            raise ValueError("a block at byte %d runs past its end" % pos)
        out.append({"index": index_low | data[pos + 10] << 32, "samples": samples, "flags": flags,
                    "crc": crc, "total": total, "size": size, "subs": subs})
        pos = end
    return out


def sub(block, ident):
    return next((d for i, d in block["subs"] if i == ident), None)


def length_only(first_wv, first_wvc, longer_wv, longer_wvc, failures):
    """Checks that longer-hybrid.wvc differs from first-hybrid.wv in its
    length alone, and records what else differs between the two pairs."""
    report = {}
    for ext, a_bytes, b_bytes, bitstream in (("wv", first_wv, longer_wv, ID_WV_BITSTREAM),
                                             ("wvc", first_wvc, longer_wvc, ID_WVC_BITSTREAM)):
        a, b = blocks(a_bytes), blocks(b_bytes)
        rows = []
        if len(a) != len(b):
            failures.append("first-hybrid.%s holds %d blocks, longer-hybrid.%s %d" % (ext, len(a), ext, len(b)))
        for i in range(min(len(a), len(b)) - 1):
            x, y = a[i], b[i]
            same = {k: x[k] == y[k] for k in ("index", "samples", "flags")}
            same["bitstream"] = sub(x, bitstream) is not None and sub(x, bitstream) == sub(y, bitstream)
            if not all(same.values()):
                failures.append("opening block %d of the two .%s files differs: %r" % (i, ext, same))
            rows.append({"block": i, "index": x["index"], "samples": x["samples"], "flags": "%#x" % x["flags"],
                         "bitstreamBytes": len(sub(x, bitstream) or b""),
                         "totals": [x["total"], y["total"]], "crcEqual": x["crc"] == y["crc"],
                         "checksumsDiffer": sub(x, ID_BLOCK_CHECKSUM) != sub(y, ID_BLOCK_CHECKSUM),
                         "otherSubBlocksDiffering": sorted("%#x" % k for k, _ in x["subs"]
                                                           if k not in (ID_BLOCK_CHECKSUM,) and sub(x, k) != sub(y, k))})
        report[ext] = {"openingBlocks": rows,
                       "lastBlocks": [{"index": z[-1]["index"], "samples": z[-1]["samples"]} for z in (a, b)]}
    riff = {}
    for name, data in (("first", first_wv), ("longer", longer_wv)):
        h = sub(blocks(data)[0], ID_RIFF_HEADER)
        riff[name] = {"riffSize": struct.unpack("<I", h[4:8])[0], "dataSize": struct.unpack("<I", h[40:44])[0]}
    report["riffHeaders"] = riff
    # What correctionMatches compares, for first-hybrid.wv beside longer-hybrid.wvc.
    wv = blocks(first_wv)[0]
    wvc = blocks(longer_wvc)
    o, last = wvc[0], wvc[-1]
    checks = {
        "opening index equal": o["index"] == wv["index"],
        "opening samples equal": o["samples"] == wv["samples"],
        "opening flags equal": o["flags"] == wv["flags"],
        "opening block a correction bitstream": sub(o, ID_WVC_BITSTREAM) is not None,
        "last block final": bool(last["flags"] & FINAL_BLOCK),
        "declared totals differ": o["total"] != wv["total"],
        "ends differ": last["index"] + last["samples"] != wv["total"],
    }
    report["correctionMatches"] = {"checks": checks, "wvTotal": wv["total"], "wvcTotal": o["total"],
                                   "wvcEnd": last["index"] + last["samples"]}
    if not all(checks.values()):
        failures.append("the longer .wvc does not differ from first-hybrid.wv in its length alone: %r" % checks)
    return report


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def file_sha256(path):
    with open(path, "rb") as f:
        return sha256(f.read())


def run(argv, cwd):
    p = subprocess.run(argv, cwd=cwd, stdin=subprocess.DEVNULL,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    text = p.stdout.decode("utf-8", "replace").replace("\r", "\n")
    lines = [ln.rstrip() for ln in text.split("\n") if ln.strip()]
    return {"argv": [os.path.basename(argv[0])] + argv[1:], "exit": p.returncode, "output": lines}


def require_version(tool, name):
    try:
        p = subprocess.run([tool, "--version"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    except OSError as err:
        sys.exit("cannot run %s: %s" % (tool, err))
    got = p.stdout.decode("utf-8", "replace").split()
    want = [name, VERSION, "libwavpack", VERSION]
    if p.returncode != 0 or got != want:
        sys.exit("%s --version said %r, want %r: another version may write other bytes" % (tool, got, want))
    return " ".join(want[:2]) + " / " + " ".join(want[2:])


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=os.path.join(here, "..", "b489", "reference"))
    ap.add_argument("--summary")
    ap.add_argument("--wavpack", default=shutil.which("wavpack"))
    ap.add_argument("--wvunpack", default=shutil.which("wvunpack"))
    ap.add_argument("--keep", action="store_true", help="keep the temporary directory")
    args = ap.parse_args()
    if not args.wavpack or not args.wvunpack:
        sys.exit("wavpack and wvunpack are needed (--wavpack, --wvunpack)")
    summary = {"tools": {"wavpack": require_version(args.wavpack, "wavpack"),
                         "wvunpack": require_version(args.wvunpack, "wvunpack")},
               "sources": {}, "encodes": [], "decodes": [], "failures": []}

    tmp = tempfile.mkdtemp(prefix="b767-")
    pcm = {}
    for name in SOURCES:
        pcm[name] = source_pcm(name)
        with open(os.path.join(tmp, name + ".wav"), "wb") as f:
            f.write(wav_file(pcm[name]))
        frames, left, right = SOURCES[name]
        summary["sources"][name] = {"frames": frames, "leftSeed": "0x%08X" % left,
                                    "rightSeed": "0x%08X" % right, "pcmSHA256": sha256(pcm[name]),
                                    "wavSHA256": file_sha256(os.path.join(tmp, name + ".wav"))}
    if pcm["longer"][:len(pcm["first"])] != pcm["first"]:
        summary["failures"].append("the longer source's first 6,000 frames are not the first source's")

    enc = os.path.join(tmp, "encode")
    os.mkdir(enc)
    for name in SOURCES:
        shutil.copyfile(os.path.join(tmp, name + ".wav"), os.path.join(enc, name + ".wav"))
    for argv in ([args.wavpack, "first.wav", "-o", "first-lossless.wv"],
                 [args.wavpack, "-b2.25", "-c", "first.wav", "-o", "first-hybrid.wv"],
                 [args.wavpack, "-b2.25", "-c", "donor.wav", "-o", "donor-hybrid.wv"],
                 [args.wavpack, "-b2.25", "-c", "longer.wav", "-o", "longer-hybrid.wv"]):
        r = run(argv, enc)
        summary["encodes"].append(r)
        if r["exit"] != 0:
            summary["failures"].append("encode %s exited %d" % (" ".join(r["argv"]), r["exit"]))
    encoded = ["first-lossless.wv", "first-hybrid.wv", "first-hybrid.wvc", "donor-hybrid.wv", "donor-hybrid.wvc",
               "longer-hybrid.wv", "longer-hybrid.wvc"]
    sums, data = {}, {}
    for n in encoded:
        p = os.path.join(enc, n)
        if os.path.exists(p):
            with open(p, "rb") as f:
                data[n] = f.read()
            sums[n] = sha256(data[n])
        else:
            summary["failures"].append("the encode wrote no %s" % n)
    summary["encoded"] = {n: {"sha256": sums.get(n), "bytes": len(data[n]) if n in data else None} for n in encoded}
    if all(n in data for n in ("first-hybrid.wv", "first-hybrid.wvc", "longer-hybrid.wv", "longer-hybrid.wvc")):
        try:
            summary["lengthOnly"] = length_only(data["first-hybrid.wv"], data["first-hybrid.wvc"],
                                                data["longer-hybrid.wv"], data["longer-hybrid.wvc"],
                                                summary["failures"])
        except ValueError as err:
            summary["failures"].append("the length-only check could not read a block: %s" % err)

    # Each decode in a directory of its own, holding its inputs alone, under
    # the names it is handed.
    decodes = [
        # label, flags, {name in the directory: corpus file}, the .wv, source, expectation
        ("lossless", [], {"first-lossless.wv": "first-lossless.wv"}, "first-lossless.wv", "first", "same"),
        ("first pair", [], {"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "first-hybrid.wvc"},
         "first-hybrid.wv", "first", "same"),
        ("donor pair", [], {"donor-hybrid.wv": "donor-hybrid.wv", "donor-hybrid.wvc": "donor-hybrid.wvc"},
         "donor-hybrid.wv", "donor", "same"),
        ("first hybrid, correction ignored", ["-i"],
         {"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "first-hybrid.wvc"},
         "first-hybrid.wv", "first", "lossy"),
        ("first hybrid, the donor's correction under its stem", [],
         {"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "donor-hybrid.wvc"},
         "first-hybrid.wv", "first", "swap:donor"),
        ("longer pair", [], {"longer-hybrid.wv": "longer-hybrid.wv", "longer-hybrid.wvc": "longer-hybrid.wvc"},
         "longer-hybrid.wv", "longer", "same"),
        ("first hybrid, the longer source's correction under its stem", [],
         {"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "longer-hybrid.wvc"},
         "first-hybrid.wv", "first", "swap:longer"),
    ]
    payloads = {}
    for i, (label, flags, files, wv, src, expect) in enumerate(decodes):
        d = os.path.join(tmp, "decode-%d" % (i + 1))
        os.mkdir(d)
        for local, corpus in files.items():
            if corpus in data:
                with open(os.path.join(d, local), "wb") as f:
                    f.write(data[corpus])
        out = wv[:-len(".wv")] + ".wav"
        r = run([args.wvunpack] + flags + [wv, "-o", out], d)
        r.update({"label": label, "inputs": {local: {"file": corpus, "sha256": sums.get(corpus)}
                                             for local, corpus in files.items()},
                  "source": src, "expect": expect})
        if r["exit"] == 0:
            try:
                payload = data_payload(os.path.join(d, out))
            except ValueError as e:
                summary["failures"].append("%s: %s" % (label, e))
            else:
                payloads[label] = payload
                r["wavSHA256"] = file_sha256(os.path.join(d, out))
                r["pcmSHA256"] = sha256(payload)
                r["comparison"] = compare(payload, pcm[src])
        summary["decodes"].append(r)
        c = r.get("comparison")
        if expect == "same" and not (r["exit"] == 0 and c and c["same"] and c["frames"] == SOURCES[src][0]):
            summary["failures"].append("%s: want exit 0 and the %s source's PCM, got exit %d, %r" % (label, src, r["exit"], c))
        if expect == "lossy" and not (r["exit"] == 0 and c and c["frames"] == SOURCES[src][0] and c["differingSamples"] > 0):
            summary["failures"].append("%s: want exit 0, %d frames and a sample that differs, got exit %d, %r" % (
                label, SOURCES[src][0], r["exit"], c))
        if expect.startswith("swap:"):
            pin = PINNED_SWAPS[expect[len("swap:"):]]
            last = r["output"][-1] if r["output"] else ""
            if r["exit"] != pin["exit"] or last != pin["last"]:
                summary["failures"].append("%s: want exit %d and %r, got exit %d and %r" % (
                    label, pin["exit"], pin["last"], r["exit"], last))

    if not summary["failures"] and payloads["lossless"] != payloads["first pair"]:
        summary["failures"].append("the lossless decode and the first pair's are not the same bytes")

    saved = {}
    if not summary["failures"]:
        saved = {"first.pcm": payloads["lossless"], "donor.pcm": payloads["donor pair"],
                 "longer.pcm": payloads["longer pair"],
                 "first-hybrid-lossy.pcm": payloads["first hybrid, correction ignored"]}
    summary["saved"] = {n: {"sha256": sha256(b), "bytes": len(b)} for n, b in saved.items()}

    if summary["failures"]:
        summary["kept"] = tmp
        print(json.dumps(summary, indent=2))
        if args.summary:
            with open(args.summary, "w") as f:
                json.dump(summary, f, indent=2)
        sys.exit(1)

    os.makedirs(args.out, exist_ok=True)
    for n in encoded:
        with open(os.path.join(args.out, n), "wb") as f:
            f.write(data[n])
    for n, b in saved.items():
        with open(os.path.join(args.out, n), "wb") as f:
            f.write(b)
    if args.keep:
        summary["kept"] = tmp
    else:
        shutil.rmtree(tmp)
    print(json.dumps(summary, indent=2))
    if args.summary:
        with open(args.summary, "w") as f:
            json.dump(summary, f, indent=2)


if __name__ == "__main__":
    main()
