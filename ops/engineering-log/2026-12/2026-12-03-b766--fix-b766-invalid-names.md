## 2026-12-03 — B766: on Windows a library path whose name Windows refuses answers 400, not 500

Branch `fix/b766-invalid-names`, from main 1de8a147. Commit 000073bd changes `internal/fs`
(`fs.go`, `invalid_name_windows.go`, `invalid_name_other.go` and the Windows test file
`invalid_name_windows_test.go`) and one test of `internal/api` (`files_test.go`); the commit after
it holds this record, the rules line and its long form. Line numbers are 000073bd's unless
1de8a147 is named.

### The sighting

Windows CI of #1423, 2026-11-07: `/v1/download` and `/v1/read`, asked by
`TestWavPackMonkeysAudioAndCorrectionFilesAreServedAsTheyAre` for the host's absolute path of a
file beside the library root, answered 500 on Windows where Linux and macOS answer 404. At
1de8a147 the test expects that 500 on Windows, citing backlog B766 (`internal/api/files_test.go`
890-897). Nothing outside the root was served.

### The cause

`resolveParts` (`internal/fs/fs.go` 214) refuses a NUL, a `..` segment between slashes (227-234)
and anything the join and the prefix check (321-332) place outside the root. On Windows a path
such as `C:\x\y.wvc` passes all three: it holds no `/`, `path.Clean` leaves its backslashes, and
Go's Windows `filepath.Join` keeps a later drive inside its result (`path/filepath/path_windows.go`
69-114 in Go 1.27.3: an element that does not end in a separator or a colon takes a `\` before the
next, and `Clean` leaves a colon after the volume name alone), so the path is `<root>\C:\x\y.wvc`,
under the root's prefix. Windows refuses to look that name up, ERROR_INVALID_NAME (errno 123), as
it refuses a `?`, `*`, `"`, `<`, `>` or `|` in a name. `ResolveChecked`'s stat (386-399 at
1de8a147) failed with neither not-exist nor ENOTDIR, so it returned the error, and
`writeResolveError` (`internal/api/files.go` 757-775) answered 500 `internal` and logged an error.
A temp path on another volume form lands below the root otherwise: on a share (`\\host\share\…`)
the `Clean` that ends `Join` folds the separators that lead it into one and the path is an
ordinary name below the root, and a device path (`\\?\C:\…`) keeps its `?` below the root. That is
reasoning, not a measurement, and the test asserts no status for those forms: its byte check
proves only that the response omitted the outside file's marker.

### The rule

`ResolveChecked` (`fs.go` 370-412) takes the root from `resolveParts` (395) and, where the stat
fails and `isInvalidName` holds (403), stats that root: where the root stats it answers
`ErrBadPath` (405), which the routes answer 400 `bad_request` through `writeResolveError`'s
existing branch; otherwise the stat's error stands. `isInvalidName` is
`errors.Is(err, windows.ERROR_INVALID_NAME)` in `invalid_name_windows.go` and false in
`invalid_name_other.go` (`//go:build !windows`). An error from `filepath.Abs` inside
`resolveParts`, a name too long (`ERROR_FILENAME_EXCED_RANGE`) among them, is returned before the
stat, as before. The comment above `ResolveChecked` (387-393) says which failure is a bad path and
why.

The root's stat: `config.Validate` checks no root's existence or name
(`internal/config/config.go` 3902-3920), so a bridge can start with a root whose own name Windows
refuses, and every path below it then fails with errno 123. That is the server's fault, which a
400 would hand to every client as its own, so the refusal counts as a bad path only while the root
stats: one more stat, on that failure alone.

B414's rule is unchanged: ENOTDIR stays the only widening of not found, and this maps to a bad
path, never to not found.

The residual: all the branch establishes is that Windows refused to look up a name below a root
that stats, so a link below the root whose target Windows refuses (the operator's own broken link,
which no client can play under either answer), or a filesystem answering errno 123 for another
cause, is answered 400 where it was 500.

### Windows alone

Refusing a drive-shaped name on every platform was weighed and refused:

