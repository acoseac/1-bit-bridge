## 2026-12-23 — B1658: `--gc` reads its settings again, and one folder in two spellings is one

The first version of the refusal left three gaps, closed here. The rule, its reasons and its
residuals are in `ops/History-rules-jobs.md`.

### What went wrong before
- **The second question asked old settings.** `--gc` read `bridge.yaml` once, as it started. A built
  bridge stopped in its walk, given a library folder inside the variants directory by a new
  `bridge.yaml` renamed into place, and let go on, unlinked an aged original in that folder and
  exited 0, in `bridge upscale`, `optimize` and `render` alike. It refuses now, exits 1 and names the
  folder; where the new file is no YAML it refuses as well, and says that it cannot read it.
- **One folder spelled twice compared as two.** No filesystem here takes two spellings for one
  folder, so `TestOverlapTakesOneFolderInTwoSpellingsForOne` gives the comparison a stat that does;
  where the disk itself does, as on macOS, it asks `Overlap` as well.
- **The doctor recommended `bridge upscale --gc`** over files that may be original recordings, and
  did not say that it can refuse.

### What it settled besides
- **"Nothing was unlinked" was too much.** Old render scratch goes between the two questions, so the
  refusal speaks of rendition files alone.
- **The exception still covers a root that is a link.** A scan of one that leads to the folder around
  the data directory listed a file in `transcoded/`; a scan by the folder's own path did not. The
  exception resolves links before it compares, so the sweeps clean that directory under both.

### Controls
Seventeen, each failing the cases predicted for it: the second question over either reading alone,
its error ignored, the first settings answered again, `optimize` and `render` left without it;
identities not compared, compared one way only, given up at a folder that is absent, granted to the
exception, asked where it applies; the exception without its first half; the doctor's sentence
missing from a hint, or said by one that recommends nothing. Comparing with the folder's parent in
place of the folder makes every pair of siblings overlap, and fails each run over a library that
lies beside the variants directory, not only the case written for it.
