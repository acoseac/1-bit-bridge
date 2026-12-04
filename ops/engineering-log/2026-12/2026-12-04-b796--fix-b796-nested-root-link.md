## 2026-12-04 — B796: library roots one inside another through a link, refused at admission

Branch `fix/b796-nested-root-link`, from main 9a6e77a1. Commit 9d53c040 adds the four tests alone
(`cmd/bridge/nested_root_link_test.go`, `internal/admin/nested_root_link_test.go`); commit a5c4c140
is the check, its four admissions and the doctor's line; the commit after it holds this record, the
scanner rules line and its long form, and a comment of `nested_roots.go` the check made stale.

### The hazard

With `libraryRoots: [/music, /alias/usb]`, `/alias` a link to `/music` and `/music/usb` a volume's
mount point, the config loads and serve starts: the folder names differ. `nestedRootsUnder` compares
the configured spellings, so a walk of `/music` protects no `music/usb` prefix. Mounted, a track has
two keys, `music/usb/Band/old.flac` and `usb/Band/old.flac`; once the volume goes, leaving a bare
mount point or no folder, the inner root reads as absent and is spared, while each full scan counts
the outer copy missing and the third reaps it, its folder and a tombstone with it. A console upload
into `music` meanwhile passes the write guard's fast path (the destination's folder resolves to
itself), lands on the bare mount point, and disarms the inner root's empty guard.

### The fix

One check where roots are admitted (`manifest.CheckNestedRootLinks`), closing both sequences for a
configuration already detectable, its indexed rows included. Each root is resolved once
(`fsutil.ResolveLinks`; where it is not there, its nearest folder that resolves, the names below kept
only where `os.Lstat` proves the first absent, so a dangling link proves nothing). A pair is refused
where the outer root's folder is, by `os.SameFile`, one of the inner root's resolved folders above it
and the inner root as configured is not the outer root as configured joined with the tail below that
folder (`caseLook.under`, so a volume that folds case keeps `music/USB` over `music/usb`). Serve asks
it after the accessibility check and before the data dir's lock, counting no start and asking no early
rollback; `bridge scan` before `OpenStore`; the console's root add after the basename check, 409
`nested-through-link` in fixed words; the offline `library add` in its config turn before the wipe;
both doctors a `nested-root-links` line, a bounded work on the roots in effect. Removals stay open, for
repair. Serve, scan and the doctor name the remedy: the inner root in place as the folder's path in
the outer one, in `BRIDGE_LIBRARY_ROOTS` where set, the count and the folder name kept, and
`directMedia.libraryRoot` matched; an upload on the bare mount point kept outside both roots.

### Red first, and the controls

On 9d53c040 each refusal case failed by assertion, on Linux: serve reached `invalid --addr` for five
layouts and for the variable over good YAML, where the doctor had no line; three scans passed, the
third reaping `music/usb/Band/old.flac` and the folder `music/usb/Band` with one journal row while
`usb/Band/old.flac` stayed; a scan made its data dir; both root adds saved the second root and wiped
the rows. Every acceptance case passed there and after. Nine controls by `go test -overlay`, each
predicted by name: the checker answering nil gave back exactly those reds; each of the four calls
bypassed alone turned only its own test red; scan's check moved after `OpenStore` turned only the fresh
data dir red; the suffix trusted turned only public serve's dangling link red; the doctor's roots
dropped turned only the doctor's half red; the ancestor identity replaced by `caseLook.under` turned
nothing red on Linux, as predicted, its red being APFS's.

### What stays open

A link changed after a check, or one first resolving later, is not seen until the next; roots that
resolve to one folder, bind mounts and races are outside it; real-path nesting still makes both keys;
reaped rows stay reaped; a replacement of another folder name changes its keys; resolution can wait on
a slow mount; dropping a third root can rescan a later conflict. The link cases' native runs on macOS
(APFS, case folding) and Windows (junctions) were not made on this host.
