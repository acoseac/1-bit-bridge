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
A temp path on a share (`\\host\share\…`) is another case: the `Clean` that ends `Join` folds the
separators that lead it into one, the path is an ordinary name below the root, and the answer is
404.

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

### Windows alone

Refusing a drive-shaped name on every platform was weighed and refused:

- on Linux and macOS `X:` is a legal folder name, and a file below it is served as any other;
- a file trashed from under such a folder (the trash's own check, `internal/trash/trash.go` 269,
  refuses a NUL and a backslash alone) would fail its restore, which resolves the origin again
  (`restore.go` 430);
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
the stat). Both run on the Windows CI leg; on Linux, `go vet` for windows type-checks them.

`TestWavPackMonkeysAudioAndCorrectionFilesAreServedAsTheyAre` (`internal/api/files_test.go`
831-934):

- every refused path is asked from byte 0 to the end (`bytes=0-`, 924), its status and the outside
  file's bytes checked by two `t.Errorf` calls (926-931); at 1de8a147 one condition joined them,
  and a 10-byte body (`bytes=0-9`) could never hold the 17-byte marker, so the byte half was dead;
- `C:\x\outside.wvc` answers 400 on Windows and 404 elsewhere (909-912, 920);
- the host's own absolute path keeps its 404 off Windows, and on Windows the byte check alone, its
  temp folder possibly a share's;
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
library the first segment names no root, so `ErrUnknownRoot` answers before any stat, 400 on the
routes that answer through `writeResolveError` and 404 on the upscale request's own mapping, before
and after.

- `/v1/download` and `/v1/read` (`files.go` 229-305; `/v1/read` with a valid `Range`, else 400
  `range_required` first): no routing row names these paths, so `ResolveChecked` runs: 500
  `internal` before, 400 `bad_request` after, all three. A routed UPnP download (282) is proxied
  before any local resolution.
- `/v1/stat` (184-221): `matchesRoot` (`internal/api/reachability.go` 253) matches none of the
  three, each being neither empty nor a lone root's name, so it changes no answer: 500 before, 400
  after.
- `/v1/list` (67-156): 500 before, 400 after.
- `/v1/lyrics` (`internal/api/lyrics.go` 104-136): 404 `lyrics_not_found` before any stat where
  lyrics are off; else the track's `ResolveChecked` (114), 500 before and 400 after. The sidecar's
  stat (56) runs only for a track that resolved, on a name the scanner found, and answers 410
  `lyrics_stale` for any error, unchanged.
- `/v1/waveform` and `/v1/spectrum` (`lookupAnalysisForRequest`, `internal/api/waveform.go`
  107-134): 404 `waveform_not_found` or `spectrum_not_found` where analysis is off; else 500
  before, 400 after.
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
