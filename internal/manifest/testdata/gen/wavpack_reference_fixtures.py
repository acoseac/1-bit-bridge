#!/usr/bin/env python3
"""Generate B767's WavPack reference corpus in ../b489/reference/ (backlog B767).

The bridge reads WavPack headers and decodes nothing (backlog B489), so its
tests were written against hand-built headers. This corpus is what the
reference encoder writes, and the reference decoder establishes which of its
files reconstruct the known PCM they were made from:

  first-lossless.wv          the first source, encoded lossless (plain wavpack)
  first-hybrid.wv/.wvc       the first source, encoded hybrid with its
                             correction file (wavpack -b2.25 -c)
  donor-hybrid.wv/.wvc       the donor source, one frame longer, encoded the
                             same way
  first.pcm                  the decode of first-lossless.wv, and of the pair
                             first-hybrid.wv + first-hybrid.wvc (one file: the
                             two decodes are byte for byte the same)
  donor.pcm                  the decode of the pair donor-hybrid.wv +
                             donor-hybrid.wvc
  first-hybrid-lossy.pcm     the decode of first-hybrid.wv with its correction
                             file ignored (wvunpack -i)

A decode's .pcm is the data chunk of the WAV file wvunpack restores, as it
stands: signed 16-bit little-endian, two channels interleaved, 48,000 Hz, no
header. The fifth decode, first-hybrid.wv beside donor-hybrid.wvc under the
name first-hybrid.wvc, in a directory of its own, is recorded (its exit
status, and only where it succeeds its PCM); nothing of it is saved unless it
succeeds.

THE SOURCES. Two channels of xorshift32 (x ^= x << 13; x ^= x >> 17;
x ^= x << 5, on 32 bits), one generator a channel, each started at its seed;
a channel's sample n is the top 16 bits of its generator's state after n + 1
steps, read as a signed 16-bit two's complement value; frame n is the left
sample then the right, each little-endian. The first source is 6,000 frames
(0.125 s at 48 kHz, 24,000 bytes), the donor 6,001. Each is written as a
44-byte canonical WAV (RIFF, WAVE, a 16-byte PCM fmt chunk, data) in a
temporary directory, which the run removes.

Every expected value is checked before anything is written: a lossless
decode must be the source's PCM byte for byte and frame for frame, the -i
decode must succeed with exactly the first source's frames and at least one
sample that differs. A check that fails writes nothing, keeps the temporary
directory, and exits 1.

Requires wavpack and wvunpack 5.9.0 (libwavpack 5.9.0): another version may
write other bytes, so the run refuses it. Made with Ubuntu 26.04's
wavpack 5.9.0-1 (/usr/bin/wavpack, /usr/bin/wvunpack).

Usage (from this directory):
    python3 wavpack_reference_fixtures.py [--out DIR] [--summary FILE]
        [--wavpack PATH] [--wvunpack PATH] [--keep]
It prints a JSON summary of every command, its exit status and the SHA-256
of every input and output; --summary writes it to FILE too.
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
}

VERSION = "5.9.0"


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
    p = subprocess.run([tool, "--version"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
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

    enc = os.path.join(tmp, "encode")
    os.mkdir(enc)
    for name in SOURCES:
        shutil.copyfile(os.path.join(tmp, name + ".wav"), os.path.join(enc, name + ".wav"))
    for argv in ([args.wavpack, "first.wav", "-o", "first-lossless.wv"],
                 [args.wavpack, "-b2.25", "-c", "first.wav", "-o", "first-hybrid.wv"],
                 [args.wavpack, "-b2.25", "-c", "donor.wav", "-o", "donor-hybrid.wv"]):
        r = run(argv, enc)
        summary["encodes"].append(r)
        if r["exit"] != 0:
            summary["failures"].append("encode %s exited %d" % (" ".join(r["argv"]), r["exit"]))
    encoded = ["first-lossless.wv", "first-hybrid.wv", "first-hybrid.wvc", "donor-hybrid.wv", "donor-hybrid.wvc"]
    sums = {}
    for n in encoded:
        p = os.path.join(enc, n)
        if os.path.exists(p):
            sums[n] = file_sha256(p)
        else:
            summary["failures"].append("the encode wrote no %s" % n)
    summary["encoded"] = {n: {"sha256": sums.get(n), "bytes": os.path.getsize(os.path.join(enc, n))
                              if n in sums else None} for n in encoded}

    # Each decode in a directory of its own, holding its inputs alone, under
    # the names the decoder is handed.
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
         "first-hybrid.wv", "first", "record"),
    ]
    payloads = {}
    for i, (label, flags, files, wv, src, expect) in enumerate(decodes):
        d = os.path.join(tmp, "decode-%d" % (i + 1))
        os.mkdir(d)
        for local, corpus in files.items():
            if corpus in sums:
                shutil.copyfile(os.path.join(enc, corpus), os.path.join(d, local))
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

    if not summary["failures"] and payloads["lossless"] != payloads["first pair"]:
        summary["failures"].append("the lossless decode and the first pair's are not the same bytes")

    saved = {}
    if not summary["failures"]:
        saved = {"first.pcm": payloads["lossless"], "donor.pcm": payloads["donor pair"],
                 "first-hybrid-lossy.pcm": payloads["first hybrid, correction ignored"]}
        swap = payloads.get("first hybrid, the donor's correction under its stem")
        if swap is not None and swap not in saved.values():
            saved["first-hybrid-swapped.pcm"] = swap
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
        shutil.copyfile(os.path.join(enc, n), os.path.join(args.out, n))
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
