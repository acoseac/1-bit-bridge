## 2026-12-04 — B796: library roots one inside another through a link, refused at admission

Branch `fix/b796-nested-root-link`, from main 9a6e77a1. Commit 9d53c040 adds the four tests alone
(`cmd/bridge/nested_root_link_test.go`, `internal/admin/nested_root_link_test.go`); commit a5c4c140
is the check, its four admissions and the doctor's line; 87ca20fe held this record's first form, the
scanner rules line and its long form, and changed a comment of `nested_roots.go`, whose cited line
84e14c16 then put back as it was, giving B796 a paragraph of its own. Round 2 (below): 68c9988d adds
its tests and two seams, 16c6be4c is its fix, and the records commit after it these corrections.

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

Runs at 87ca20fe, as #1621's merge commit (940cda58) records them (go1.27.3, linux/amd64): the
ordinary `go test ./...` passed across 95 packages; `-race` passed for `./cmd/bridge`,
`./internal/admin` and `./internal/manifest`; vet on four targets was clean; `gofmt -l` listed
nothing; `make docs-check` passed.

### What stays open

A link changed after a check, or one first resolving later, is not seen until the next; roots that
resolve to one folder, bind mounts and races are outside it; real-path nesting still makes both keys;
reaped rows stay reaped; a replacement of another folder name changes its keys; resolution can wait on
a slow mount; dropping a third root can rescan a later conflict. The link cases' native runs on macOS
(APFS, case folding) and Windows (junctions) were not made on this host.

### Round 2

At 84e14c16: a regular file at the mount point was refused already, with no test; at a volume root
the walk visited the inner root itself and named the outer root as its own replacement; a leaf whose
folder has the outer root's identity was refused on its parent; the remedy kept the folder name
unconditionally and prescribed an edit that gives two roots one folder name; the doctor's check was
the config loads' kind of work, so four checks held on stalled mounts held back the console doctor's
next load; it was submitted for one root, read every unanswered wait as a timeout and was bound to
the first run, whose answer bridge doctor --fix's second report reused; the managed doctors printed
paths and shell steps; and the 409's advice fitted one order of the add.

The fix: the walk takes the folders strictly above the inner root; a pair of one resolved spelling or
of two identities `os.SameFile` takes for one is skipped; the replacement is held to
`bridgefs.ValidateRoots` in a copy of the roots in effect (`NestedRootLinkError.Collision`), and the
remedy (`nestedRootLinkSteps`) keeps or changes the folder name as the edit does, or names no edit;
"through a link or another spelling"; the check is `ProbeRun.Topology`, a kind of its own in the
roots' class, asked of two roots or more, of the run `doctor.Run` hands `Deps.RootTopology`, its
unanswered waits worded by `Wait.Unanswered`; a managed reader gets a path-free fail and its
operator; the 409's one fixed message covers both orders.

Red first, on 68c9988d, whose production code is 84e14c16's, the pre-fix baseline (Linux): the
volume-root rows refused with Inner "/" and Replacement equal to
Outer; the equal-identity leaf refused in both orders; the collision prescribed "configure it as";
the fifth console load said 4 earlier loads had not finished; one root submitted two checks; a full
root class still began one; a stopped check read as a timeout; --fix asked one check and printed no
conflict; the remedy lacked its folder-name advice and the managed doctors printed paths; both 409
orders lacked the two-order advice. The public-serve and scan file rows, the distinct `MUSIC` target on
this case-sensitive volume and the past-bound row passed there, as coverage, the past-bound row because
its assertion matched the old timeout wording. 68c9988d also failed
cmd/bridge's goroutine-drain guard, which its pre-commit check did not run: the four-request test did
not drain its requests on cleanup; 16c6be4c adds the drain.

Fifteen controls on 16c6be4c by `go test -overlay`, each predicted by name, every anchor counted
once, each building: skipping a known non-directory inner form let public serve reach `--addr`
after its warn and the three file scans proceed, reaping `music/usb/Band/old.flac` and its folder
with one journal row while `usb/Band/old.flac` stayed; dropping every form with no first FileInfo
lost the proven-missing alias child's refusal alone; topology back on the loads' kind held the
corrected load back and let a full class start a check; the two-root guard removed made one root
submit two checks and, unpredicted, held the four-check case's one-root request on its own check to
that case's 90 s harness deadline (no assertion evidence); one wording for all three waits, the old
walk with string equality, the old walk alone, the identity skip removed, topology bound to the
first run, link-only words, an unconditional keep-name, an unchecked replacement, path-bearing
managed lines, the one-order 409 and an EqualFold ancestor match (the distinct `MUSIC` target) each
failed only its own assertions. Fourteen as predicted; the fifteenth added that deadline.

Gates on the fix staged before its drain line: pinned gofmt listed nothing; vet of `./...` and of
the four packages for linux/amd64, linux/arm64, darwin/arm64 and windows/amd64 passed; every
package's test binary compiled and linked (95); the four packages uncached, ordinary and under
`-race`, passed but for cmd/bridge's drain guard in both runs (binaries built before the drain
line; race cmd/bridge 2,068 s, admin 1,544 s). With the line, the drain and blank-keeper guards and
the case they named passed, as did the round's tests at `-count=3` (129, 12 and 9 PASS lines, none
skipped) and the cited-name and docblock guards. The full `make fmt vet test build-all` gate was
not run here: it is pending before a push. `make docs-check` with these records staged: no result
recorded; at the final head, a1199f38, the PR head that was squash-merged as 940cda58 (as GitHub
records it): no result recorded.

Native results: Linux alone. The APFS and case-folding branches and the junction cases were not run
on this host: pending a native run of a1199f38. The strict-ancestry (volume-root) case was not
pending: at that head it skipped on Windows always, so no native run there could cover it.
