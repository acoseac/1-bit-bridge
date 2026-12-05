## 2026-12-05 — B1173: the topology tests pin the first stat, use absolute folders, bound their waits

Branch `fix/b1173-nested-root-lows`, from main d3564b43 (B1165, #1625). Commit 0505313c changes two
tests; the records commit after it adds this entry and, for item 5, a clause in an existing sentence
of the B796 entry that identifies the PR head squash-merged. No production file changes.

### What changed

1. `TestTheTopologyCheckWalksStrictAncestorsAlone` counted the volume root's refused stats, which a
   stand-in answering the identity first and refusing a later lookup also meets, while the check
   keeps a stat's value and drops its error (`internal/manifest/nested_roots.go:429`). Each row now
   requires of the root's first stat no identity and `fs.ErrPermission` where withheld, the root's
   identity and no error where read, beside the count; the withheld row runs mirror first too.
2. A relative `TMPDIR` gives a relative `t.TempDir()` (go1.27.3's `testing.go:1615`). That test makes
   its folder absolute before `fsutil.ResolveLinks` (Windows' junction-aware resolver takes only an
   absolute path), and `TestEachListOfRootsIsATopologyWorkOfItsOwn` before deriving its roots.
3. The work-key test's four `Topology` waits share one context bounded by `doctorRootsDeadline`, a
   wait no answer ends failing at once (`Wait.Unanswered`): its probe clock stands still, so a work
   that never answered held it to the test binary's timeout. A healthy wait still ends by its work.
4. The volume-root test fails (`t.Fatalf`) if the derived root candidate has a parent distinct from
   itself; its skip passed silently.
5. The B796 entry says a1199f38 was the PR head squash-merged as 940cda58; here `git diff a1199f38
   940cda58` equals `git diff 9a6e77a1 25a1c970` (Lows 25) byte for byte.

### Proof and runs (linux/amd64, go1.27.3, the Makefile's tags, GOTMPDIR unset)

Each run predicted in writing first, and each came so, but for the line a failure cited, which a
mutation's added lines moved. Item 2, each test binary run from its package directory with `TMPDIR`
a relative folder made there: at d3564b43 the manifest test failed three rows at "the mirror's stat
answered <nil>" and both descendant rows at "want … refused as …" (the link's relative target
dangles), the doctor test at once at "the roots … loaded as …" (relative roots joined onto the
config's folder); on 0505313c both passed, and with an absolute `TMPDIR`. Item 4, `root` given the
fixture's folder: SKIP at d3564b43; on 0505313c FAIL, "no volume root is derived from …: … has a
folder above it"; put back, PASS. Item 1, on 0505313c, each control restored by path: the stand-in
answering the identity first and refusing the next lookup, and answering it beside
`fs.ErrPermission`, each failed the two withheld rows alone, at the first-stat assertion ("answered
&{/ …}, <nil>" and "…, permission denied"), the count passing; d3564b43's test passed both. Item 3,
the held stand-in (`standInTopology(t, p, true, nil)`) in the test's place: in d3564b43's test (by
`go test -overlay`) it ran to the test binary's timeout (the `go test` setting `-timeout 2m30s`); on
0505313c the test failed in 90.04 s, "gave no answer: the topology check was stopped: …", its work
let go and drained at cleanup; put back, PASS.

On 0505313c, whose Go files are the head's, in one build-slot session: the pinned gofmt listed neither
file and did list a misformatted probe; `go vet ./...` clean for linux/amd64, linux/arm64,
darwin/arm64 and windows/amd64; the two tests `-race -count=3`, 3 PASS lines each, none skipped;
`./internal/manifest/... ./cmd/bridge/...` ok (224.9 s, 732.2 s); `./...` ok in 95 packages, 16 with
no test files (cmd/bridge 784.4 s). With these records staged, `make docs-check` and cmd/bridge's
four source guards passed, a ghost name planted in this entry failing the citation guard first.