- on Linux and macOS `X:` is a legal folder name, and a file below it is served as any other;
- a file trashed from under such a folder (the trash's own check, `internal/trash/trash.go` 269,
  refuses a NUL and a backslash alone) would fail its restore, which resolves the origin again
  (`internal/trash/restore.go` 430);
- a configured root named `X:` would be listed and stat'ed (`internal/api/files.go` 70 and 186)
  but refused when browsed.

The leading-slash rule (`fs.go` 236-253: a leading `/` is a redundant prefix of the root's) is
unchanged too.

### Tests

`internal/fs/invalid_name_windows_test.go`, Windows alone. `TestANameWindowsRefusesIsABadPath`
takes `C:\x\y.wvc`, `Artist/C:/track.wvc`, `Artist/what?.flac` and `Artist/a*b.flac` under a
single root whose `Artist` folder is made first, so each stat reaches the refused name. For each it
asserts the premise first, that `Resolve` succeeds and the stat of its result fails wrapping
ERROR_INVALID_NAME (naming the error where it does not), then that `ResolveChecked` answers
`ErrBadPath`. A colon in the last element is NTFS stream syntax and may answer another errno, so
the drive case is a folder `C:` with a file below it. `TestARootWhoseNameWindowsRefusesStaysAnError`
asks `Album/track.flac` below a root `<temp>\Mu?ic`: an error, neither `ErrBadPath` nor
`ErrNotFound`, whichever step refuses it (the root's `filepath.Abs`, which the resolver keeps, or
the stat). Both run on the Windows CI leg; on Linux, `go vet` for windows type-checks them. At
e9d4d0cd the second states its premises and names the stat whose error it keeps (the last
section).

`TestWavPackMonkeysAudioAndCorrectionFilesAreServedAsTheyAre` (`internal/api/files_test.go`
831-934):

- every refused path is asked from byte 0 to the end (`bytes=0-`, 924), its status and the outside
  file's bytes checked by two `t.Errorf` calls (926-931); at 1de8a147 one condition joined them,
  and a 10-byte body (`bytes=0-9`) could never hold the 17-byte marker, so the byte half was dead;
- `C:\x\outside.wvc` answers 400 on Windows and 404 elsewhere (909-912, 920);
- the host's own absolute path keeps its 404 off Windows, and on Windows the byte check alone, its
  temp folder possibly a share's (at e9d4d0cd, 400 where its volume is a plain drive letter: the
  last section);
- a request for `/Artist/Packed/01 a.wv`, escaped with `url.PathEscape`, answers 200 and that
  file's bytes on every platform (896-902);
- off Windows a file at `X:/what?.flac` is served as the other fixtures are, its downloads, a
  range, a tail and a stat (833-838).

### Controls

Predicted in writing before each ran, on 000073bd, the route test alone (non-race, the release
tags); an in-tree edit restored from memory and the tree checked byte-equal to the commit after
each, an overlay touching nothing tracked. Every one as predicted:

- `resolveParts` skipping the `..` refusal and the containment check for `../outside.wvc` alone,
  which serves the outside file: red, exactly four messages, both checks on both routes,
  "/v1/download of "../outside.wvc": status 206, want 400", "/v1/download of "../outside.wvc"
  served the file outside the root: status 206, body "not the library's"" and the same two for
  `/v1/read`; the leading-slash request and every other case green;
- the same edit under 1de8a147's test file (an overlay): red by the status half alone, one message
  a route ("status 206, want 400"), so the base caught that escape by its status only;
- every slash-delimited segment holding a colon refused on every platform, the alternative refused
  above: red on Linux, exactly seven messages, `X:/what?.flac`'s two downloads, its range, tail and
  stat at 400, and `C:\x\outside.wvc` at 400 where 404 is wanted, on both routes;
- this commit's route test over 1de8a147's `fs.go` (an overlay): green, every case, so the change
  moves nothing Linux answers;
- the mapping's logic on Linux, EACCES standing in for ERROR_INVALID_NAME (an overlay of
  `invalid_name_other.go` and a throwaway test file): a folder of mode 000 below a root that stats
  answers `ErrBadPath`, and a root below a folder of mode 000 keeps its permission error; with the
  root's stat taken out of the mapping the second answers `ErrBadPath`, red.

