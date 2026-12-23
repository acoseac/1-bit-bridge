## 2026-12-23 — B1658: `--gc` counts the settings file's own library folders, and the exception follows the scan

Three layouts still let a clean-up of the renditions delete an original recording, closed here. The
rule, its reasons and its residuals are in `ops/History-rules-jobs.md`.

### What went wrong before
- **`BRIDGE_LIBRARY_ROOTS` hid the file's own folders from `--gc`.** A built bridge served with the
  variable set, and its console added a folder inside the variants directory: `bridge.yaml` named it
  and the service listed a recording in it. `bridge upscale --gc`, run beside it with the same
  variable, unlinked an original there and exited 0. So did all three commands where the file named
  the folder from the start or gained it during the walk. They refuse now, exit 1 and name it.
- **The exception asked where the links lead, and the scan goes by name.** `bridge scan` listed a
  recording in `transcoded/` and `--gc` unlinked the original beside it with the library root a link
  to the folder around the data directory, with the data directory named through that link, and with
  the data directory a link to another folder of its root. With the root and the data directory both
  named through the link the scan lists nothing there, and the clean-up still runs.
- **A folder whose identity cannot be read counted as another folder**, and a data directory that does
  not resolve gave no reason. No filesystem here makes such an identity, so
  `TestOverlapCannotTellByAnIdentityItCannotRead` gives the comparison a stat that does.

### What it settled besides
- **The name to ask the scan's rule for is the one its walk meets**, not the configured one. With
  `Music/bridge` a link to `Music/Archive`, the configured name is passed over while the scan indexes
  `Music/Archive/transcoded`.
- **The background sweep still goes by the folders in effect.** With the variable set it refused over
  the folder the console had added for as long as that service ran. After the next start the folder is
  no library folder any more, and the first tick unlinked both `.flac` files in it.

### Controls
Nineteen, each failing the cases predicted for it. The file's own folders: left out of the first
reading or of the second, taken as written, the folders in effect dropped beside them, a file that
does not decode read as naming none, an empty one refused. The exception: without the scan's rule,
with that rule asked for the data directory's configured name or below the resolved root, and with
identities asked where it applies. The identities: compared one way only, either way; an error or an
identity unlike itself read as "not in it", for the folder and for one above it; an absent folder
read as "cannot tell", which also fails the six runs whose first library folder is never made. The
data directory left out of the question whether a path resolves, and the sentence for a folder that
cannot be reached taken out of the Jobs card.
