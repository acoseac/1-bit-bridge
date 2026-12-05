## 2026-12-05 — LOWS26: B1176 and B1177, linked fixtures under a relative TMPDIR, two tests' checks, two records

Branch `fix/lows26-tests-and-records`, from main b7ac8a54 (B1166, #1626). Commits: 5fcd2094 (B1176.1
alone), 881d22fc (the other Go changes, the tested head) and 40a582f2, the records commit that
corrected the B1173 and B1166 entries; production code changes one comment. Every completed run:
go1.27.3, native linux/amd64, `GOPROXY=off`, `GOFLAGS=-tags=ts_omit_webclient,ts_omit_debugeventbus`,
`GOMAXPROCS=8` (half the CPUs), `GOTMPDIR` unset, temp folders on disk under `.tmp/`, no link on their
way; each prediction was written before its run, and each run came as predicted, the raw decode's
error naming its field.

### What changed

- B1176.1: `linkedLayout` makes its folder absolute (`filepath.Abs`, checked), then resolves it
  (checked): under a relative `TMPDIR` each link's target repeated the relative folder and dangled.
- B1176.4 to B1176.6, `TestTheTopologyCheckWalksStrictAncestorsAlone`: its docblock says it fails if
  the derived root candidate has a parent distinct from itself; `Abs`'s error now has its own fatal
  check before the resolve (the guard before it already skipped `ResolveLinks` when `Abs` failed);
  the first-stat check branches on withheld rows (no identity, `fs.ErrPermission`) and read ones (no
  error, the root's identity), each with its own words and the pair it got.
- B1177.1: `generatedItemCount`'s comment says what a regeneration and the console each count.
  B1177.4: `wireItemsOf` stops on the typed decode's error by view, and only then on the raw one's.
- Records (B1176.2 to B1176.4, B1177.2, B1177.3): the B1173 entry's timeout wording, item 4 and item
  5's clause; the B1166 entry's never-set `json:"views"` line and the end of its mix-list sentence.

### Runs and controls

The manifest test binary ran from its package folder, `TMPDIR` the relative `.tmp/lows26-rel` or
that folder absolute. At b7ac8a54, relative: `TestTheTopologyCheckTakesEqualEndpointsForOneFolder`
failed both orders at `:899`, "with an identity of its own: <nil>, want the leaf refused", and
`TestAReplacementTwoRootsWouldShareANameIsNoEdit` at `:920`, "a replacement two roots would share a
name in: <nil>", and `:924`, "the replacement that keeps the names apart: <nil>"; absolute, both
passed. At 5fcd2094 both passed either way, and the parent's `linkedLayout` initialization in a copy
laid over the package (`go test -overlay`) gave the same four reds (`:900` twice, `:921`, `:925`);
with the overlay deleted, a binary rebuilt from the tracked tree passed the relative pair again. At
881d22fc the three topology tests passed relative. Controls there, each on a fresh copy that put
three lines above what it cites (so a copy's line is the head's plus three), its diff read, then
deleted, the test passing again and `git status` empty: the root's first stat answering its identity
beside `fs.ErrPermission` in the withheld rows failed those two alone at `:868` (head `:865`, their
`t.Errorf`), "answered &{/ …}, permission denied, want no identity and a refusal", the count
passing; `nil, nil` in the read rows, those two alone at `:872` (head `:869`), "answered <nil>,
<nil>, want its identity and no error"; the APE view's body `{` failed `two_days/intact` alone at
`:474` (head `:471`, its APE call, as `wireItemsOf` and the closure calling it are helpers), "view
APE: typed response unmarshal: unexpected end of JSON input";
`{"playlists":[{"items":[{"probe":1e1000}]}]}`, "view APE: raw JSON unmarshal: json: cannot
unmarshal number 1e1000 into Go struct field .playlists.0.items.0.probe of type float64".

### Gates on 881d22fc, and what did not run

The pinned `gofmt -l` of the three Go files listed none; `go vet ./...` was clean on the host and for
linux/amd64, linux/arm64, darwin/arm64 and windows/amd64; `-race -count=3` gave the three topology
tests 3 PASS lines each and the Lift Off test 3, none skipped; `-race` over manifest, api and
smartplaylistgen was ok (1531.3 s, 170.3 s, 35.8 s); `./...` gave 95 packages ok and 16 with no test
files (cmd/bridge 784.9 s). A first start of the gate, given eight CPUs and so `GOMAXPROCS=4`, was
stopped after its vets. With these records staged, `make docs-check` and the citation and docblock
guards passed. Tests ran on linux/amd64 alone: the other platforms were vetted only, so the Windows
junction branch and macOS's aliased temp folder under these fixtures are unrun. A later commit
rewrote the comment's last four lines (how the console counts, when the API omits Christmas),
corrected this entry and, as the nine-line comment (four at b7ac8a54) moves `generate.go`'s later
lines down by five, set `ops/History-rules-smart-mixes.md`'s `generate.go:517-528` to `:522-533`
and `:194,223` to `:194,228`, its calls at `:155,203` unmoved. There the pinned `gofmt -l` listed
nothing, `go vet ./internal/smartplaylistgen/` and `go build ./...` passed, and with the three files
staged the two guards and `make docs-check` passed; no test reran, as only a comment and records
changed.