### The near-clones, reported and not changed

Each traced on Windows for `C:\x`, `C:/x` and `Artist/a?b` below a single root. In a multi-root
library the answer turns on whether the first segment matches a configured root's basename
(`fs.go` 280-284). Where it does not (`C:\x`, whose first segment is the whole value, `C:/x`, and
`Artist/a?b` beside no root named `Artist`), `ErrUnknownRoot` answers before any stat, 400 on the
routes that answer through `writeResolveError` and 404 on the upscale request's own mapping
(`internal/api/upscale.go` 306-307), before and after. Where it does, as `Artist/a?b` beside a
configured root named `Artist`, that root is chosen, the stat is reached, and every route answers
as for a single root below: 500 before and 400 after, the upscale request included, and the
console's player 404 throughout.

- `/v1/download` and `/v1/read` (`files.go` 229-305; `/v1/read` with a valid `Range`, else 400
  `range_required` first): no routing row names these paths, so `ResolveChecked` runs: 500
  `internal` before, 400 `bad_request` after, all three. A routed UPnP download (282) is proxied
  before any local resolution.
- `/v1/stat` (184-221): `matchesRoot` (`internal/api/reachability.go` 253) matches none of the
  three, each being neither empty nor a lone root's name, so it changes no answer: 500 before, 400
  after.
- `/v1/list` (67-156): 500 before, 400 after.
- `/v1/lyrics` (`internal/api/lyrics.go` 104-136): it answers 404 `lyrics_not_found` before any
  stat only while its store is nil (105), and serve wires the store unconditionally
  (`cmd/bridge/main.go` 5004), so in production the requested track's `ResolveChecked` (114) is
  reached: 500 before, 400 after. A failure resolving its stored sidecar (56) answers 410
  `lyrics_stale`, unchanged; that stat runs only for a track that resolved, on a name the scanner
  found.
- `/v1/waveform` and `/v1/spectrum` (`lookupAnalysisForRequest`, `internal/api/waveform.go`
  107-134): they answer 404 `waveform_not_found` or `spectrum_not_found` before the stat only
  while the analysis store is nil (108), and serve wires it even with analysis disabled
  (`cmd/bridge/main.go` 5003), so both reach the resolver: 500 before, 400 after.
- the upscale request (`internal/api/upscale.go` 298-313): 503 where upscaling is off and 400 for
  an unknown kind, both before the stat; the body's backslashes become slashes (251), so `C:\x` is
  asked as `C:/x`; then its own mapping, 500 `internal` before and 400 `bad_request` after, all
  three.
- the console's player (`internal/admin/player_audio.go` 311-347): `normaliseBrowsePath`
  (`handlers_library_browse.go` 932) refuses `C:\x` for its backslash, 400 `bad_path` before and
  after; `C:/x` and `Artist/a?b` reach `ResolveChecked` (343), whose every error answers 404
  `not_found`, before and after.
- DLNA (`cmd/bridge/dlna_wiring.go` 774): a renderer names a track by an id, never a path; the
  index resolves the manifest's stored paths with `Resolve`, which this change leaves alone, when
  it is built, so none of the three reaches it, and an id the index does not hold is 404, before
  and after.
- `validateRelativePath` (`internal/api/upscale_delete.go` 856): it refuses `C:\x` for its
  backslash, 400; it takes `C:/x` and `Artist/a?b`, which the delete looks up among the store's
  renditions with no resolver and no stat, 200 with `deletedCount` 0, before and after.

### Runs

On 000073bd: `go vet` of `./internal/fs/` and `./internal/api/` for linux, windows and darwin with
the release tags is clean, so the Windows test file type-checks; `internal/fs`'s tests and the
route test pass on Linux. The runs on this record's own commit are in the branch's report: a
record cannot hold the runs made on its own commit.

### The query each row asks, the root test's premises and the comment

Commit e9d4d0cd changes `internal/api/files_test.go`, `internal/fs/invalid_name_windows_test.go`
and the comment above `ResolveChecked`, no production code line; the commit after it holds this
section, the corrections above and the rules line's edit. Lines here are e9d4d0cd's.

- The refused paths' requests (`files_test.go` 928-936). `url.QueryEscape` sent a space as `+`,
  which `safeQuery` keeps as a `+` (`internal/api/query.go` 34-41), so a path holding a space was
  asked as another path, and the host's temp path, held to the byte check alone on Windows, would
  have probed nothing where it held one. Each row now sends
  `strings.ReplaceAll(url.QueryEscape(path), "+", "%20")` and first requires `safeQuery` to read
  exactly its path back from that query, the row's requests skipped otherwise (931-934); the
  space-and-NUL row holds an `&` too (924), which `url.PathEscape` leaves unescaped. Red first,
  with the check in place and the old encoding: `files_test.go:925: premise: the query
  "path=Artist%2FPacked%2F01+a%26b.wv%00.flac" asks for "Artist/Packed/01+a&b.wv\x00.flac", not
  "Artist/Packed/01 a&b.wv\x00.flac"`; green with the new one. Line 925 is the location the
  red-first run reported with the old encoding; at `e9d4d0cd` the check is at line 932.
- The host's temp path on Windows (911-916) expects 400 where `filepath.VolumeName` is exactly a
  letter and a colon, as the `C:\x\outside.wvc` row does, and keeps the byte check alone for any
  other volume form: a share, or a device path such as `\\?\C:` (Go's `VolumeName` takes any byte
  before a colon as a drive, `internal/filepathlite/path_windows.go` 206-216 in Go 1.27.3). Off
  Windows it stays 404.
- `TestARootWhoseNameWindowsRefusesStaysAnError` (`invalid_name_windows_test.go` 41-71) states its
  premises, each a `Fatalf`: the root's `filepath.Abs` succeeds (53), `Resolve` joins the child
  below it (57), and Windows refuses the stat of the root and of the child alike (61). It then
  requires the error kept to wrap ERROR_INVALID_NAME and to be neither `ErrBadPath` nor
  `ErrNotFound` (65-66), and to be an `*os.PathError` naming the child (68-69): both stats wrap
  the same errno, so only the path tells the child's stat from the root's.
- The comment above `ResolveChecked` (`fs.go` 387-396) says what the guard establishes, the
  residual under The rule; no code changed.

Controls, predicted in writing before each ran, on e9d4d0cd, each restored and the tree checked
byte-equal to the commit after it, every one as predicted:

- the encoding switched to `url.PathEscape`: red, one message, `files_test.go:932: premise: the
  query "path=Artist%2FPacked%2F01%20a&b.wv%00.flac" asks for "Artist/Packed/01 a", not
  "Artist/Packed/01 a&b.wv\x00.flac"`;
- the root test laid over on Linux as an untagged file (an overlay), EACCES standing in for
  ERROR_INVALID_NAME, its root below a folder of mode 000, `isInvalidName`'s other-platform twin
  answering a permission error: green at e9d4d0cd; with the root's stat taken out of the mapping,
  red by both verdict assertions (66 and 69 in the Windows file); with the root's stat error
  returned in place of the child's, red by the path assertion alone (69).

What the Windows job is predicted to show at e9d4d0cd: `windows-latest` keeps its Go temp folder
on a plain drive (`%TEMP%`, `C:\Users\RUNNER~1\AppData\Local\Temp`, `.github/workflows/gate.yml`
709-710), so the host-path row expects 400 and gets it, `<root>\C:\Users\…` being refused at its
`C:` below a root that stats; the root test is green, every premise holding. On a head without
the root's stat it is red at 66, `ErrBadPath`, and at 69, which says why.

Runs on e9d4d0cd's code: `go vet` and `go test -c` of `./internal/fs/` and `./internal/api/` for
windows/amd64, the target of the PR's `windows-latest` leg (`.github/workflows/gate.yml` 654), are
clean, and the two test binaries hold the new tests; on Linux, `go vet` of both packages is
clean, `go test` of both once passed 840 tests and 739 subtests, none failed, one skipped
(`TestResolveAcceptsFilesystemRootWindows`, Windows' alone), and `-race -count=3` passed 2,520 and
2,217, three times as many, none failed, that one skipped each time (`internal/api` 424 s); `make
fmt vet` is clean.
